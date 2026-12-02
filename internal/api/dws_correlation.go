package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"niuma/internal/agents/dwscorrelation"
	"niuma/internal/channel"
	"niuma/internal/conversation"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/store"
)

const (
	dwsTicketWindow            = 4 * time.Hour
	dwsAttachmentContextWindow = time.Hour
	dwsLeadWindow              = 10 * time.Minute
	dwsBatchSize               = 40
	dwsLinked                  = "linked"
)

type dwsInbound struct {
	channel.InboundMessage
	DwsTicketID string `json:"dws_ticket_id,omitempty"`
}

type dwsMessage struct {
	row domain.IMInbound
	msg channel.InboundMessage
}

type dwsTicket struct {
	ticket   *domain.Ticket
	match    conversation.Candidate
	activity time.Time
}

type dwsReview struct {
	item   dwsMessage
	review domain.DwsReview
	input  dwscorrelation.Message
	target string
}

func dwsTicketActive(t *domain.Ticket) bool {
	if t.HandlingMode != domain.HandlingModeAI {
		return false
	}
	switch t.Status {
	case domain.TicketStatusInvestigating, domain.TicketStatusWaitingInfo, domain.TicketStatusWaitingTechAssist:
		return true
	default:
		return false
	}
}

// CorrelateDwsMessages reads the persisted DWS inbox without blocking the CLI poller.
func (s *Server) CorrelateDwsMessages(ctx context.Context) error {
	targets, err := s.dwsPollTargets(ctx)
	if err != nil {
		return err
	}
	var result error
	for _, target := range targets {
		err := s.correlateDwsGroup(ctx, target, time.Now().UTC())
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		result = errors.Join(result, err)
		if ctx.Err() != nil {
			break
		}
	}
	return result
}

func (s *Server) correlateDwsGroup(ctx context.Context, target pollTarget, now time.Time) error {
	ref := channel.ConversationRef{ProjectID: target.projectID, Platform: domain.IMDingTalk, AccountID: target.accountID,
		Kind: channel.ConvGroup, ConversationID: target.convID}
	rows, err := s.store.ListDwsMessages(ctx, ref.Key(), now.Add(-dwsTicketWindow), dwsHistoryLimit)
	if err != nil {
		return err
	}
	var messages []dwsMessage
	needsReview := false
	for _, row := range rows {
		var msg channel.InboundMessage
		if json.Unmarshal(row.Payload, &msg) == nil && msg.ConversationRef() == ref && msg.PlatformMsgID != "" &&
			msg.SenderID != "" && !s.dingtalk.isSelfMessage(msg) && !msg.SentAt.After(now) {
			messages = append(messages, dwsMessage{row: row, msg: msg})
			needsReview = needsReview || row.State == "context" && row.DwsReviewKey != dwsLinked && !msg.MentionsBot
		}
	}
	if !needsReview {
		return nil
	}
	tickets, candidates, err := s.buildConversationCandidates(ctx, ref)
	if err != nil {
		return err
	}
	dwsTickets := make([]dwsTicket, 0, len(tickets))
	linked := make(map[string]bool)
	for i, tk := range tickets {
		c := candidates[i]
		activity := tk.CreatedAt
		if c.LastGroupActivityAt.After(activity) {
			activity = c.LastGroupActivityAt
		}
		if c.WaitingInfoAsked != nil && c.WaitingInfoAsked.After(activity) {
			activity = *c.WaitingInfoAsked
		}
		dwsTickets = append(dwsTickets, dwsTicket{ticket: tk, match: c, activity: activity})
		maps.Copy(linked, c.LinkedMsgIDs)
	}
	targetInputs := make(map[string]dwscorrelation.Target)
	var reviews []dwsReview
	for i := len(messages) - 1; i >= 0 && len(reviews) < dwsBatchSize; i-- {
		item := messages[i]
		msg := item.msg
		if item.row.State != "context" || item.row.DwsReviewKey == dwsLinked || msg.MentionsBot {
			continue
		}
		review := dwsReview{item: item, review: domain.DwsReview{ID: item.row.ID, PreviousKey: item.row.DwsReviewKey}}
		if linked[msg.PlatformMsgID] {
			review.review.Key = dwsLinked
			reviews = append(reviews, review)
			continue
		}
		exact, options := dwsTargets(msg, now, target.projectKey, dwsTickets)
		if exact != "" {
			review.target = exact
			reviews = append(reviews, review)
			continue
		}
		if len(options) == 0 {
			continue
		}

		input := dwsMessageInput(msg, messages)
		if input.Text == "" && len(input.Files) == 0 {
			continue
		}
		for _, opt := range options {
			input.CandidateIDs = append(input.CandidateIDs, opt.ID)
		}
		slices.Sort(input.CandidateIDs)
		key := input
		if len(input.Files) == 0 && len([]rune(input.Text)) > 8 {
			key.NearbyText = nil
		}
		keyInput, err := json.Marshal(key)
		if err != nil {
			return err
		}
		hash := sha256.Sum256(keyInput)
		review.review.Key = hex.EncodeToString(hash[:])
		if review.review.Key == item.row.DwsReviewKey {
			continue
		}
		review.input = input
		reviews = append(reviews, review)
		for _, opt := range options {
			targetInputs[opt.ID] = opt
		}
	}
	if len(reviews) == 0 {
		return nil
	}

	var result error
	if len(targetInputs) != 0 {
		result = s.matchDwsReviews(ctx, ref.ProjectID, reviews, targetInputs)
	}
	// Keep rule-based matches and existing links even when the model is unavailable.
	writeErr := s.applyDwsReviews(ctx, reviews, result == nil)
	if errors.Is(result, errDwsModelUnavailable) {
		return writeErr
	}
	return errors.Join(result, writeErr)
}

func dwsTargets(msg channel.InboundMessage, now time.Time, projectKey string, tickets []dwsTicket) (string, []dwscorrelation.Target) {
	numbers := make(map[string]bool)
	for _, number := range conversation.MentionedTicketNumbers(msg.Text) {
		if strings.EqualFold(number[:strings.LastIndexByte(number, '-')], projectKey) {
			numbers[number] = true
		}
	}
	var exact []dwsTicket
	for _, candidate := range tickets {
		if msg.ReplyToMsgID != "" && candidate.match.LinkedMsgIDs[msg.ReplyToMsgID] {
			exact = append(exact, candidate)
		}
	}
	if len(exact) == 0 && len(numbers) == 1 {
		for _, candidate := range tickets {
			if numbers[strings.ToUpper(candidate.ticket.Number)] {
				exact = append(exact, candidate)
			}
		}
	}
	if len(exact) > 0 || len(numbers) > 0 {
		if len(exact) == 1 && dwsTicketActive(exact[0].ticket) {
			return exact[0].ticket.ID, nil
		}
		return "", nil
	}

	var options []dwscorrelation.Target
	for _, candidate := range tickets {
		tk := candidate.ticket
		if !dwsTicketActive(tk) || candidate.activity.Before(now.Add(-dwsTicketWindow)) ||
			msg.SentAt.Before(tk.CreatedAt.Add(-dwsLeadWindow)) {
			continue
		}
		options = append(options, dwscorrelation.Target{
			ID: tk.ID, Number: tk.Number, Summary: dwsPromptText(tk.Title+"\n"+tk.Summary, 350),
			LastResponse: dwsPromptText(strings.Join(candidate.match.WaitingInfoQuestions, "\n"), 220),
			Participants: slices.Sorted(maps.Keys(candidate.match.ParticipantIDs)),
		})
	}
	return "", options
}

var dwsSensitiveText = regexp.MustCompile(`(?i)(?:https?://[^\s<>"，。]+|(?:postgres(?:ql)?|mysql|redis)://[^\s<>"，。]+|[[:alnum:]._%+\-]+@[[:alnum:].\-]+\.[a-z]{2,}|\b1[3-9][0-9]{9}\b|\bbearer[ \t]+[\w.+/=-]+|["']?(?:api[_ -]?key|password|passwd|secret|token|session[_ -]?webhook|authorization|密码|密钥|令牌)["']?\s*[:=：]\s*(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,，;；]+))`)

func dwsPromptText(text string, limit int) string {
	text = dwsSensitiveText.ReplaceAllString(strings.TrimSpace(text), "[已隐藏]")
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

func dwsMessageInput(msg channel.InboundMessage, messages []dwsMessage) dwscorrelation.Message {
	input := dwscorrelation.Message{ID: msg.PlatformMsgID, Sender: msg.SenderID, ReplyTo: msg.ReplyToMsgID, Text: dwsPromptText(msg.Text, 500)}
	for _, file := range msg.Attachments[:min(4, len(msg.Attachments))] {
		input.Files = append(input.Files, dwsPromptText(strings.TrimSpace(file.Kind+" "+file.FileName), 120))
	}
	if len(input.Files) == 0 && msg.Kind != "" && msg.Kind != "text" {
		input.Files = []string{dwsPromptText(msg.Kind, 40)}
	}
	window := dwsLeadWindow
	if len(input.Files) > 0 && input.Text == "" {
		window = dwsAttachmentContextWindow
	}
	for _, nearby := range messages {
		other := nearby.msg
		if other.SenderID != msg.SenderID || other.PlatformMsgID == msg.PlatformMsgID ||
			other.SentAt.Before(msg.SentAt.Add(-window)) || other.SentAt.After(msg.SentAt.Add(window)) {
			continue
		}
		if text := dwsPromptText(other.Text, 220); text != "" {
			input.NearbyText = append(input.NearbyText, text)
			if len(input.NearbyText) == 3 {
				break
			}
		}
	}
	return input
}

func (s *Server) matchDwsReviews(ctx context.Context, projectID string, reviews []dwsReview, targets map[string]dwscorrelation.Target) error {
	prj, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	s.cfgMu.RLock()
	cfg := s.cfg.LLM
	s.cfgMu.RUnlock()
	cfg.ProjectFallbackProfiles = prj.AgentConfig.Models.RoleFallbackProfiles
	resolved, err := llm.ResolveModel(domain.AgentRoleDwsCorrelation, prj.AgentConfig.Models, cfg)
	if err != nil || !llm.HasChatModel(cfg, resolved.Profile, string(domain.AgentRoleDwsCorrelation), "") {
		return errDwsModelUnavailable
	}
	var inputs []dwscorrelation.Message
	for _, review := range reviews {
		if review.input.ID != "" {
			inputs = append(inputs, review.input)
		}
	}
	targetInputs := make([]dwscorrelation.Target, 0, len(targets))
	for _, id := range slices.Sorted(maps.Keys(targets)) {
		targetInputs = append(targetInputs, targets[id])
	}
	ctx, finish := s.trackRuntimeWork(ctx, projectID, "", domain.AgentRoleDwsCorrelation, resolved.ProfileName, "dws.correlation")
	matches, err := dwscorrelation.MatchMessages(ctx, s.llmGateway(cfg), resolved.ProfileName, targetInputs, inputs)
	finish(err)
	if err != nil {
		return err
	}
	applyDwsMatches(reviews, matches, targets)
	return nil
}

var errDwsModelUnavailable = errors.New("DWS correlation model unavailable")

func applyDwsMatches(reviews []dwsReview, matches []dwscorrelation.Match, targets map[string]dwscorrelation.Target) {
	byMessage := make(map[string]dwscorrelation.Match)
	counts := make(map[string]int)
	for _, match := range matches {
		counts[match.MessageID]++
		byMessage[match.MessageID] = match
	}
	for i := range reviews {
		review := &reviews[i]
		input := review.input
		match := byMessage[input.ID]
		if counts[input.ID] != 1 || match.Confidence != "high" || strings.TrimSpace(match.Evidence) == "" ||
			!slices.Contains(input.CandidateIDs, match.TargetID) {
			continue
		}
		target := targets[match.TargetID]
		if input.Text == "" && len(input.NearbyText) == 0 &&
			(len(input.CandidateIDs) != 1 || !slices.Contains(target.Participants, input.Sender)) {
			continue
		}
		review.target = match.TargetID
	}
}

func (s *Server) applyDwsReviews(ctx context.Context, reviews []dwsReview, modelOK bool) error {
	var updates []domain.DwsReview
	for _, item := range reviews {
		update := item.review
		if item.target != "" {
			msg := item.item.msg
			owned, err := s.store.ClaimIMGroup(ctx, msg.ProjectID, imClaimConversation(msg), msg.PlatformMsgID, msg.AccountID)
			if err != nil {
				return err
			}
			update.Key = dwsLinked
			if owned {
				update.Payload, err = json.Marshal(dwsInbound{InboundMessage: msg, DwsTicketID: item.target})
				if err != nil {
					return err
				}
			}
		} else if !modelOK && item.input.ID != "" {
			continue
		}
		updates = append(updates, update)
	}
	if len(updates) == 0 {
		return nil
	}
	return s.store.ApplyDwsReviews(ctx, updates)
}

func (s *Server) processDwsFollowup(ctx context.Context, in dwsInbound) error {
	msg := in.InboundMessage
	ref := msg.ConversationRef()
	if ref.Kind != channel.ConvGroup || ref.Platform != domain.IMDingTalk || msg.Source != channel.SourcePull {
		return errIMRouteUnavailable
	}
	account, err := s.imAccount(ctx, ref.ProjectID, ref.AccountID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil || !imAccountAllows(account, msg) || !account.PullContext || !slices.Contains(account.DwsGroupIDs, ref.ConversationID) {
		return err
	}
	_, candidates, err := s.buildConversationCandidates(ctx, ref)
	if err != nil {
		return err
	}
	linked := make(map[string]bool)
	for _, candidate := range candidates {
		maps.Copy(linked, candidate.LinkedMsgIDs)
	}
	if linked[msg.PlatformMsgID] {
		return nil
	}
	_, err = s.attachIMMessageToTicket(ctx, in.DwsTicketID, msg, true)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}
