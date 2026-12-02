package llm

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"strings"

	"niuma/internal/config"
)

type Thinking struct {
	Source string `json:"source"`
	chatThinking
}

type chatThinking struct {
	ReasoningContent *string `json:"reasoning_content,omitempty"`
	EncryptedContent string  `json:"encrypted_content,omitempty"`
}

type chatMessage struct {
	Role       string     `json:"role"`
	Content    *string    `json:"content,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	Reasoning  *string    `json:"reasoning,omitempty"`
	chatThinking
}

func (m chatMessage) historyMessage() Message {
	out := Message{Role: m.Role, ToolCallID: m.ToolCallID, ToolCalls: m.ToolCalls}
	if m.Content != nil {
		out.Content = *m.Content
	}
	if m.ReasoningContent == nil {
		m.ReasoningContent = m.Reasoning
	}
	if m.ReasoningContent != nil || m.EncryptedContent != "" {
		out.Thinking = &Thinking{chatThinking: m.chatThinking}
	}
	return out
}

type thinkingReplay struct {
	mode      config.ThinkingReplay
	source    string
	deepSeek  bool
	encrypted bool
}

func resolveThinkingReplay(prof config.ModelProfile, prov config.ProviderConfig) thinkingReplay {
	replay := thinkingReplay{mode: prof.ThinkingReplay, encrypted: prof.Params["thinking_display"] == "summarized"}
	autoMode := config.ThinkingReplayOff
	if endpoint, err := url.Parse(prov.BaseURL); err == nil {
		autoMode, replay.deepSeek = autoThinkingReplay(prof, endpoint)
		if arkEncryptedThinking(prof, endpoint) {
			replay.encrypted = true
		}
	}
	if replay.mode == "" || replay.mode == config.ThinkingReplayAuto {
		replay.mode = autoMode
	}
	if replay.mode != config.ThinkingReplayOff {
		source := prof.Provider + "\x00" + strings.TrimRight(prov.BaseURL, "/") + "\x00" + prof.Model
		replay.source = fmt.Sprintf("%x", sha256.Sum256([]byte(source)))
	}
	return replay
}

func arkEncryptedThinking(prof config.ModelProfile, endpoint *url.URL) bool {
	host, model := strings.ToLower(endpoint.Hostname()), strings.ToLower(prof.Model)
	return strings.HasPrefix(host, "ark.") && strings.HasSuffix(host, ".volces.com") &&
		(strings.HasPrefix(model, "doubao-seed-2-1-") || model == "doubao-seed-evolving")
}

func isMiMoHost(host string) bool {
	return strings.HasSuffix(strings.ToLower(host), ".xiaomimimo.com")
}

// defaultThinkingParams fills only documented controls for known provider/model combinations.
func defaultThinkingParams(prof config.ModelProfile, prov config.ProviderConfig) map[string]any {
	endpoint, err := url.Parse(prov.BaseURL)
	if err != nil || (prof.EffectiveKind() != config.ModelKindLLM && prof.EffectiveKind() != config.ModelKindVision) {
		return nil
	}
	host, model := strings.ToLower(endpoint.Hostname()), strings.ToLower(prof.Model)
	enabled := map[string]any{"type": "enabled"}
	switch {
	case host == "api.deepseek.com" && strings.HasPrefix(model, "deepseek-"):
		return map[string]any{"thinking": enabled, "reasoning_effort": "high"}
	case isMiMoHost(host) && strings.HasPrefix(model, "mimo-v2"):
		return map[string]any{"thinking": enabled}
	case (host == "api.moonshot.cn" || host == "api.moonshot.ai" || host == "api.kimi.com") &&
		(strings.HasPrefix(model, "kimi-k2.5") || strings.HasPrefix(model, "kimi-k2.6")):
		return map[string]any{"thinking": enabled}
	case (host == "open.bigmodel.cn" || host == "api.z.ai") &&
		(strings.HasPrefix(model, "glm-4.5") || strings.HasPrefix(model, "glm-4.6") || strings.HasPrefix(model, "glm-4.7") || strings.HasPrefix(model, "glm-5")):
		return map[string]any{"thinking": enabled}
	case ((strings.HasPrefix(host, "dashscope") && strings.HasSuffix(host, ".aliyuncs.com")) || strings.HasSuffix(host, ".maas.aliyuncs.com")) &&
		(strings.HasPrefix(model, "qwen3.5-") || strings.HasPrefix(model, "qwen3.6-") || strings.HasPrefix(model, "qwen3.8-") || strings.HasPrefix(model, "qwen4-")):
		return map[string]any{"enable_thinking": true}
	case host == "api.openai.com" && strings.HasPrefix(model, "gpt-5") &&
		!strings.Contains(model, "-chat") && !strings.Contains(model, "-audio") && !strings.Contains(model, "-image"):
		if strings.Contains(model, "-pro") {
			return map[string]any{"reasoning_effort": "high"}
		}
		return map[string]any{"reasoning_effort": "medium"}
	}
	return nil
}

func autoThinkingReplay(prof config.ModelProfile, endpoint *url.URL) (config.ThinkingReplay, bool) {
	thinking, _ := prof.Params["thinking"].(map[string]any)
	if thinking["type"] == "disabled" || prof.Params["enable_thinking"] == false {
		return config.ThinkingReplayOff, false
	}
	model := strings.ToLower(prof.Model)
	host := strings.ToLower(endpoint.Hostname())
	switch {
	case host == "api.deepseek.com" && strings.HasPrefix(model, "deepseek-"):
		if model != "deepseek-chat" || thinking["type"] == "enabled" {
			return config.ThinkingReplayAll, true
		}
	case arkEncryptedThinking(prof, endpoint):
		return config.ThinkingReplayAll, false
	case isMiMoHost(host):
		return config.ThinkingReplayToolCalls, false
	case host == "api.moonshot.cn" || host == "api.moonshot.ai" || host == "api.kimi.com":
		return config.ThinkingReplayAll, false
	case host == "open.bigmodel.cn" || host == "api.z.ai":
		clear, explicit := thinking["clear_thinking"].(bool)
		if (explicit && !clear) || (!explicit && (strings.Contains(endpoint.Path, "/coding/") || strings.HasPrefix(model, "glm-5.4"))) {
			return config.ThinkingReplayAll, false
		}
		return config.ThinkingReplayToolCalls, false
	case strings.HasPrefix(host, "dashscope") && strings.HasSuffix(host, ".aliyuncs.com"), strings.HasSuffix(host, ".maas.aliyuncs.com"):
		if strings.HasPrefix(model, "mimo-") {
			return config.ThinkingReplayToolCalls, false
		}
		preserve, explicit := prof.Params["preserve_thinking"].(bool)
		if explicit {
			if preserve {
				return config.ThinkingReplayAll, false
			}
			break
		}
		for _, prefix := range []string{"qwen4-max", "qwen3.8-max", "qwen3.8-flash", "qwen3.8-omni-flash", "kimi-k3", "kimi-k2.7-code", "kimi/kimi-k2.7-code"} {
			if strings.HasPrefix(model, prefix) {
				return config.ThinkingReplayAll, false
			}
		}
	}
	return config.ThinkingReplayOff, false
}

func (r thinkingReplay) retain(m *Message) {
	if r.mode == config.ThinkingReplayOff || m.Role != "assistant" || (r.mode == config.ThinkingReplayToolCalls && len(m.ToolCalls) == 0) {
		m.Thinking = nil
	}
	if m.Thinking == nil {
		return
	}
	if r.encrypted {
		m.Thinking.ReasoningContent = nil // A displayed summary cannot restore reasoning.
	} else {
		m.Thinking.EncryptedContent = ""
	}
	if m.Thinking.ReasoningContent == nil && m.Thinking.EncryptedContent == "" {
		m.Thinking = nil
		return
	}
	m.Thinking.Source = r.source
}

func (r thinkingReplay) messages(history []Message, hasTools bool) ([]chatMessage, bool) {
	if history == nil {
		return nil, false
	}
	messages := make([]chatMessage, len(history))
	sentThinking := false
	for i, m := range history {
		out := &messages[i]
		*out = chatMessage{Role: m.Role, ToolCallID: m.ToolCallID, ToolCalls: m.ToolCalls}
		if m.Content != "" || m.Role == "tool" {
			out.Content = &m.Content
		}
		if m.Role != "assistant" || r.mode == config.ThinkingReplayOff || (r.deepSeek && !hasTools) ||
			(r.mode == config.ThinkingReplayToolCalls && len(m.ToolCalls) == 0) {
			continue
		}
		if m.Thinking != nil && m.Thinking.Source == r.source {
			if r.encrypted {
				out.EncryptedContent = m.Thinking.EncryptedContent
			} else {
				out.ReasoningContent = m.Thinking.ReasoningContent
			}
		}
		if r.deepSeek && out.ReasoningContent == nil {
			// DeepSeek expects the field even on non-thinking assistant turns in mixed history.
			empty := ""
			out.ReasoningContent = &empty
		}
		sentThinking = sentThinking || out.EncryptedContent != "" || (out.ReasoningContent != nil && *out.ReasoningContent != "")
	}
	return messages, sentThinking
}
