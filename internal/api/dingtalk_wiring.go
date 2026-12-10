package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/channel"
	"niuma/internal/channel/dingtalk"
	"niuma/internal/domain"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

type projectStreamRunner struct {
	appKey    string
	appSecret string
	baseURL   string
	cancel    context.CancelFunc
	done      chan struct{}
	client    *dingtalk.StreamClient
}

type dingtalkHub struct {
	configureMu      sync.Mutex
	mu               sync.Mutex
	sessions         map[channel.ConversationRef]dingtalkWebhook
	selfFingerprints map[string]time.Time
	botUserID        string
	botSender        *dingtalk.BotSender
	guard            *channel.OutboundGuard
	dwsLogin         *dingtalk.DwsDeviceLoginManager
	dwsBinary        string
	dwsAuthErr       string
	dwsPollMu        sync.Mutex
	dwsLastPoll      time.Time
	projectOpenAPI   map[string]*dingtalk.OpenAPIClient
	projectStreams   map[string]*projectStreamRunner
	streamCtx        context.Context
	debug            *dingtalk.DebugLog
}

type dingtalkWebhook struct {
	url     string
	expires time.Time
}

func newDingTalkHub() *dingtalkHub {
	h := &dingtalkHub{
		sessions:         make(map[channel.ConversationRef]dingtalkWebhook),
		selfFingerprints: make(map[string]time.Time),
		botSender:        dingtalk.NewBotSender(),
		guard:            channel.NewOutboundGuard(),
		dwsLogin:         dingtalk.NewDwsDeviceLoginManager(),
		dwsBinary:        "dws",
		projectOpenAPI:   make(map[string]*dingtalk.OpenAPIClient),
		projectStreams:   make(map[string]*projectStreamRunner),
		debug:            dingtalk.NewDebugLog(200),
	}
	return h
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
	client := dingtalk.NewDwsClient(s.effectiveDwsConfigDir())
	client.Binary = s.dingtalk.dwsBinaryName()
	return client
}

func (h *dingtalkHub) rememberWebhook(ref channel.ConversationRef, url string, expires time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions[ref] = dingtalkWebhook{url: url, expires: expires}
}

func (h *dingtalkHub) setDwsUserID(userID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.TrimSpace(userID) != "" {
		h.botUserID = strings.TrimSpace(userID)
	}
}

func (h *dingtalkHub) recordSelfOutbound(ref channel.ConversationRef, text string) {
	norm := normalizeFingerprint(text)
	if norm == "" {
		return
	}
	now := time.Now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	for key, expires := range h.selfFingerprints {
		if now.After(expires) {
			delete(h.selfFingerprints, key)
		}
	}
	h.selfFingerprints[ref.Key()+"::"+norm] = now.Add(10 * time.Minute)
}

func (h *dingtalkHub) isSelfMessage(msg channel.InboundMessage) bool {
	if msg.IsBot {
		return true
	}
	// Filter dws echoes only. Callback senders have already been classified by the platform.
	if msg.Source != channel.SourcePull || msg.Channel != domain.IMDingTalk {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.botUserID != "" && msg.SenderID == h.botUserID {
		return true
	}
	if norm := normalizeFingerprint(msg.Text); norm != "" {
		if exp, ok := h.selfFingerprints[msg.ConversationRef().Key()+"::"+norm]; ok && time.Now().UTC().Before(exp) {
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

func (s *Server) sendToDingTalkConversation(ctx context.Context, tk *domain.Ticket, ref channel.ConversationRef, title, content string, mentions []string, manual, markdown bool) (string, error) {
	if err := s.dingtalk.guard.Check(tk, content, manual); err != nil {
		return "", err
	}
	s.dingtalk.mu.Lock()
	client := s.dingtalk.projectOpenAPI[ref.AccountID]
	webhook := s.dingtalk.sessions[ref]
	s.dingtalk.mu.Unlock()

	if ref.Kind == channel.ConvDirect {
		mentions = nil
	}
	if webhook.expires.After(time.Now().UTC().Add(30 * time.Second)) {
		var err error
		if markdown {
			err = s.dingtalk.botSender.SendMarkdown(ctx, webhook.url, tk, title, content, mentions, manual)
		} else {
			sender := dingtalk.NewWebhookSender(s.dingtalk.botSender, func(string) string { return webhook.url })
			_, err = sender.SendText(ctx, ref.ConversationID, content, mentions)
		}
		if err == nil {
			s.dingtalk.recordSelfOutbound(ref, content)
			return "", nil
		}
		if !errors.Is(err, dingtalk.ErrWebhookRejected) {
			return "", err
		}
	}
	if client == nil || !client.Configured() {
		return "", errIMRouteUnavailable
	}
	var receipt string
	var err error
	switch {
	case ref.Kind == channel.ConvDirect && markdown:
		receipt, err = client.SendDirectMarkdown(ctx, ref.PeerID, title, content)
	case ref.Kind == channel.ConvDirect:
		receipt, err = client.SendDirectText(ctx, ref.PeerID, content)
	case markdown:
		receipt, err = client.SendGroupMarkdown(ctx, ref.ConversationID, title, content, mentions)
	default:
		receipt, err = client.SendGroupText(ctx, ref.ConversationID, content, mentions)
	}
	if err == nil {
		s.dingtalk.recordSelfOutbound(ref, content)
	}
	return receipt, err
}

func (s *Server) attachIMMessageToTicket(ctx context.Context, ticketID string, msg channel.InboundMessage, dws bool) (string, error) {
	tk, err := s.store.GetTicket(ctx, ticketID)
	if err != nil {
		return "", err
	}
	if !msg.ConversationRef().MatchesTicket(tk) || tk.Status == domain.TicketStatusClosed || dws && !dwsTicketActive(tk) {
		return "", nil
	}
	now := time.Now().UTC()
	tk.AddParticipant(msg.SenderID, msg.SenderName)
	material := map[string]any{
		"platform_msg_id": msg.PlatformMsgID,
		"sender_id":       msg.SenderID,
		"sender_name":     msg.SenderName,
		"text":            msg.Text,
	}
	if msg.ConvType == channel.ConvGroup && msg.ConversationTitle != "" {
		material["conversation_title"] = msg.ConversationTitle
	}
	if dws && len(msg.Attachments) > 0 {
		var files []string
		for _, attachment := range msg.Attachments {
			files = append(files, strings.TrimSpace(attachment.Kind+" "+attachment.FileName))
		}
		material["attachment_names"] = files
	}
	ev := newTicketEvent(tk.ID, "im_message", "im:"+msg.SenderID, material)
	ev.SourceKey = msg.TicketSourceKey()
	if tk.HandlingMode == domain.HandlingModeHuman {
		tk.LastActivityAt, tk.UpdatedAt = now, now
		if err := s.store.UpdateTicket(ctx, tk, ev); err != nil && !errors.Is(err, store.ErrDuplicate) {
			return "", err
		}
		return tk.ID, nil
	}
	keepAssist := tk.Status == domain.TicketStatusWaitingTechAssist
	if !keepAssist && tk.Status == domain.TicketStatusWaitingInfo {
		material["prev_status"] = string(tk.Status)
		if err := ticket.Transition(tk, domain.TicketStatusInvestigating, now); err != nil {
			return "", err
		}
		ev = newTicketEvent(tk.ID, "im_message", "im:"+msg.SenderID, material)
		ev.SourceKey = msg.TicketSourceKey()
	} else if !keepAssist {
		tk.LastActivityAt = now
		tk.UpdatedAt = now
	} else {
		tk.UpdatedAt = now
	}
	if msg.Channel == domain.IMDingTalk {
		s.downloadDingTalkAttachmentsForTicket(ctx, nil, tk.ID, false, msg)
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
		s.publishFlow(tk.ProjectID, imFlowNode(msg.AccountID, msg.Channel), tk.ID)
	}
	return tk.ID, nil
}

func (s *Server) downloadDingTalkAttachmentsForTicket(ctx context.Context, _ *domain.Project, ticketID string, initial bool, msgs ...channel.InboundMessage) {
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
	recordDownload := func(msg channel.InboundMessage, att channel.InboundAttachment, name string) {
		s.logger.Info("downloaded dingtalk attachment", "ticket_id", ticketID, "file", name)
		recordTicketMessageAttachmentFile(dataDir, ticketID, msg.PlatformMsgID, name)
		if initial && msg.SenderID == msgs[0].SenderID && att.Kind == "picture" {
			if err := saveTicketSymptomImage(dataDir, ticketID, name); err != nil {
				s.logger.Warn("save ticket symptom image failed", "ticket_id", ticketID, "error", err)
			}
		}
	}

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
					recordDownload(msg, att, name)
				}
				continue
			}
			if att.DownloadCode != "" {
				key := "dl:" + att.DownloadCode
				if seen[key] {
					continue
				}
				seen[key] = true
				s.dingtalk.mu.Lock()
				openAPI := s.dingtalk.projectOpenAPI[msg.AccountID]
				s.dingtalk.mu.Unlock()
				if openAPI == nil || !openAPI.Configured() {
					continue
				}
				if name, err := openAPI.DownloadRobotMessageFile(ctx, att.DownloadCode, destDir, att.FileName); err != nil {
					s.logger.Warn("download dingtalk openapi attachment failed", "ticket_id", ticketID, "msg_id", msg.PlatformMsgID, "error", err)
				} else if name != "" {
					recordDownload(msg, att, name)
				}
			}
		}
	}
}

func msgFilesManifestPath(dataDir, ticketID string) string {
	return filepath.Join(dataDir, "attachments", ticketID, ".msg_files.json")
}

func loadMsgFilesManifest(path string) map[string][]string {
	out := map[string][]string{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func saveMsgFilesManifest(path string, m map[string][]string) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, raw, 0o600)
}

func recordTicketMessageAttachmentFile(dataDir, ticketID, platformMsgID, fileName string) {
	if !validSinglePathName(ticketID) || strings.TrimSpace(platformMsgID) == "" || strings.TrimSpace(fileName) == "" {
		return
	}
	path := msgFilesManifestPath(dataDir, ticketID)
	manifest := loadMsgFilesManifest(path)
	if !slices.Contains(manifest[platformMsgID], fileName) {
		manifest[platformMsgID] = append(manifest[platformMsgID], fileName)
		saveMsgFilesManifest(path, manifest)
	}
}

func reassignTicketAttachments(dataDir, fromTicketID, toTicketID string, platformMsgIDs []string) {
	if strings.TrimSpace(dataDir) == "" || !validSinglePathName(fromTicketID) || len(platformMsgIDs) == 0 {
		return
	}
	if toTicketID != "" && !validSinglePathName(toTicketID) {
		return
	}
	fromManifestPath := msgFilesManifestPath(dataDir, fromTicketID)
	fromManifest := loadMsgFilesManifest(fromManifestPath)
	if len(fromManifest) == 0 {
		return
	}
	fromDir := filepath.Join(dataDir, "attachments", fromTicketID, "tech_assist")
	var destDir string
	var toManifestPath string
	var toManifest map[string][]string
	if toTicketID != "" {
		destDir = filepath.Join(dataDir, "attachments", toTicketID, "tech_assist")
		toManifestPath = msgFilesManifestPath(dataDir, toTicketID)
		toManifest = loadMsgFilesManifest(toManifestPath)
	} else {
		destDir = filepath.Join(dataDir, "attachments", fromTicketID, ".retracted")
	}

	changed := false
	for _, msgID := range platformMsgIDs {
		names := fromManifest[msgID]
		if len(names) == 0 {
			continue
		}
		delete(fromManifest, msgID)
		changed = true
		_ = os.MkdirAll(destDir, 0o755)
		for _, name := range names {
			if !validSinglePathName(name) {
				continue
			}
			src := filepath.Join(fromDir, name)
			if _, err := os.Stat(src); err != nil {
				continue
			}
			dstName := name
			dst := filepath.Join(destDir, dstName)
			if _, err := os.Stat(dst); err == nil {
				dstName = msgID + "_" + name
				dst = filepath.Join(destDir, dstName)
			}
			if err := os.Rename(src, dst); err == nil && toTicketID != "" {
				if !slices.Contains(toManifest[msgID], dstName) {
					toManifest[msgID] = append(toManifest[msgID], dstName)
				}
			}
		}
	}
	if changed {
		saveMsgFilesManifest(fromManifestPath, fromManifest)
		if toTicketID != "" {
			saveMsgFilesManifest(toManifestPath, toManifest)
		}
	}
}

func (s *Server) reassignTicketAttachmentsAndSession(ctx context.Context, fromTicketID, toTicketID string, platformMsgIDs []string, rolledBack bool) {
	s.cfgMu.RLock()
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	reassignTicketAttachments(dataDir, fromTicketID, toTicketID, platformMsgIDs)
	if !rolledBack || !validSinglePathName(fromTicketID) {
		return
	}
	sessionPath := filepath.Join(dataDir, "agent_sessions", fromTicketID+".json")
	backupPath := sessionPath + ".pre_supplement"
	backup, err := loadTicketAgentSession(backupPath)
	if err != nil || len(backup.Messages) == 0 {
		return
	}
	if events, evErr := s.store.ListTicketEvents(ctx, fromTicketID); evErr == nil && len(events) > 0 {
		backup.LastEventID = events[len(events)-1].ID
	}
	if err := saveTicketAgentSession(sessionPath, backup); err == nil {
		_ = os.Remove(backupPath)
	}
}

const dwsHistoryLimit = 200

type pollTarget struct {
	accountID  string
	convID     string
	projectID  string
	projectKey string
}

// PollDingTalkGroups runs a single paced round for all projects.
func (s *Server) PollDingTalkGroups(ctx context.Context) error {
	hub := s.dingtalk
	if hub == nil || !hub.dwsPollMu.TryLock() {
		return nil
	}
	defer hub.dwsPollMu.Unlock()
	s.cfgMu.RLock()
	interval := time.Duration(s.cfg.Channel.DwsPollSeconds()) * time.Second
	s.cfgMu.RUnlock()
	if time.Since(hub.dwsLastPoll) < interval {
		return nil
	}
	defer func() { hub.dwsLastPoll = time.Now().UTC() }()

	targets, err := s.dwsPollTargets(ctx)
	if err != nil || len(targets) == 0 {
		return err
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

	for i, target := range targets {
		if i > 0 {
			timer := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		msgs, err := client.ListGroupMessages(ctx, target.convID, dwsHistoryLimit)
		if errors.Is(err, dingtalk.ErrDwsRateLimited) {
			return err
		}
		if err != nil {
			s.logger.Warn("dws list group messages failed", "project_id", target.projectID, "conv", target.convID)
			continue
		}
		sort.SliceStable(msgs, func(i, j int) bool {
			return msgs[i].SentAt.Before(msgs[j].SentAt)
		})

		for _, msg := range msgs {
			msg.ProjectID, msg.AccountID, msg.Channel = target.projectID, target.accountID, "dingtalk"
			if msg.PlatformMsgID == "" || s.dingtalk.isSelfMessage(msg) {
				continue
			}
			payload, err := json.Marshal(msg)
			if err != nil {
				return err
			}
			if err := s.store.AcceptIMInbound(ctx, domain.IMInbound{ID: domain.NewID("imi"), DedupeKey: msg.DedupeKey(),
				SessionKey: msg.ConversationRef().Key(), Payload: payload, State: "context", NextAt: msg.SentAt}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Server) dwsPollTargets(ctx context.Context) ([]pollTarget, error) {
	accounts, err := s.store.ListIMAccounts(ctx, "")
	if err != nil {
		return nil, err
	}
	byProject := make(map[string][]domain.IMAccount)
	for _, a := range accounts {
		if a.Enabled && a.Platform == domain.IMDingTalk && a.PullContext && len(a.DwsGroupIDs) > 0 {
			byProject[a.ProjectID] = append(byProject[a.ProjectID], a)
		}
	}
	if len(byProject) == 0 {
		return nil, nil
	}
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	targets := make([]pollTarget, 0, len(accounts))
	seen := make(map[string]bool)
	for _, prj := range projects {
		for _, a := range byProject[prj.ID] {
			for _, convID := range a.DwsGroupIDs {
				if seen[convID] {
					continue
				}
				seen[convID] = true
				targets = append(targets, pollTarget{accountID: a.ID, convID: convID, projectID: prj.ID, projectKey: prj.Key})
			}
		}
	}
	return targets, nil
}

func (s *Server) handleTicketRelayReply(w http.ResponseWriter, r *http.Request) {
	tk, err := s.store.GetTicket(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "ticket not found")
		return
	}
	var body struct {
		Content         string `json:"content"`
		ClientRequestID string `json:"client_request_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil || strings.TrimSpace(body.Content) == "" {
		writeErr(w, http.StatusBadRequest, "请填写代发回复内容")
		return
	}
	if tk.SourceAccountID == "" || tk.ConversationID == "" {
		writeErr(w, http.StatusBadRequest, "该工单未关联独立 IM 账号")
		return
	}
	s.queueIMRelay(w, r, tk, strings.TrimSpace(body.Content), body.ClientRequestID)
}

func waitingInfoQuestions(event *domain.TicketEvent) []string {
	if event == nil {
		return nil
	}
	var payload struct {
		Questions []string `json:"questions"`
	}
	if json.Unmarshal(event.Payload, &payload) != nil {
		return nil
	}
	var questions []string
	for _, question := range payload.Questions {
		if text := strings.TrimSpace(question); text != "" {
			questions = append(questions, text)
		}
	}
	return questions
}
