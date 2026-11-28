package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/smtp"
	"strings"
	"sync"
	"time"
)

type Kind string

const (
	KindEscalation     Kind = "escalation"
	KindTechAssist     Kind = "tech_assist"
	KindIssueConfirmed Kind = "issue_confirmed"
)

type TargetType string

const (
	TargetWebhook       TargetType = "webhook"
	TargetEmail         TargetType = "email"
	TargetDingTalkGroup TargetType = "dingtalk_group"
	TargetDingTalkUser  TargetType = "dingtalk_user"
)

type Target struct {
	Type    TargetType `json:"type"`
	URL     string     `json:"url,omitempty"`
	Secret  string     `json:"secret,omitempty"`
	Emails  []string   `json:"emails,omitempty"`
	UserIDs []string   `json:"user_ids,omitempty"`
	GroupID string     `json:"group_id,omitempty"`
}

type Message struct {
	Kind         Kind      `json:"kind"`
	TicketID     string    `json:"ticket_id"`
	TicketNumber string    `json:"ticket_number"`
	Title        string    `json:"title"`
	Priority     string    `json:"priority"`
	Summary      string    `json:"summary"`
	Reason       string    `json:"reason,omitempty"`
	WebURL       string    `json:"web_url,omitempty"`
	Timestamp    time.Time `json:"timestamp"`
}

type SMTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
}

type Service struct {
	httpClient   *http.Client
	smtpCfg      SMTPConfig
	dedupeWindow time.Duration
	mu           sync.Mutex
	recentSent   map[string]time.Time
}

func NewService(smtpCfg SMTPConfig, dedupeWindow time.Duration) *Service {
	if dedupeWindow <= 0 {
		dedupeWindow = 10 * time.Minute
	}
	return &Service{
		httpClient:   &http.Client{Timeout: 10 * time.Second},
		smtpCfg:      smtpCfg,
		dedupeWindow: dedupeWindow,
		recentSent:   make(map[string]time.Time),
	}
}

func FormatTitle(m Message) string {
	switch m.Kind {
	case KindTechAssist:
		return fmt.Sprintf("[技术协助 HITL] %s · %s", m.TicketNumber, m.Title)
	case KindIssueConfirmed:
		return fmt.Sprintf("[已确认缺陷] %s · %s", m.TicketNumber, m.Title)
	default:
		return fmt.Sprintf("[转人工接管] %s · %s", m.TicketNumber, m.Title)
	}
}

// Send dispatches a notification to all targets with deduplication by (ticket, kind, level).
func (s *Service) Send(ctx context.Context, level string, targets []Target, msg Message) (sent int, skipped bool, errs []error) {
	if msg.Timestamp.IsZero() {
		msg.Timestamp = time.Now().UTC()
	}
	key := fmt.Sprintf("%s::%s::%s", msg.TicketID, msg.Kind, level)
	s.mu.Lock()
	if prev, ok := s.recentSent[key]; ok && time.Since(prev) < s.dedupeWindow {
		s.mu.Unlock()
		return 0, true, nil
	}
	s.recentSent[key] = time.Now()
	s.mu.Unlock()

	for _, t := range targets {
		var err error
		switch t.Type {
		case TargetWebhook:
			err = s.sendWebhook(ctx, t, msg)
		case TargetDingTalkGroup:
			err = s.sendDingTalkWebhook(ctx, t, msg)
		case TargetEmail:
			err = s.sendEmail(t, msg)
		case TargetDingTalkUser:
			// Direct user work-notification requires corp access token; webhook fallback if configured.
			if t.URL != "" {
				err = s.sendWebhook(ctx, t, msg)
			} else {
				err = fmt.Errorf("dingtalk user target missing delivery endpoint")
			}
		default:
			err = fmt.Errorf("unsupported notify target type: %s", t.Type)
		}
		if err != nil {
			errs = append(errs, err)
		} else {
			sent++
		}
	}
	return sent, false, errs
}

func (s *Service) sendWebhook(ctx context.Context, t Target, msg Message) error {
	body, err := json.Marshal(map[string]any{
		"title":   FormatTitle(msg),
		"message": msg,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if t.Secret != "" {
		mac := hmac.New(sha256.New, []byte(t.Secret))
		mac.Write(body)
		req.Header.Set("X-Mendora-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook %s returned status %d", t.URL, resp.StatusCode)
	}
	return nil
}

func (s *Service) sendDingTalkWebhook(ctx context.Context, t Target, msg Message) error {
	if t.URL == "" {
		return fmt.Errorf("dingtalk group target missing webhook url")
	}
	title := FormatTitle(msg)
	md := dingTalkMarkdown(msg)
	body, _ := json.Marshal(map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"title": title,
			"text":  md,
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("dingtalk webhook returned %d", resp.StatusCode)
	}
	return nil
}

func dingTalkMarkdown(msg Message) string {
	md := fmt.Sprintf("### %s\n- **优先级**：%s\n- **摘要**：%s\n- **原因**：%s",
		FormatTitle(msg), msg.Priority, msg.Summary, msg.Reason)
	if msg.WebURL != "" {
		md += fmt.Sprintf("\n- [点击前往 Web 处理](%s)", msg.WebURL)
	}
	return md
}

func emailBody(from string, emails []string, msg Message) string {
	body := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\n\n原因: %s\n",
		from, strings.Join(emails, ","), FormatTitle(msg), msg.Summary, msg.Reason)
	if msg.WebURL != "" {
		body += "链接: " + msg.WebURL + "\n"
	}
	return body
}

func (s *Service) sendEmail(t Target, msg Message) error {
	if s.smtpCfg.Host == "" || len(t.Emails) == 0 {
		return fmt.Errorf("smtp host or recipient emails not configured")
	}
	addr := fmt.Sprintf("%s:%d", s.smtpCfg.Host, s.smtpCfg.Port)
	var auth smtp.Auth
	if s.smtpCfg.Username != "" {
		auth = smtp.PlainAuth("", s.smtpCfg.Username, s.smtpCfg.Password, s.smtpCfg.Host)
	}
	body := emailBody(s.smtpCfg.From, t.Emails, msg)
	return smtp.SendMail(addr, auth, s.smtpCfg.From, t.Emails, []byte(body))
}
