package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"niuma/internal/domain"
)

type Kind string

const (
	KindTicketCreated  Kind = "ticket_created"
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
	Keyword string     `json:"keyword,omitempty"`
	GroupID string     `json:"group_id,omitempty"`
}

type Message struct {
	Kind         Kind      `json:"kind"`
	TicketID     string    `json:"ticket_id"`
	TicketNumber string    `json:"ticket_number"`
	Title        string    `json:"title"`
	Priority     string    `json:"priority"`
	Source       string    `json:"source,omitempty"`
	Reporter     string    `json:"reporter,omitempty"`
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
	title := strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(domain.NormalizeModelText(m.Title)))
	prefix := "[转人工接管]"
	switch m.Kind {
	case KindTicketCreated:
		prefix = "[新建工单]"
	case KindTechAssist:
		prefix = "[技术协助 HITL]"
	case KindIssueConfirmed:
		prefix = "[已确认缺陷]"
	}
	if title == "" {
		return prefix + " " + m.TicketNumber
	}
	return fmt.Sprintf("%s %s · %s", prefix, m.TicketNumber, title)
}

// Send dispatches a notification to all targets with deduplication by (ticket, kind, level).
func (s *Service) Send(ctx context.Context, level string, targets []Target, msg Message) (sent int, skipped bool, errs []error) {
	msg.Title = domain.NormalizeModelText(msg.Title)
	msg.Summary = domain.NormalizeModelText(msg.Summary)
	msg.Reason = domain.NormalizeModelText(msg.Reason)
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
		sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		var err error
		switch t.Type {
		case TargetWebhook:
			err = s.sendWebhook(sendCtx, t, msg)
		case TargetDingTalkGroup:
			state, code := s.assistDingTalkGroup(sendCtx, t, t.Keyword, msg)
			if state != assistAccepted {
				err = fmt.Errorf("dingtalk webhook delivery %s: %s", state, code)
			}
		case TargetEmail:
			err = s.sendEmail(sendCtx, t, msg)
		case TargetDingTalkUser:
			// Direct user work-notification requires corp access token; webhook fallback if configured.
			if t.URL != "" {
				err = s.sendWebhook(sendCtx, t, msg)
			} else {
				err = fmt.Errorf("dingtalk user target missing delivery endpoint")
			}
		default:
			err = fmt.Errorf("unsupported notify target type: %s", t.Type)
		}
		cancel()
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
		req.Header.Set("X-NiuMa-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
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

func formatSource(msg Message) string {
	source := strings.TrimSpace(msg.Source)
	reporter := strings.TrimSpace(msg.Reporter)
	switch {
	case source != "" && reporter != "":
		return fmt.Sprintf("%s（%s）", source, reporter)
	case source != "":
		return source
	case reporter != "":
		return reporter
	default:
		return ""
	}
}

func dingTalkMarkdown(msg Message) string {
	md := "### " + FormatTitle(msg)
	if src := formatSource(msg); src != "" {
		md += "\n- **来源**：" + src
	}
	if p := strings.TrimSpace(msg.Priority); p != "" {
		md += "\n- **优先级**：" + p
	}
	if summary := strings.TrimSpace(msg.Summary); summary != "" && summary != strings.TrimSpace(msg.Title) {
		md += "\n- **摘要**：" + summary
	}
	if reason := strings.TrimSpace(msg.Reason); reason != "" {
		md += "\n- **原因**：" + reason
	}
	if msg.WebURL != "" {
		md += fmt.Sprintf("\n- [点击前往 Web 处理](%s)", msg.WebURL)
	}
	return md
}

func emailBody(from string, emails []string, msg Message) string {
	body := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n",
		from, strings.Join(emails, ","), mime.QEncoding.Encode("UTF-8", FormatTitle(msg)))
	if src := formatSource(msg); src != "" {
		body += "来源: " + src + "\n"
	}
	if msg.Summary != "" {
		body += msg.Summary + "\n\n"
	}
	if msg.Reason != "" {
		body += "原因: " + msg.Reason + "\n"
	}
	if msg.WebURL != "" {
		body += "链接: " + msg.WebURL + "\n"
	}
	return body
}
