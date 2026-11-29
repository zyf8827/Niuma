package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/channel/dingtalk"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/notify"
	"niuma/internal/store"
)

func applyAssistTargets(old, updated *[]domain.TechAssistTarget) (*[]domain.TechAssistTarget, error) {
	if updated == nil {
		return old, nil
	}
	if len(*updated) > 30 {
		return nil, errors.New("技术协助通知最多设置 30 个目标")
	}
	previous := make(map[string]domain.TechAssistTarget)
	if old != nil {
		for _, target := range *old {
			previous[target.ID] = target
		}
	}
	items := make([]domain.TechAssistTarget, 0, len(*updated))
	ids, destinations := make(map[string]bool), make(map[string]bool)
	for _, target := range *updated {
		original, exists := previous[target.ID]
		if !exists || original.Type != target.Type {
			target.ID = domain.NewID("ntgt")
		}
		if exists && original.Type == target.Type {
			if target.WebhookURL == "" && !target.ClearWebhook {
				target.WebhookURL = original.WebhookURL
			}
			if target.SignSecret == "" && !target.ClearSignSecret {
				target.SignSecret = original.SignSecret
			}
		}
		if target.ClearWebhook {
			target.WebhookURL = ""
		}
		if target.ClearSignSecret {
			target.SignSecret = ""
		}
		target.ClearWebhook, target.ClearSignSecret, target.HasWebhook, target.HasSignSecret = false, false, false, false
		target.WebhookURL = strings.TrimSpace(target.WebhookURL)
		target.SignSecret = strings.TrimSpace(target.SignSecret)
		target.Keyword = strings.TrimSpace(target.Keyword)
		var destination string
		switch target.Type {
		case "email":
			target.Address = strings.TrimSpace(target.Address)
			addr, err := mail.ParseAddress(target.Address)
			if err != nil || addr.Address != target.Address || strings.ContainsAny(target.Address, "\r\n") {
				return nil, errors.New("请填写有效的技术联系人邮箱")
			}
			destination = strings.ToLower(target.Address)
		case "dingtalk_user":
			target.UserID = strings.TrimSpace(target.UserID)
			if target.UserID == "" || len(target.UserID) > 128 || strings.ContainsAny(target.UserID, "\r\n\t ") {
				return nil, errors.New("请填写有效的钉钉企业 UserID")
			}
			destination = target.UserID
		case "dingtalk_group":
			if target.WebhookURL != "" {
				endpoint, err := url.Parse(target.WebhookURL)
				if err != nil || endpoint.Scheme != "https" || !strings.EqualFold(endpoint.Host, "oapi.dingtalk.com") ||
					endpoint.Path != "/robot/send" || endpoint.User != nil || endpoint.Fragment != "" || endpoint.Query().Get("access_token") == "" {
					return nil, errors.New("请填写钉钉群机器人 HTTPS Webhook")
				}
			}
			if len(target.Keyword) > 128 || strings.ContainsAny(target.Keyword, "\r\n") || len(target.SignSecret) > 512 {
				return nil, errors.New("群机器人关键字或加签密钥格式有误")
			}
			destination = target.WebhookURL
		default:
			return nil, errors.New("通知渠道无效")
		}
		if target.Type != "dingtalk_group" {
			target.WebhookURL, target.SignSecret, target.Keyword = "", "", ""
		}
		if target.Type != "email" {
			target.Address = ""
		}
		if target.Type != "dingtalk_user" {
			target.UserID = ""
		}
		key := target.Type + "\x00" + destination
		if ids[target.ID] || (destination != "" && destinations[key]) {
			return nil, errors.New("请移除重复的通知目标")
		}
		ids[target.ID], destinations[key] = true, true
		items = append(items, target)
	}
	return &items, nil
}

func redactedAssistTargets(targets *[]domain.TechAssistTarget) *[]domain.TechAssistTarget {
	if targets == nil {
		return nil
	}
	out := make([]domain.TechAssistTarget, 0, len(*targets))
	for _, t := range *targets {
		t.HasWebhook, t.HasSignSecret = t.WebhookURL != "", t.SignSecret != ""
		t.WebhookURL, t.SignSecret = "", ""
		out = append(out, t)
	}
	return &out
}

func (s *Server) assistRequest(ctx context.Context, tk *domain.Ticket) (*domain.TicketEvent, error) {
	if tk.Status != domain.TicketStatusWaitingTechAssist || tk.HandlingMode != domain.HandlingModeAI {
		return nil, store.ErrNotFound
	}
	events, err := s.store.ListTicketEvents(ctx, tk.ID)
	if err != nil {
		return nil, err
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == "tech_assist_requested" && (tk.ActiveAssistID == "" || tk.ActiveAssistID == events[i].ID) {
			return events[i], nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Server) enqueueAssistRound(ctx context.Context, prj *domain.Project, tk *domain.Ticket, round string) error {
	targets := prj.AgentConfig.NotifyPolicy.TechAssistTargets
	if targets == nil || len(*targets) == 0 {
		return nil
	}
	request, err := s.assistRequest(ctx, tk)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.store.EnqueueAssistDeliveries(ctx, store.NewAssistDeliveries(*targets, tk.ID, request.ID, round, time.Now().UTC()))
}

func (s *Server) ProcessAssistDelivery(ctx context.Context) error {
	now := time.Now().UTC()
	item, err := s.store.ClaimAssistDelivery(ctx, now, now.Add(30*time.Second), domain.NewID("alease"))
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	item.State, item.LastError = s.deliverAssist(ctx, item)
	item.UpdatedAt = time.Now().UTC()
	if item.State == "temporary_failure" {
		delays := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}
		item.State = "failed"
		if item.Attempts <= len(delays) {
			item.State = "pending"
			item.NextAt = item.UpdatedAt.Add(delays[item.Attempts-1])
		}
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.store.FinishAssistDelivery(finish, item)
}

func (s *Server) resolveAssistDelivery(ctx context.Context, item domain.AssistDelivery) (*domain.Ticket, *domain.Project, *domain.TechAssistTarget, error) {
	tk, err := s.store.GetTicket(ctx, item.TicketID)
	if err != nil {
		return nil, nil, nil, err
	}
	request, err := s.assistRequest(ctx, tk)
	if err != nil {
		return nil, nil, nil, err
	}
	if request.ID != item.RequestID {
		return nil, nil, nil, store.ErrConflict
	}
	prj, err := s.store.GetProject(ctx, tk.ProjectID)
	if err != nil {
		return nil, nil, nil, err
	}
	if targets := prj.AgentConfig.NotifyPolicy.TechAssistTargets; targets != nil {
		for _, target := range *targets {
			if target.ID == item.TargetID {
				return tk, prj, &target, nil
			}
		}
	}
	return nil, nil, nil, store.ErrConflict
}

func (s *Server) deliverAssist(ctx context.Context, item domain.AssistDelivery) (string, string) {
	tk, prj, target, err := s.resolveAssistDelivery(ctx, item)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
		return "cancelled", "request_or_target_changed"
	}
	if err != nil {
		return "temporary_failure", "storage_unavailable"
	}
	version := store.AssistTargetVersion(*target)
	if version != item.TargetVersion {
		return "cancelled", "target_updated"
	}
	s.cfgMu.RLock()
	notifier := s.notifier
	s.cfgMu.RUnlock()
	if notifier == nil {
		return "failed", "configuration_unavailable"
	}
	sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	msg := notify.Message{Kind: notify.KindTechAssist, TicketID: tk.ID, TicketNumber: tk.Number, Title: tk.Title, Priority: tk.Priority,
		Summary: tk.TechAssistPrompt, Reason: "需要技术人员协助验证", WebURL: config.PublicTicketURL(s.publicBaseURL(), tk.ID), Timestamp: time.Now().UTC()}
	return s.sendAssistTarget(sendCtx, notifier, prj, target, msg)
}

func (s *Server) handleAssistDeliveries(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := s.store.GetTicket(r.Context(), id); err != nil {
		writeErr(w, 404, "工单不存在")
		return
	}
	items, err := s.store.ListAssistDeliveries(r.Context(), id)
	if err != nil {
		writeErr(w, 500, "无法读取通知回执")
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) handleRetryAssistDelivery(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	deliveries, err := s.store.ListAssistDeliveries(ctx, id)
	if err != nil {
		writeErr(w, 500, "无法读取通知回执")
		return
	}
	for _, item := range deliveries {
		if item.ID != chi.URLParam(r, "delivery_id") {
			continue
		}
		_, _, target, err := s.resolveAssistDelivery(ctx, item)
		if err != nil {
			writeErr(w, 409, "协助请求或通知目标已变化")
			return
		}
		version := store.AssistTargetVersion(*target)
		if err := s.store.RetryAssistDelivery(ctx, item.ID, id, item.RequestID, version, time.Now().UTC()); err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeErr(w, 409, "当前投递记录无法重试")
			} else {
				writeErr(w, 500, "无法重试通知")
			}
			return
		}
		writeJSON(w, 202, map[string]any{"id": item.ID, "state": "pending"})
		return
	}
	writeErr(w, 404, "通知回执不存在")
}

func (s *Server) enqueueAssistNotification(ctx context.Context, prj *domain.Project, tk *domain.Ticket, level string) error {
	if level == "initial" {
		return nil
	}
	round := level
	if level == "remind" {
		s.cfgMu.RLock()
		window := s.cfg.Notify.DefaultDedupeMinutes
		s.cfgMu.RUnlock()
		if window <= 0 {
			window = 10
		}
		round = fmt.Sprintf("remind-%d", time.Now().UTC().Unix()/int64(window*60))
	}
	return s.enqueueAssistRound(ctx, prj, tk, round)
}

func (s *Server) sendAssistTarget(ctx context.Context, notifier *notify.Service, prj *domain.Project, target *domain.TechAssistTarget, msg notify.Message) (string, string) {
	out := notify.Target{Type: notify.TargetType(target.Type), URL: target.WebhookURL, Secret: target.SignSecret}
	if target.Address != "" {
		out.Emails = []string{target.Address}
	}
	if target.UserID != "" {
		out.UserIDs = []string{target.UserID}
	}
	var client *dingtalk.OpenAPIClient
	if target.Type == string(notify.TargetDingTalkUser) {
		accounts, err := s.store.ListIMAccounts(ctx, prj.ID)
		if err != nil {
			return "temporary_failure", "storage_unavailable"
		}
		var accountID string
		for _, account := range accounts {
			if account.Enabled && account.Platform == domain.IMDingTalk {
				if accountID != "" {
					return "failed", "ambiguous_dingtalk_account"
				}
				accountID = account.ID
			}
		}
		s.dingtalk.mu.Lock()
		client = s.dingtalk.projectOpenAPI[accountID]
		s.dingtalk.mu.Unlock()
	}
	var direct func(context.Context, string, string, string) error
	if client != nil && client.Configured() {
		direct = func(ctx context.Context, id, title, markdown string) error {
			_, err := client.SendDirectMarkdown(ctx, id, title, markdown)
			return err
		}
	}
	return notifier.SendAssist(ctx, out, target.Keyword, msg, direct)
}
