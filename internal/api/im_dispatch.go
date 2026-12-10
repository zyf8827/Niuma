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
	"niuma/internal/config"
	"niuma/internal/conversation"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/notify"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

var (
	errDispatcherModelUnconfigured = errors.New("dispatcher model not configured")
	errIMContextOnly               = errors.New("IM message retained as context")
	errIMPendingClarification      = errors.New("IM message awaiting clarification")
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
	if msg.ConvType == channel.ConvGroup {
		if !explicit && quotedTicket == "" {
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
	default:
		decision = conversation.Evaluate(conversation.MessageInput{
			PlatformMsgID: msg.PlatformMsgID, SenderID: msg.SenderID, Text: msg.Text,
			ReplyToMsgID: msg.ReplyToMsgID, SentAt: msg.SentAt,
			IsAttachment: len(msg.Attachments) > 0 || (msg.Kind != "" && msg.Kind != "text"),
		}, candidates, conversation.Config{
			AffinityWindow: time.Duration(prj.AgentConfig.Correlation.AffinityWindowMinutes) * time.Minute,
			AnswerWindow:   time.Duration(prj.AgentConfig.Correlation.AnswerWindowMinutes) * time.Minute,
			AttachMinScore: prj.AgentConfig.Correlation.AutoAttachMinScore,
		})
	}
	sender := &queuedIMSender{srv: s, ref: ref}
	var attachments func(context.Context, *domain.Project, string, bool, ...channel.InboundMessage)
	if ref.Platform == domain.IMDingTalk {
		attachments = s.downloadDingTalkAttachmentsForTicket
	}
	action, _, err := s.runChannelDispatcher(ctx, prj, msg, reason, tickets, window, decision, false, sender, attachments)
	if err == nil && sender.err == nil && action == "clarify" {
		return errIMPendingClarification
	}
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
		ignored := ticket.IgnoredSupplementEventIDs(events)
		for _, ev := range events {
			if ev == nil || ignored[ev.ID] {
				continue
			}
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

func (s *Server) runChannelDispatcher(ctx context.Context, prj *domain.Project, merged channel.InboundMessage, triggerReason string, openTickets []*domain.Ticket, windowCopy []channel.InboundMessage, decision conversation.Decision, silentFollowUp bool, sender channel.Sender, attachments func(context.Context, *domain.Project, string, bool, ...channel.InboundMessage)) (string, string, error) {
	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()

	llmCfg.ProjectFallbackProfiles = prj.AgentConfig.Models.RoleFallbackProfiles
	resolved, resolveErr := llm.ResolveModel(domain.AgentRoleDispatcher, prj.AgentConfig.Models, llmCfg)
	if resolveErr != nil || !llm.HasChatModel(llmCfg, resolved.Profile, string(domain.AgentRoleDispatcher), "") {
		s.logger.Warn("IM message waiting for dispatcher model configuration",
			"project_id", prj.ID, "conv", merged.ConvPlatformID, "trigger", triggerReason)
		return "", "", errDispatcherModelUnconfigured
	}

	orch := dispatcher.NewOrchestrator(s.store, s.mem, sender, s.dingtalk.guard, s.llmGateway(llmCfg))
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
		s.notifyProjectTicket(prj, tk, notify.KindTicketCreated, "")
	}
	orch.OnTicketEscalated = func(cbCtx context.Context, cbPrj *domain.Project, cbTk *domain.Ticket, reason string) {
		s.NotifyTicket(cbCtx, cbPrj, cbTk, notify.KindEscalation, "initial", reason)
	}
	orch.OnTicketMessageLinked = func(cbCtx context.Context, cbPrj *domain.Project, tkID string, initial bool, msgs []channel.InboundMessage) {
		if attachments != nil {
			attachments(cbCtx, cbPrj, tkID, initial, msgs...)
		}
	}
	var linkedTicketID string
	if decision.Action == "attach" && decision.Best != nil {
		linkedTicketID = decision.Best.TicketID
	}
	dutyProfile := strings.TrimSpace(llmCfg.RoleDefaultProfiles[config.DutyChatRole])
	if dutyProfile == "" {
		dutyProfile = resolved.ProfileName
	}
	ref := merged.ConversationRef()
	var pendingMaterials []channel.InboundMessage
	if rawPending, pErr := s.store.ListIMPendingClarification(ctx, ref.Key(), time.Now().UTC().Add(-60*time.Minute)); pErr == nil {
		for _, raw := range rawPending {
			var pm channel.InboundMessage
			if json.Unmarshal(raw, &pm) == nil && pm.PlatformMsgID != "" && pm.PlatformMsgID != merged.PlatformMsgID {
				pendingMaterials = append(pendingMaterials, pm)
			}
		}
	}
	ticketHints := make(map[string]dispatcher.TicketHint)
	for _, tk := range openTickets {
		if tk == nil || tk.Status != domain.TicketStatusWaitingInfo {
			continue
		}
		if events, evErr := s.store.ListTicketEvents(ctx, tk.ID); evErr == nil {
			if qs := waitingInfoQuestions(domain.IMStatusEvent(tk.Status, events)); len(qs) > 0 {
				ticketHints[tk.ID] = dispatcher.TicketHint{WaitingQuestions: qs}
			}
		}
	}
	var action, affectedID string
	s.publishFlow(prj.ID, imFlowNode(merged.AccountID, merged.Channel), "dispatcher")
	_, _, runErr := orch.RunOnce(ctx, prj, merged.ConvPlatformID, resolved.ProfileName, triggerReason,
		openTickets, windowCopy, merged, dispatcher.RunOptions{
			MaxContext:       resolved.Profile.MaxContext,
			Compaction:       s.harnessCompaction(resolved.Profile.MaxContext),
			Publish:          s.sse.Publish,
			SilentFollowUp:   silentFollowUp,
			LinkedTicketID:   linkedTicketID,
			DutyChatProfile:  dutyProfile,
			PendingMaterials: pendingMaterials,
			TicketHints:      ticketHints,
			OnMarkPending: func(cbCtx context.Context, msgIDs []string) {
				_ = s.store.MarkIMPendingClarification(cbCtx, ref.Key(), msgIDs)
			},
			OnClearPending: func(cbCtx context.Context, msgIDs []string) {
				_ = s.store.ClearIMPendingClarification(cbCtx, ref.Key(), msgIDs)
			},
			OnReassignAttachments: func(cbCtx context.Context, fromTicketID, toTicketID string, platformMsgIDs []string, rolledBack bool) {
				s.reassignTicketAttachmentsAndSession(cbCtx, fromTicketID, toTicketID, platformMsgIDs, rolledBack)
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
