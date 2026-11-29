package dingtalk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"niuma/internal/domain"
)

const defaultOpenAPIBase = "https://api.dingtalk.com"

var ErrSendRetryable = errors.New("dingtalk did not accept message yet")
var ErrSendRejected = errors.New("dingtalk rejected message")

// OpenAPIClient calls DingTalk Enterprise Internal App APIs (OAuth2 token + robot groupMessages send).
type OpenAPIClient struct {
	BaseURL    string
	AppKey     string
	AppSecret  string
	RobotCode  string
	HTTPClient *http.Client

	mu             sync.Mutex
	accessToken    string
	tokenExpiresAt time.Time
}

func NewOpenAPIClient(baseURL, appKey, appSecret, robotCode string) *OpenAPIClient {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = defaultOpenAPIBase
	}
	return &OpenAPIClient{
		BaseURL:    base,
		AppKey:     strings.TrimSpace(appKey),
		AppSecret:  strings.TrimSpace(appSecret),
		RobotCode:  strings.TrimSpace(robotCode),
		HTTPClient: &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *OpenAPIClient) Configured() bool {
	return c != nil && strings.TrimSpace(c.AppKey) != "" && strings.TrimSpace(c.AppSecret) != ""
}

func (c *OpenAPIClient) effectiveRobotCode() string {
	if strings.TrimSpace(c.RobotCode) != "" {
		return strings.TrimSpace(c.RobotCode)
	}
	return strings.TrimSpace(c.AppKey)
}

func (c *OpenAPIClient) effectiveBase() string {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return defaultOpenAPIBase
	}
	return base
}

func (c *OpenAPIClient) client() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (c *OpenAPIClient) GetAccessToken(ctx context.Context) (string, error) {
	if !c.Configured() {
		return "", errors.New("dingtalk app_key and app_secret are required")
	}
	now := time.Now().UTC()
	c.mu.Lock()
	if c.accessToken != "" && now.Add(2*time.Minute).Before(c.tokenExpiresAt) {
		tok := c.accessToken
		c.mu.Unlock()
		return tok, nil
	}
	c.mu.Unlock()

	body, _ := json.Marshal(map[string]string{
		"appKey":    c.AppKey,
		"appSecret": c.AppSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.effectiveBase()+"/v1.0/oauth2/accessToken", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("dingtalk accessToken returned %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		AccessToken string `json:"accessToken"`
		ExpireIn    int64  `json:"expireIn"`
		Code        string `json:"code"`
		Message     string `json:"message"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("parse dingtalk accessToken: %w", err)
	}
	if parsed.Code != "" {
		return "", fmt.Errorf("dingtalk accessToken error %s: %s", parsed.Code, parsed.Message)
	}
	if strings.TrimSpace(parsed.AccessToken) == "" {
		return "", errors.New("dingtalk accessToken response missing token")
	}
	ttl := time.Duration(parsed.ExpireIn) * time.Second
	if ttl <= 0 {
		ttl = 7200 * time.Second
	}
	c.mu.Lock()
	c.accessToken = parsed.AccessToken
	c.tokenExpiresAt = time.Now().UTC().Add(ttl)
	c.mu.Unlock()
	return parsed.AccessToken, nil
}

// SendGroupText sends a plain text message via DingTalk Robot OpenAPI.
// DingTalk's OpenAPI sampleText template does not support @ mentions (any @userId renders as literal text),
// so mentionIDs are intentionally omitted; real @ mentions require sessionWebhook or a custom group webhook.
func (c *OpenAPIClient) SendGroupText(ctx context.Context, convID, text string, _ []string) (string, error) {
	return c.sendGroupMessage(ctx, convID, "sampleText", map[string]string{
		"content": text,
	})
}

func (c *OpenAPIClient) SendDirectText(ctx context.Context, userID, text string) (string, error) {
	return c.sendDirectMessage(ctx, userID, "sampleText", map[string]string{
		"content": text,
	})
}

// SendGroupMarkdown sends a Markdown message via DingTalk Robot OpenAPI.
// DingTalk's OpenAPI sampleMarkdown template does not support @ mentions (any @userId renders as literal text),
// so mentionIDs are intentionally omitted; real @ mentions require sessionWebhook or a custom group webhook.
func (c *OpenAPIClient) SendGroupMarkdown(ctx context.Context, convID, title, md string, _ []string) (string, error) {
	if strings.TrimSpace(title) == "" {
		title = "通知"
	}
	return c.sendGroupMessage(ctx, convID, "sampleMarkdown", map[string]string{
		"title": title,
		"text":  md,
	})
}

func (c *OpenAPIClient) SendDirectMarkdown(ctx context.Context, userID, title, md string) (string, error) {
	if strings.TrimSpace(title) == "" {
		title = "通知"
	}
	return c.sendDirectMessage(ctx, userID, "sampleMarkdown", map[string]string{
		"title": title,
		"text":  md,
	})
}

func (c *OpenAPIClient) SendGroupActionCard(ctx context.Context, convID, title, text, singleTitle, singleURL string) (string, error) {
	param := map[string]string{
		"title": title,
		"text":  text,
	}
	if strings.TrimSpace(singleURL) != "" {
		if strings.TrimSpace(singleTitle) == "" {
			singleTitle = "查看工单详情"
		}
		param["singleTitle"] = strings.TrimSpace(singleTitle)
		param["singleURL"] = strings.TrimSpace(singleURL)
	} else {
		return c.sendGroupMessage(ctx, convID, "sampleMarkdown", map[string]string{
			"title": title,
			"text":  text,
		})
	}
	return c.sendGroupMessage(ctx, convID, "sampleActionCard", param)
}

func (c *OpenAPIClient) sendDirectMessage(ctx context.Context, userID, msgKey string, msgParam any) (string, error) {
	if !c.Configured() {
		return "", errors.New("dingtalk app credentials not configured")
	}
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return "", errors.New("userId required for direct message")
	}
	tok, err := c.GetAccessToken(ctx)
	if err != nil {
		return "", err
	}
	paramBytes, err := json.Marshal(msgParam)
	if err != nil {
		return "", err
	}
	payload, _ := json.Marshal(map[string]any{
		"robotCode": c.effectiveRobotCode(),
		"userIds":   []string{uid},
		"msgKey":    msgKey,
		"msgParam":  string(paramBytes),
	})
	return c.postRobotMessage(ctx, tok, "/v1.0/robot/oToMessages/batchSend", payload)
}

func (c *OpenAPIClient) sendGroupMessage(ctx context.Context, convID, msgKey string, msgParam any) (string, error) {
	if !c.Configured() {
		return "", errors.New("dingtalk app credentials not configured")
	}
	if strings.TrimSpace(convID) == "" {
		return "", errors.New("openConversationId required")
	}
	tok, err := c.GetAccessToken(ctx)
	if err != nil {
		return "", err
	}
	paramBytes, err := json.Marshal(msgParam)
	if err != nil {
		return "", err
	}
	payload, _ := json.Marshal(map[string]string{
		"robotCode":          c.effectiveRobotCode(),
		"openConversationId": strings.TrimSpace(convID),
		"msgKey":             msgKey,
		"msgParam":           string(paramBytes),
	})
	return c.postRobotMessage(ctx, tok, "/v1.0/robot/groupMessages/send", payload)
}

func (c *OpenAPIClient) postRobotMessage(ctx context.Context, tok, path string, payload []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.effectiveBase()+path, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-acs-dingtalk-access-token", tok)
	resp, err := c.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusUnauthorized {
		c.mu.Lock()
		c.accessToken = ""
		c.tokenExpiresAt = time.Time{}
		c.mu.Unlock()
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusUnauthorized {
		return "", fmt.Errorf("%w: %d", ErrSendRetryable, resp.StatusCode)
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout {
		return "", fmt.Errorf("%w: %d", ErrSendRejected, resp.StatusCode)
	}
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("dingtalk %s returned %d", path, resp.StatusCode)
	}
	if readErr != nil {
		return "", readErr
	}
	var parsed struct {
		ProcessQueryKey string `json:"processQueryKey"`
		Code            string `json:"code"`
		Message         string `json:"message"`
		ErrCode         int    `json:"errcode"`
		ErrMsg          string `json:"errmsg"`
	}
	if json.Unmarshal(raw, &parsed) == nil {
		if parsed.Code != "" {
			return "", fmt.Errorf("%w: %s", ErrSendRejected, parsed.Code)
		}
		if parsed.ErrCode != 0 {
			return "", fmt.Errorf("%w: %d", ErrSendRejected, parsed.ErrCode)
		}
		if strings.TrimSpace(parsed.ProcessQueryKey) != "" {
			return strings.TrimSpace(parsed.ProcessQueryKey), nil
		}
	}
	return "", errors.New("dingtalk send response missing receipt")
}

// DownloadRobotMessageFile exchanges a DingTalk Stream/Webhook downloadCode for a temporary URL
// and saves the file into destDir.
func (c *OpenAPIClient) DownloadRobotMessageFile(ctx context.Context, downloadCode, destDir, fallbackName string) (string, error) {
	if !c.Configured() {
		return "", errors.New("dingtalk app credentials not configured")
	}
	code := strings.TrimSpace(downloadCode)
	if code == "" {
		return "", errors.New("downloadCode is required")
	}
	tok, err := c.GetAccessToken(ctx)
	if err != nil {
		return "", err
	}
	payload, _ := json.Marshal(map[string]string{
		"downloadCode": code,
		"robotCode":    c.effectiveRobotCode(),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.effectiveBase()+"/v1.0/robot/messageFiles/download", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-acs-dingtalk-access-token", tok)
	resp, err := c.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("dingtalk downloadCode returned %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		DownloadURL string `json:"downloadUrl"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || strings.TrimSpace(parsed.DownloadURL) == "" {
		return "", fmt.Errorf("dingtalk downloadUrl missing in response")
	}

	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.DownloadURL, nil)
	if err != nil {
		return "", err
	}
	dlResp, err := c.client().Do(dlReq)
	if err != nil {
		return "", err
	}
	defer dlResp.Body.Close()
	if dlResp.StatusCode >= 300 {
		return "", fmt.Errorf("download file returned %d", dlResp.StatusCode)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}
	name := filepath.Base(strings.TrimSpace(fallbackName))
	if name == "" || name == "." || name == "/" {
		ext := ".bin"
		if ct := dlResp.Header.Get("Content-Type"); ct != "" {
			if exts, _ := mime.ExtensionsByType(ct); len(exts) > 0 {
				ext = exts[0]
			}
		}
		name = domain.NewID("dtatt") + ext
	}
	data, err := io.ReadAll(io.LimitReader(dlResp.Body, 50<<20))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(destDir, name), data, 0o644); err != nil {
		return "", err
	}
	return name, nil
}
