package api

import (
	"context"
	"strings"
	"time"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/notify"
)

func newNotifyService(cfg config.NotifyConfig) *notify.Service {
	dedupe := time.Duration(cfg.DefaultDedupeMinutes) * time.Minute
	return notify.NewService(notify.SMTPConfig{
		Host:     cfg.SMTPHost,
		Port:     cfg.SMTPPort,
		Username: cfg.SMTPUsername,
		Password: cfg.SMTPPassword,
		From:     cfg.SMTPFrom,
	}, dedupe)
}

func buildNotifyTargets(policy domain.ProjectNotifyPolicy, kind notify.Kind) []notify.Target {
	var rawURL string
	switch kind {
	case notify.KindTechAssist:
		rawURL = strings.TrimSpace(policy.TechAssistWebhookURL)
		if rawURL == "" {
			rawURL = strings.TrimSpace(policy.EscalationWebhookURL)
		}
	case notify.KindIssueConfirmed:
		rawURL = strings.TrimSpace(policy.IssueConfirmedWebhookURL)
		if rawURL == "" {
			rawURL = strings.TrimSpace(policy.EscalationWebhookURL)
		}
	default:
		rawURL = strings.TrimSpace(policy.EscalationWebhookURL)
	}

	var targets []notify.Target
	if rawURL != "" {
		targetType := notify.TargetWebhook
		if strings.Contains(strings.ToLower(rawURL), "oapi.dingtalk.com/robot/send") {
			targetType = notify.TargetDingTalkGroup
		}
		targets = append(targets, notify.Target{Type: targetType, URL: rawURL})
	}

	if emails := splitNotifyEmails(policy.NotifyEmails); len(emails) > 0 {
		targets = append(targets, notify.Target{Type: notify.TargetEmail, Emails: emails})
	}
	return targets
}

func splitNotifyEmails(raw string) []string {
	var emails []string
	for _, part := range strings.Split(raw, ",") {
		if email := strings.TrimSpace(part); email != "" {
			emails = append(emails, email)
		}
	}
	return emails
}

func (s *Server) notifyProjectTicket(prj *domain.Project, tk *domain.Ticket, kind notify.Kind, reason string) {
	policy := prj.AgentConfig.NotifyPolicy
	var targets []notify.Target
	if emails := splitNotifyEmails(policy.TicketEventEmails); len(emails) > 0 {
		targets = append(targets, notify.Target{Type: notify.TargetEmail, Emails: emails})
	}
	if policy.TicketEventWebhookURL != "" {
		targets = append(targets, notify.Target{
			Type: notify.TargetDingTalkGroup, URL: policy.TicketEventWebhookURL,
			Secret: policy.TicketEventSignSecret, Keyword: policy.TicketEventKeyword,
		})
	}
	if len(targets) == 0 {
		return
	}
	msg := notify.Message{
		Kind:         kind,
		TicketID:     tk.ID,
		TicketNumber: tk.Number,
		Title:        strings.TrimSpace(tk.Title),
		Priority:     strings.TrimSpace(tk.Priority),
		Source:       tk.SourceLabel(),
		Reporter:     strings.TrimSpace(tk.ReporterName),
		Summary:      strings.TrimSpace(tk.Summary),
		Reason:       strings.TrimSpace(reason),
		WebURL:       config.PublicTicketURL(s.publicBaseURL(), tk.ID),
		Timestamp:    time.Now().UTC(),
	}
	// shortcut: delivery is process-local, use a durable queue if restart recovery is required.
	go s.sendTicketNotification(context.Background(), "project", targets, msg)
}

// NotifyTicket dispatches ticket notifications according to project notify policy without logging credentials or URLs.
func (s *Server) NotifyTicket(ctx context.Context, prj *domain.Project, tk *domain.Ticket, kind notify.Kind, level, reason string) {
	if prj == nil || tk == nil {
		return
	}
	if kind == notify.KindEscalation && level == "initial" {
		s.notifyProjectTicket(prj, tk, kind, reason)
	}
	if kind == notify.KindTechAssist && prj.AgentConfig.NotifyPolicy.TechAssistTargets != nil {
		if err := s.enqueueAssistNotification(ctx, prj, tk, level); err != nil {
			s.logger.Warn("enqueue assist notification failed", "ticket_id", tk.ID)
		}
		return
	}
	targets := buildNotifyTargets(prj.AgentConfig.NotifyPolicy, kind)
	if len(targets) == 0 {
		return
	}

	summary := strings.TrimSpace(tk.Summary)
	switch kind {
	case notify.KindTechAssist:
		if p := strings.TrimSpace(tk.TechAssistPrompt); p != "" {
			summary = p
		}
	case notify.KindIssueConfirmed:
		if tk.AIConclusion != nil && strings.TrimSpace(tk.AIConclusion.Summary) != "" {
			summary = strings.TrimSpace(tk.AIConclusion.Summary)
		}
	}
	if summary == "" {
		summary = tk.Title
	}

	webURL := config.PublicTicketURL(s.publicBaseURL(), tk.ID)

	msg := notify.Message{
		Kind:         kind,
		TicketID:     tk.ID,
		TicketNumber: tk.Number,
		Title:        tk.Title,
		Priority:     tk.Priority,
		Source:       tk.SourceLabel(),
		Reporter:     strings.TrimSpace(tk.ReporterName),
		Summary:      summary,
		Reason:       reason,
		WebURL:       webURL,
		Timestamp:    time.Now().UTC(),
	}

	s.sendTicketNotification(ctx, level, targets, msg)
}

func (s *Server) sendTicketNotification(ctx context.Context, level string, targets []notify.Target, msg notify.Message) {
	s.cfgMu.RLock()
	notifier := s.notifier
	s.cfgMu.RUnlock()
	if notifier == nil {
		return
	}
	sendCtx, cancel := context.WithTimeout(ctx, time.Duration(len(targets))*10*time.Second)
	defer cancel()
	sent, skipped, errs := notifier.Send(sendCtx, level, targets, msg)
	if len(errs) > 0 {
		s.logger.Warn("ticket notification partial failure",
			"ticket_id", msg.TicketID, "kind", msg.Kind, "level", level, "sent", sent, "errors", len(errs))
	} else if !skipped {
		s.logger.Info("ticket notification dispatched",
			"ticket_id", msg.TicketID, "kind", msg.Kind, "level", level, "sent", sent)
	}
	if sent > 0 {
		if err := s.store.AppendTicketEvent(sendCtx, newTicketEvent(msg.TicketID, "notification_sent", "system", map[string]any{
			"kind":  msg.Kind,
			"level": level,
			"sent":  sent,
		})); err != nil {
			s.logger.Warn("append notification event failed", "ticket_id", msg.TicketID, "error", err)
		}
	}
}
