package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"mendora/internal/harness/tool"
)

type MCPSourceConfig struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Endpoint    string            `json:"endpoint"`
	Headers     map[string]string `json:"headers,omitempty"`
	AllowTools  []string          `json:"allow_tools,omitempty"`
}

// MCPSource connects to any Streamable HTTP MCP server using JSON-RPC 2.0.
type MCPSource struct {
	cfg    MCPSourceConfig
	client *http.Client
}

func NewMCPSource(cfg MCPSourceConfig) *MCPSource {
	return &MCPSource{
		cfg:    cfg,
		client: &http.Client{Timeout: 30 * time.Second},
	}
}

func (m *MCPSource) ID() string       { return m.cfg.ID }
func (m *MCPSource) Kind() string     { return "mcp" }
func (m *MCPSource) Mode() Mode       { return ModeLive }
func (m *MCPSource) Describe() string { return m.cfg.Description }

type mcpToolDesc struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func (m *MCPSource) ListTools(ctx context.Context) ([]mcpToolDesc, error) {
	raw, err := m.rpc(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var res struct {
		Tools []mcpToolDesc `json:"tools"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	if len(m.cfg.AllowTools) == 0 {
		return res.Tools, nil
	}
	allow := make(map[string]bool, len(m.cfg.AllowTools))
	for _, n := range m.cfg.AllowTools {
		allow[n] = true
	}
	var filtered []mcpToolDesc
	for _, t := range res.Tools {
		if allow[t.Name] {
			filtered = append(filtered, t)
		}
	}
	return filtered, nil
}

func (m *MCPSource) CallTool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	if len(m.cfg.AllowTools) > 0 {
		allowed := false
		for _, n := range m.cfg.AllowTools {
			if n == name {
				allowed = true
				break
			}
		}
		if !allowed {
			return "", fmt.Errorf("mcp tool %q is not in allow_tools", name)
		}
	}
	var parsed any = map[string]any{}
	if len(args) > 0 {
		_ = json.Unmarshal(args, &parsed)
	}
	raw, err := m.rpc(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": parsed,
	})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (m *MCPSource) Test(ctx context.Context) error {
	_, err := m.ListTools(ctx)
	return err
}

func (m *MCPSource) Tools() []tool.Tool {
	return []tool.Tool{&mcpBridgeTool{src: m}}
}

func (m *MCPSource) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	reqBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.cfg.Endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range m.cfg.Headers {
		req.Header.Set(k, v)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mcp server %s returned %d: %s", m.cfg.Name, resp.StatusCode, string(b))
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &envelope); err != nil {
		return nil, err
	}
	if envelope.Error != nil {
		return nil, fmt.Errorf("mcp rpc error %d: %s", envelope.Error.Code, envelope.Error.Message)
	}
	return envelope.Result, nil
}

type mcpBridgeTool struct{ src *MCPSource }

func (t *mcpBridgeTool) Name() string { return "mcp_" + t.src.cfg.Name }
func (t *mcpBridgeTool) Description() string {
	return fmt.Sprintf("调用外部 MCP 服务 %s 的工具：%s", t.src.cfg.Name, t.src.cfg.Description)
}
func (t *mcpBridgeTool) Permission() tool.Permission { return tool.PermExternal }
func (t *mcpBridgeTool) Yields() bool                { return false }
func (t *mcpBridgeTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"tool":{"type":"string"},"arguments":{"type":"object"}},"required":["tool"]}`)
}
func (t *mcpBridgeTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	out, err := t.src.CallTool(ctx, in.Tool, in.Arguments)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	return tool.Result{Output: out}, nil
}
