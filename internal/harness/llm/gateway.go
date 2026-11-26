package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

// OpenAICompatGateway calls OpenAI-compatible endpoints (DashScope/Qwen, DeepSeek, Kimi, GLM).
type OpenAICompatGateway struct {
	cfg      config.LLMConfig
	http     *http.Client
	redactor Redactor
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

func (g *OpenAICompatGateway) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	g.redactor.RedactRequest(&req)
	prof, ok := g.cfg.ModelProfiles[req.ProfileName]
	if !ok {
		return nil, fmt.Errorf("model profile %q not found", req.ProfileName)
	}
	prov, ok := g.cfg.Providers[prof.Provider]
	if !ok {
		return nil, fmt.Errorf("provider %q not found", prof.Provider)
	}

	payload := map[string]any{
		"model":    prof.Model,
		"messages": req.Messages,
	}
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, prov.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if prov.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+prov.APIKey)
	}

	resp, err := g.http.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("llm provider %s returned %d: %s", prof.Provider, resp.StatusCode, string(respBytes))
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
		return nil, fmt.Errorf("decode llm response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("llm returned zero choices")
	}
	return &ChatResponse{
		Message:      parsed.Choices[0].Message,
		FinishReason: parsed.Choices[0].FinishReason,
		TokensIn:     parsed.Usage.PromptTokens,
		TokensOut:    parsed.Usage.CompletionTokens,
		Model:        parsed.Model,
	}, nil
}
