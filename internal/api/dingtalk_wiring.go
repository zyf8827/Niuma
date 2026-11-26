package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"mendora/internal/agents/dispatcher"
	"mendora/internal/auth"
	"mendora/internal/channel"
	"mendora/internal/channel/dingtalk"
	"mendora/internal/conversation"
	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/notify"
	"mendora/internal/store"
	"mendora/internal/ticket"
)

const maxDingTalkWindowMessages = 50

type dingtalkSession struct {
	convMu         sync.Mutex
	projectID      string
	sessionWebhook string
	window         []channel.InboundMessage
}

type dingtalkHub struct {
	mu                  sync.Mutex
	sessions            map[string]*dingtalkSession
	mentionedDispatched map[string]bool
	dedupe              *dingtalk.DedupeIngester
	botSender           *dingtalk.BotSender
	guard               *channel.OutboundGuard
	dwsClient           *dingtalk.DwsClient
	dwsAuthErr          string
}

func newDingTalkHub(dwsConfigDir string) *dingtalkHub {
	var dwsClient *dingtalk.DwsClient
	if dir := strings.TrimSpace(dwsConfigDir); dir != "" {
		dwsClient = dingtalk.NewDwsClient(dir)
	}
	return &dingtalkHub{
		sessions:            make(map[string]*dingtalkSession),
		mentionedDispatched: make(map[string]bool),
		dedupe:              dingtalk.NewDedupeIngester(),
		botSender:           dingtalk.NewBotSender(),
		guard:               channel.NewOutboundGuard(),
		dwsClient:           dwsClient,
	}
}

func (h *dingtalkHub) ensureSession(convID, projectID, sessionWebhook string) *dingtalkSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	sess, ok := h.sessions[convID]
	if !ok {
		sess = &dingtalkSession{projectID: projectID}
		h.sessions[convID] = sess
	}
	if projectID != "" {
		sess.projectID = projectID
	}
	if strings.TrimSpace(sessionWebhook) != "" {
		sess.sessionWebhook = strings.TrimSpace(sessionWebhook)
	}
	return sess
}

func (h *dingtalkHub) resolveWebhook(convID string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if sess, ok := h.sessions[convID]; ok {
		return sess.sessionWebhook
	}
	return ""
}

func (h *dingtalkHub) shouldProcessIngest(isNew bool, merged channel.InboundMessage) bool {
	key := merged.ConvPlatformID + "::" + merged.PlatformMsgID
	h.mu.Lock()
	defer h.mu.Unlock()
	if isNew {
		if merged.MentionsBot {
			h.mentionedDispatched[key] = true
		}
		return true
	}
	if merged.MentionsBot && !h.mentionedDispatched[key] {
		h.mentionedDispatched[key] = true
		return true
	}
	return false
}

func (h *dingtalkHub) snapshotSessions() []struct {
	convID    string
	projectID string
} {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]struct {
		convID    string
		projectID string
	}, 0, len(h.sessions))
	for convID, sess := range h.sessions {
		if sess.projectID != "" {
			out = append(out, struct {
				convID    string
				projectID string
			}{convID: convID, projectID: sess.projectID})
		}
	}
	return out
}

func (h *dingtalkHub) setDWSAuthError(msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dwsAuthErr = msg
}

func (h *dingtalkHub) dwsAuthError() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dwsAuthErr
}

// ProcessDingTalkMessage ingests one DingTalk inbound message (push callback or dws pull),
// deduplicates, evaluates ticket correlation, and dispatches either silent attachment or Dispatcher Agent.
func (s *Server) ProcessDingTalkMessage(ctx context.Context, projectID string, msg channel.InboundMessage, sessionWebhook string) (string, string, error) {
	if s.dingtalk == nil {
		return "", "", errors.New("dingtalk hub not initialized")
	}
	if strings.TrimSpace(msg.ConvPlatformID) == "" || strings.TrimSpace(msg.PlatformMsgID) == "" {
		return "", "", errors.New("conversation_id and msg_id are required")
	}
	prj, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return "", "", err
	}

	sess := s.dingtalk.ensureSession(msg.ConvPlatformID, prj.ID, sessionWebhook)
	isNew, merged := s.dingtalk.dedupe.Ingest(msg)
	if !s.dingtalk.shouldProcessIngest(isNew, merged) {
		return "deduped", "", nil
	}

	sess.convMu.Lock()
	defer sess.convMu.Unlock()

	sess.window = append(sess.window, merged)
	if len(sess.window) > maxDingTalkWindowMessages {
		sess.window = sess.window[len(sess.window)-maxDingTalkWindowMessages:]
	}
	windowCopy := append([]channel.InboundMessage(nil), sess.window...)

	openTickets, candidates, err := s.buildConversationCandidates(ctx, prj.ID, merged.ConvPlatformID)
	if err != nil {
		return "", "", err
	}

	decision := conversation.Evaluate(conversation.MessageInput{
		PlatformMsgID: merged.PlatformMsgID,
		SenderID:      merged.SenderID,
		Text:          merged.Text,
		ReplyToMsgID:  merged.ReplyToMsgID,
		SentAt:        merged.SentAt,
		IsAttachment:  merged.Kind == "file" || merged.Kind == "picture" || merged.Kind == "audio" || merged.Kind == "video",
	}, candidates, conversation.Config{
		AffinityWindow: time.Duration(prj.AgentConfig.Correlation.AffinityWindowMinutes) * time.Minute,
		AnswerWindow:   time.Duration(prj.AgentConfig.Correlation.AnswerWindowMinutes) * time.Minute,
	})

	if !merged.MentionsBot && merged.ConvType != channel.ConvDirect {
		if decision.Action == "attach" && decision.Best != nil {
			tkID, attachErr := s.attachDingTalkMessageToTicket(ctx, decision.Best.TicketID, merged)
			if attachErr != nil {
				return "", "", attachErr
			}
			return "attached_silent", tkID, nil
		}
		return "stored", "", nil
	}

	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()

	resolved, resolveErr := llm.ResolveModel(domain.AgentRoleDispatcher, prj.AgentConfig.Models, llmCfg)
	if resolveErr == nil && strings.TrimSpace(llmCfg.Providers[resolved.Profile.Provider].APIKey) != "" {
		sender := dingtalk.NewWebhookSender(s.dingtalk.botSender, s.dingtalk.resolveWebhook)
		orch := dispatcher.NewOrchestrator(s.store, s.mem, sender, s.dingtalk.guard, llm.NewGateway(llmCfg, nil))
		orch.OnSnapshotRepos = s.snapshotProjectRepos
		orch.OnTicketClosed = s.TriggerCurateClosedTicket
		orch.OnTicketEscalated = func(cbCtx context.Context, cbPrj *domain.Project, cbTk *domain.Ticket, reason string) {
			s.NotifyTicket(cbCtx, cbPrj, cbTk, notify.KindEscalation, "initial", reason)
		}
		var action, affectedID string
		_, _, runErr := orch.RunOnce(ctx, prj, merged.ConvPlatformID, resolved.ProfileName, "dingtalk.mention",
			openTickets, windowCopy, merged, dispatcher.RunOptions{
				MaxContext: resolved.Profile.MaxContext,
				Publish:    s.sse.Publish,
				OnAction: func(a, id string) {
					action = a
					affectedID = id
				},
			})
		if runErr != nil {
			return "", "", runErr
		}
		if action == "" {
			action = "replied"
		}
		return action, affectedID, nil
	}

	// Deterministic fallback when Dispatcher LLM profile/key is not configured.
	if decision.Action == "attach" && decision.Best != nil {
		tkID, attachErr := s.attachDingTalkMessageToTicket(ctx, decision.Best.TicketID, merged)
		if attachErr != nil {
			return "", "", attachErr
		}
		if tk, getErr := s.store.GetTicket(ctx, tkID); getErr == nil && tk.HandlingMode == domain.HandlingModeAI {
			if wh := s.dingtalk.resolveWebhook(merged.ConvPlatformID); wh != "" {
				_ = s.dingtalk.botSender.SendMarkdown(ctx, wh, tk, tk.Number+" 已补充",
					fmt.Sprintf("已将您的补充信息归入工单 **%s**，正在继续排查。", tk.Number),
					mentionList(merged.SenderID), false)
			}
		}
		return "attached", tkID, nil
	}

	tk, createErr := s.createFallbackDingTalkTicket(ctx, prj, merged)
	if createErr != nil {
		return "", "", createErr
	}
	if wh := s.dingtalk.resolveWebhook(merged.ConvPlatformID); wh != "" {
		_ = s.dingtalk.botSender.SendMarkdown(ctx, wh, tk, tk.Number+" 已受理",
			fmt.Sprintf("已受理您的反馈，工单编号：**%s**，正在为您排查处理。", tk.Number),
			mentionList(merged.SenderID), false)
	}
	return "created", tk.ID, nil
}

func (s *Server) buildConversationCandidates(ctx context.Context, projectID, convID string) ([]*domain.Ticket, []conversation.Candidate, error) {
	all, err := s.store.ListTickets(ctx, store.TicketFilter{ProjectID: projectID})
	if err != nil {
		return nil, nil, err
	}
	var openTickets []*domain.Ticket
	var candidates []conversation.Candidate
	for _, tk := range all {
		if tk.Status == domain.TicketStatusClosed {
			continue
		}
		if tk.ConversationID != "" && tk.ConversationID != convID {
			continue
		}
		openTickets = append(openTickets, tk)

		events, evErr := s.store.ListTicketEvents(ctx, tk.ID)
		if evErr != nil {
			continue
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
					}
					if p.SenderID != "" {
						cand.ParticipantIDs[p.SenderID] = true
						if prev, ok := cand.LastSenderMsgAt[p.SenderID]; !ok || ev.CreatedAt.After(prev) {
							cand.LastSenderMsgAt[p.SenderID] = ev.CreatedAt
						}
					}
				}
			case "agent_report":
				if tk.Status == domain.TicketStatusWaitingInfo {
					askedAt := ev.CreatedAt
					cand.WaitingInfoAsked = &askedAt
					cand.WaitingInfoTarget = tk.ReporterID
				}
			}
		}
		candidates = append(candidates, cand)
	}
	return openTickets, candidates, nil
}

func (s *Server) attachDingTalkMessageToTicket(ctx context.Context, ticketID string, msg channel.InboundMessage) (string, error) {
	tk, err := s.store.GetTicket(ctx, ticketID)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	ev := newTicketEvent(tk.ID, "im_message", "im:"+msg.SenderID, map[string]any{
		"platform_msg_id": msg.PlatformMsgID,
		"sender_id":       msg.SenderID,
		"sender_name":     msg.SenderName,
		"text":            msg.Text,
	})
	if tk.HandlingMode == domain.HandlingModeHuman {
		if err := s.store.AppendTicketEvent(ctx, ev); err != nil {
			return "", err
		}
		return tk.ID, nil
	}
	if tk.Status == domain.TicketStatusWaitingInfo {
		if err := ticket.Transition(tk, domain.TicketStatusInvestigating, now); err != nil {
			return "", err
		}
	} else {
		tk.LastActivityAt = now
		tk.UpdatedAt = now
	}
	ev.AgentTrigger = "ticket.message_appended"
	if err := s.store.UpdateTicket(ctx, tk, ev); err != nil {
		return "", err
	}
	return tk.ID, nil
}

func (s *Server) createFallbackDingTalkTicket(ctx context.Context, prj *domain.Project, msg channel.InboundMessage) (*domain.Ticket, error) {
	num, err := s.store.NextTicketNumber(ctx, prj.ID, prj.Key)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(msg.Text)
	if runes := []rune(title); len(runes) > 60 {
		title = string(runes[:60])
	}
	if title == "" {
		title = "钉钉群反馈"
	}
	now := time.Now().UTC()
	tk := &domain.Ticket{
		ID:             domain.NewID("tkt"),
		ProjectID:      prj.ID,
		Number:         num,
		Title:          title,
		Summary:        strings.TrimSpace(msg.Text),
		Status:         domain.TicketStatusInvestigating,
		HandlingMode:   domain.HandlingModeAI,
		Kind:           "normal",
		Priority:       "P3",
		Category:       "unknown",
		IssueKind:      domain.IssueKindNone,
		ReporterID:     msg.SenderID,
		ReporterName:   msg.SenderName,
		ConversationID: msg.ConvPlatformID,
		RepoSnapshots:  s.snapshotProjectRepos(ctx, prj),
		LastActivityAt: now,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	evStatus := newTicketEvent(tk.ID, "status_changed", "agent:dispatcher", map[string]any{
		"to":     tk.Status,
		"reason": "dingtalk_webhook_created",
	})
	evStatus.AgentTrigger = "ticket.created"
	evMsg := newTicketEvent(tk.ID, "im_message", "im:"+msg.SenderID, map[string]any{
		"platform_msg_id": msg.PlatformMsgID,
		"sender_id":       msg.SenderID,
		"sender_name":     msg.SenderName,
		"text":            msg.Text,
	})
	if err := s.store.CreateTicket(ctx, tk, evStatus, evMsg); err != nil {
		return nil, err
	}
	return tk, nil
}

func (s *Server) dispatchTicketOutboundToDingTalk(ctx context.Context, tk *domain.Ticket, prevStatus domain.TicketStatus) {
	if s.dingtalk == nil || tk == nil || tk.ConversationID == "" || tk.Status == prevStatus {
		return
	}
	webhook := s.dingtalk.resolveWebhook(tk.ConversationID)
	if webhook == "" {
		return
	}

	s.cfgMu.RLock()
	webBase := strings.TrimRight(s.cfg.Server.PublicBaseURL, "/")
	s.cfgMu.RUnlock()

	atIDs := mentionList(tk.ReporterID)
	switch tk.Status {
	case domain.TicketStatusAnswered:
		if err := s.dingtalk.botSender.SendConclusionCard(ctx, webhook, tk, webBase); err != nil {
			s.logger.Warn("send dingtalk conclusion card failed", "ticket_id", tk.ID, "error", err)
		}
	case domain.TicketStatusConfirmedIssue:
		advice := "已核实属于系统问题，已同步技术团队安排修复。"
		if tk.AIConclusion != nil && strings.TrimSpace(tk.AIConclusion.UserAdvice) != "" {
			advice += "\n\n临时处理建议：" + strings.TrimSpace(tk.AIConclusion.UserAdvice)
		}
		if err := s.dingtalk.botSender.SendMarkdown(ctx, webhook, tk, tk.Number+" 问题已确认",
			fmt.Sprintf("### %s 问题已确认\n\n%s", tk.Number, advice), atIDs, false); err != nil {
			s.logger.Warn("send dingtalk confirmed_issue failed", "ticket_id", tk.ID, "error", err)
		}
	case domain.TicketStatusWaitingInfo:
		md := fmt.Sprintf("### %s 需要补充信息\n\n请补充更多操作现象、报错信息或相关截图，以便继续为您排查。", tk.Number)
		if err := s.dingtalk.botSender.SendMarkdown(ctx, webhook, tk, tk.Number+" 需要补充信息", md, atIDs, false); err != nil {
			s.logger.Warn("send dingtalk waiting_info failed", "ticket_id", tk.ID, "error", err)
		}
	case domain.TicketStatusEscalated:
		// One-time transition notice before complete AI silence; OutboundGuard still inspects for technical leakage.
		md := fmt.Sprintf("### %s 已转人工处理\n\n该问题已转交技术人员跟进处理。", tk.Number)
		if err := s.dingtalk.botSender.SendMarkdown(ctx, webhook, nil, tk.Number+" 已转人工", md, atIDs, false); err != nil {
			s.logger.Warn("send dingtalk escalation notice failed", "ticket_id", tk.ID, "error", err)
		}
	}
}

// PollDingTalkGroups polls active DingTalk conversations via `dws` CLI to capture non-@ group messages.
func (s *Server) PollDingTalkGroups(ctx context.Context) error {
	if s.dingtalk == nil || s.dingtalk.dwsClient == nil {
		return nil
	}
	if err := s.dingtalk.dwsClient.CheckAuthStatus(ctx); err != nil {
		if errors.Is(err, dingtalk.ErrAuthExpired) {
			s.dingtalk.setDWSAuthError("dws 助理账号未登录或授权已过期")
		} else {
			s.dingtalk.setDWSAuthError(err.Error())
		}
		return err
	}
	s.dingtalk.setDWSAuthError("")

	sessions := s.dingtalk.snapshotSessions()
	for _, sess := range sessions {
		msgs, err := s.dingtalk.dwsClient.ListGroupMessages(ctx, sess.convID, maxDingTalkWindowMessages)
		if err != nil {
			s.logger.Warn("dws list group messages failed", "conv", sess.convID, "error", err)
			continue
		}
		for _, m := range msgs {
			if _, _, err := s.ProcessDingTalkMessage(ctx, sess.projectID, m, ""); err != nil {
				s.logger.Warn("process pulled dingtalk message failed", "conv", sess.convID, "msg_id", m.PlatformMsgID, "error", err)
			}
		}
	}
	return nil
}

func (s *Server) handleTicketRelayReply(w http.ResponseWriter, r *http.Request) {
	tk, err := s.store.GetTicket(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "ticket not found")
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Content) == "" {
		writeErr(w, http.StatusBadRequest, "请填写代发回复内容")
		return
	}
	if s.dingtalk == nil || tk.ConversationID == "" {
		writeErr(w, http.StatusBadRequest, "该工单未关联钉钉会话")
		return
	}
	webhook := s.dingtalk.resolveWebhook(tk.ConversationID)
	if webhook == "" {
		writeErr(w, http.StatusBadRequest, "尚未缓存该群聊的钉钉会话回调地址，请先在群内 @ 机器人触发一次回调")
		return
	}
	content := strings.TrimSpace(body.Content)
	if err := s.dingtalk.botSender.SendMarkdown(r.Context(), webhook, tk, tk.Number+" 人工回复", content, mentionList(tk.ReporterID), true); err != nil {
		writeErr(w, http.StatusBadGateway, "发送到钉钉群失败: "+err.Error())
		return
	}
	u := auth.CurrentUser(r.Context())
	ev := newTicketEvent(tk.ID, "human_relay_sent", "human:"+u.Username, map[string]any{
		"user_name": u.DisplayName,
		"content":   content,
	})
	if err := s.store.AppendTicketEvent(r.Context(), ev); err != nil {
		writeErr(w, http.StatusInternalServerError, "记录时间线失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true, "event_id": ev.ID})
}

func mentionList(userID string) []string {
	if strings.TrimSpace(userID) == "" {
		return nil
	}
	return []string{strings.TrimSpace(userID)}
}
