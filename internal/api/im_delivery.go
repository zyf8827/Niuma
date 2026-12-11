package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"niuma/internal/auth"
	"niuma/internal/channel"
	"niuma/internal/channel/dingtalk"
	"niuma/internal/channel/imhttp"
	"niuma/internal/domain"
	"niuma/internal/store"
)

var errIMRouteUnavailable = errors.New("原会话接入账号或发送方式不可用")

func (s *Server) ProcessIMInbound(ctx context.Context) error {
	for range 20 {
		now := time.Now().UTC()
		in, err := s.store.ClaimIMInbound(ctx, now, now.Add(16*time.Minute), domain.NewID("ilease"))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		in.State, in.Result = "done", ""
		var msg dwsInbound
		coalesced := false
		if err := json.Unmarshal(in.Payload, &msg); err != nil {
			in.State, in.Result = "failed", "invalid_payload"
		} else if in.TicketID == "" && in.ReplyID == "" {
			if msg.DwsTicketID == "" && isBareAttachmentMessage(msg.InboundMessage) {
				if hasLater, checkErr := s.store.HasLaterPendingIMInbound(ctx, in.SessionKey, in.ID, msg.SenderID); checkErr == nil && hasLater {
					in.Result = domain.IMContextOnly
					coalesced = true
				}
			}
			if !coalesced {
				runCtx, cancel := context.WithTimeout(store.WithIMInbound(ctx, in), 15*time.Minute)
				if msg.DwsTicketID != "" {
					err = s.processDwsFollowup(runCtx, msg)
				} else {
					err = s.processIMMessage(runCtx, msg.InboundMessage)
				}
				cancel()
				if errors.Is(err, errIMContextOnly) {
					in.Result = domain.IMContextOnly
				} else if errors.Is(err, errIMPendingClarification) {
					in.Result = domain.IMPendingClarification
				} else if errors.Is(err, errDispatcherModelUnconfigured) {
					in.State, in.Result = "pending", "model_unconfigured"
					in.NextAt = time.Now().UTC().Add(15 * time.Second)
				} else if err != nil {
					in.State, in.Result = "failed", "dispatch_failed"
					if in.Attempts < 4 {
						in.State = "pending"
						in.NextAt = time.Now().UTC().Add([]time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}[in.Attempts-1])
					}
					s.logger.Warn("IM inbox processing failed", "inbox_id", in.ID, "attempt", in.Attempts)
				}
			}
		}
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		finishErr := s.store.FinishIMInbound(finishCtx, in)
		cancel()
		if finishErr != nil || !coalesced {
			return finishErr
		}
	}
	return nil
}

func (s *Server) ProcessIMDelivery(ctx context.Context) error {
	now := time.Now().UTC()
	d, err := s.store.ClaimIMDelivery(ctx, now, now.Add(30*time.Second))
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	event := s.deliverIM(sendCtx, &d)
	finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer finishCancel()
	return s.store.FinishIMDelivery(finishCtx, d, event)
}

func (s *Server) deliverIM(ctx context.Context, d *domain.IMDelivery) *domain.TicketEvent {
	d.State, d.Result = "cancelled", "ticket_or_route_changed"
	var tk *domain.Ticket
	if d.TicketID != "" {
		var err error
		tk, err = s.store.GetTicket(ctx, d.TicketID)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				retryIMDelivery(d, "ticket_lookup_failed")
			}
			return nil
		}
		if tk.ProjectID != d.ProjectID || tk.SourceAccountID != d.AccountID || tk.ConversationID != d.ConversationID {
			return nil
		}
	}
	text, title := d.Text, d.Title
	switch d.Kind {
	case string(domain.TicketStatusWaitingInfo), string(domain.TicketStatusConfirmedIssue), string(domain.TicketStatusAnswered):
		if tk == nil || string(tk.Status) != d.Kind {
			return nil
		}
		events, err := s.store.ListTicketEvents(ctx, tk.ID)
		if err != nil {
			retryIMDelivery(d, "ticket_lookup_failed")
			return nil
		}
		latest := domain.IMStatusEvent(tk.Status, events)
		if latest == nil || latest.ID != d.Text {
			return nil
		}
		switch tk.Status {
		case domain.TicketStatusWaitingInfo:
			title = tk.Number + " 需要补充信息"
			text = "请补充更多操作现象、报错信息或相关截图，以便继续为您排查。"
			if questions := waitingInfoQuestions(latest); len(questions) > 0 {
				text = "为了更快定位问题，请补充以下信息：\n\n" + strings.Join(questions, "\n")
			}
		case domain.TicketStatusConfirmedIssue:
			title = tk.Number + " 问题已确认"
			text = "已核实属于系统问题，已同步技术团队安排修复。"
			if tk.AIConclusion != nil && strings.TrimSpace(tk.AIConclusion.UserAdvice) != "" {
				text += "\n\n临时处理建议：" + strings.TrimSpace(tk.AIConclusion.UserAdvice)
			}
		case domain.TicketStatusAnswered:
			if tk.AIConclusion == nil {
				return nil
			}
			title = tk.Number + " 处理建议"
			text = tk.AIConclusion.UserAdvice
		}
	case "ack", "append_ack":
		if tk == nil || tk.Status == domain.TicketStatusClosed {
			return nil
		}
	}
	if tk != nil && d.Kind != "manual" && d.Kind != "reply" {
		text = appendPublicTicketLink(text, s.publicTicketURL(tk.ID))
	}
	if tk == nil && d.ManualActor == "" {
		candidates, err := s.store.ListTickets(ctx, store.TicketFilter{ProjectID: d.ProjectID, AccountID: d.AccountID, ConversationID: d.ConversationID, HandlingMode: domain.HandlingModeHuman})
		if err != nil {
			retryIMDelivery(d, "ticket_lookup_failed")
			return nil
		}
		for _, item := range candidates {
			if item.Status != domain.TicketStatusClosed && item.ConversationType == d.ConversationType &&
				(d.ConversationType != string(channel.ConvDirect) || item.ReporterID == d.ReporterID) {
				d.Result = "human_handling"
				return nil
			}
		}
	}
	manual := d.ManualActor != ""
	if tk != nil && !manual {
		current, err := s.store.GetTicket(ctx, tk.ID)
		if err != nil {
			retryIMDelivery(d, "ticket_lookup_failed")
			return nil
		}
		if current.Revision != tk.Revision {
			if current.HandlingMode == domain.HandlingModeHuman {
				d.Result = "human_handling"
				return nil
			}
			retryIMDelivery(d, "ticket_changed")
			return nil
		}
	}
	account, err := s.imAccount(ctx, d.ProjectID, d.AccountID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		retryIMDelivery(d, "account_lookup_failed")
		return nil
	}
	target := channel.InboundMessage{ProjectID: d.ProjectID, Channel: account.Platform, AccountID: d.AccountID,
		ConvPlatformID: d.ConversationID, ConvType: channel.ConvType(d.ConversationType), SenderID: d.ReporterID}
	if err != nil || !imAccountAllows(account, target) || tk != nil && !target.ConversationRef().MatchesTicket(tk) {
		d.State, d.Result = "failed", "route_unavailable"
		return nil
	}
	var msgID string
	if target.Channel == domain.IMDingTalk {
		if !manual && target.ConvType == channel.ConvGroup && d.Kind == string(domain.TicketStatusWaitingInfo) {
			text += "\n\n请在群里 @ 机器人后回复。"
		}
		d.Receipt, err = s.sendToDingTalkConversation(ctx, tk, target.ConversationRef(), title, text, d.Mentions, manual, d.Kind != "reply" && d.Kind != "ack" && d.Kind != "append_ack")
	} else {
		err = s.dingtalk.guard.Check(tk, text, manual)
		if err == nil {
			if title != "" {
				text = title + "\n\n" + text
			}
			// Text-only transports show the URL directly.
			if tk != nil {
				link := s.publicTicketURL(tk.ID)
				if link != "" {
					text = strings.ReplaceAll(text, "[查看工单]("+link+")", "查看工单："+link)
				}
			}
			var sent imhttp.SendResult
			sent, err = s.imHTTP.Send(ctx, account, d.ConversationType, d.ConversationID, d.ReporterID, text)
			msgID, d.Receipt = sent.MessageID, sent.Receipt
		}
	}
	switch {
	case err == nil:
		d.State, d.Result = "sent", ""
		if !manual {
			s.publishFlow(d.ProjectID, "dispatcher", d.AccountID)
		}
		if manual && tk != nil {
			return newTicketEvent(tk.ID, "human_relay_sent", "human:"+d.ManualActor, map[string]any{"content": d.Text, "conversation_type": d.ConversationType, "account_id": d.AccountID, "message_id": msgID})
		}
		var statusEventID string
		switch domain.TicketStatus(d.Kind) {
		case domain.TicketStatusWaitingInfo, domain.TicketStatusAnswered, domain.TicketStatusConfirmedIssue:
			statusEventID = d.Text
		}
		if tk != nil && (msgID != "" || statusEventID != "") {
			return newTicketEvent(tk.ID, domain.IMDeliveryConfirmedEvent, "system", domain.IMDeliveryConfirmation{
				AccountID: d.AccountID, MessageID: msgID, StatusEventID: statusEventID,
			})
		}
	case errors.Is(err, channel.ErrHumanModeSilenced):
		d.State, d.Result = "cancelled", "human_handling"
	case errors.Is(err, dingtalk.ErrSendRetryable), errors.Is(err, imhttp.ErrSendRetryable):
		retryIMDelivery(d, "provider_retry_later")
	case errors.Is(err, channel.ErrTechnicalLeakage), errors.Is(err, errIMRouteUnavailable), errors.Is(err, dingtalk.ErrSendRejected), errors.Is(err, imhttp.ErrSendRejected):
		d.State, d.Result = "failed", "reply_blocked"
	default:
		d.State, d.Result = "unknown", "provider_receipt_missing"
	}
	return nil
}

func retryIMDelivery(d *domain.IMDelivery, result string) {
	d.State, d.Result = "failed", result
	if d.Attempts < 4 {
		d.State = "pending"
		d.NextAt = time.Now().UTC().Add([]time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}[d.Attempts-1])
	}
}

func (s *Server) queueIMRelay(w http.ResponseWriter, r *http.Request, tk *domain.Ticket, content, requestID string) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" || len(requestID) > 128 {
		writeErr(w, http.StatusBadRequest, "请提供有效的代发请求 ID")
		return
	}
	u := auth.CurrentUser(r.Context())
	d := domain.IMDelivery{
		ID: domain.NewID("imo"), ActionKey: domain.EventKey("manual", tk.ID, u.ID, requestID),
		SessionKey: domain.IMSessionKey(tk.ProjectID, tk.SourceAccountID, tk.ConversationType, tk.ConversationID, tk.ReporterID),
		NextAt:     time.Now().UTC(), ProjectID: tk.ProjectID, AccountID: tk.SourceAccountID, TicketID: tk.ID, ConversationID: tk.ConversationID,
		ConversationType: tk.ConversationType, ReporterID: tk.ReporterID, Mentions: tk.ParticipantIDs(),
		Kind: "manual", Title: tk.Number + " 人工回复", Text: content, ManualActor: u.Username,
	}
	id, err := s.store.QueueIMDelivery(r.Context(), d)
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "该请求 ID 已用于另一条消息")
		return
	}
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "暂时无法受理发送")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"delivery_id": id})
}

func (s *Server) handleIMDelivery(w http.ResponseWriter, r *http.Request) {
	d, err := s.store.GetIMDelivery(r.Context(), chi.URLParam(r, "delivery_id"))
	if err != nil || d.TicketID != chi.URLParam(r, "id") {
		writeErr(w, http.StatusNotFound, "投递记录不存在")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

type queuedIMSender struct {
	srv *Server
	ref channel.ConversationRef
	err error
}

func (*queuedIMSender) Capabilities() channel.Capabilities { return channel.Capabilities{} }

func (s *queuedIMSender) SendText(ctx context.Context, convID, text string, mentions []string) (string, error) {
	id, _, err := s.SendTicketText(ctx, nil, convID, domain.NormalizeModelText(text), mentions)
	return id, err
}

func (s *queuedIMSender) SendMarkdown(ctx context.Context, convID, title, text string, mentions []string) (string, error) {
	return s.SendText(ctx, convID, title+"\n\n"+text, mentions)
}

func (s *queuedIMSender) SendTicketText(ctx context.Context, tk *domain.Ticket, convID, text string, mentions []string) (string, bool, error) {
	text = domain.NormalizeModelText(text)
	in := store.IMInboundContext(ctx)
	if in.ID == "" || convID != s.ref.ConversationID {
		return "", false, errIMRouteUnavailable
	}
	ticketID := ""
	if tk != nil {
		ticketID = tk.ID
	}
	d := domain.IMDelivery{
		ID: domain.NewID("imo"), ActionKey: in.ID + ":reply",
		SessionKey: domain.IMSessionKey(s.ref.ProjectID, s.ref.AccountID, string(s.ref.Kind), convID, s.ref.PeerID),
		NextAt:     time.Now().UTC(), ProjectID: s.ref.ProjectID, AccountID: s.ref.AccountID, TicketID: ticketID, ConversationID: convID,
		ConversationType: string(s.ref.Kind), ReporterID: s.ref.PeerID, Mentions: mentions, Kind: "reply", Text: text,
	}
	id, err := s.srv.store.RecordIMReply(ctx, in, d)
	if err != nil {
		s.err = err
		return "", false, fmt.Errorf("保存回复失败: %w", err)
	}
	return id, true, nil
}

func (s *Server) handleListIMDeliveries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	if _, err := s.store.GetTicket(ctx, id); err != nil {
		writeErr(w, http.StatusNotFound, "工单不存在")
		return
	}
	items, err := s.store.ListTicketIMDeliveries(ctx, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法查询投递记录")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
