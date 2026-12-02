package llm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"niuma/internal/config"
)

func TestGateway_ReplaysThinkingAcrossToolCallsAndCheckpoint(t *testing.T) {
	type wireMessage struct {
		Role             string  `json:"role"`
		Content          *string `json:"content"`
		ToolCallID       string  `json:"tool_call_id"`
		ReasoningContent *string `json:"reasoning_content"`
		Thinking         any     `json:"thinking"`
	}
	received := make(chan []wireMessage, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string        `json:"model"`
			Messages []wireMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body.Model == "unavailable" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received <- body.Messages
		if len(body.Messages) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"role":"assistant","reasoning":"开始 "}}]}

data: {"choices":[{"delta":{"reasoning_content":"检查\n","tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"done","reasoning":"第二轮"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()
	g := NewGateway(config.LLMConfig{
		Providers: map[string]config.ProviderConfig{"test": {BaseURL: srv.URL}},
		ModelProfiles: map[string]config.ModelProfile{
			"test":        {Provider: "test", Model: "thinking-model", ThinkingReplay: config.ThinkingReplayAll},
			"unavailable": {Provider: "test", Model: "unavailable", Fallback: []string{"fallback"}},
			"fallback":    {Provider: "test", Model: "fallback-model", ThinkingReplay: config.ThinkingReplayAll},
		},
	}, nil)
	req := ChatRequest{
		ProfileName: "test",
		Messages:    []Message{{Role: "user", Content: "check"}},
		Tools:       []ToolDefinition{{Type: "function", Function: ToolDefinitionFunction{Name: "read"}}},
	}
	first, err := g.Chat(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	<-received
	if first.Message.Content != "" || len(first.Message.ToolCalls) != 1 {
		t.Fatalf("unexpected assistant message: %+v", first.Message)
	}
	req.Messages = append(req.Messages, first.Message, Message{Role: "tool", ToolCallID: "call_1"})
	saved, err := json.Marshal(req.Messages)
	if err != nil {
		t.Fatal(err)
	}
	req.Messages = nil
	if err := json.Unmarshal(saved, &req.Messages); err != nil {
		t.Fatal(err)
	}
	second, err := g.Chat(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	messages := <-received
	if got := messages[1]; got.ReasoningContent == nil || *got.ReasoningContent != "开始 检查\n" || got.Content != nil || got.Thinking != nil ||
		messages[2].ToolCallID != "call_1" || messages[2].Content == nil || *messages[2].Content != "" {
		t.Fatalf("unexpected tool continuation: %+v", messages)
	}
	req.Messages = append(req.Messages, second.Message, Message{Role: "user", Content: "follow up"})
	if _, err := g.Chat(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	messages = <-received
	if got := messages[3]; got.ReasoningContent == nil || *got.ReasoningContent != "第二轮" || got.Content == nil || *got.Content != "done" {
		t.Fatalf("unexpected follow-up: %+v", got)
	}
	req.ProfileName = "unavailable"
	if _, err := g.Chat(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	messages = <-received
	if messages[1].ReasoningContent != nil || messages[3].ReasoningContent != nil || messages[2].ToolCallID != "call_1" || messages[3].Content == nil || *messages[3].Content != "done" {
		t.Fatalf("fallback should receive ordinary history without the source model's reasoning: %+v", messages)
	}
}

func TestThinkingReplay_OfficialPoliciesAndOrigin(t *testing.T) {
	deepSeek := config.ProviderConfig{BaseURL: "https://api.deepseek.com/v1/"}
	prof := config.ModelProfile{Provider: "native", Model: "deepseek-reasoner"}
	replay := resolveThinkingReplay(prof, deepSeek)
	reasoning := " exact reasoning "
	history := []Message{{Role: "assistant", Content: "old history"}, {Role: "assistant", Content: "answer", Thinking: &Thinking{chatThinking: chatThinking{ReasoningContent: &reasoning}}}}
	replay.retain(&history[1])
	if got, sent := replay.messages(history, false); sent || got[1].ReasoningContent != nil {
		t.Fatalf("DeepSeek replayed into a request without tools: %+v", got)
	}
	if got, sent := replay.messages(history, true); !sent || got[0].ReasoningContent == nil || *got[0].ReasoningContent != "" || got[1].ReasoningContent == nil || *got[1].ReasoningContent != reasoning {
		t.Fatalf("DeepSeek should replay all available reasoning and include the empty field for legacy messages: %+v", got)
	}
	prof.ThinkingReplay = config.ThinkingReplayAll
	prof.Model = "other-model"
	if got, sent := resolveThinkingReplay(prof, deepSeek).messages(history, true); sent || got[1].ReasoningContent != nil || got[1].historyMessage().Content != "answer" {
		t.Fatalf("changed model should receive only ordinary history: %+v", got)
	}
	prof.Model = "deepseek-reasoner"
	if got, sent := resolveThinkingReplay(prof, config.ProviderConfig{BaseURL: "https://proxy.example/v1"}).messages(history, true); sent || got[1].ReasoningContent != nil {
		t.Fatalf("changed endpoint received reasoning: %+v", got)
	}
	mimo := resolveThinkingReplay(config.ModelProfile{}, config.ProviderConfig{BaseURL: "https://api.xiaomimimo.com/v1"})
	history[0].ToolCalls = []ToolCall{{ID: "call_1"}}
	history[0].Thinking = &Thinking{chatThinking: chatThinking{ReasoningContent: &reasoning}}
	mimo.retain(&history[0])
	if got, sent := mimo.messages(history, true); !sent || got[0].ReasoningContent == nil || got[1].ReasoningContent != nil {
		t.Fatalf("MiMo should replay only tool-calling messages: %+v", got)
	}
}

func TestThinkingReplay_QwenEncryptedContent(t *testing.T) {
	const stream = `data: {"choices":[{"delta":{"reasoning_content":"Display summary"}}]}

data: {"choices":[{"delta":{"encrypted_content":"ciphertext+/=="}}]}

data: {"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]}

data: [DONE]

`
	resp, err := parseSSEChatResponse(strings.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	prof := config.ModelProfile{Model: "qwen4-max", Params: map[string]any{"thinking_display": "summarized"}}
	prov := config.ProviderConfig{BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1"}
	replay := resolveThinkingReplay(prof, prov)
	replay.retain(&resp.Message)
	got, sent := replay.messages([]Message{resp.Message}, false)
	if !sent || got[0].EncryptedContent != "ciphertext+/==" || got[0].ReasoningContent != nil || got[0].historyMessage().Content != "answer" {
		t.Fatalf("expected only encrypted reasoning with the answer: %+v", got)
	}
}

func TestThinkingReplay_ArkEncryptedContentStaysWithItsModel(t *testing.T) {
	provider := config.ProviderConfig{BaseURL: "https://ark.cn-beijing.volces.com/api/v3"}
	profile := config.ModelProfile{Provider: "ark", Model: "doubao-seed-2-1-pro-260915"}
	replay := resolveThinkingReplay(profile, provider)
	message := chatMessage{Role: "assistant", chatThinking: chatThinking{EncryptedContent: "ciphertext"}}.historyMessage()
	replay.retain(&message)
	history := []Message{message}
	got, sent := replay.messages(history, true)
	if !sent || got[0].EncryptedContent != "ciphertext" {
		t.Fatalf("expected Ark reasoning to be replayed: %+v", got)
	}
	profile.Model = "doubao-seed-2-1-lite-260915"
	if got, sent := resolveThinkingReplay(profile, provider).messages(history, true); sent || got[0].EncryptedContent != "" {
		t.Fatalf("reasoning was sent to a different model: %+v", got)
	}
}

func TestDefaultThinkingParamsMatchProviderAndModel(t *testing.T) {
	deepseek := defaultThinkingParams(config.ModelProfile{Model: "deepseek-flash"}, config.ProviderConfig{BaseURL: "https://api.deepseek.com/v1"})
	thinking, _ := deepseek["thinking"].(map[string]any)
	if thinking["type"] != "enabled" || deepseek["reasoning_effort"] != "high" {
		t.Fatalf("DeepSeek defaults: %+v", deepseek)
	}
	proxy := defaultThinkingParams(config.ModelProfile{Model: "deepseek-flash"}, config.ProviderConfig{BaseURL: "https://proxy.example/v1"})
	if proxy != nil {
		t.Fatalf("unexpected defaults for unknown endpoint: %+v", proxy)
	}
}
