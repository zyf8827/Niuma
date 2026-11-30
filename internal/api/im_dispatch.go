package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"niuma/internal/agents/dispatcher"
	"niuma/internal/channel"
	"niuma/internal/conversation"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/notify"
	"niuma/internal/store"
)

var (
	errDispatcherModelUnconfigured = errors.New("dispatcher model not configured")
	errIMContextOnly               = errors.New("IM message retained as context")
)

func (s *Server) processIMMessage(ctx context.Context, msg channel.InboundMessage) error {
	ref := msg.ConversationRef()
	if ref.AccountID == "" || ref.ConversationID == "" || msg.PlatformMsgID == "" {
		return errIMRouteUnavailable
	}
	account, err := s.imAccount(ctx, ref.ProjectID, ref.AccountID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil || !imAccountAllows(account, msg) || s.dingtalk.isSelfMessage(msg) {
		return err
	}
	prj, err := s.store.GetProject(ctx, ref.ProjectID)
	if err != nil {
		return err
	}
	tickets, candidates, err := s.buildConversationCandidates(ctx, ref)
	if err != nil {
		return err
	}

	// A unique exact quote outranks heuristics, including when several tickets share a group.
	var quotedTicket string
	if msg.ReplyToMsgID != "" {
		for _, candidate := range candidates {
			if !candidate.LinkedMsgIDs[msg.ReplyToMsgID] {
				continue
			}
			if quotedTicket != "" {
				quotedTicket = ""
				break
			}
			quotedTicket = candidate.TicketID
		}
	}
	explicit := msg.MentionsBot || msg.ConvType == channel.ConvDirect
	var feedback *domain.QARecord
	if quotedTicket == "" && (explicit || msg.ReplyToMsgID != "") {
		feedback, err = dispatcher.FindQAFeedback(ctx, s.store, ref.ProjectID, ref.ConversationID, msg)
		if err != nil {
			return err
		}
	}
	if msg.ConvType == channel.ConvGroup {
		if !explicit && quotedTicket == "" && feedback == nil {
			if account.PullContext && slices.Contains(account.DwsGroupIDs, ref.ConversationID) {
				return errIMContextOnly
			}
			return nil
		}
		owned, err := s.store.ClaimIMGroup(ctx, ref.ProjectID, imClaimConversation(msg), msg.PlatformMsgID, ref.AccountID)
		if err != nil || !owned {
			return err
		}
	}
	if !explicit && quotedTicket != "" {
		_, err = s.attachIMMessageToTicket(ctx, quotedTicket, msg, false)
		return err
	}

	cfg := prj.AgentConfig.Dispatcher.Resolved()
	includeDws := account.PullContext && slices.Contains(account.DwsGroupIDs, ref.ConversationID)
	rows, err := s.store.ListIMContext(ctx, ref.Key(), time.Now().UTC().Add(-time.Duration(cfg.LookbackMinutes)*time.Minute), cfg.LookbackMaxMessages, includeDws)
	if err != nil {
		return err
	}
	window := make([]channel.InboundMessage, 0, len(rows)+1)
	for _, raw := range rows {
		var before channel.InboundMessage
		if json.Unmarshal(raw, &before) == nil && before.PlatformMsgID != msg.PlatformMsgID && before.ConversationRef() == ref &&
			!before.SentAt.After(msg.SentAt) && !s.dingtalk.isSelfMessage(before) {
			window = append(window, before)
		}
	}
	sort.SliceStable(window, func(i, j int) bool { return window[i].SentAt.Before(window[j].SentAt) })
	window = dispatcher.TrimWindow(append(window, msg), cfg.LookbackMaxMessages, time.Duration(cfg.LookbackMinutes)*time.Minute, time.Now().UTC())

	reason := "im.mention"
	if ref.Kind == channel.ConvDirect {
		reason = "im.direct"
	}
	var decision conversation.Decision
	switch {
	case quotedTicket != "":
		decision = conversation.Decision{Action: "attach", Best: &conversation.Score{TicketID: quotedTicket}}
	case feedback != nil:
		reason = "im.qa_feedback"
	default:
		decision = conversation.Evaluate(conversation.MessageInput{
			PlatformMsgID: msg.PlatformMsgID, SenderID: msg.SenderID, Text: msg.Text,
			ReplyToMsgID: msg.ReplyToMsgID, SentAt: msg.SentAt, IsAttachment: len(msg.Attachments) > 0,
		}, candidates, conversation.Config{
			AffinityWindow: time.Duration(prj.AgentConfig.Correlation.AffinityWindowMinutes) * time.Minute,
			AnswerWindow:   time.Duration(prj.AgentConfig.Correlation.AnswerWindowMinutes) * time.Minute,
			AttachMinScore: prj.AgentConfig.Correlation.AutoAttachMinScore,
		})
	}
	sender := &queuedIMSender{srv: s, ref: ref}
	var attachments func(context.Context, *domain.Project, string, ...channel.InboundMessage)
	if ref.Platform == domain.IMDingTalk {
		attachments = s.downloadDingTalkAttachmentsForTicket
	}
	_, _, err = s.runChannelDispatcher(ctx, prj, msg, reason, tickets, window, decision, false, sender, attachments, nil)
	return errors.Join(err, sender.err)
}

func (s *Server) buildConversationCandidates(ctx context.Context, ref channel.ConversationRef) ([]*domain.Ticket, []conversation.Candidate, error) {
	all, err := s.store.ListTickets(ctx, store.TicketFilter{ProjectID: ref.ProjectID, AccountID: ref.AccountID, ConversationID: ref.ConversationID})
	if err != nil {
		return nil, nil, err
	}
	var openTickets []*domain.Ticket
	var candidates []conversation.Candidate
	for _, tk := range all {
		if !ref.MatchesTicket(tk) || tk.Status == domain.TicketStatusClosed {
			continue
		}
		openTickets = append(openTickets, tk)

		events, evErr := s.store.ListTicketEvents(ctx, tk.ID)
		if evErr != nil {
			return nil, nil, evErr
		}
		cand := conversation.Candidate{
			TicketID:        tk.ID,
			TicketNumber:    tk.Number,
			Status:          tk.Status,
			ReporterID:      tk.ReporterID,
			ParticipantIDs:  map[string]bool{},
			LastSenderMsgAt: map[string]time.Time{},
			LinkedMsgIDs:    map[string]bool{},
		}
		if tk.ReporterID != "" {
			cand.ParticipantIDs[tk.ReporterID] = true
		}
		for _, p := range tk.Participants {
			if p.ID != "" {
				cand.ParticipantIDs[p.ID] = true
			}
		}
		for _, ev := range events {
			switch ev.Type {
			case "im_message":
				var p struct {
					PlatformMsgID string `json:"platform_msg_id"`
					SenderID      string `json:"sender_id"`
				}
				if json.Unmarshal(ev.Payload, &p) == nil {
					if p.PlatformMsgID != "" {
						cand.LinkedMsgIDs[p.PlatformMsgID] = true
						if ev.CreatedAt.After(cand.LastGroupActivityAt) {
							cand.LastGroupActivityAt = ev.CreatedAt
						}
					}
					if p.SenderID != "" {
						cand.ParticipantIDs[p.SenderID] = true
						if prev, ok := cand.LastSenderMsgAt[p.SenderID]; !ok || ev.CreatedAt.After(prev) {
							cand.LastSenderMsgAt[p.SenderID] = ev.CreatedAt
						}
					}
				}
			case domain.IMDeliveryConfirmedEvent, "human_relay_sent":
				var receipt domain.IMDeliveryConfirmation
				if json.Unmarshal(ev.Payload, &receipt) == nil && receipt.AccountID == ref.AccountID && receipt.MessageID != "" {
					cand.LinkedMsgIDs[receipt.MessageID] = true
					if ev.CreatedAt.After(cand.LastGroupActivityAt) {
						cand.LastGroupActivityAt = ev.CreatedAt
					}
				}
			}
		}
		if tk.Status == domain.TicketStatusWaitingInfo {
			cand.WaitingInfoQuestions = waitingInfoQuestions(domain.IMStatusEvent(tk.Status, events))
			if sentAt := domain.IMStatusSentAt(tk, events); !sentAt.IsZero() {
				cand.WaitingInfoAsked = &sentAt
				cand.WaitingInfoTarget = tk.ReporterID
			}
		}
		candidates = append(candidates, cand)
	}
	return openTickets, candidates, nil
}

func (s *Server) runChannelDispatcher(ctx context.Context, prj *domain.Project, merged channel.InboundMessage, triggerReason string, openTickets []*domain.Ticket, windowCopy []channel.InboundMessage, decision conversation.Decision, silentFollowUp bool, sender channel.Sender, attachments func(context.Context, *domain.Project, string, ...channel.InboundMessage), previousQA *domain.QARecord) (string, string, error) {
	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()

	resolved, resolveErr := llm.ResolveModel(domain.AgentRoleDispatcher, prj.AgentConfig.Models, llmCfg)
	if resolveErr != nil || strings.TrimSpace(llmCfg.Providers[resolved.Profile.Provider].APIKey) == "" {
		s.logger.Warn("IM message waiting for dispatcher model configuration",
			"project_id", prj.ID, "conv", merged.ConvPlatformID, "trigger", triggerReason)
		return "", "", errDispatcherModelUnconfigured
	}

	orch := dispatcher.NewOrchestrator(s.store, s.mem, sender, s.dingtalk.guard, s.llmGateway(llmCfg))
	orch.KB = s.kb
	orch.OnHandoff = func(from, to string) { s.publishFlow(prj.ID, from, to) }
	orch.TicketURL = func(tk *domain.Ticket) string {
		if !merged.ConversationRef().MatchesTicket(tk) {
			return ""
		}
		return s.publicTicketURL(tk.ID)
	}
	orch.OnSnapshotRepos = s.snapshotProjectRepos
	orch.OnTicketClosed = func(ticketID string) { s.triggerCurateClosedTicket(ticketID, "dispatcher") }
	orch.OnTicketCreated = func(prj *domain.Project, tk *domain.Ticket) {
		s.notifyProjectTicket(prj, tk, notify.KindTicketCreated)
	}
	orch.OnTicketEscalated = func(cbCtx context.Context, cbPrj *domain.Project, cbTk *domain.Ticket, reason string) {
		s.NotifyTicket(cbCtx, cbPrj, cbTk, notify.KindEscalation, "initial", reason)
	}
	orch.OnTicketMessageLinked = func(cbCtx context.Context, cbPrj *domain.Project, tkID string, msgs []channel.InboundMessage) {
		if attachments != nil {
			attachments(cbCtx, cbPrj, tkID, msgs...)
		}
	}
	var linkedTicketID string
	if decision.Action == "attach" && decision.Best != nil {
		linkedTicketID = decision.Best.TicketID
	}
	var action, affectedID string
	s.publishFlow(prj.ID, imFlowNode(merged.AccountID, merged.Channel), "dispatcher")
	_, _, runErr := orch.RunOnce(ctx, prj, merged.ConvPlatformID, resolved.ProfileName, triggerReason,
		openTickets, windowCopy, merged, dispatcher.RunOptions{
			MaxContext:     resolved.Profile.MaxContext,
			Compaction:     s.harnessCompaction(resolved.Profile.MaxContext),
			Publish:        s.sse.Publish,
			SilentFollowUp: silentFollowUp,
			LinkedTicketID: linkedTicketID,
			PreviousQA:     previousQA,
			CheckQALink: func(ctx context.Context) (bool, error) {
				_, candidates, err := s.buildConversationCandidates(ctx, merged.ConversationRef())
				if err != nil {
					return false, err
				}
				nowLinked := conversation.Evaluate(conversation.MessageInput{
					PlatformMsgID: merged.PlatformMsgID, SenderID: merged.SenderID, Text: merged.Text,
					ReplyToMsgID: merged.ReplyToMsgID, SentAt: merged.SentAt,
					IsAttachment: len(merged.Attachments) > 0,
				}, candidates, conversation.Config{
					AffinityWindow: time.Duration(prj.AgentConfig.Correlation.AffinityWindowMinutes) * time.Minute,
					AnswerWindow:   time.Duration(prj.AgentConfig.Correlation.AnswerWindowMinutes) * time.Minute,
					AttachMinScore: prj.AgentConfig.Correlation.AutoAttachMinScore,
				})
				return nowLinked.Action == "attach", nil
			},
			OnAction: func(a, id string) {
				if a == "replied" && action != "" {
					return
				}
				action = a
				if id != "" {
					affectedID = id
				}
			},
		})
	if runErr != nil {
		return "", "", runErr
	}
	if action == "" {
		action = "ignored"
	}
	return action, affectedID, nil
}
