package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"niuma/internal/config"
	"niuma/internal/domain"
)

// ErrStreamIdleTimeout is returned when an LLM request produces no bytes within the idle deadline.
var ErrStreamIdleTimeout = errors.New("llm stream idle timeout")

type Message struct {
	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	Thinking   *Thinking  `json:"thinking,omitempty"`
}

type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolDefinition struct {
	Type        string                 `json:"type"`
	Function    ToolDefinitionFunction `json:"function"`
	FallbackFor config.InputModality   `json:"-"`
}

type ToolDefinitionFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type ChatRequest struct {
	Scenario        string
	ProfileName     string
	Messages        []Message
	Tools           []ToolDefinition
	Temperature     *float64
	DisableThinking bool // Applied when the provider supports a per-request switch.
}

type ChatResponse struct {
	Message        Message
	FinishReason   string // stop | tool_calls | length | content_filter
	TokensIn       int
	CachedTokensIn int
	TokensOut      int
	Model          string
}

// Redactor is a pre-reserved hook for future PII/secret redaction before outbound LLM calls (D26).
type Redactor interface {
	RedactRequest(req *ChatRequest)
}

type NoopRedactor struct{}

func (NoopRedactor) RedactRequest(*ChatRequest) {}

type Provider interface {
	Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error)
}

type ResolvedModel struct {
	ProfileName string              `json:"profile_name"`
	Source      string              `json:"source"` // project_role | project_default | system_role | system_default
	Profile     config.ModelProfile `json:"profile"`
}

type CapabilityMode string

const (
	CapabilityModeProfile     CapabilityMode = "profile"
	CapabilityModeFallbackLLM CapabilityMode = "fallback_llm"
	CapabilityModeBuiltin     CapabilityMode = "builtin"
	CapabilityModeDisabled    CapabilityMode = "disabled"
)

type ResolvedCapability struct {
	Kind        config.ModelKind    `json:"kind"`
	Mode        CapabilityMode      `json:"mode"`
	ProfileName string              `json:"profile_name,omitempty"`
	Source      string              `json:"source,omitempty"`
	Profile     config.ModelProfile `json:"profile,omitempty"`
}

// ResolveModel resolves the effective LLM profile with 4-tier inheritance:
// Project Role > Project Default > System Role Default > System Global Default.
// Knowledge migration uses its project or system role slot, then follows the curator.
func ResolveModel(role domain.AgentRole, proj domain.ProjectModelConfig, sys config.LLMConfig) (ResolvedModel, error) {
	pick := func(name, source string) (ResolvedModel, bool, error) {
		if name == "" {
			return ResolvedModel{}, false, nil
		}
		prof, ok := sys.ModelProfiles[name]
		if !ok {
			return ResolvedModel{}, false, fmt.Errorf("unknown model profile %q (from %s)", name, source)
		}
		if prof.EffectiveKind() != config.ModelKindLLM {
			return ResolvedModel{}, false, fmt.Errorf("model profile %q has kind %s, expected llm (from %s)", name, prof.EffectiveKind(), source)
		}
		return ResolvedModel{ProfileName: name, Source: source, Profile: prof}, true, nil
	}

	var projRole string
	switch role {
	case domain.AgentRoleDispatcher:
		projRole = proj.Dispatcher
	case domain.AgentRoleDwsCorrelation:
		projRole = proj.DwsCorrelation
	case domain.AgentRoleTicket:
		projRole = proj.Ticket
	case domain.AgentRoleCurator:
		projRole = proj.Curator
	case domain.AgentRoleMemoryReflect:
		projRole = proj.MemoryReflect
	case domain.AgentRoleKBMigrator:
		projRole = proj.KBMigrator
	}
	if res, ok, err := pick(projRole, "project_role"); ok || err != nil {
		return res, err
	}
	if role == domain.AgentRoleKBMigrator {
		if res, ok, err := pick(sys.RoleDefaultProfiles[string(role)], "system_role"); ok || err != nil {
			return res, err
		}
		return ResolveModel(domain.AgentRoleCurator, proj, sys)
	}
	if res, ok, err := pick(proj.Default, "project_default"); ok || err != nil {
		return res, err
	}
	if res, ok, err := pick(sys.RoleDefaultProfiles[string(role)], "system_role"); ok || err != nil {
		return res, err
	}
	if res, ok, err := pick(sys.DefaultModelProfile, "system_default"); ok || err != nil {
		return res, err
	}
	return ResolvedModel{}, fmt.Errorf("no default model profile configured for role %s", role)
}

// ResolveCapability resolves multimodal/retrieval capabilities with explicit defaults:
// - vision: project -> system -> fallback to main LLM (assumed multimodal)
// - ocr: project -> system -> builtin offline OCR
// - asr / embedding / rerank: project (if applicable) -> system -> disabled
func ResolveCapability(kind config.ModelKind, proj domain.ProjectModelConfig, sys config.LLMConfig) (ResolvedCapability, error) {
	pick := func(name, source string) (ResolvedCapability, bool, error) {
		if name == "" {
			return ResolvedCapability{}, false, nil
		}
		prof, ok := sys.ModelProfiles[name]
		if !ok {
			return ResolvedCapability{}, false, fmt.Errorf("unknown %s profile %q (from %s)", kind, name, source)
		}
		return ResolvedCapability{
			Kind:        kind,
			Mode:        CapabilityModeProfile,
			ProfileName: name,
			Source:      source,
			Profile:     prof,
		}, true, nil
	}

	var projName string
	switch kind {
	case config.ModelKindVision:
		projName = proj.Vision
	case config.ModelKindOCR:
		projName = proj.OCR
	case config.ModelKindASR:
		projName = proj.ASR
	case config.ModelKindRerank:
		projName = proj.Rerank
	}
	if res, ok, err := pick(projName, "project_role"); ok || err != nil {
		return res, err
	}
	if res, ok, err := pick(sys.RoleDefaultProfiles[string(kind)], "system_role"); ok || err != nil {
		return res, err
	}

	switch kind {
	case config.ModelKindVision:
		llmRes, err := ResolveModel(domain.AgentRoleTicket, proj, sys)
		if err != nil {
			return ResolvedCapability{Kind: kind, Mode: CapabilityModeDisabled}, nil
		}
		if !llmRes.Profile.VisionCapable() {
			return ResolvedCapability{Kind: kind, Mode: CapabilityModeDisabled}, nil
		}
		return ResolvedCapability{
			Kind:        kind,
			Mode:        CapabilityModeFallbackLLM,
			ProfileName: llmRes.ProfileName,
			Source:      llmRes.Source,
			Profile:     llmRes.Profile,
		}, nil
	case config.ModelKindOCR:
		return ResolvedCapability{Kind: kind, Mode: CapabilityModeBuiltin}, nil
	default:
		return ResolvedCapability{Kind: kind, Mode: CapabilityModeDisabled}, nil
	}
}

// OpenAICompatGateway calls OpenAI-compatible endpoints (DashScope/Qwen, DeepSeek, Kimi, GLM).
type OpenAICompatGateway struct {
	cfg           config.LLMConfig
	http          *http.Client
	streamHTTP    *http.Client
	idleTimeout   time.Duration
	retryAttempts int
	redactor      Redactor
	usage         UsageRecorder
	loadMedia     func(config.ModelProfile) []MediaInput
	diagnostics   func() func(ChatDetail)
	simulatePi    bool
}

// defaultRetryAttempts is the number of tries per chat call when no explicit retry cap is set.
const defaultRetryAttempts = 3

func NewGateway(cfg config.LLMConfig, redactor Redactor) *OpenAICompatGateway {
	if redactor == nil {
		redactor = NoopRedactor{}
	}
	return &OpenAICompatGateway{
		cfg:           cfg,
		http:          &http.Client{Timeout: 120 * time.Second},
		streamHTTP:    &http.Client{},
		idleTimeout:   120 * time.Second,
		retryAttempts: defaultRetryAttempts,
		redactor:      redactor,
	}
}

// SetHTTPTimeout replaces the per-request HTTP / stream idle deadline. Zero keeps the 120s default.
func (g *OpenAICompatGateway) SetHTTPTimeout(d time.Duration) {
	if d > 0 {
		g.http.Timeout = d
		g.idleTimeout = d
	}
}

// SetRetryAttempts caps tries per chat call. Values below 1 keep the built-in default of 3.
func (g *OpenAICompatGateway) SetRetryAttempts(n int) {
	if n >= 1 {
		g.retryAttempts = min(n, 10)
	}
}

// SetUsageRecorder attaches metering. A nil recorder disables it.
func (g *OpenAICompatGateway) SetUsageRecorder(rec UsageRecorder) {
	g.usage = rec
}

func (g *OpenAICompatGateway) SetChatDiagnostics(recorder func() func(ChatDetail)) {
	g.diagnostics = recorder
}

func (g *OpenAICompatGateway) SetSimulatePi(enabled bool) {
	g.simulatePi = enabled
}

// SetMediaLoader enables native attachment inputs for agent turns with tools.
func (g *OpenAICompatGateway) SetMediaLoader(load func(config.ModelProfile) []MediaInput) {
	g.loadMedia = load
}

type modelRunKey struct{}

// WithModelRun scopes the selected fallback to a single sequence of chat calls.
func WithModelRun(ctx context.Context) context.Context {
	if _, ok := ctx.Value(modelRunKey{}).(*modelRun); ok {
		return ctx
	}
	return context.WithValue(ctx, modelRunKey{}, &modelRun{selected: make(map[modelRoute]int)})
}

type modelRun struct {
	mu       sync.Mutex
	selected map[modelRoute]int
}

type modelRoute struct {
	gateway  *OpenAICompatGateway
	profile  string
	role     string
	scenario string
}

func (g *OpenAICompatGateway) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	g.redactor.RedactRequest(&req)
	prof, ok := g.cfg.ModelProfiles[req.ProfileName]
	if !ok {
		return nil, fmt.Errorf("model profile %q not found", req.ProfileName)
	}

	attr, _ := callAttrFrom(ctx)
	route := modelRoute{gateway: g, profile: req.ProfileName, role: attr.Role, scenario: req.Scenario}
	candidates := g.candidates(prof, route.role, route.scenario)
	run, _ := ctx.Value(modelRunKey{}).(*modelRun)
	start := 0
	if run != nil {
		run.mu.Lock()
		defer run.mu.Unlock()
		start = run.selected[route]
	}

	var lastErr error
	callID := ""
	if g.diagnostics != nil {
		callID = domain.NewID("lchat")
	}
	for offset, cand := range candidates[start:] {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		prov, ok := g.cfg.Providers[cand.Provider]
		if !ok || (prov.APIKey == "" && prov.APIKeyEnv != "") {
			lastErr = fmt.Errorf("provider %q is missing configuration or credentials", cand.Provider)
			continue
		}
		var media []MediaInput
		candidateReq := req
		if g.loadMedia != nil && len(req.Tools) != 0 && len(cand.InputModalities) != 0 {
			candidateReq.Tools = make([]ToolDefinition, 0, len(req.Tools))
			for _, def := range req.Tools {
				if !cand.SupportsInput(def.FallbackFor) {
					candidateReq.Tools = append(candidateReq.Tools, def)
				}
			}
			media = g.loadMedia(cand)
		}
		if g.simulatePi {
			candidateReq.Messages = piMessages(req.Messages, candidateReq.Tools)
		}
		if run != nil && offset > 0 {
			run.selected[route] = start + offset
		}
		resp, err := g.chatWithRetry(ctx, cand, prov, candidateReq, media, callID, len(candidates)-start-offset)
		if err == nil {
			if resp.Model == "" {
				resp.Model = cand.Model
			}
			g.recordUsage(ctx, req.ProfileName, cand, resp)
			return resp, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

// ActiveCandidate returns the active model candidate for the current run, reflecting any fallback selected so far.
func (g *OpenAICompatGateway) ActiveCandidate(ctx context.Context, profileName, role, scenario string) (config.ModelProfile, bool) {
	prof, ok := g.cfg.ModelProfiles[profileName]
	if !ok {
		return config.ModelProfile{}, false
	}
	if role == "" {
		if attr, ok := callAttrFrom(ctx); ok {
			role = attr.Role
		}
	}
	route := modelRoute{gateway: g, profile: profileName, role: role, scenario: scenario}
	candidates := g.candidates(prof, route.role, route.scenario)
	if len(candidates) == 0 {
		return config.ModelProfile{}, false
	}
	idx := 0
	if run, ok := ctx.Value(modelRunKey{}).(*modelRun); ok && run != nil {
		run.mu.Lock()
		idx = run.selected[route]
		run.mu.Unlock()
	}
	if idx < 0 || idx >= len(candidates) {
		idx = len(candidates) - 1
	}
	return candidates[idx], true
}

func (g *OpenAICompatGateway) candidates(primary config.ModelProfile, role, scenario string) []config.ModelProfile {
	candidates := []config.ModelProfile{primary}
	for _, names := range [][]string{
		g.cfg.ProjectFallbackProfiles[scenario],
		g.cfg.ProjectFallbackProfiles[role],
		g.cfg.RoleFallbackProfiles[scenario],
		g.cfg.RoleFallbackProfiles[role],
		g.cfg.DefaultFallbackProfiles,
		primary.Fallback,
	} {
		for _, name := range names {
			candidate, valid := g.resolveFallbackProfile(name, primary)
			if valid && candidate.EffectiveKind() == primary.EffectiveKind() &&
				!slices.ContainsFunc(candidates, func(p config.ModelProfile) bool {
					return p.Provider == candidate.Provider && p.Model == candidate.Model
				}) {
				candidates = append(candidates, candidate)
			}
		}
		if len(candidates) > 1 {
			break
		}
	}
	return candidates
}

// HasChatModel reports whether a configured candidate can serve a production call.
func HasChatModel(cfg config.LLMConfig, primary config.ModelProfile, role, scenario string) bool {
	g := OpenAICompatGateway{cfg: cfg}
	for _, candidate := range g.candidates(primary, role, scenario) {
		provider, ok := cfg.Providers[candidate.Provider]
		if ok && strings.TrimSpace(provider.BaseURL) != "" &&
			(strings.TrimSpace(provider.APIKey) != "" || provider.APIKeyEnv == "") {
			return true
		}
	}
	return false
}

func (g *OpenAICompatGateway) resolveFallbackProfile(fb string, primary config.ModelProfile) (config.ModelProfile, bool) {
	fb = strings.TrimSpace(fb)
	if fb == "" {
		return config.ModelProfile{}, false
	}
	if prof, ok := g.cfg.ModelProfiles[fb]; ok {
		return prof, true
	}
	if provName, modelName, ok := strings.Cut(fb, "/"); ok && provName != "" && modelName != "" {
		if _, exists := g.cfg.Providers[provName]; exists {
			return config.ModelProfile{
				Kind:     primary.EffectiveKind(),
				Provider: provName,
				Model:    modelName,
				Params:   primary.Params,
			}, true
		}
	}
	return config.ModelProfile{}, false
}

func (g *OpenAICompatGateway) chatWithRetry(ctx context.Context, prof config.ModelProfile, prov config.ProviderConfig, req ChatRequest, media []MediaInput, callID string, remainingModels int) (*ChatResponse, error) {
	maxAttempts := g.retryAttempts
	if maxAttempts < 1 {
		maxAttempts = defaultRetryAttempts
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			wait := min(time.Duration(1<<uint(attempt-1))*200*time.Millisecond, 2*time.Second)
			if deadline, ok := ctx.Deadline(); ok && remainingModels > 1 {
				wait = min(wait, time.Until(deadline)/4)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
		}
		idleTimeout := g.idleTimeout
		if deadline, ok := ctx.Deadline(); ok && remainingModels > 1 {
			// Leave time for later candidates when the current model sends nothing.
			slots := maxAttempts - attempt + remainingModels - 1
			idleTimeout = min(idleTimeout, max(time.Nanosecond, time.Until(deadline)/time.Duration(slots)))
		}
		resp, retryable, err := g.chatSingle(ctx, prof, prov, req, media, callID, attempt+1, idleTimeout)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if !retryable || ctx.Err() != nil {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

func (g *OpenAICompatGateway) chatSingle(ctx context.Context, prof config.ModelProfile, prov config.ProviderConfig, req ChatRequest, media []MediaInput, callID string, attempt int, idleTimeout time.Duration) (result *ChatResponse, retryable bool, callErr error) {
	var detail *ChatDetail
	var captured bytes.Buffer
	if g.diagnostics != nil {
		if record := g.diagnostics(); record != nil {
			attr, _ := callAttrFrom(ctx)
			detail = &ChatDetail{
				CallAttr: attr, CallID: callID, Profile: req.ProfileName, Provider: prof.Provider, Model: prof.Model,
				Attempt: attempt, StartedAt: time.Now().UTC(),
			}
			defer func() {
				detail.DurationMS = time.Since(detail.StartedAt).Milliseconds()
				detail.Response = captured.String()
				if prov.APIKey != "" {
					encoded, _ := json.Marshal(prov.APIKey)
					replacer := strings.NewReplacer(prov.APIKey, "[REDACTED]", string(encoded[1:len(encoded)-1]), "[REDACTED]")
					detail.Request = replacer.Replace(detail.Request)
					detail.Response = replacer.Replace(detail.Response)
				}
				detail.Retryable = retryable
				switch {
				case errors.Is(callErr, ErrStreamIdleTimeout), errors.Is(callErr, context.DeadlineExceeded):
					detail.Outcome = "timeout"
				case errors.Is(callErr, context.Canceled):
					detail.Outcome = "cancelled"
				case detail.HTTPStatus >= 300:
					detail.Outcome = "http_error"
				case callErr != nil:
					detail.Outcome = "request_or_response_error"
				default:
					detail.Outcome = "ok"
				}
				if result != nil {
					detail.FinishReason = result.FinishReason
					detail.TokensIn, detail.TokensOut = result.TokensIn, result.TokensOut
					detail.CachedTokensIn = result.CachedTokensIn
				}
				record(*detail)
			}()
		}
	}

	if !prof.ThinkingReplay.Valid() {
		return nil, false, fmt.Errorf("invalid thinking_replay %q", prof.ThinkingReplay)
	}
	payload := make(map[string]any, len(prof.Params)+8)
	for k, v := range defaultThinkingParams(prof, prov) {
		payload[k] = v
	}
	for k, v := range prof.Params {
		payload[k] = v
	}
	if thinking, ok := payload["thinking"].(map[string]any); ok && thinking["type"] == "disabled" {
		if _, explicit := prof.Params["reasoning_effort"]; !explicit {
			delete(payload, "reasoning_effort")
		}
	}
	if req.DisableThinking {
		if endpoint, err := url.Parse(prov.BaseURL); err == nil && isMiMoHost(endpoint.Hostname()) {
			payload["thinking"] = map[string]any{"type": "disabled"}
		}
	}
	payload["model"] = prof.Model
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
	} else if req.Tools != nil {
		delete(payload, "tools")
	}
	prof.Params = payload
	replay := resolveThinkingReplay(prof, prov)
	messages, sentThinking := replay.messages(req.Messages, payload["tools"] != nil)
	payload["messages"] = messages
	if len(media) != 0 {
		payload["messages"] = withMediaInputs(messages, media)
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if _, explicit := payload["stream"]; !explicit {
		payload["stream"] = true
		payload["stream_options"] = map[string]any{"include_usage": true}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}
	if detail != nil {
		detail.Request = string(body)
	}

	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()
	var timedOut atomic.Bool
	timer := time.AfterFunc(idleTimeout, func() {
		timedOut.Store(true)
		cancelReq()
	})
	defer timer.Stop()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(prov.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream, application/json")
	if prov.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+prov.APIKey)
	}

	client := g.streamHTTP
	if client == nil {
		client = g.http
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		if timedOut.Load() {
			return nil, ctx.Err() == nil, fmt.Errorf("%w after %s (provider=%s model=%s)", ErrStreamIdleTimeout, idleTimeout, prof.Provider, prof.Model)
		}
		return nil, ctx.Err() == nil, err
	}
	defer resp.Body.Close()
	timer.Reset(idleTimeout)
	var responseBody io.Reader = resp.Body
	if detail != nil {
		detail.HTTPStatus = resp.StatusCode
		detail.ContentType = resp.Header.Get("Content-Type")
		responseBody = io.TeeReader(resp.Body, &captured)
	}

	if resp.StatusCode >= 300 {
		const maxErrorBody = 64 << 10
		raw, _ := io.ReadAll(io.LimitReader(responseBody, maxErrorBody+1))
		if detail != nil && len(raw) > maxErrorBody {
			detail.ResponseTruncated = true
			captured.Truncate(maxErrorBody)
		}
		providerErr := parseProviderError(raw)
		contextTooLong := providerErr.isContextLength() || (providerErr == nil && isContextLengthText(string(raw)))
		errSummary := providerErr.summary(!sentThinking, prov.APIKey)
		var callFailure error
		switch {
		case contextTooLong && errSummary != "":
			callFailure = fmt.Errorf("llm provider %s returned HTTP %d (%w; %s)", prof.Provider, resp.StatusCode, ErrContextLengthExceeded, errSummary)
		case contextTooLong:
			callFailure = fmt.Errorf("llm provider %s returned HTTP %d (%w)", prof.Provider, resp.StatusCode, ErrContextLengthExceeded)
		case errSummary != "":
			callFailure = fmt.Errorf("llm provider %s returned HTTP %d (%s)", prof.Provider, resp.StatusCode, errSummary)
		default:
			callFailure = fmt.Errorf("llm provider %s returned HTTP %d", prof.Provider, resp.StatusCode)
		}
		return nil, providerErr.retryable(resp.StatusCode), callFailure
	}

	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		out, err := parseSSEChatResponse(responseBody, func() { timer.Reset(idleTimeout) })
		if err != nil {
			if timedOut.Load() {
				return nil, ctx.Err() == nil, fmt.Errorf("%w after %s (provider=%s model=%s)", ErrStreamIdleTimeout, idleTimeout, prof.Provider, prof.Model)
			}
			var providerErr *providerError
			if errors.As(err, &providerErr) {
				return nil, providerErr.retryable(0), err
			}
			return nil, ctx.Err() == nil, err
		}
		return finishChat(out, replay)
	}

	respBytes, err := io.ReadAll(responseBody)
	if err != nil {
		if timedOut.Load() {
			return nil, ctx.Err() == nil, fmt.Errorf("%w after %s (provider=%s model=%s)", ErrStreamIdleTimeout, idleTimeout, prof.Provider, prof.Model)
		}
		return nil, ctx.Err() == nil, err
	}
	out, retryable, err := parseJSONChatResponse(respBytes)
	if err != nil {
		return nil, retryable, err
	}
	return finishChat(out, replay)
}

func finishChat(out *ChatResponse, replay thinkingReplay) (*ChatResponse, bool, error) {
	switch out.FinishReason {
	case "insufficient_system_resource", "aborted":
		return nil, true, fmt.Errorf("llm generation interrupted: %s", out.FinishReason)
	}
	replay.retain(&out.Message)
	return out, false, nil
}

type usagePayload struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	PromptCacheHit      int `json:"prompt_cache_hit_tokens"`
	CachedTokens        int `json:"cached_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

func (u usagePayload) cachedInputTokens() int {
	cached := 0
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		cached = u.PromptTokensDetails.CachedTokens
	} else if u.PromptCacheHit > 0 {
		cached = u.PromptCacheHit
	} else if u.CachedTokens > 0 {
		cached = u.CachedTokens
	}
	if u.PromptTokens > 0 && cached > u.PromptTokens {
		cached = u.PromptTokens
	}
	return cached
}

func parseJSONChatResponse(respBytes []byte) (*ChatResponse, bool, error) {
	if providerErr := parseProviderError(respBytes); providerErr != nil {
		return nil, providerErr.retryable(0), providerErr
	}
	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message      chatMessage `json:"message"`
			FinishReason string      `json:"finish_reason"`
		} `json:"choices"`
		Usage usagePayload `json:"usage"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, true, fmt.Errorf("decode llm response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return nil, true, fmt.Errorf("llm returned zero choices")
	}
	return &ChatResponse{
		Message:        parsed.Choices[0].Message.historyMessage(),
		FinishReason:   parsed.Choices[0].FinishReason,
		TokensIn:       parsed.Usage.PromptTokens,
		CachedTokensIn: parsed.Usage.cachedInputTokens(),
		TokensOut:      parsed.Usage.CompletionTokens,
		Model:          parsed.Model,
	}, false, nil
}

func parseSSEChatResponse(r io.Reader, onActivity func()) (*ChatResponse, error) {
	reader := bufio.NewReader(r)
	var content strings.Builder
	var reasoning strings.Builder
	var sawReasoning bool
	var encryptedContent string
	var role string
	var model string
	var finishReason string
	var tokensIn, cachedTokensIn, tokensOut int

	type toolAcc struct {
		id   string
		typ  string
		name string
		args strings.Builder
	}
	toolCalls := map[int]*toolAcc{}
	sawChunk := false
	sawDone := false

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 && onActivity != nil {
			onActivity()
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if data == "[DONE]" {
				sawDone = true
				break
			}
			if data != "" {
				if providerErr := parseProviderError([]byte(data)); providerErr != nil {
					return nil, providerErr
				}
				var chunk struct {
					Model   string `json:"model"`
					Choices []struct {
						Delta struct {
							chatThinking
							Reasoning *string `json:"reasoning"`
							Role      string  `json:"role"`
							Content   string  `json:"content"`
							ToolCalls []struct {
								Index    int    `json:"index"`
								ID       string `json:"id"`
								Type     string `json:"type"`
								Function struct {
									Name      string `json:"name"`
									Arguments string `json:"arguments"`
								} `json:"function"`
							} `json:"tool_calls"`
						} `json:"delta"`
						FinishReason string `json:"finish_reason"`
					} `json:"choices"`
					Usage *usagePayload `json:"usage"`
				}
				if uerr := json.Unmarshal([]byte(data), &chunk); uerr == nil {
					sawChunk = true
					if chunk.Model != "" {
						model = chunk.Model
					}
					if chunk.Usage != nil {
						if chunk.Usage.PromptTokens > 0 {
							tokensIn = chunk.Usage.PromptTokens
						}
						if cached := chunk.Usage.cachedInputTokens(); cached > 0 {
							cachedTokensIn = cached
						}
						if chunk.Usage.CompletionTokens > 0 {
							tokensOut = chunk.Usage.CompletionTokens
						}
					}
					if len(chunk.Choices) > 0 {
						c := chunk.Choices[0]
						if c.Delta.Role != "" {
							role = c.Delta.Role
						}
						if c.Delta.Content != "" {
							content.WriteString(c.Delta.Content)
						}
						part := c.Delta.ReasoningContent
						if part == nil {
							part = c.Delta.Reasoning
						}
						if part != nil {
							sawReasoning = true
							reasoning.WriteString(*part)
						}
						if c.Delta.EncryptedContent != "" {
							encryptedContent = c.Delta.EncryptedContent
						}
						for _, tc := range c.Delta.ToolCalls {
							acc := toolCalls[tc.Index]
							if acc == nil {
								acc = &toolAcc{typ: "function"}
								toolCalls[tc.Index] = acc
							}
							if tc.ID != "" {
								acc.id = tc.ID
							}
							if tc.Type != "" {
								acc.typ = tc.Type
							}
							if tc.Function.Name != "" {
								acc.name += tc.Function.Name
							}
							if tc.Function.Arguments != "" {
								acc.args.WriteString(tc.Function.Arguments)
							}
						}
						if c.FinishReason != "" {
							finishReason = c.FinishReason
						}
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}

	if !sawChunk {
		return nil, fmt.Errorf("llm stream ended without data")
	}
	if !sawDone && finishReason == "" {
		return nil, io.ErrUnexpectedEOF
	}
	if role == "" {
		role = "assistant"
	}
	var assembled []ToolCall
	if len(toolCalls) > 0 {
		indices := make([]int, 0, len(toolCalls))
		for idx := range toolCalls {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		for _, idx := range indices {
			acc := toolCalls[idx]
			assembled = append(assembled, ToolCall{
				ID:   acc.id,
				Type: acc.typ,
				Function: ToolCallFunction{
					Name:      acc.name,
					Arguments: acc.args.String(),
				},
			})
		}
	}
	answer := content.String()
	message := chatMessage{Role: role, Content: &answer, ToolCalls: assembled}
	if sawReasoning {
		value := reasoning.String()
		message.ReasoningContent = &value
	}
	message.EncryptedContent = encryptedContent
	return &ChatResponse{
		Message:        message.historyMessage(),
		FinishReason:   finishReason,
		TokensIn:       tokensIn,
		CachedTokensIn: cachedTokensIn,
		TokensOut:      tokensOut,
		Model:          model,
	}, nil
}

// shortcut: embeddings, ASR and OCR are not metered; record them when those responses include token counts.
func (g *OpenAICompatGateway) recordUsage(ctx context.Context, requestedProfile string, used config.ModelProfile, resp *ChatResponse) {
	if g.usage == nil || resp == nil {
		return
	}
	attr, ok := callAttrFrom(ctx)
	if !ok {
		return
	}
	model := strings.TrimSpace(resp.Model)
	if model == "" {
		model = used.Model
	}
	g.usage.RecordLLMCall(ctx, CallUsage{
		CallAttr:       attr,
		Profile:        requestedProfile,
		Model:          model,
		TokensIn:       resp.TokensIn,
		CachedTokensIn: resp.CachedTokensIn,
		TokensOut:      resp.TokensOut,
	})
}
