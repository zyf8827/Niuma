package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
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
	mu         sync.Mutex
	timer      *time.Timer
	gen        uint64
	burstStart time.Time
	running    bool
	trailing   bool
	hasTrigger bool
	projectID  string
	trigger    channel.InboundMessage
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
	sessions            map[string]*dingtalkSession
	mentionedDispatched map[string]bool
	polledWatermarks    map[string]bool
	selfMessageIDs      map[string]bool
	selfFingerprints    map[string]time.Time
	botUserID           string
	botUserName         string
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
}

func newDingTalkHub(dwsConfigDir string) *dingtalkHub {
	var dwsClient *dingtalk.DwsClient
	if dir := strings.TrimSpace(dwsConfigDir); dir != "" {
		dwsClient = dingtalk.NewDwsClient(dir)
	}
	return &dingtalkHub{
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

func (h *dingtalkHub) setBotSelf(userID, userName string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.TrimSpace(userID) != "" {
		h.botUserID = strings.TrimSpace(userID)
	}
	if strings.TrimSpace(userName) != "" {
		h.botUserName = strings.TrimSpace(userName)
	}
}

func (h *dingtalkHub) botName() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.botUserName
}

func (h *dingtalkHub) recordSelfOutbound(convID, msgID, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.TrimSpace(msgID) != "" {
		h.selfMessageIDs[convID+"::"+strings.TrimSpace(msgID)] = true
	}
	norm := normalizeFingerprint(text)
	if norm != "" {
		now := time.Now().UTC()
		for k, exp := range h.selfFingerprints {
			if now.After(exp) {
				delete(h.selfFingerprints, k)
			}
		}
		h.selfFingerprints[convID+"::"+norm] = now.Add(10 * time.Minute)
	}
}

func (h *dingtalkHub) isSelfMessage(msg channel.InboundMessage) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if msg.PlatformMsgID != "" && h.selfMessageIDs[msg.ConvPlatformID+"::"+msg.PlatformMsgID] {
		return true
	}
	if h.botUserID != "" && msg.SenderID != "" && msg.SenderID == h.botUserID {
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
) (string, error) {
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
				return msgID, nil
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
			return msgID, nil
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

	trigger := merged.MentionsBot || merged.ConvType == channel.ConvDirect
	if !trigger {
		if decision.Action == "attach" && decision.Best != nil {
			tkID, attachErr := s.attachDingTalkMessageToTicket(ctx, decision.Best.TicketID, merged)
			sess.convMu.Unlock()
			if attachErr != nil {
				return "", "", attachErr
			}
			s.noteDispatcherChatter(sess, cfg)
			return "attached_silent", tkID, nil
		}
		sess.convMu.Unlock()
		s.noteDispatcherChatter(sess, cfg)
		return "stored", "", nil
	}
	sess.convMu.Unlock()

	if !s.claimDispatcherRun(sess, prj.ID, merged, cfg) {
		return "coalesced", "", nil
	}
	action, ticketID, runErr := s.runDingTalkDispatcher(ctx, prj, merged, openTickets, windowCopy, decision)
	s.finishDispatcher(ctx, sess)
	return action, ticketID, runErr
}

// claimDispatcherRun is true when the caller must run the dispatcher inline.
// A positive debounce waits for a quiet gap, capped by DebounceMaxSeconds, and returns false.
func (s *Server) claimDispatcherRun(sess *dingtalkSession, projectID string, msg channel.InboundMessage, cfg domain.DispatcherConfig) bool {
	sess.burst.mu.Lock()
	defer sess.burst.mu.Unlock()
	sess.burst.projectID = projectID
	sess.burst.trigger = msg
	sess.burst.hasTrigger = true
	if cfg.DebounceSeconds <= 0 {
		if sess.burst.running {
			sess.burst.trailing = true
			return false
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
	sess.burst.running = true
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
	if _, _, err := s.runDingTalkDispatcher(runCtx, prj, msg, tickets, window, decision); err != nil {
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
	if err != nil || cfg.DebounceSeconds > 0 {
		sess.burst.mu.Lock()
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

	sess.burst.mu.Lock()
	msg := sess.burst.trigger
	sess.burst.trailing = false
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
	if _, _, runErr := s.runDingTalkDispatcher(ctx, prj, msg, tickets, window, decision); runErr != nil {
		s.logger.Warn("dingtalk dispatcher follow-up failed", "conv", sess.convID, "error", runErr)
	}
	s.finishDispatcher(ctx, sess)
}

func (s *Server) runDingTalkDispatcher(ctx context.Context, prj *domain.Project, merged channel.InboundMessage, openTickets []*domain.Ticket, windowCopy []channel.InboundMessage, decision conversation.Decision) (string, string, error) {
	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()

	resolved, resolveErr := llm.ResolveModel(domain.AgentRoleDispatcher, prj.AgentConfig.Models, llmCfg)
	if resolveErr == nil && strings.TrimSpace(llmCfg.Providers[resolved.Profile.Provider].APIKey) != "" {
		sender := &dingtalkOutboundSender{srv: s, prj: prj, convType: merged.ConvType, reporterID: merged.SenderID}
		orch := dispatcher.NewOrchestrator(s.store, s.mem, sender, s.dingtalk.guard, s.llmGateway(llmCfg))
		orch.PublicBaseURL = s.publicBaseURL()
		orch.OnSnapshotRepos = s.snapshotProjectRepos
		orch.OnTicketClosed = s.TriggerCurateClosedTicket
		orch.OnTicketEscalated = func(cbCtx context.Context, cbPrj *domain.Project, cbTk *domain.Ticket, reason string) {
			s.NotifyTicket(cbCtx, cbPrj, cbTk, notify.KindEscalation, "initial", reason)
		}
		var action, affectedID string
		_, _, runErr := orch.RunOnce(ctx, prj, merged.ConvPlatformID, resolved.ProfileName, "dingtalk.mention",
			openTickets, windowCopy, merged, dispatcher.RunOptions{
				MaxContext: resolved.Profile.MaxContext,
				Compaction: s.harnessCompaction(resolved.Profile.MaxContext),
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
	atIDs := mentionList(merged.SenderID)
	if merged.ConvType == channel.ConvDirect {
		atIDs = nil
	}
	if decision.Action == "attach" && decision.Best != nil {
		tkID, attachErr := s.attachDingTalkMessageToTicket(ctx, decision.Best.TicketID, merged)
		if attachErr != nil {
			return "", "", attachErr
		}
		if tk, getErr := s.store.GetTicket(ctx, tkID); getErr == nil && tk.HandlingMode == domain.HandlingModeAI {
			replyMentions := ticketMentionIDs(tk, merged.ConvType)
			if len(replyMentions) == 0 {
				replyMentions = atIDs
			}
			_, _ = s.sendToDingTalkConversation(ctx, prj, tk, merged.ConvPlatformID, tk.Number+" 已补充",
				appendPublicTicketLink(fmt.Sprintf("已将您的补充信息归入工单 **%s**，正在继续排查。", tk.Number), s.publicBaseURL(), tk.ID),
				replyMentions, false, true, merged.ConvType, merged.SenderID)
		}
		return "attached", tkID, nil
	}

	tk, createErr := s.createFallbackDingTalkTicket(ctx, prj, merged)
	if createErr != nil {
		return "", "", createErr
	}
	_, _ = s.sendToDingTalkConversation(ctx, prj, tk, merged.ConvPlatformID, tk.Number+" 已受理",
		appendPublicTicketLink(fmt.Sprintf("已受理您的反馈，工单编号：**%s**，正在为您排查处理。", tk.Number), s.publicBaseURL(), tk.ID),
		atIDs, false, true, merged.ConvType, merged.SenderID)
	return "created", tk.ID, nil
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

func (s *Server) matchesGroupTrigger(prj *domain.Project, convID, text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	if botName := strings.TrimSpace(s.dingtalk.botName()); botName != "" {
		if strings.Contains(lower, "@"+strings.ToLower(botName)) {
			return true
		}
	}
	if prj == nil {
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
	if tk.HandlingMode == domain.HandlingModeHuman {
		if participantsChanged {
			tk.LastActivityAt = now
			tk.UpdatedAt = now
			if err := s.store.UpdateTicket(ctx, tk, ev); err != nil {
				return "", err
			}
		} else if err := s.store.AppendTicketEvent(ctx, ev); err != nil {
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
	srcChannel := strings.TrimSpace(msg.Channel)
	if srcChannel == "" {
		srcChannel = "dingtalk"
	}
	tk := &domain.Ticket{
		ID:               domain.NewID("tkt"),
		ProjectID:        prj.ID,
		Number:           num,
		Title:            title,
		Summary:          strings.TrimSpace(msg.Text),
		Status:           domain.TicketStatusInvestigating,
		HandlingMode:     domain.HandlingModeAI,
		Kind:             "normal",
		Priority:         "P3",
		Category:         "unknown",
		IssueKind:        domain.IssueKindNone,
		ReporterID:       msg.SenderID,
		ReporterName:     msg.SenderName,
		ConversationID:   msg.ConvPlatformID,
		SourceChannel:    srcChannel,
		ConversationType: string(msg.ConvType),
		RepoSnapshots:    s.snapshotProjectRepos(ctx, prj),
		LastActivityAt:   now,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	tk.AddParticipant(msg.SenderID, msg.SenderName)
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

func (s *Server) dispatchTicketOutboundToDingTalk(ctx context.Context, prj *domain.Project, tk *domain.Ticket, prevStatus domain.TicketStatus) {
	if s.dingtalk == nil || tk == nil || tk.ConversationID == "" || tk.Status == prevStatus {
		return
	}

	webBase := s.publicBaseURL()
	convType := channel.ConvType(tk.ConversationType)
	if convType == "" {
		convType = channel.ConvGroup
	}
	atIDs := ticketMentionIDs(tk, convType)
	switch tk.Status {
	case domain.TicketStatusAnswered:
		if wh := s.dingtalk.resolveWebhook(tk.ProjectID, tk.ConversationID); wh != "" {
			if err := s.dingtalk.botSender.SendConclusionCard(ctx, wh, tk, webBase); err == nil {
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
			md := appendPublicTicketLink(fmt.Sprintf("### %s 处理建议\n\n%s", tk.Number, tk.AIConclusion.UserAdvice), webBase, tk.ID)
			if _, err := s.sendToDingTalkConversation(ctx, prj, tk, tk.ConversationID, tk.Number+" 处理建议", md, atIDs, false, true, convType, tk.ReporterID); err != nil {
				s.logger.Warn("send dingtalk conclusion fallback failed", "ticket_id", tk.ID, "error", err)
			}
		}
	case domain.TicketStatusConfirmedIssue:
		advice := "已核实属于系统问题，已同步技术团队安排修复。"
		if tk.AIConclusion != nil && strings.TrimSpace(tk.AIConclusion.UserAdvice) != "" {
			advice += "\n\n临时处理建议：" + strings.TrimSpace(tk.AIConclusion.UserAdvice)
		}
		md := appendPublicTicketLink(fmt.Sprintf("### %s 问题已确认\n\n%s", tk.Number, advice), webBase, tk.ID)
		if _, err := s.sendToDingTalkConversation(ctx, prj, tk, tk.ConversationID, tk.Number+" 问题已确认", md, atIDs, false, true, convType, tk.ReporterID); err != nil {
			s.logger.Warn("send dingtalk confirmed_issue failed", "ticket_id", tk.ID, "error", err)
		}
	case domain.TicketStatusWaitingInfo:
		md := appendPublicTicketLink(
			fmt.Sprintf("### %s 需要补充信息\n\n请补充更多操作现象、报错信息或相关截图，以便继续为您排查。", tk.Number),
			webBase, tk.ID)
		if _, err := s.sendToDingTalkConversation(ctx, prj, tk, tk.ConversationID, tk.Number+" 需要补充信息", md, atIDs, false, true, convType, tk.ReporterID); err != nil {
			s.logger.Warn("send dingtalk waiting_info failed", "ticket_id", tk.ID, "error", err)
		}
	case domain.TicketStatusEscalated:
		// One-time transition notice before complete AI silence; OutboundGuard still inspects for technical leakage.
		md := appendPublicTicketLink(
			fmt.Sprintf("### %s 已转人工处理\n\n该问题已转交技术人员跟进处理。", tk.Number),
			webBase, tk.ID)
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
	s.dingtalk.setBotSelf(st.UserID, st.UserName)

	targets := make([]pollTarget, 0, len(targetByConv))
	for _, t := range targetByConv {
		targets = append(targets, t)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].convID < targets[j].convID })

	for _, target := range targets {
		lookbackN := 200
		lookbackAge := 120 * time.Minute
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
