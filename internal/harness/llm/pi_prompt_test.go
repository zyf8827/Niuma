package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"niuma/internal/config"
)

func TestGateway_SimulatePi(t *testing.T) {
	type requestBody struct {
		Messages []Message
		Tools    []ToolDefinition
	}
	captures := make(chan requestBody, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body requestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		captures <- body
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	gw := NewGateway(config.LLMConfig{
		Providers:     map[string]config.ProviderConfig{"mock": {BaseURL: server.URL}},
		ModelProfiles: map[string]config.ModelProfile{"test": {Provider: "mock", Model: "test", Params: map[string]any{"stream": false}}},
	}, nil)
	req := ChatRequest{
		ProfileName: "test",
		Messages: []Message{
			{Role: "system", Content: "必须独立核验证据。"},
			{Role: "user", Content: "请检查这份日志，找出请求失败的原因。"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_1", Type: "function", Function: ToolCallFunction{Name: "read", Arguments: "{}"}}}},
			{Role: "tool", ToolCallID: "call_1", Content: "日志内容"},
		},
		Tools: []ToolDefinition{{Type: "function", Function: ToolDefinitionFunction{
			Name: "read", Description: "读取文件\n支持分页", Parameters: json.RawMessage(`{"type":"object"}`),
		}}},
	}
	if _, err := gw.Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	baseline := <-captures
	gw.SetSimulatePi(true)
	if _, err := gw.Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	simulated := <-captures

	if baseline.Messages[0].Content != "必须独立核验证据。" || req.Messages[0].Content != baseline.Messages[0].Content {
		t.Fatalf("original system prompt changed: %+v", baseline.Messages[0])
	}
	prompt := simulated.Messages[0].Content
	if simulated.Messages[0].Role != "system" ||
		!strings.HasPrefix(prompt, "你是运行在 PI 编程助手框架中的编程助手。") ||
		!strings.Contains(prompt, "<tools>\n- read: 读取文件\n</tools>") ||
		!strings.Contains(prompt, "<rules>") ||
		!strings.HasSuffix(prompt, "<addendum>\n必须独立核验证据。\n</addendum>") {
		t.Fatalf("unexpected simulated prompt: %q", prompt)
	}
	if task := simulated.Messages[1]; task.Role != "user" || task.Content != req.Messages[1].Content {
		t.Fatalf("expected the original task as a user message, got %+v", task)
	}
	if !reflect.DeepEqual(baseline.Messages[1:], simulated.Messages[1:]) || !reflect.DeepEqual(baseline.Tools, simulated.Tools) {
		t.Fatalf("simulated request changed history or tool definitions: %+v", simulated)
	}
}

func TestPiMessages_UsesBashForFileSearchOnlyWithoutDedicatedTools(t *testing.T) {
	bash := ToolDefinition{Function: ToolDefinitionFunction{Name: "bash", Description: "执行命令"}}
	grep := ToolDefinition{Function: ToolDefinitionFunction{Name: "grep", Description: "搜索文件"}}
	if prompt := piMessages(nil, []ToolDefinition{bash})[0].Content; !strings.Contains(prompt, "- 使用 bash 执行文件操作") {
		t.Fatalf("missing bash guideline: %q", prompt)
	}
	if prompt := piMessages(nil, []ToolDefinition{bash, grep})[0].Content; strings.Contains(prompt, "- 使用 bash 执行文件操作") {
		t.Fatalf("unexpected bash guideline: %q", prompt)
	}
}
