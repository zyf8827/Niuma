package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"mendora/internal/config"
	"mendora/internal/domain"
)

type Message struct {
	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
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
	Type     string                 `json:"type"`
	Function ToolDefinitionFunction `json:"function"`
}

type ToolDefinitionFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type ChatRequest struct {
	ProfileName string
	Messages    []Message
	Tools       []ToolDefinition
	Temperature *float64
}

type ChatResponse struct {
	Message      Message
	FinishReason string // stop | tool_calls | length | content_filter
	TokensIn     int
	TokensOut    int
	Model        string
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
	case domain.AgentRoleTicket:
		projRole = proj.Ticket
	case domain.AgentRoleCurator:
		projRole = proj.Curator
	case domain.AgentRoleMemoryReflect:
		projRole = proj.MemoryReflect
	}
	if res, ok, err := pick(projRole, "project_role"); ok || err != nil {
		return res, err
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
	cfg      config.LLMConfig
	http     *http.Client
	redactor Redactor
	usage    UsageRecorder
}

func NewGateway(cfg config.LLMConfig, redactor Redactor) *OpenAICompatGateway {
	if redactor == nil {
		redactor = NoopRedactor{}
	}
	return &OpenAICompatGateway{
		cfg:      cfg,
		http:     &http.Client{Timeout: 120 * time.Second},
		redactor: redactor,
	}
}

// SetHTTPTimeout replaces the per-request HTTP deadline. Zero keeps the 120s default.
func (g *OpenAICompatGateway) SetHTTPTimeout(d time.Duration) {
	if d > 0 {
		g.http.Timeout = d
	}
}

// SetUsageRecorder attaches metering. A nil recorder disables it.
func (g *OpenAICompatGateway) SetUsageRecorder(rec UsageRecorder) {
	g.usage = rec
}

func (g *OpenAICompatGateway) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	g.redactor.RedactRequest(&req)
	prof, ok := g.cfg.ModelProfiles[req.ProfileName]
	if !ok {
		return nil, fmt.Errorf("model profile %q not found", req.ProfileName)
	}

	candidates := []config.ModelProfile{prof}
	for _, fb := range prof.Fallback {
		if fbProf, ok := g.resolveFallbackProfile(fb, prof); ok {
			candidates = append(candidates, fbProf)
		}
	}

	var lastErr error
	for _, cand := range candidates {
		prov, ok := g.cfg.Providers[cand.Provider]
		if !ok {
			lastErr = fmt.Errorf("provider %q not found", cand.Provider)
			continue
		}
		resp, err := g.chatWithRetry(ctx, cand, prov, req)
		if err == nil {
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

func (g *OpenAICompatGateway) chatWithRetry(ctx context.Context, prof config.ModelProfile, prov config.ProviderConfig, req ChatRequest) (*ChatResponse, error) {
	const maxAttempts = 3
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			wait := time.Duration(attempt) * 50 * time.Millisecond
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
		}
		resp, retryable, err := g.chatSingle(ctx, prof, prov, req)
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

func (g *OpenAICompatGateway) chatSingle(ctx context.Context, prof config.ModelProfile, prov config.ProviderConfig, req ChatRequest) (*ChatResponse, bool, error) {
	payload := make(map[string]any, len(prof.Params)+4)
	for k, v := range prof.Params {
		payload[k] = v
	}
	payload["model"] = prof.Model
	payload["messages"] = req.Messages
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(prov.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if prov.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+prov.APIKey)
	}

	resp, err := g.http.Do(httpReq)
	if err != nil {
		return nil, ctx.Err() == nil, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, ctx.Err() == nil, err
	}
	if resp.StatusCode >= 300 {
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return nil, retryable, fmt.Errorf("llm provider %s returned HTTP %d", prof.Provider, resp.StatusCode)
	}

	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message      Message `json:"message"`
			FinishReason string  `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, false, fmt.Errorf("decode llm response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return nil, false, fmt.Errorf("llm returned zero choices")
	}
	return &ChatResponse{
		Message:      parsed.Choices[0].Message,
		FinishReason: parsed.Choices[0].FinishReason,
		TokensIn:     parsed.Usage.PromptTokens,
		TokensOut:    parsed.Usage.CompletionTokens,
		Model:        parsed.Model,
	}, false, nil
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
		CallAttr:  attr,
		Profile:   requestedProfile,
		Model:     model,
		TokensIn:  resp.TokensIn,
		TokensOut: resp.TokensOut,
	})
}
