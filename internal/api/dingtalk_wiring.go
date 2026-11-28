package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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

type dingtalkSession struct {
	convMu                  sync.Mutex
	convID                  string
	projectID               string
	convType                channel.ConvType
	reporterID              string
	sessionWebhook          string
	sessionWebhookExpiresAt time.Time
	window                  []channel.InboundMessage
	// burst coalesces @ / direct messages in this conversation into one dispatcher run.
	burst dispatcherBurst
}

// dispatcherBurst merges a burst of messages so a busy chat does not call the model once per line.
// An in-flight run is not cancelled: cancelling after a tool call can create a second ticket.
type dispatcherBurst struct {
	mu            sync.Mutex
	timer         *time.Timer
	gen           uint64
	burstStart    time.Time
	running       bool
	trailing      bool
	hasTrigger    bool
	projectID     string
	trigger       channel.InboundMessage
	triggerReason string
}

type projectStreamRunner struct {
	appKey    string
	appSecret string
	baseURL   string
	cancel    context.CancelFunc
	done      chan struct{}
	client    *dingtalk.StreamClient
}

type dingtalkHub struct {
	mu                  sync.Mutex
	stateFile           string
	sessions            map[string]*dingtalkSession
	mentionedDispatched map[string]bool
	polledWatermarks    map[string]bool
	selfMessageIDs      map[string]bool
	selfFingerprints    map[string]time.Time
	botUserID           string
	dedupe              *dingtalk.DedupeIngester
	botSender           *dingtalk.BotSender
	guard               *channel.OutboundGuard
	dwsClient           *dingtalk.DwsClient
	dwsLogin            *dingtalk.DwsDeviceLoginManager
	dwsBinary           string
	dwsAuthErr          string
	openAPIClient       *dingtalk.OpenAPIClient
	projectOpenAPI      map[string]*dingtalk.OpenAPIClient
	projectStreams      map[string]*projectStreamRunner
	streamCtx           context.Context
	streamCancel        context.CancelFunc
	streamDone          chan struct{}
	streamClient        *dingtalk.StreamClient
	callbackWG          sync.WaitGroup
	debug               *dingtalk.DebugLog
}

type persistedDingTalkSession struct {
	ConvID                  string                   `json:"conv_id"`
	ProjectID               string                   `json:"project_id"`
	ConvType                channel.ConvType         `json:"conv_type"`
	ReporterID              string                   `json:"reporter_id,omitempty"`
	SessionWebhook          string                   `json:"session_webhook,omitempty"`
	SessionWebhookExpiresAt time.Time                `json:"session_webhook_expires_at,omitempty"`
	Window                  []channel.InboundMessage `json:"window,omitempty"`
}

type persistedDingTalkState struct {
	Sessions            map[string]persistedDingTalkSession `json:"sessions,omitempty"`
	PolledWatermarks    map[string]bool                     `json:"polled_watermarks,omitempty"`
	MentionedDispatched map[string]bool                     `json:"mentioned_dispatched,omitempty"`
	SelfMessageIDs      map[string]bool                     `json:"self_message_ids,omitempty"`
}

func newDingTalkHub(dataDir, dwsConfigDir string) *dingtalkHub {
	var dwsClient *dingtalk.DwsClient
	if dir := strings.TrimSpace(dwsConfigDir); dir != "" {
		dwsClient = dingtalk.NewDwsClient(dir)
	}
	stateFile := ""
	if dir := strings.TrimSpace(dataDir); dir != "" {
		stateFile = filepath.Join(dir, "dingtalk_state.json")
	}
	h := &dingtalkHub{
		stateFile:           stateFile,
		sessions:            make(map[string]*dingtalkSession),
		mentionedDispatched: make(map[string]bool),
		polledWatermarks:    make(map[string]bool),
		selfMessageIDs:      make(map[string]bool),
		selfFingerprints:    make(map[string]time.Time),
		dedupe:              dingtalk.NewDedupeIngester(),
		botSender:           dingtalk.NewBotSender(),
		guard:               channel.NewOutboundGuard(),
		dwsClient:           dwsClient,
		dwsLogin:            dingtalk.NewDwsDeviceLoginManager(),
		dwsBinary:           "dws",
		projectOpenAPI:      make(map[string]*dingtalk.OpenAPIClient),
		projectStreams:      make(map[string]*projectStreamRunner),
		debug:               dingtalk.NewDebugLog(200),
	}
	h.loadState()
	return h
}

func (h *dingtalkHub) loadState() {
	if h.stateFile == "" {
		return
	}
	raw, err := os.ReadFile(h.stateFile)
	if err != nil {
		return
	}
	var st persistedDingTalkState
	if json.Unmarshal(raw, &st) != nil {
		return
	}
	for k, ps := range st.Sessions {
		sess := &dingtalkSession{
			convID:                  ps.ConvID,
			projectID:               ps.ProjectID,
			convType:                ps.ConvType,
			reporterID:              ps.ReporterID,
			sessionWebhook:          ps.SessionWebhook,
			sessionWebhookExpiresAt: ps.SessionWebhookExpiresAt,
			window:                  ps.Window,
		}
		h.sessions[k] = sess
		for _, m := range ps.Window {
			_, _ = h.dedupe.Ingest(m)
		}
	}
	for k, v := range st.PolledWatermarks {
		if v {
			h.polledWatermarks[k] = true
		}
	}
	for k, v := range st.MentionedDispatched {
		if v {
			h.mentionedDispatched[k] = true
		}
	}
	for k, v := range st.SelfMessageIDs {
		if v {
			h.selfMessageIDs[k] = true
		}
	}
}

func (h *dingtalkHub) saveState() {
	if h == nil || h.stateFile == "" {
		return
	}
	h.mu.Lock()
	st := persistedDingTalkState{
		Sessions:            make(map[string]persistedDingTalkSession, len(h.sessions)),
		PolledWatermarks:    make(map[string]bool, len(h.polledWatermarks)),
		MentionedDispatched: make(map[string]bool, len(h.mentionedDispatched)),
		SelfMessageIDs:      make(map[string]bool, len(h.selfMessageIDs)),
	}
	sessList := make([]struct {
		key  string
		sess *dingtalkSession
	}, 0, len(h.sessions))
	for k, s := range h.sessions {
		sessList = append(sessList, struct {
			key  string
			sess *dingtalkSession
		}{key: k, sess: s})
	}
	for k, v := range h.polledWatermarks {
		st.PolledWatermarks[k] = v
	}
	for k, v := range h.mentionedDispatched {
		st.MentionedDispatched[k] = v
	}
	for k, v := range h.selfMessageIDs {
		st.SelfMessageIDs[k] = v
	}
	filePath := h.stateFile
	h.mu.Unlock()

	for _, item := range sessList {
		item.sess.convMu.Lock()
		winCopy := append([]channel.InboundMessage(nil), item.sess.window...)
		item.sess.convMu.Unlock()
		h.mu.Lock()
		ps := persistedDingTalkSession{
			ConvID:                  item.sess.convID,
			ProjectID:               item.sess.projectID,
			ConvType:                item.sess.convType,
			ReporterID:              item.sess.reporterID,
			SessionWebhook:          item.sess.sessionWebhook,
			SessionWebhookExpiresAt: item.sess.sessionWebhookExpiresAt,
			Window:                  winCopy,
		}
		h.mu.Unlock()
		st.Sessions[item.key] = ps
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(filePath), 0o755)
	tmp := filePath + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, filePath)
	}
}

func (h *dingtalkHub) setDWSConfigDir(dir string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	dir = strings.TrimSpace(dir)
	if dir == "" {
		h.dwsClient = nil
		return
	}
	client := dingtalk.NewDwsClient(dir)
	if h.dwsBinary != "" {
		client.Binary = h.dwsBinary
	}
	h.dwsClient = client
}

func (h *dingtalkHub) dwsBinaryName() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.dwsBinary == "" {
		return "dws"
	}
	return h.dwsBinary
}

func (s *Server) effectiveDwsConfigDir() string {
	s.cfgMu.RLock()
	dir := strings.TrimSpace(s.cfg.Channel.DwsConfigDir)
	dataDir := strings.TrimSpace(s.cfg.Storage.DataDir)
	s.cfgMu.RUnlock()
	if dir != "" {
		return dir
	}
	if dataDir == "" {
		dataDir = "./data"
	}
	return dataDir + "/dws"
}

func (s *Server) hasConfiguredDws() bool {
	if s.dingtalk == nil {
		return false
	}
	s.cfgMu.RLock()
	cfgDir := strings.TrimSpace(s.cfg.Channel.DwsConfigDir)
	s.cfgMu.RUnlock()
	if cfgDir != "" {
		return true
	}
	s.dingtalk.mu.Lock()
	configured := s.dingtalk.dwsClient != nil ||
		(s.dingtalk.dwsBinary != "" && s.dingtalk.dwsBinary != "dws") ||
		s.dingtalk.botUserID != ""
	s.dingtalk.mu.Unlock()
	return configured
}

func (s *Server) dwsClient() *dingtalk.DwsClient {
	dir := s.effectiveDwsConfigDir()
	s.dingtalk.mu.Lock()
	client := s.dingtalk.dwsClient
	bin := s.dingtalk.dwsBinary
	s.dingtalk.mu.Unlock()
	if client == nil {
		client = dingtalk.NewDwsClient(dir)
	}
	if bin != "" {
		client.Binary = bin
	}
	return client
}

func sessionKey(projectID, convID string) string {
	return strings.TrimSpace(projectID) + "::" + strings.TrimSpace(convID)
}

func (h *dingtalkHub) ensureSession(convID, projectID, sessionWebhook string, expiresAt time.Time, convType channel.ConvType, reporterID string) *dingtalkSession {
	key := sessionKey(projectID, convID)
	h.mu.Lock()
	defer h.mu.Unlock()
	sess, ok := h.sessions[key]
	if !ok {
		sess = &dingtalkSession{
			convID:    strings.TrimSpace(convID),
			projectID: strings.TrimSpace(projectID),
		}
		h.sessions[key] = sess
	}
	if strings.TrimSpace(projectID) != "" {
		sess.projectID = strings.TrimSpace(projectID)
	}
	if convType != "" {
		sess.convType = convType
	}
	if strings.TrimSpace(reporterID) != "" {
		sess.reporterID = strings.TrimSpace(reporterID)
	}
	if strings.TrimSpace(sessionWebhook) != "" {
		sess.sessionWebhook = strings.TrimSpace(sessionWebhook)
		sess.sessionWebhookExpiresAt = expiresAt
	}
	return sess
}

func (h *dingtalkHub) resolveWebhook(projectID, convID string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	sess := h.lookupSessionLocked(projectID, convID)
	if sess == nil || sess.sessionWebhook == "" {
		return ""
	}
	if !sess.sessionWebhookExpiresAt.IsZero() && time.Now().UTC().After(sess.sessionWebhookExpiresAt.Add(-30*time.Second)) {
		sess.sessionWebhook = ""
		sess.sessionWebhookExpiresAt = time.Time{}
		return ""
	}
	return sess.sessionWebhook
}

func (h *dingtalkHub) clearWebhook(projectID, convID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if sess := h.lookupSessionLocked(projectID, convID); sess != nil {
		sess.sessionWebhook = ""
		sess.sessionWebhookExpiresAt = time.Time{}
	}
}

func (h *dingtalkHub) lookupSessionLocked(projectID, convID string) *dingtalkSession {
	if strings.TrimSpace(projectID) != "" {
		return h.sessions[sessionKey(projectID, convID)]
	}
	suffix := "::" + strings.TrimSpace(convID)
	for k, sess := range h.sessions {
		if strings.HasSuffix(k, suffix) {
			return sess
		}
	}
	return nil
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

func (h *dingtalkHub) markInitialWatermark(convID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	already := h.polledWatermarks[convID]
	h.polledWatermarks[convID] = true
	return !already
}

func (h *dingtalkHub) markHistorySeen(convID, msgID string, mentioned bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if mentioned {
		h.mentionedDispatched[convID+"::"+msgID] = true
	}
}

func (h *dingtalkHub) setDwsUserID(userID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.TrimSpace(userID) != "" {
		h.botUserID = strings.TrimSpace(userID)
	}
}

func (h *dingtalkHub) recordSelfOutbound(convID, msgID string, texts ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.TrimSpace(msgID) != "" {
		h.selfMessageIDs[convID+"::"+strings.TrimSpace(msgID)] = true
	}
	now := time.Now().UTC()
	cleaned := false
	for _, text := range texts {
		norm := normalizeFingerprint(text)
		if norm == "" {
			continue
		}
		if !cleaned {
			for k, exp := range h.selfFingerprints {
				if now.After(exp) {
					delete(h.selfFingerprints, k)
				}
			}
			cleaned = true
		}
		h.selfFingerprints[convID+"::"+norm] = now.Add(10 * time.Minute)
	}
}

func (h *dingtalkHub) isSelfMessage(msg channel.InboundMessage) bool {
	if msg.IsBot {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if msg.PlatformMsgID != "" && h.selfMessageIDs[msg.ConvPlatformID+"::"+msg.PlatformMsgID] {
		return true
	}
	// Enterprise bot callbacks (SourcePush) only deliver user messages directed to the bot;
	// h.botUserID reflects the dws CLI account, which may be a human admin account.
	if msg.Source != channel.SourcePush && h.botUserID != "" && msg.SenderID != "" && msg.SenderID == h.botUserID {
		return true
	}
	if norm := normalizeFingerprint(msg.Text); norm != "" {
		if exp, ok := h.selfFingerprints[msg.ConvPlatformID+"::"+norm]; ok && time.Now().UTC().Before(exp) {
			return true
		}
	}
	return false
}

func normalizeFingerprint(text string) string {
	s := strings.TrimSpace(text)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) > 120 {
		s = string(runes[:120])
	}
	return s
}

func (h *dingtalkHub) snapshotSessions() []struct {
	convID    string
	projectID string
	convType  channel.ConvType
} {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]struct {
		convID    string
		projectID string
		convType  channel.ConvType
	}, 0, len(h.sessions))
	for _, sess := range h.sessions {
		if sess.projectID != "" && sess.convID != "" {
			out = append(out, struct {
				convID    string
				projectID string
				convType  channel.ConvType
			}{convID: sess.convID, projectID: sess.projectID, convType: sess.convType})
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

type dingtalkOutboundSender struct {
	srv        *Server
	prj        *domain.Project
	convType   channel.ConvType
	reporterID string
}

func (s *dingtalkOutboundSender) Capabilities() channel.Capabilities {
	return channel.Capabilities{
		SupportsCard:       true,
		SupportsCardUpdate: false,
		SupportsMention:    s.convType != channel.ConvDirect,
		SupportsPullSync:   true,
	}
}

func (s *dingtalkOutboundSender) SendText(ctx context.Context, convID, text string, mentionIDs []string) (string, error) {
	return s.srv.sendToDingTalkConversation(ctx, s.prj, nil, convID, "", text, mentionIDs, false, false, s.convType, s.reporterID)
}

func (s *dingtalkOutboundSender) SendMarkdown(ctx context.Context, convID, title, md string, mentionIDs []string) (string, error) {
	return s.srv.sendToDingTalkConversation(ctx, s.prj, nil, convID, title, md, mentionIDs, false, true, s.convType, s.reporterID)
}

// sendToDingTalkConversation enforces OutboundGuard and delivers back to the exact origin channel:
// - Direct messages: unexpired sessionWebhook -> Enterprise OpenAPI oToMessages/batchSend (never group API/dws).
// - Group messages: unexpired sessionWebhook -> Enterprise OpenAPI groupMessages/send -> dws chat message send.
func (s *Server) sendToDingTalkConversation(
	ctx context.Context,
	prj *domain.Project,
	tk *domain.Ticket,
	convID, title, content string,
	mentionIDs []string,
	isManualRelay, asMarkdown bool,
	convType channel.ConvType,
	reporterID string,
) (messageID string, sendErr error) {
	if s.dingtalk == nil {
		return "", errors.New("dingtalk hub not initialized")
	}
	if err := s.dingtalk.guard.Check(tk, content, isManualRelay); err != nil {
		return "", err
	}
	if prj == nil && tk != nil && tk.ProjectID != "" {
		prj, _ = s.store.GetProject(ctx, tk.ProjectID)
	}
	projectID := ""
	if prj != nil {
		projectID = prj.ID
	} else if tk != nil {
		projectID = tk.ProjectID
	}

	defer func() {
		if sendErr == nil && !isManualRelay {
			s.publishFlow(projectID, "dispatcher", "dingtalk")
		}
	}()

	effConvType := convType
	if tk != nil && tk.ConversationType != "" {
		effConvType = channel.ConvType(tk.ConversationType)
	}
	effReporterID := strings.TrimSpace(reporterID)
	if tk != nil && strings.TrimSpace(tk.ReporterID) != "" {
		effReporterID = strings.TrimSpace(tk.ReporterID)
	}
	if effConvType == "" || effReporterID == "" {
		s.dingtalk.mu.Lock()
		if sess := s.dingtalk.lookupSessionLocked(projectID, convID); sess != nil {
			if effConvType == "" {
				effConvType = sess.convType
			}
			if effReporterID == "" {
				effReporterID = sess.reporterID
			}
		}
		s.dingtalk.mu.Unlock()
	}
	if effConvType == "" {
		effConvType = channel.ConvGroup
	}
	if effConvType == channel.ConvDirect {
		mentionIDs = nil
	}

	if wh := s.dingtalk.resolveWebhook(projectID, convID); wh != "" {
		if asMarkdown {
			if err := s.dingtalk.botSender.SendMarkdown(ctx, wh, tk, title, content, mentionIDs, isManualRelay); err == nil {
				msgID := domain.NewID("dtmsg")
				s.dingtalk.recordSelfOutbound(convID, msgID, content)
				return msgID, nil
			} else {
				s.logger.Warn("dingtalk sessionWebhook markdown failed, trying fallback", "conv", convID, "conv_type", effConvType, "error", err)
				s.dingtalk.clearWebhook(projectID, convID)
			}
		} else {
			ws := dingtalk.NewWebhookSender(s.dingtalk.botSender, func(string) string { return wh })
			if msgID, err := ws.SendText(ctx, convID, content, mentionIDs); err == nil {
				s.dingtalk.recordSelfOutbound(convID, msgID, content)
				return msgID, nil
			} else {
				s.logger.Warn("dingtalk sessionWebhook text failed, trying fallback", "conv", convID, "conv_type", effConvType, "error", err)
				s.dingtalk.clearWebhook(projectID, convID)
			}
		}
	}

	var openAPIErr error
	if apiClient := s.dingtalkOpenAPIClientForProject(prj); apiClient != nil && apiClient.Configured() {
		// OpenAPI returns a delivery query key, not an ID users can quote.
		var msgID string
		if effConvType == channel.ConvDirect {
			if effReporterID == "" {
				openAPIErr = fmt.Errorf("单聊会话 %s 缺少上报人 reporter_id", convID)
			} else if asMarkdown {
				msgID, openAPIErr = apiClient.SendDirectMarkdown(ctx, effReporterID, title, content)
			} else {
				msgID, openAPIErr = apiClient.SendDirectText(ctx, effReporterID, content)
			}
			if openAPIErr == nil {
				s.dingtalk.recordSelfOutbound(convID, msgID, content)
				return "", nil
			}
			return "", openAPIErr
		}

		if asMarkdown {
			msgID, openAPIErr = apiClient.SendGroupMarkdown(ctx, convID, title, content, mentionIDs)
		} else {
			msgID, openAPIErr = apiClient.SendGroupText(ctx, convID, content, mentionIDs)
		}
		if openAPIErr == nil {
			s.dingtalk.recordSelfOutbound(convID, msgID, content)
			return "", nil
		}
		s.logger.Warn("dingtalk openapi group send failed, trying dws fallback", "conv", convID, "error", openAPIErr)
	}

	if effConvType == channel.ConvDirect {
		return "", fmt.Errorf("未找到单聊 %s 的有效 sessionWebhook，且未配置项目或系统的企业内部应用凭证", convID)
	}

	client := s.dwsClient()
	if _, err := exec.LookPath(client.Binary); err == nil {
		msgID, err := client.SendGroupMessage(ctx, convID, title, content)
		if err != nil {
			return "", err
		}
		s.dingtalk.recordSelfOutbound(convID, msgID, content)
		return msgID, nil
	}

	if openAPIErr != nil {
		return "", openAPIErr
	}
	return "", fmt.Errorf("未找到群 %s 的有效 sessionWebhook，且未配置企业内部应用凭证或可用的 dws CLI", convID)
}

// ProcessDingTalkMessage ingests one DingTalk inbound message without an explicit sessionWebhook expiry.
func (s *Server) ProcessDingTalkMessage(ctx context.Context, projectID string, msg channel.InboundMessage, sessionWebhook string) (string, string, error) {
	return s.ProcessDingTalkMessageWithExpiry(ctx, projectID, msg, sessionWebhook, time.Time{})
}

// ProcessDingTalkMessageWithExpiry ingests one DingTalk inbound message (push/stream callback or dws pull),
// deduplicates, evaluates ticket correlation, and dispatches either silent attachment or Dispatcher Agent.
func (s *Server) ProcessDingTalkMessageWithExpiry(ctx context.Context, projectID string, msg channel.InboundMessage, sessionWebhook string, sessionWebhookExpiresAt time.Time) (string, string, error) {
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

	sess := s.dingtalk.ensureSession(msg.ConvPlatformID, prj.ID, sessionWebhook, sessionWebhookExpiresAt, msg.ConvType, msg.SenderID)
	if s.dingtalk.isSelfMessage(msg) {
		_, _ = s.dingtalk.dedupe.Ingest(msg)
		return "ignored_self", "", nil
	}

	// Apply project trigger keywords / assistant name mention detection when pulled without bot callback metadata.
	if !msg.MentionsBot {
		msg.MentionsBot = s.matchesGroupTrigger(prj, msg.ConvPlatformID, msg.Text)
	}

	isNew, merged := s.dingtalk.dedupe.Ingest(msg)
	if !s.dingtalk.shouldProcessIngest(isNew, merged) {
		return "deduped", "", nil
	}

	cfg := prj.AgentConfig.Dispatcher.Resolved()
	sess.convMu.Lock()

	sess.window = append(sess.window, merged)
	sess.window = dispatcher.TrimWindow(sess.window, cfg.LookbackMaxMessages, time.Duration(cfg.LookbackMinutes)*time.Minute, time.Now().UTC())
	windowCopy := append([]channel.InboundMessage(nil), sess.window...)

	openTickets, candidates, err := s.buildConversationCandidates(ctx, prj.ID, merged.ConvPlatformID, merged.ConvType, merged.SenderID)
	if err != nil {
		sess.convMu.Unlock()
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
		AttachMinScore: prj.AgentConfig.Correlation.AutoAttachMinScore,
	})

	explicitTrigger := merged.MentionsBot || merged.ConvType == channel.ConvDirect
	triggerReason := "dingtalk.mention"
	if merged.ConvType == channel.ConvDirect {
		triggerReason = "dingtalk.direct"
	}
	if decision.Action != "attach" {
		previous, lookupErr := dispatcher.FindQAFeedback(ctx, s.store, prj.ID, merged.ConvPlatformID, merged)
		if lookupErr != nil {
			sess.convMu.Unlock()
			return "", "", lookupErr
		}
		if previous != nil {
			triggerReason = "dingtalk.qa_feedback"
		}
	}
	if !explicitTrigger {
		if decision.Action == "attach" && decision.Best != nil {
			tkID, attachErr := s.attachDingTalkMessageToTicket(ctx, decision.Best.TicketID, merged)
			sess.convMu.Unlock()
			s.dingtalk.saveState()
			if attachErr != nil {
				return "", "", attachErr
			}
			s.noteDispatcherChatter(sess, cfg)
			return "attached_silent", tkID, nil
		}
		contextEnabled := s.isContextTriggerEnabled(prj, merged.ConvPlatformID)
		qaFeedback := triggerReason == "dingtalk.qa_feedback"
		if (!qaFeedback && !contextEnabled) || !s.hasDispatcherLLM(prj) {
			sess.convMu.Unlock()
			s.dingtalk.saveState()
			s.noteDispatcherChatter(sess, cfg)
			return "stored", "", nil
		}
		triggerReason = "dingtalk.context"
		if qaFeedback {
			triggerReason = "dingtalk.qa_feedback"
		}
	}
	sess.convMu.Unlock()
	s.dingtalk.saveState()

	if !s.claimDispatcherRun(sess, prj.ID, merged, triggerReason, cfg) {
		return "coalesced", "", nil
	}
	action, ticketID, runErr := s.runDispatcherWithPostCreateSync(ctx, sess, prj, merged, triggerReason, openTickets, windowCopy, decision)
	s.finishDispatcher(ctx, sess)
	return action, ticketID, runErr
}

// claimDispatcherRun is true when the caller must run the dispatcher inline.
// A positive debounce waits for a quiet gap, capped by DebounceMaxSeconds, and returns false.
func (s *Server) claimDispatcherRun(sess *dingtalkSession, projectID string, msg channel.InboundMessage, triggerReason string, cfg domain.DispatcherConfig) bool {
	sess.burst.mu.Lock()
	defer sess.burst.mu.Unlock()
	if sess.burst.hasTrigger && sess.burst.triggerReason == "dingtalk.qa_feedback" && triggerReason != "dingtalk.qa_feedback" {
		return false
	}
	sess.burst.projectID = projectID
	sess.burst.trigger = msg
	if !sess.burst.hasTrigger || sess.burst.triggerReason == "" || sess.burst.triggerReason == "dingtalk.context" || triggerReason != "dingtalk.context" {
		sess.burst.triggerReason = triggerReason
	}
	sess.burst.hasTrigger = true
	if cfg.DebounceSeconds <= 0 || triggerReason == "dingtalk.qa_feedback" {
		if sess.burst.running {
			sess.burst.trailing = true
			return false
		}
		if triggerReason == "dingtalk.qa_feedback" {
			if sess.burst.timer != nil {
				sess.burst.timer.Stop()
				sess.burst.timer = nil
			}
			sess.burst.hasTrigger = false
			sess.burst.burstStart = time.Time{}
			sess.burst.gen++
		}
		sess.burst.running = true
		return true
	}
	if sess.burst.running {
		sess.burst.trailing = true
		return false
	}
	if sess.burst.burstStart.IsZero() {
		sess.burst.burstStart = time.Now()
	}
	s.rearmBurstLocked(sess, cfg)
	return false
}

// noteDispatcherChatter extends the quiet wait while people keep talking before the run starts.
func (s *Server) noteDispatcherChatter(sess *dingtalkSession, cfg domain.DispatcherConfig) {
	if cfg.DebounceSeconds <= 0 {
		return
	}
	sess.burst.mu.Lock()
	defer sess.burst.mu.Unlock()
	if sess.burst.running || sess.burst.timer == nil || !sess.burst.hasTrigger {
		return
	}
	s.rearmBurstLocked(sess, cfg)
}

func (s *Server) rearmBurstLocked(sess *dingtalkSession, cfg domain.DispatcherConfig) {
	quiet := time.Duration(cfg.DebounceSeconds) * time.Second
	maxWait := time.Duration(cfg.DebounceMaxSeconds) * time.Second
	elapsed := time.Since(sess.burst.burstStart)
	wait := nextDispatchWait(quiet, maxWait, elapsed)
	if sess.burst.timer != nil {
		sess.burst.timer.Stop()
	}
	sess.burst.gen++
	gen := sess.burst.gen
	sess.burst.timer = time.AfterFunc(wait, func() { s.fireDispatcher(sess, gen) })
}

func (s *Server) fireDispatcher(sess *dingtalkSession, gen uint64) {
	sess.burst.mu.Lock()
	if gen != sess.burst.gen || sess.burst.running || !sess.burst.hasTrigger {
		sess.burst.mu.Unlock()
		return
	}
	msg := sess.burst.trigger
	projectID := sess.burst.projectID
	triggerReason := sess.burst.triggerReason
	if triggerReason == "" {
		triggerReason = "dingtalk.mention"
	}
	sess.burst.running = true
	sess.burst.hasTrigger = false
	sess.burst.triggerReason = ""
	sess.burst.timer = nil
	sess.burst.burstStart = time.Time{}
	sess.burst.gen++
	sess.burst.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	prj, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		s.logger.Warn("dingtalk dispatcher load project failed", "project_id", projectID, "error", err)
		s.finishDispatcher(ctx, sess)
		return
	}
	cfg := prj.AgentConfig.Dispatcher.Resolved()
	runCtx, runCancel := context.WithTimeout(ctx, time.Duration(cfg.MaxSecondsPerRun)*time.Second)
	defer runCancel()

	sess.convMu.Lock()
	window := dispatcher.TrimWindow(append([]channel.InboundMessage(nil), sess.window...), cfg.LookbackMaxMessages, time.Duration(cfg.LookbackMinutes)*time.Minute, time.Now().UTC())
	sess.convMu.Unlock()
	if msg.ConvPlatformID == "" {
		msg.ConvPlatformID = sess.convID
	}
	if msg.ConvType == "" {
		msg.ConvType = sess.convType
	}
	tickets, candidates, err := s.buildConversationCandidates(runCtx, prj.ID, msg.ConvPlatformID, msg.ConvType, msg.SenderID)
	if err != nil {
		s.logger.Warn("dingtalk dispatcher candidates failed", "project_id", projectID, "conv", sess.convID, "error", err)
		s.finishDispatcher(runCtx, sess)
		return
	}
	decision := conversation.Evaluate(conversation.MessageInput{
		PlatformMsgID: msg.PlatformMsgID,
		SenderID:      msg.SenderID,
		Text:          msg.Text,
		ReplyToMsgID:  msg.ReplyToMsgID,
		SentAt:        msg.SentAt,
		IsAttachment:  msg.Kind == "file" || msg.Kind == "picture" || msg.Kind == "audio" || msg.Kind == "video",
	}, candidates, conversation.Config{
		AffinityWindow: time.Duration(prj.AgentConfig.Correlation.AffinityWindowMinutes) * time.Minute,
		AnswerWindow:   time.Duration(prj.AgentConfig.Correlation.AnswerWindowMinutes) * time.Minute,
		AttachMinScore: prj.AgentConfig.Correlation.AutoAttachMinScore,
	})
	if _, _, err := s.runDispatcherWithPostCreateSync(runCtx, sess, prj, msg, triggerReason, tickets, window, decision); err != nil {
		s.logger.Warn("dingtalk dispatcher run failed", "project_id", projectID, "conv", sess.convID, "error", err)
	}
	s.finishDispatcher(runCtx, sess)
}

func (s *Server) finishDispatcher(ctx context.Context, sess *dingtalkSession) {
	sess.burst.mu.Lock()
	if !sess.burst.trailing {
		sess.burst.running = false
		sess.burst.mu.Unlock()
		return
	}
	projectID := sess.burst.projectID
	sess.burst.mu.Unlock()

	prj, err := s.store.GetProject(ctx, projectID)
	cfg := domain.DispatcherConfig{}
	if err == nil {
		cfg = prj.AgentConfig.Dispatcher.Resolved()
	}
	sess.burst.mu.Lock()
	if err != nil || (cfg.DebounceSeconds > 0 && sess.burst.triggerReason != "dingtalk.qa_feedback") {
		sess.burst.trailing = false
		sess.burst.running = false
		if err == nil && cfg.DebounceSeconds > 0 && sess.burst.hasTrigger {
			sess.burst.burstStart = time.Now()
			s.rearmBurstLocked(sess, cfg)
		}
		sess.burst.mu.Unlock()
		if err != nil {
			s.logger.Warn("dingtalk dispatcher follow-up skipped", "project_id", projectID, "error", err)
		}
		return
	}

	msg := sess.burst.trigger
	triggerReason := sess.burst.triggerReason
	if triggerReason == "" {
		triggerReason = "dingtalk.mention"
	}
	sess.burst.trailing = false
	sess.burst.hasTrigger = false
	sess.burst.triggerReason = ""
	sess.burst.mu.Unlock()
	sess.convMu.Lock()
	window := dispatcher.TrimWindow(append([]channel.InboundMessage(nil), sess.window...), cfg.LookbackMaxMessages, time.Duration(cfg.LookbackMinutes)*time.Minute, time.Now().UTC())
	sess.convMu.Unlock()
	if msg.ConvPlatformID == "" {
		msg.ConvPlatformID = sess.convID
	}
	tickets, candidates, candErr := s.buildConversationCandidates(ctx, prj.ID, msg.ConvPlatformID, msg.ConvType, msg.SenderID)
	if candErr != nil {
		s.logger.Warn("dingtalk dispatcher follow-up candidates failed", "conv", sess.convID, "error", candErr)
		s.finishDispatcher(ctx, sess)
		return
	}
	decision := conversation.Evaluate(conversation.MessageInput{
		PlatformMsgID: msg.PlatformMsgID,
		SenderID:      msg.SenderID,
		Text:          msg.Text,
		ReplyToMsgID:  msg.ReplyToMsgID,
		SentAt:        msg.SentAt,
	}, candidates, conversation.Config{
		AffinityWindow: time.Duration(prj.AgentConfig.Correlation.AffinityWindowMinutes) * time.Minute,
		AnswerWindow:   time.Duration(prj.AgentConfig.Correlation.AnswerWindowMinutes) * time.Minute,
		AttachMinScore: prj.AgentConfig.Correlation.AutoAttachMinScore,
	})
	if _, _, runErr := s.runDispatcherWithPostCreateSync(ctx, sess, prj, msg, triggerReason, tickets, window, decision); runErr != nil {
		s.logger.Warn("dingtalk dispatcher follow-up failed", "conv", sess.convID, "error", runErr)
	}
	s.finishDispatcher(ctx, sess)
}

func (s *Server) runDispatcherWithPostCreateSync(
	ctx context.Context,
	sess *dingtalkSession,
	prj *domain.Project,
	merged channel.InboundMessage,
	triggerReason string,
	openTickets []*domain.Ticket,
	windowCopy []channel.InboundMessage,
	decision conversation.Decision,
) (string, string, error) {
	action, ticketID, runErr := s.runDingTalkDispatcher(ctx, prj, merged, triggerReason, openTickets, windowCopy, decision, false)
	if runErr != nil {
		return action, ticketID, runErr
	}
	if action == "created" && ticketID != "" && sess != nil {
		s.syncPostCreateChatInputs(ctx, sess, prj, merged, ticketID, windowCopy)
	}
	return action, ticketID, nil
}

// syncPostCreateChatInputs runs after ticket creation + immediate ack reply:
// it loops to pull latest group messages (and inspect concurrent window updates)
// and silently merges any extra inputs into the newly created ticket without double-replying.
func (s *Server) syncPostCreateChatInputs(
	ctx context.Context,
	sess *dingtalkSession,
	prj *domain.Project,
	triggerMsg channel.InboundMessage,
	ticketID string,
	initialWindow []channel.InboundMessage,
) {
	if s.dingtalk == nil || sess == nil || prj == nil || ticketID == "" {
		return
	}
	knownMsgIDs := make(map[string]bool, len(initialWindow)+1)
	for _, m := range initialWindow {
		if m.PlatformMsgID != "" {
			knownMsgIDs[m.PlatformMsgID] = true
		}
	}
	if triggerMsg.PlatformMsgID != "" {
		knownMsgIDs[triggerMsg.PlatformMsgID] = true
	}

	cfg := prj.AgentConfig.Dispatcher.Resolved()
	s.cfgMu.RLock()
	pullTimeoutSec := s.cfg.Channel.MentionImmediatePullTimeout
	s.cfgMu.RUnlock()
	if pullTimeoutSec <= 0 {
		pullTimeoutSec = 3
	}

	var dwsClient *dingtalk.DwsClient
	dwsChecked := false
	dwsReady := false

	const maxRounds = 3
	for round := 0; round < maxRounds; round++ {
		if ctx.Err() != nil {
			return
		}
		var pulled []channel.InboundMessage
		if sess.convType != channel.ConvDirect && s.hasConfiguredDws() {
			if !dwsChecked {
				dwsChecked = true
				c := s.dwsClient()
				if _, err := exec.LookPath(c.Binary); err == nil && s.dingtalk.dwsAuthError() == "" {
					statusCtx, cancelStatus := context.WithTimeout(ctx, time.Duration(pullTimeoutSec)*time.Second)
					st, stErr := c.Status(statusCtx)
					cancelStatus()
					if stErr == nil && st.Installed && st.Authenticated {
						s.dingtalk.setDwsUserID(st.UserID)
						dwsClient = c
						dwsReady = true
					}
				}
			}
			if dwsReady {
				pullCtx, cancelPull := context.WithTimeout(ctx, time.Duration(pullTimeoutSec)*time.Second)
				msgs, pullErr := dwsClient.ListGroupMessages(pullCtx, sess.convID, cfg.LookbackMaxMessages)
				cancelPull()
				if pullErr != nil {
					s.logger.Warn("post-create dingtalk pull failed", "conv", sess.convID, "ticket_id", ticketID, "error", pullErr)
				} else {
					sort.SliceStable(msgs, func(i, j int) bool {
						return msgs[i].SentAt.Before(msgs[j].SentAt)
					})
					pulled = msgs
				}
			}
		}

		isInitialPull := false
		if len(pulled) > 0 {
			isInitialPull = s.dingtalk.markInitialWatermark(sess.convID)
		}
		refTime := triggerMsg.SentAt
		if refTime.IsZero() {
			refTime = time.Now().UTC()
		}
		burstCutoff := refTime.Add(-2 * time.Minute)

		var extraMsgs []channel.InboundMessage
		sess.convMu.Lock()
		for _, m := range pulled {
			if s.dingtalk.isSelfMessage(m) {
				_, _ = s.dingtalk.dedupe.Ingest(m)
				if m.PlatformMsgID != "" {
					knownMsgIDs[m.PlatformMsgID] = true
				}
				continue
			}
			if !m.MentionsBot {
				m.MentionsBot = s.matchesGroupTrigger(prj, m.ConvPlatformID, m.Text)
			}
			isNew, merged := s.dingtalk.dedupe.Ingest(m)
			if !s.dingtalk.shouldProcessIngest(isNew, merged) {
				continue
			}
			if isInitialPull && !merged.SentAt.IsZero() && merged.SentAt.Before(burstCutoff) {
				s.dingtalk.markHistorySeen(sess.convID, merged.PlatformMsgID, merged.MentionsBot)
				sess.window = append(sess.window, merged)
				if merged.PlatformMsgID != "" {
					knownMsgIDs[merged.PlatformMsgID] = true
				}
				continue
			}
			sess.window = append(sess.window, merged)
		}
		sess.window = dispatcher.TrimWindow(sess.window, cfg.LookbackMaxMessages, time.Duration(cfg.LookbackMinutes)*time.Minute, time.Now().UTC())
		for _, m := range sess.window {
			if m.PlatformMsgID == "" || knownMsgIDs[m.PlatformMsgID] {
				continue
			}
			knownMsgIDs[m.PlatformMsgID] = true
			if s.dingtalk.isSelfMessage(m) {
				continue
			}
			extraMsgs = append(extraMsgs, m)
		}
		windowSnapshot := append([]channel.InboundMessage(nil), sess.window...)
		sess.convMu.Unlock()

		if len(pulled) > 0 {
			s.dingtalk.saveState()
		}

		// Clear trailing burst trigger if this sync loop already consumed it.
		sess.burst.mu.Lock()
		if sess.burst.trailing && sess.burst.trigger.PlatformMsgID != "" && knownMsgIDs[sess.burst.trigger.PlatformMsgID] {
			sess.burst.trailing = false
			sess.burst.hasTrigger = false
			sess.burst.triggerReason = ""
		}
		sess.burst.mu.Unlock()

		if len(extraMsgs) == 0 {
			break
		}

		openTickets, candidates, candErr := s.buildConversationCandidates(ctx, prj.ID, sess.convID, sess.convType, triggerMsg.SenderID)
		if candErr != nil {
			s.logger.Warn("post-create candidates load failed", "conv", sess.convID, "ticket_id", ticketID, "error", candErr)
			return
		}

		for _, m := range extraMsgs {
			if m.ConvPlatformID == "" {
				m.ConvPlatformID = sess.convID
			}
			if m.ConvType == "" {
				m.ConvType = sess.convType
			}
			isAtt := m.Kind == "file" || m.Kind == "picture" || m.Kind == "audio" || m.Kind == "video"
			decision := conversation.Evaluate(conversation.MessageInput{
				PlatformMsgID: m.PlatformMsgID,
				SenderID:      m.SenderID,
				Text:          m.Text,
				ReplyToMsgID:  m.ReplyToMsgID,
				SentAt:        m.SentAt,
				IsAttachment:  isAtt,
			}, candidates, conversation.Config{
				AffinityWindow: time.Duration(prj.AgentConfig.Correlation.AffinityWindowMinutes) * time.Minute,
				AnswerWindow:   time.Duration(prj.AgentConfig.Correlation.AnswerWindowMinutes) * time.Minute,
				AttachMinScore: prj.AgentConfig.Correlation.AutoAttachMinScore,
			})

			sameSender := triggerMsg.SenderID != "" && m.SenderID == triggerMsg.SenderID
			if !m.MentionsBot && (sameSender || decision.Action == "attach") {
				targetID := ticketID
				if decision.Action == "attach" && decision.Best != nil {
					targetID = decision.Best.TicketID
				}
				if _, attachErr := s.attachDingTalkMessageToTicket(ctx, targetID, m); attachErr != nil {
					s.logger.Warn("post-create silent attach failed", "ticket_id", targetID, "msg_id", m.PlatformMsgID, "error", attachErr)
				}
				continue
			}

			if !m.MentionsBot && !s.isContextTriggerEnabled(prj, sess.convID) {
				continue
			}
			if !s.hasDispatcherLLM(prj) {
				continue
			}
			followTrigger := "dingtalk.context"
			if m.MentionsBot {
				if m.ConvType == channel.ConvDirect {
					followTrigger = "dingtalk.direct"
				} else {
					followTrigger = "dingtalk.mention"
				}
			}
			silentFollowUp := !m.MentionsBot || sameSender
			if _, _, dErr := s.runDingTalkDispatcher(ctx, prj, m, followTrigger, openTickets, windowSnapshot, decision, silentFollowUp); dErr != nil {
				s.logger.Warn("post-create dispatcher follow-up failed", "ticket_id", ticketID, "msg_id", m.PlatformMsgID, "error", dErr)
			}
		}
	}
}

func (s *Server) runDingTalkDispatcher(ctx context.Context, prj *domain.Project, merged channel.InboundMessage, triggerReason string, openTickets []*domain.Ticket, windowCopy []channel.InboundMessage, decision conversation.Decision, silentFollowUp bool) (string, string, error) {
	if triggerReason == "" {
		triggerReason = "dingtalk.mention"
	}
	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()

	resolved, resolveErr := llm.ResolveModel(domain.AgentRoleDispatcher, prj.AgentConfig.Models, llmCfg)
	if resolveErr != nil || strings.TrimSpace(llmCfg.Providers[resolved.Profile.Provider].APIKey) == "" {
		s.logger.Warn("dingtalk dispatcher skipped: model or api key not configured",
			"project_id", prj.ID, "conv", merged.ConvPlatformID, "trigger", triggerReason)
		return "model_unconfigured", "", nil
	}

	sender := &dingtalkOutboundSender{srv: s, prj: prj, convType: merged.ConvType, reporterID: merged.SenderID}
	orch := dispatcher.NewOrchestrator(s.store, s.mem, sender, s.dingtalk.guard, s.llmGateway(llmCfg))
	orch.KB = s.kb
	orch.OnHandoff = func(from, to string) { s.publishFlow(prj.ID, from, to) }
	orch.TicketURL = func(tk *domain.Ticket) string {
		if tk.ProjectID != prj.ID || tk.ConversationID != merged.ConvPlatformID ||
			(tk.ConversationType != "" && tk.ConversationType != string(merged.ConvType)) ||
			(merged.ConvType == channel.ConvDirect && tk.ReporterID != merged.SenderID) {
			return ""
		}
		return s.publicTicketURL(tk.ID)
	}
	orch.OnSnapshotRepos = s.snapshotProjectRepos
	orch.OnTicketClosed = func(ticketID string) { s.triggerCurateClosedTicket(ticketID, "dispatcher") }
	orch.OnTicketEscalated = func(cbCtx context.Context, cbPrj *domain.Project, cbTk *domain.Ticket, reason string) {
		s.NotifyTicket(cbCtx, cbPrj, cbTk, notify.KindEscalation, "initial", reason)
	}
	orch.OnTicketMessageLinked = func(cbCtx context.Context, cbPrj *domain.Project, tkID string, msgs []channel.InboundMessage) {
		s.downloadDingTalkAttachmentsForTicket(cbCtx, cbPrj, tkID, msgs...)
	}
	var linkedTicketID string
	if decision.Action == "attach" && decision.Best != nil {
		linkedTicketID = decision.Best.TicketID
	}
	var action, affectedID string
	s.publishFlow(prj.ID, "dingtalk", "dispatcher")
	_, _, runErr := orch.RunOnce(ctx, prj, merged.ConvPlatformID, resolved.ProfileName, triggerReason,
		openTickets, windowCopy, merged, dispatcher.RunOptions{
			MaxContext:     resolved.Profile.MaxContext,
			Compaction:     s.harnessCompaction(resolved.Profile.MaxContext),
			Publish:        s.sse.Publish,
			SilentFollowUp: silentFollowUp,
			LinkedTicketID: linkedTicketID,
			CheckQALink: func(ctx context.Context) (bool, error) {
				_, candidates, err := s.buildConversationCandidates(ctx, prj.ID, merged.ConvPlatformID, merged.ConvType, merged.SenderID)
				if err != nil {
					return false, err
				}
				nowLinked := conversation.Evaluate(conversation.MessageInput{
					PlatformMsgID: merged.PlatformMsgID, SenderID: merged.SenderID, Text: merged.Text,
					ReplyToMsgID: merged.ReplyToMsgID, SentAt: merged.SentAt,
					IsAttachment: len(merged.Attachments) > 0,
				}, candidates, conversation.Config{
					AffinityWindow: time.Duration(prj.AgentConfig.Correlation.AffinityWindowMinutes) * time.Minute,
					AnswerWindow:   time.Duration(prj.AgentConfig.Correlation.AnswerWindowMinutes) * time.Minute,
					AttachMinScore: prj.AgentConfig.Correlation.AutoAttachMinScore,
				})
				return nowLinked.Action == "attach", nil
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

// nextDispatchWait is the delay before a coalesced dispatcher run.
// quiet is the silence gap. maxWait is measured from the first message of the burst.
func nextDispatchWait(quiet, maxWait, elapsed time.Duration) time.Duration {
	if quiet <= 0 {
		return 0
	}
	if maxWait < quiet {
		maxWait = quiet
	}
	remain := maxWait - elapsed
	if remain <= 0 {
		return 0
	}
	if quiet < remain {
		return quiet
	}
	return remain
}

func (s *Server) isContextTriggerEnabled(prj *domain.Project, convID string) bool {
	if prj == nil {
		return false
	}
	for _, g := range prj.AgentConfig.DingTalkGroups {
		if g.ConversationID == convID && g.Enabled {
			return g.EffectiveTriggerMode() == domain.DingTalkTriggerModeContext
		}
	}
	return false
}

func (s *Server) hasDispatcherLLM(prj *domain.Project) bool {
	if prj == nil {
		return false
	}
	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()
	resolved, err := llm.ResolveModel(domain.AgentRoleDispatcher, prj.AgentConfig.Models, llmCfg)
	if err != nil {
		return false
	}
	return strings.TrimSpace(llmCfg.Providers[resolved.Profile.Provider].APIKey) != ""
}

func (s *Server) matchesGroupTrigger(prj *domain.Project, convID, text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" || prj == nil {
		return false
	}
	for _, g := range prj.AgentConfig.DingTalkGroups {
		if g.ConversationID != convID || !g.Enabled {
			continue
		}
		for _, kw := range g.TriggerKeywords {
			k := strings.ToLower(strings.TrimSpace(kw))
			if k != "" && strings.Contains(lower, k) {
				return true
			}
		}
	}
	return false
}

func (s *Server) buildConversationCandidates(ctx context.Context, projectID, convID string, convType channel.ConvType, senderID string) ([]*domain.Ticket, []conversation.Candidate, error) {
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
		if tk.ConversationID != convID {
			continue
		}
		if tk.ConversationType != "" && convType != "" && tk.ConversationType != string(convType) {
			continue
		}
		if convType == channel.ConvDirect && senderID != "" && tk.ReporterID != "" && tk.ReporterID != senderID {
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
		for _, p := range tk.Participants {
			if p.ID != "" {
				cand.ParticipantIDs[p.ID] = true
			}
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
	participantsChanged := tk.AddParticipant(msg.SenderID, msg.SenderName)
	ev := newTicketEvent(tk.ID, "im_message", "im:"+msg.SenderID, map[string]any{
		"platform_msg_id": msg.PlatformMsgID,
		"sender_id":       msg.SenderID,
		"sender_name":     msg.SenderName,
		"text":            msg.Text,
	})
	ev.SourceKey = domain.IMSourceKey(tk.ConversationID, msg.PlatformMsgID)
	if tk.HandlingMode == domain.HandlingModeHuman {
		if participantsChanged {
			tk.LastActivityAt = now
			tk.UpdatedAt = now
			if err := s.store.UpdateTicket(ctx, tk, ev); err != nil {
				if errors.Is(err, store.ErrDuplicate) {
					return tk.ID, nil
				}
				return "", err
			}
		} else if err := s.store.AppendTicketEvent(ctx, ev); err != nil {
			if errors.Is(err, store.ErrDuplicate) {
				return tk.ID, nil
			}
			return "", err
		}
		return tk.ID, nil
	}
	keepAssist := tk.Status == domain.TicketStatusWaitingTechAssist
	if !keepAssist && tk.Status == domain.TicketStatusWaitingInfo {
		if err := ticket.Transition(tk, domain.TicketStatusInvestigating, now); err != nil {
			return "", err
		}
	} else if !keepAssist {
		tk.LastActivityAt = now
		tk.UpdatedAt = now
	} else {
		tk.UpdatedAt = now
	}
	if prj, err := s.store.GetProject(ctx, tk.ProjectID); err == nil {
		s.downloadDingTalkAttachmentsForTicket(ctx, prj, tk.ID, msg)
	}
	if !keepAssist {
		ev.AgentTrigger = "ticket.message_appended"
	}
	if err := s.store.UpdateTicket(ctx, tk, ev); err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			return tk.ID, nil
		}
		return "", err
	}
	if ev.AgentTrigger != "" {
		s.publishFlow(tk.ProjectID, "dingtalk", tk.ID)
	}
	return tk.ID, nil
}

func (s *Server) downloadDingTalkAttachmentsForTicket(ctx context.Context, prj *domain.Project, ticketID string, msgs ...channel.InboundMessage) {
	if !validSinglePathName(ticketID) || len(msgs) == 0 {
		return
	}
	s.cfgMu.RLock()
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	destDir := filepath.Join(dataDir, "attachments", ticketID, "tech_assist")
	seen := map[string]bool{}
	var dwsCli *dingtalk.DwsClient
	var openAPI *dingtalk.OpenAPIClient

	for _, msg := range msgs {
		for _, att := range msg.Attachments {
			if att.ResourceID != "" {
				key := "res:" + att.ResourceID
				if seen[key] {
					continue
				}
				seen[key] = true
				if dwsCli == nil {
					dwsCli = s.dwsClient()
				}
				if _, err := exec.LookPath(dwsCli.Binary); err != nil {
					continue
				}
				if name, err := dwsCli.DownloadMessageResource(ctx, msg.ConvPlatformID, msg.PlatformMsgID, att.ResourceID, att.ResourceType, destDir); err != nil {
					s.logger.Warn("download dingtalk dws attachment failed", "ticket_id", ticketID, "msg_id", msg.PlatformMsgID, "error", err)
				} else if name != "" {
					s.logger.Info("downloaded dingtalk attachment", "ticket_id", ticketID, "file", name)
				}
				continue
			}
			if att.DownloadCode != "" {
				key := "dl:" + att.DownloadCode
				if seen[key] {
					continue
				}
				seen[key] = true
				if openAPI == nil {
					openAPI = s.dingtalkOpenAPIClientForProject(prj)
				}
				if openAPI == nil || !openAPI.Configured() {
					continue
				}
				if name, err := openAPI.DownloadRobotMessageFile(ctx, att.DownloadCode, destDir, att.FileName); err != nil {
					s.logger.Warn("download dingtalk openapi attachment failed", "ticket_id", ticketID, "msg_id", msg.PlatformMsgID, "error", err)
				} else if name != "" {
					s.logger.Info("downloaded dingtalk attachment", "ticket_id", ticketID, "file", name)
				}
			}
		}
	}
}

func (s *Server) dispatchTicketOutboundToDingTalk(ctx context.Context, prj *domain.Project, tk *domain.Ticket, prevStatus domain.TicketStatus) {
	if s.dingtalk == nil || tk == nil || tk.ConversationID == "" || tk.Status == prevStatus {
		return
	}

	switch tk.Status {
	case domain.TicketStatusAnswered, domain.TicketStatusConfirmedIssue, domain.TicketStatusWaitingInfo, domain.TicketStatusEscalated:
		s.publishFlow(tk.ProjectID, tk.ID, "dispatcher")
	default:
		return
	}

	pageURL := s.publicTicketURL(tk.ID)
	convType := channel.ConvType(tk.ConversationType)
	if convType == "" {
		convType = channel.ConvGroup
	}
	atIDs := ticketMentionIDs(tk, convType)
	switch tk.Status {
	case domain.TicketStatusAnswered:
		if wh := s.dingtalk.resolveWebhook(tk.ProjectID, tk.ConversationID); wh != "" {
			if err := s.dingtalk.botSender.SendConclusionCard(ctx, wh, tk, pageURL); err == nil {
				s.publishFlow(tk.ProjectID, "dispatcher", "dingtalk")
				if tk.AIConclusion != nil {
					s.dingtalk.recordSelfOutbound(tk.ConversationID, "", tk.AIConclusion.UserAdvice)
				}
				return
			} else {
				s.logger.Warn("send dingtalk conclusion card failed, trying fallback", "ticket_id", tk.ID, "error", err)
				if !errors.Is(err, channel.ErrHumanModeSilenced) && !errors.Is(err, channel.ErrTechnicalLeakage) {
					s.dingtalk.clearWebhook(tk.ProjectID, tk.ConversationID)
				}
			}
		}
		if tk.AIConclusion != nil {
			md := appendPublicTicketLink(fmt.Sprintf("### %s 处理建议\n\n%s", tk.Number, tk.AIConclusion.UserAdvice), pageURL)
			if _, err := s.sendToDingTalkConversation(ctx, prj, tk, tk.ConversationID, tk.Number+" 处理建议", md, atIDs, false, true, convType, tk.ReporterID); err != nil {
				s.logger.Warn("send dingtalk conclusion fallback failed", "ticket_id", tk.ID, "error", err)
			}
		}
	case domain.TicketStatusConfirmedIssue:
		advice := "已核实属于系统问题，已同步技术团队安排修复。"
		if tk.AIConclusion != nil && strings.TrimSpace(tk.AIConclusion.UserAdvice) != "" {
			advice += "\n\n临时处理建议：" + strings.TrimSpace(tk.AIConclusion.UserAdvice)
		}
		md := appendPublicTicketLink(fmt.Sprintf("### %s 问题已确认\n\n%s", tk.Number, advice), pageURL)
		if _, err := s.sendToDingTalkConversation(ctx, prj, tk, tk.ConversationID, tk.Number+" 问题已确认", md, atIDs, false, true, convType, tk.ReporterID); err != nil {
			s.logger.Warn("send dingtalk confirmed_issue failed", "ticket_id", tk.ID, "error", err)
		}
	case domain.TicketStatusWaitingInfo:
		body := "请补充更多操作现象、报错信息或相关截图，以便继续为您排查。"
		events, _ := s.store.ListTicketEvents(ctx, tk.ID)
		if questions := latestWaitingInfoQuestions(events); len(questions) > 0 {
			var sb strings.Builder
			sb.WriteString("为了更快定位问题，请补充以下信息：\n\n")
			for i, q := range questions {
				fmt.Fprintf(&sb, "%d. %s\n", i+1, q)
			}
			body = strings.TrimSpace(sb.String())
		}
		md := appendPublicTicketLink(
			fmt.Sprintf("### %s 需要补充信息\n\n%s", tk.Number, body),
			pageURL)
		if _, err := s.sendToDingTalkConversation(ctx, prj, tk, tk.ConversationID, tk.Number+" 需要补充信息", md, atIDs, false, true, convType, tk.ReporterID); err != nil {
			s.logger.Warn("send dingtalk waiting_info failed", "ticket_id", tk.ID, "error", err)
		}
	case domain.TicketStatusEscalated:
		// One-time transition notice before complete AI silence; OutboundGuard still inspects for technical leakage.
		md := appendPublicTicketLink(
			fmt.Sprintf("### %s 已转人工处理\n\n该问题已转交技术人员跟进处理。", tk.Number),
			pageURL)
		if _, err := s.sendToDingTalkConversation(ctx, prj, nil, tk.ConversationID, tk.Number+" 已转人工", md, atIDs, false, true, convType, tk.ReporterID); err != nil {
			s.logger.Warn("send dingtalk escalation notice failed", "ticket_id", tk.ID, "error", err)
		}
	}
}

type pollTarget struct {
	convID    string
	projectID string
}

// PollDingTalkGroups polls all project-bound DingTalk groups and active callback sessions via `dws` CLI.
// On a group's first poll, historical messages seed the dedupe & lookback window without creating tickets.
func (s *Server) PollDingTalkGroups(ctx context.Context) error {
	if s.dingtalk == nil {
		return nil
	}

	targetByConv := map[string]pollTarget{}
	if projects, err := s.store.ListProjects(ctx); err == nil {
		for _, prj := range projects {
			for _, g := range prj.AgentConfig.DingTalkGroups {
				if g.Enabled && strings.TrimSpace(g.ConversationID) != "" {
					convID := strings.TrimSpace(g.ConversationID)
					s.dingtalk.ensureSession(convID, prj.ID, "", time.Time{}, channel.ConvGroup, "")
					targetByConv[convID] = pollTarget{convID: convID, projectID: prj.ID}
				}
			}
		}
	}
	for _, sess := range s.dingtalk.snapshotSessions() {
		if sess.convType == channel.ConvDirect {
			continue
		}
		if _, exists := targetByConv[sess.convID]; !exists {
			targetByConv[sess.convID] = pollTarget{convID: sess.convID, projectID: sess.projectID}
		}
	}
	if len(targetByConv) == 0 {
		return nil
	}

	client := s.dwsClient()
	if _, err := exec.LookPath(client.Binary); err != nil {
		return nil
	}
	st, err := client.Status(ctx)
	if err != nil {
		s.dingtalk.setDWSAuthError(err.Error())
		return err
	}
	if !st.Installed {
		return nil
	}
	if !st.Authenticated {
		msg := st.Message
		if msg == "" {
			msg = "dws 助理账号未登录或授权已过期"
		}
		s.dingtalk.setDWSAuthError(msg)
		return dingtalk.ErrAuthExpired
	}
	s.dingtalk.setDWSAuthError("")
	s.dingtalk.setDwsUserID(st.UserID)

	targets := make([]pollTarget, 0, len(targetByConv))
	for _, t := range targetByConv {
		targets = append(targets, t)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].convID < targets[j].convID })

	for _, target := range targets {
		lookbackN := 200
		lookbackAge := 60 * time.Minute
		if prj, err := s.store.GetProject(ctx, target.projectID); err == nil {
			cfg := prj.AgentConfig.Dispatcher.Resolved()
			lookbackN = cfg.LookbackMaxMessages
			lookbackAge = time.Duration(cfg.LookbackMinutes) * time.Minute
		}
		msgs, err := client.ListGroupMessages(ctx, target.convID, lookbackN)
		if err != nil {
			s.logger.Warn("dws list group messages failed", "conv", target.convID, "error", err)
			continue
		}
		sort.SliceStable(msgs, func(i, j int) bool {
			return msgs[i].SentAt.Before(msgs[j].SentAt)
		})

		isInitial := s.dingtalk.markInitialWatermark(target.convID)
		if isInitial {
			sess := s.dingtalk.ensureSession(target.convID, target.projectID, "", time.Time{}, channel.ConvGroup, "")
			sess.convMu.Lock()
			for _, m := range msgs {
				isNew, merged := s.dingtalk.dedupe.Ingest(m)
				if isNew {
					s.dingtalk.markHistorySeen(target.convID, m.PlatformMsgID, merged.MentionsBot)
					sess.window = append(sess.window, merged)
				}
			}
			sess.window = dispatcher.TrimWindow(sess.window, lookbackN, lookbackAge, time.Now().UTC())
			sess.convMu.Unlock()
			s.dingtalk.saveState()
			continue
		}

		for _, m := range msgs {
			if _, _, err := s.ProcessDingTalkMessage(ctx, target.projectID, m, ""); err != nil {
				s.logger.Warn("process pulled dingtalk message failed", "conv", target.convID, "msg_id", m.PlatformMsgID, "error", err)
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
	prj, _ := s.store.GetProject(r.Context(), tk.ProjectID)
	content := strings.TrimSpace(body.Content)
	convType := channel.ConvType(tk.ConversationType)
	if convType == "" {
		convType = channel.ConvGroup
	}
	atIDs := ticketMentionIDs(tk, convType)
	if _, err := s.sendToDingTalkConversation(r.Context(), prj, tk, tk.ConversationID, tk.Number+" 人工回复", content, atIDs, true, true, convType, tk.ReporterID); err != nil {
		writeErr(w, http.StatusBadGateway, "发送到钉钉失败: "+err.Error())
		return
	}
	u := auth.CurrentUser(r.Context())
	ev := newTicketEvent(tk.ID, "human_relay_sent", "human:"+u.Username, map[string]any{
		"user_name":         u.DisplayName,
		"content":           content,
		"conversation_type": string(convType),
	})
	if err := s.store.AppendTicketEvent(r.Context(), ev); err != nil {
		writeErr(w, http.StatusInternalServerError, "记录时间线失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true, "event_id": ev.ID})
}

func mentionList(userID string) []string {
	return dingtalk.FilterMentionUserIDs([]string{userID})
}

func ticketMentionIDs(tk *domain.Ticket, convType channel.ConvType) []string {
	if tk == nil || convType == channel.ConvDirect {
		return nil
	}
	return dingtalk.FilterMentionUserIDs(tk.ParticipantIDs())
}

func latestWaitingInfoQuestions(events []*domain.TicketEvent) []string {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != "agent_report" {
			continue
		}
		var p struct {
			Questions []string `json:"questions"`
		}
		if json.Unmarshal(events[i].Payload, &p) == nil && len(p.Questions) > 0 {
			var out []string
			for _, q := range p.Questions {
				if trimmed := strings.TrimSpace(q); trimmed != "" {
					out = append(out, trimmed)
				}
			}
			return out
		}
	}
	return nil
}
