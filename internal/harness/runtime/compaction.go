package runtime

import (
	"context"
	"fmt"
	"strings"

	"mendora/internal/harness/llm"
)

// Structured compaction prompt adapted from pi's durable/src/harness/compaction.ts,
// preserving exact file paths, function names, commit SHAs, and verified evidence.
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
	MaxContextTokens int // Trigger compaction when estimated tokens exceed 70% of this; 0 disables
	KeepRecentMsgs   int // Number of trailing messages kept verbatim (default 6)
}

// EstimateTokens provides a fast UTF-8 / CJK-aware token estimate (~2.5 bytes per token conservatively).
func EstimateTokens(msgs []llm.Message) int {
	totalBytes := 0
	for _, m := range msgs {
		totalBytes += len(m.Content) + 16
		for _, tc := range m.ToolCalls {
			totalBytes += len(tc.Function.Name) + len(tc.Function.Arguments) + 16
		}
	}
	return totalBytes/3 + 1
}

// CompactIfNeeded compacts old conversation prefix into a structured <summary> message when
// estimated tokens exceed 70% of cfg.MaxContextTokens, preserving system prompt and recent turns.
func CompactIfNeeded(ctx context.Context, provider llm.Provider, profileName string, msgs []llm.Message, cfg CompactionConfig) ([]llm.Message, bool, error) {
	if cfg.MaxContextTokens <= 0 || provider == nil {
		return msgs, false, nil
	}
	threshold := int(float64(cfg.MaxContextTokens) * 0.70)
	if EstimateTokens(msgs) < threshold {
		return msgs, false, nil
	}
	keep := cfg.KeepRecentMsgs
	if keep <= 0 {
		keep = 6
	}
	// Must keep system prompt (index 0) + at least `keep` trailing messages, and cut on a non-tool boundary.
	if len(msgs) <= keep+2 {
		return msgs, false, nil
	}
	cut := len(msgs) - keep
	for cut > 1 && msgs[cut].Role == "tool" {
		cut--
	}
	if cut <= 1 {
		return msgs, false, nil
	}

	var transcript strings.Builder
	for _, m := range msgs[1:cut] {
		content := m.Content
		if len(content) > 2000 {
			content = content[:2000] + "... [truncated]"
		}
		fmt.Fprintf(&transcript, "[%s]: %s\n", m.Role, content)
	}

	resp, err := provider.Chat(ctx, llm.ChatRequest{
		ProfileName: profileName,
		Messages: []llm.Message{
			{Role: "system", Content: compactionSystemPrompt},
			{Role: "user", Content: fmt.Sprintf(compactionUserPromptTemplate, transcript.String())},
		},
	})
	if err != nil {
		return msgs, false, err
	}

	summaryMsg := llm.Message{
		Role:    "user",
		Content: "The investigation history before this point was compacted into the following structured checkpoint:\n\n<summary>\n" + strings.TrimSpace(resp.Message.Content) + "\n</summary>",
	}
	compacted := make([]llm.Message, 0, 2+len(msgs)-cut)
	compacted = append(compacted, msgs[0], summaryMsg)
	compacted = append(compacted, msgs[cut:]...)
	return compacted, true, nil
}
