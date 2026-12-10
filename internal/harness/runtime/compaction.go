package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"niuma/internal/harness/llm"
)

// Structured compaction prompt adapted from pi's durable/src/harness/compaction.ts & coding-agent/compaction/utils.ts.
const compactionSystemPrompt = `You are a context summarization assistant for a technical support agent.
Read the conversation history and produce a concise structured checkpoint summary so the agent can seamlessly continue investigating.
Do NOT continue the conversation. ONLY output the structured summary.`

const compactionUserPromptTemplate = `Summarize the earlier investigation turns below into a structured checkpoint.
If the history starts with an earlier summary, preserve its verified facts and fold the newer turns into it.
Preserve exact file paths, line numbers, commit SHAs, log excerpts, and error messages.

Use this EXACT format:

## Goal
[What issue is being investigated]

## Verified Facts & Evidence
- [Exact file paths, line numbers, log snippets, or KB references already verified]

## Progress
### Done
- [x] [Completed checks]
### In Progress / Hypotheses
- [ ] [Active checks]
### Blocked / Gaps
- [Missing evidence or pending inputs]

## Next Steps
1. [Immediate next action]

Conversation to compact:
%s`

type CompactionConfig struct {
	MaxContextTokens int     // Trigger compaction against this window; 0 disables
	KeepRecentTokens int     // Trailing token budget kept verbatim (default 20000)
	TriggerRatio     float64 // Fraction of the window that starts compaction (default 0.70)
}

type FileOps struct {
	Read     map[string]bool
	Modified map[string]bool
}

func newFileOps() *FileOps {
	return &FileOps{Read: map[string]bool{}, Modified: map[string]bool{}}
}

func extractFileOps(msgs []llm.Message) *FileOps {
	ops := newFileOps()
	for _, m := range msgs {
		// Carry forward previous <read-files> and <modified-files> tags from earlier compactions.
		if m.Role == "user" && strings.Contains(m.Content, "<summary>") {
			parseXMLTagLines(m.Content, "read-files", ops.Read)
			parseXMLTagLines(m.Content, "modified-files", ops.Modified)
		}
		if m.Role != "assistant" {
			continue
		}
		for _, tc := range m.ToolCalls {
			var args map[string]any
			if json.Unmarshal([]byte(tc.Function.Arguments), &args) != nil {
				continue
			}
			p, _ := args["path"].(string)
			if p == "" {
				continue
			}
			switch tc.Function.Name {
			case "read", "kb_read":
				ops.Read[p] = true
			case "write", "edit":
				ops.Modified[p] = true
			}
		}
	}
	return ops
}

func parseXMLTagLines(text, tag string, dst map[string]bool) {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	start := strings.Index(text, openTag)
	if start == -1 {
		return
	}
	rest := text[start+len(openTag):]
	end := strings.Index(rest, closeTag)
	if end == -1 {
		return
	}
	for _, line := range strings.Split(rest[:end], "\n") {
		if t := strings.TrimSpace(line); t != "" {
			dst[t] = true
		}
	}
}

func formatFileOps(ops *FileOps) string {
	var readOnly, modified []string
	for p := range ops.Modified {
		modified = append(modified, p)
	}
	for p := range ops.Read {
		if !ops.Modified[p] {
			readOnly = append(readOnly, p)
		}
	}
	sort.Strings(readOnly)
	sort.Strings(modified)

	var sections []string
	if len(readOnly) > 0 {
		sections = append(sections, "<read-files>\n"+strings.Join(readOnly, "\n")+"\n</read-files>")
	}
	if len(modified) > 0 {
		sections = append(sections, "<modified-files>\n"+strings.Join(modified, "\n")+"\n</modified-files>")
	}
	if len(sections) == 0 {
		return ""
	}
	return "\n\n" + strings.Join(sections, "\n\n")
}

// EstimateMessageTokens estimates tokens for a single message (~3 bytes/token conservative for mixed CJK/ASCII).
func EstimateMessageTokens(m llm.Message) int {
	b := len(m.Content) + 16
	if m.Thinking != nil {
		b += len(m.Thinking.EncryptedContent)
		if m.Thinking.ReasoningContent != nil {
			b += len(*m.Thinking.ReasoningContent)
		}
	}
	for _, tc := range m.ToolCalls {
		b += len(tc.Function.Name) + len(tc.Function.Arguments) + 16
	}
	return b/3 + 1
}

// EstimateContextTokens uses the last real provider usage when available plus estimated trailing messages (pi pattern).
func EstimateContextTokens(msgs []llm.Message, lastUsageTokens, lastUsageMsgIdx int) int {
	if lastUsageTokens > 0 && lastUsageMsgIdx >= 0 && lastUsageMsgIdx < len(msgs) {
		total := lastUsageTokens
		for i := lastUsageMsgIdx + 1; i < len(msgs); i++ {
			total += EstimateMessageTokens(msgs[i])
		}
		return total
	}
	total := 0
	for _, m := range msgs {
		total += EstimateMessageTokens(m)
	}
	return total
}

func serializeForSummary(msgs []llm.Message) string {
	var parts []string
	for _, m := range msgs {
		switch m.Role {
		case "user":
			if strings.TrimSpace(m.Content) != "" {
				parts = append(parts, "[User]: "+m.Content)
			}
		case "assistant":
			if strings.TrimSpace(m.Content) != "" {
				parts = append(parts, "[Assistant]: "+m.Content)
			}
			if len(m.ToolCalls) > 0 {
				var calls []string
				for _, tc := range m.ToolCalls {
					calls = append(calls, fmt.Sprintf("%s(%s)", tc.Function.Name, tc.Function.Arguments))
				}
				parts = append(parts, "[Assistant tool calls]: "+strings.Join(calls, "; "))
			}
		case "tool":
			content := m.Content
			if len(content) > 2000 {
				content = content[:2000] + fmt.Sprintf("\n[... %d more bytes truncated]", len(content)-2000)
			}
			parts = append(parts, "[Tool result]: "+content)
		}
	}
	return strings.Join(parts, "\n\n")
}

// CompactIfNeeded compacts old prefix into a structured <summary> with <read-files>/<modified-files> tracking
// when estimated context exceeds TriggerRatio of MaxContextTokens (default 70%), keeping KeepRecentTokens verbatim.
func CompactIfNeeded(ctx context.Context, provider llm.Provider, profileName string, msgs []llm.Message, lastUsageTokens, lastUsageMsgIdx int, cfg CompactionConfig) ([]llm.Message, bool, error) {
	if cfg.MaxContextTokens <= 0 || provider == nil {
		return msgs, false, nil
	}
	ratio := cfg.TriggerRatio
	if ratio <= 0 || ratio >= 1 {
		ratio = 0.70
	}
	threshold := int(float64(cfg.MaxContextTokens) * ratio)
	if EstimateContextTokens(msgs, lastUsageTokens, lastUsageMsgIdx) < threshold {
		return msgs, false, nil
	}
	return compactMessages(ctx, provider, profileName, msgs, cfg, false)
}

// ForceCompact aggressively compacts older conversation history regardless of token estimation thresholds,
// used to recover when a provider rejects a request with ErrContextLengthExceeded.
func ForceCompact(ctx context.Context, provider llm.Provider, profileName string, msgs []llm.Message, cfg CompactionConfig) ([]llm.Message, bool, error) {
	if provider == nil || len(msgs) <= 2 {
		return msgs, false, nil
	}
	return compactMessages(ctx, provider, profileName, msgs, cfg, true)
}

func compactMessages(ctx context.Context, provider llm.Provider, profileName string, msgs []llm.Message, cfg CompactionConfig, force bool) ([]llm.Message, bool, error) {
	keepBudget := cfg.KeepRecentTokens
	if keepBudget <= 0 {
		keepBudget = 20000
	}
	cut := findCompactionCut(msgs, keepBudget)
	if force && (cut <= 1 || cut >= len(msgs)) {
		totalEst := EstimateContextTokens(msgs, 0, -1)
		cut = findCompactionCut(msgs, max(1, totalEst/2))
		if cut <= 1 || cut >= len(msgs) {
			cut = 2
			for cut < len(msgs) && msgs[cut].Role == "tool" {
				cut++
			}
		}
	}
	if cut <= 1 || cut >= len(msgs) {
		return msgs, false, nil
	}

	toCompact := msgs[1:cut]
	ops := extractFileOps(toCompact)
	transcript := serializeForSummary(toCompact)

	resp, err := provider.Chat(ctx, llm.ChatRequest{
		ProfileName: profileName,
		Messages: []llm.Message{
			{Role: "system", Content: compactionSystemPrompt},
			{Role: "user", Content: fmt.Sprintf(compactionUserPromptTemplate, transcript)},
		},
	})
	if err != nil && force && errors.Is(err, llm.ErrContextLengthExceeded) && len(transcript) > 16000 {
		clipped := transcript[:8000] + "\n...[middle compacted]...\n" + transcript[len(transcript)-8000:]
		resp, err = provider.Chat(ctx, llm.ChatRequest{
			ProfileName: profileName,
			Messages: []llm.Message{
				{Role: "system", Content: compactionSystemPrompt},
				{Role: "user", Content: fmt.Sprintf(compactionUserPromptTemplate, clipped)},
			},
		})
	}
	if err != nil {
		return msgs, false, err
	}

	summaryBody := strings.TrimSpace(resp.Message.Content) + formatFileOps(ops)
	summaryMsg := llm.Message{
		Role:    "user",
		Content: "The investigation history before this point was compacted into the following structured checkpoint:\n\n<summary>\n" + summaryBody + "\n</summary>",
	}
	compacted := make([]llm.Message, 0, 2+len(msgs)-cut)
	compacted = append(compacted, msgs[0], summaryMsg)
	compacted = append(compacted, msgs[cut:]...)
	return compacted, true, nil
}

func findCompactionCut(msgs []llm.Message, keepBudget int) int {
	// Walk backwards from end accumulating up to keepBudget tokens to find cut point.
	cut := len(msgs)
	acc := 0
	for i := len(msgs) - 1; i > 1; i-- {
		tok := EstimateMessageTokens(msgs[i])
		if acc+tok > keepBudget && cut < len(msgs) {
			break
		}
		acc += tok
		cut = i
	}
	// Never start kept suffix on a tool result (must keep its preceding assistant toolCall message).
	for cut > 1 && cut < len(msgs) && msgs[cut].Role == "tool" {
		cut--
	}
	return cut
}
