package imhttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"niuma/internal/domain"
)

var (
	ErrSendRetryable = errors.New("IM provider has not accepted the message yet")
	ErrSendRejected  = errors.New("IM provider rejected the message")
)

type tokenEntry struct {
	value    string
	expiry   time.Time
	revision int64
}

type Client struct {
	HTTP   *http.Client
	mu     sync.Mutex
	tokens map[string]tokenEntry
}

type SendResult struct {
	Receipt   string
	MessageID string
}

type response struct {
	Code           *int   `json:"code"`
	ErrCode        *int   `json:"errcode"`
	TenantToken    string `json:"tenant_access_token"`
	AccessToken    string `json:"access_token"`
	Expire         int    `json:"expire"`
	ExpiresIn      int    `json:"expires_in"`
	MessageID      string `json:"msgid"`
	InvalidUser    string `json:"invaliduser"`
	UnlicensedUser string `json:"unlicenseduser"`
	Data           struct {
		MessageID string `json:"message_id"`
	} `json:"data"`
}

const (
	feishuAPI = "https://open.feishu.cn"
	weComAPI  = "https://qyapi.weixin.qq.com"
)

func (c *Client) do(ctx context.Context, method, path string, body any, bearer string) (response, error) {
	var data response
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return data, ErrSendRejected
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, path, reader)
	if err != nil {
		return data, ErrSendRejected
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	reply, err := client.Do(req)
	if err != nil {
		return data, errors.New("unable to confirm IM provider response")
	}
	defer reply.Body.Close()
	if reply.StatusCode == http.StatusTooManyRequests || reply.StatusCode == http.StatusUnauthorized {
		return data, ErrSendRetryable
	}
	if reply.StatusCode >= 400 && reply.StatusCode < 500 && reply.StatusCode != http.StatusRequestTimeout {
		return data, ErrSendRejected
	}
	if reply.StatusCode < 200 || reply.StatusCode >= 300 {
		return data, errors.New("IM provider response missing receipt")
	}
	if err := json.NewDecoder(io.LimitReader(reply.Body, 64<<10)).Decode(&data); err != nil {
		return data, errors.New("IM provider response missing receipt")
	}
	code := data.Code
	if code == nil {
		code = data.ErrCode
	}
	if code == nil {
		return data, errors.New("IM provider response missing status")
	}
	switch *code {
	case 0:
		return data, nil
	case 40014, 42001, 45009, 99991663, 99991400:
		return data, ErrSendRetryable
	default:
		return data, fmt.Errorf("%w (%d)", ErrSendRejected, *code)
	}
}

func (c *Client) accessToken(ctx context.Context, a domain.IMAccount) (string, error) {
	c.mu.Lock()
	current := c.tokens[a.ID]
	c.mu.Unlock()
	now := time.Now()
	if current.value != "" && current.revision == a.Revision && current.expiry.After(now) {
		return current.value, nil
	}
	var data response
	var err error
	var token string
	var sec int
	if a.Platform == domain.IMFeishu {
		data, err = c.do(ctx, http.MethodPost, feishuAPI+"/open-apis/auth/v3/tenant_access_token/internal",
			map[string]string{"app_id": a.AppKey, "app_secret": a.AppSecret}, "")
		token, sec = data.TenantToken, data.Expire
	} else {
		q := url.Values{"corpid": {a.AppKey}, "corpsecret": {a.AppSecret}}
		data, err = c.do(ctx, http.MethodGet, weComAPI+"/cgi-bin/gettoken?"+q.Encode(), nil, "")
		token, sec = data.AccessToken, data.ExpiresIn
	}
	if errors.Is(err, ErrSendRejected) {
		return "", err
	}
	if err != nil || token == "" {
		return "", ErrSendRetryable
	}
	if sec > 60 {
		c.mu.Lock()
		if c.tokens == nil {
			c.tokens = map[string]tokenEntry{}
		}
		c.tokens[a.ID] = tokenEntry{value: token, expiry: now.Add(time.Duration(sec-60) * time.Second), revision: a.Revision}
		c.mu.Unlock()
	}
	return token, nil
}

func (c *Client) Send(ctx context.Context, a domain.IMAccount, kind, conversationID, reporterID, text string) (SendResult, error) {
	platform := a.Platform
	if platform != domain.IMFeishu && platform != domain.IMWeCom || platform == domain.IMWeCom && (kind != "direct" || reporterID == "" || reporterID == "@all" || strings.Contains(reporterID, "|")) {
		return SendResult{}, ErrSendRejected
	}
	token, err := c.accessToken(ctx, a)
	if err != nil {
		return SendResult{}, err
	}
	var data response
	if a.Platform == domain.IMFeishu {
		receiveType, receiveID := "chat_id", conversationID
		if kind == "direct" {
			receiveType, receiveID = "open_id", reporterID
		}
		content, _ := json.Marshal(map[string]string{"text": text})
		data, err = c.do(ctx, http.MethodPost, feishuAPI+"/open-apis/im/v1/messages?receive_id_type="+receiveType,
			map[string]string{"receive_id": receiveID, "msg_type": "text", "content": string(content)}, token)
		if err == nil && data.Data.MessageID == "" {
			err = errors.New("feishu send response missing receipt")
		}
	} else {
		agentID, _ := strconv.Atoi(a.RobotCode)
		q := url.Values{"access_token": {token}}
		data, err = c.do(ctx, http.MethodPost, weComAPI+"/cgi-bin/message/send?"+q.Encode(),
			map[string]any{"touser": reporterID, "agentid": agentID, "msgtype": "text", "text": map[string]string{"content": text}}, "")
		if err == nil && (strings.TrimSpace(data.InvalidUser) != "" || strings.TrimSpace(data.UnlicensedUser) != "") {
			err = ErrSendRejected
		}

	}
	if errors.Is(err, ErrSendRetryable) {
		c.mu.Lock()
		if entry := c.tokens[a.ID]; entry.value == token {
			delete(c.tokens, a.ID)
		}
		c.mu.Unlock()
	}
	if err != nil {
		return SendResult{}, err
	}
	if a.Platform == domain.IMFeishu {
		return SendResult{MessageID: data.Data.MessageID, Receipt: data.Data.MessageID}, nil
	}
	return SendResult{Receipt: data.MessageID}, nil
}
