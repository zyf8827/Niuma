package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	assistAccepted         = "accepted"
	assistFailed           = "failed"
	assistUnknown          = "unknown"
	assistTemporaryFailure = "temporary_failure"
)

// SendAssist delivers one assist notification.
// direct is used only for dingtalk_user and is called as direct(ctx, userID, title, markdown).
// Return values are a state and a stable error code. Raw error text is never returned.
func (s *Service) SendAssist(ctx context.Context, t Target, keyword string, msg Message, direct func(context.Context, string, string, string) error) (state, errorCode string) {
	switch t.Type {
	case TargetDingTalkUser:
		return s.assistDingTalkUser(ctx, t, msg, direct)
	case TargetEmail:
		return s.assistEmail(ctx, t, msg)
	case TargetDingTalkGroup:
		return s.assistDingTalkGroup(ctx, t, keyword, msg)
	default:
		return assistFailed, "unsupported_target"
	}
}

func (s *Service) assistDingTalkUser(ctx context.Context, t Target, msg Message, direct func(context.Context, string, string, string) error) (string, string) {
	if direct == nil || len(t.UserIDs) != 1 || t.UserIDs[0] == "" {
		return assistFailed, "invalid_target"
	}
	err := direct(ctx, t.UserIDs[0], FormatTitle(msg), dingTalkMarkdown(msg))
	if err == nil {
		return assistAccepted, ""
	}
	if assistTimeout(err) {
		return assistUnknown, "timeout"
	}
	return assistFailed, "direct"
}

func (s *Service) assistEmail(ctx context.Context, t Target, msg Message) (string, string) {
	if s == nil || s.smtpCfg.Host == "" || len(t.Emails) != 1 || t.Emails[0] == "" {
		return assistFailed, "invalid_target"
	}
	err := s.sendEmail(ctx, t, msg)
	if err == nil {
		return assistAccepted, ""
	}
	if assistTimeout(err) {
		return assistUnknown, "timeout"
	}
	var smtpErr *textproto.Error
	if errors.As(err, &smtpErr) && smtpErr.Code >= 500 {
		return assistFailed, "smtp_rejected"
	}
	return assistTemporaryFailure, "smtp"
}

func (s *Service) assistDingTalkGroup(ctx context.Context, t Target, keyword string, msg Message) (string, string) {
	if s == nil || s.httpClient == nil {
		return assistFailed, "invalid_target"
	}
	endpoint, err := ParseDingTalkWebhookURL(t.URL)
	if err != nil {
		return assistFailed, "invalid_webhook"
	}
	text := dingTalkMarkdown(msg)
	if keyword != "" {
		text = keyword + "\n\n" + text
	}
	if t.Secret != "" {
		ts := time.Now().UnixMilli()
		q := endpoint.Query()
		q.Set("timestamp", strconv.FormatInt(ts, 10))
		q.Set("sign", dingTalkSign(ts, t.Secret))
		endpoint.RawQuery = q.Encode()
	}

	body, err := json.Marshal(map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"title": FormatTitle(msg),
			"text":  text,
		},
	})
	if err != nil {
		return assistFailed, "encode"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return assistFailed, "request"
	}
	req.Header.Set("Content-Type", "application/json")

	client := *s.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := client.Do(req)
	if err != nil {
		if assistTimeout(err) {
			return assistUnknown, "timeout"
		}
		return assistTemporaryFailure, "transport"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return assistTemporaryFailure, fmt.Sprintf("http_%d", resp.StatusCode)
		}
		return assistFailed, fmt.Sprintf("http_%d", resp.StatusCode)
	}
	var payload struct {
		ErrCode *int `json:"errcode"`
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, 1<<20))
	if err := dec.Decode(&payload); err != nil || payload.ErrCode == nil {
		return assistUnknown, "response"
	}
	if *payload.ErrCode != 0 {
		return assistFailed, fmt.Sprintf("errcode_%d", *payload.ErrCode)
	}
	return assistAccepted, ""
}

// ParseDingTalkWebhookURL accepts only the DingTalk custom robot endpoint.
func ParseDingTalkWebhookURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "oapi.dingtalk.com") || u.Path != "/robot/send" || u.User != nil || u.Fragment != "" || u.Query().Get("access_token") == "" {
		return nil, errors.New("invalid webhook")
	}
	return u, nil
}

// dingTalkSign is timestamp milliseconds, a newline, and the secret, then HMAC-SHA256, base64.
// The caller puts the result in a query string so it is URL-encoded once.
func dingTalkSign(ts int64, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10) + "\n" + secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func assistTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (s *Service) sendEmail(ctx context.Context, t Target, msg Message) error {
	if s.smtpCfg.Host == "" || len(t.Emails) == 0 {
		return errors.New("smtp host or recipient emails not configured")
	}
	host := s.smtpCfg.Host
	address := net.JoinHostPort(host, strconv.Itoa(s.smtpCfg.Port))
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err := client.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if s.smtpCfg.Username != "" {
		if err := client.Auth(smtp.PlainAuth("", s.smtpCfg.Username, s.smtpCfg.Password, host)); err != nil {
			return err
		}
	}
	if err := client.Mail(s.smtpCfg.From); err != nil {
		return err
	}
	for _, email := range t.Emails {
		if err := client.Rcpt(email); err != nil {
			return err
		}
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	msg.Title = strings.NewReplacer("\r", " ", "\n", " ").Replace(msg.Title)
	if _, err := io.WriteString(writer, emailBody(s.smtpCfg.From, t.Emails, msg)); err != nil {
		return err
	}
	return writer.Close()
}
