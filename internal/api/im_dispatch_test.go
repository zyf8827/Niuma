package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"niuma/internal/config"
	"strings"
	"testing"
)

// configureMockDispatcherLLM wires a deterministic mock OpenAI server for dispatcher tests:
// if the user message mentions an open ticket number on the board it calls append_to_ticket,
// otherwise it calls create_ticket using the inbound text as title, followed by reply.
func configureMockDispatcherLLM(t *testing.T, sysCfg *config.Config) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")

		var sysText, userText, lastToolOut string
		hasTool := false
		for _, m := range req.Messages {
			s, _ := m.Content.(string)
			switch m.Role {
			case "system":
				sysText = s
			case "user":
				userText = s
			case "tool":
				hasTool = true
				lastToolOut = s
			}
		}
		if hasTool {
			var res struct {
				TicketID     string `json:"ticket_id"`
				TicketNumber string `json:"ticket_number"`
			}
			_ = json.Unmarshal([]byte(lastToolOut), &res)
			replyArgs, _ := json.Marshal(map[string]any{
				"ticket_id": res.TicketID,
				"text":      "已受理您的反馈，正在为您排查处理。",
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{map[string]any{
							"id": "mock_reply", "type": "function",
							"function": map[string]string{"name": "reply", "arguments": string(replyArgs)},
						}},
					},
				}},
			})
			return
		}

		// Extract the inbound message body after the "收到...消息（...）：\n" line in userText.
		title := strings.TrimSpace(userText)
		if marker := strings.Index(title, "消息（"); marker >= 0 {
			title = title[marker:]
		}
		if idx := strings.Index(title, "\n"); idx >= 0 {
			title = strings.TrimSpace(title[idx+1:])
		}
		if title == "" {
			title = "钉钉反馈"
		}

		// Check if the inbound message references any open ticket number listed on the workbench board ("- NUM (ID:tkt_...)").
		boardText := sysText + "\n" + userText
		for _, line := range strings.Split(boardText, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "- ") || !strings.Contains(line, "(ID:") {
				continue
			}
			rest := strings.TrimPrefix(line, "- ")
			sp := strings.Index(rest, " (ID:")
			if sp <= 0 {
				continue
			}
			num := strings.TrimSpace(rest[:sp])
			idPart := rest[sp+len(" (ID:"):]
			end := strings.Index(idPart, ")")
			if end <= 0 {
				continue
			}
			tkID := idPart[:end]
			if num != "" && strings.Contains(title, num) {
				appendArgs, _ := json.Marshal(map[string]any{"ticket_id": tkID, "text": title})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{
						"finish_reason": "tool_calls",
						"message": map[string]any{
							"role": "assistant",
							"tool_calls": []any{map[string]any{
								"id": "mock_append", "type": "function",
								"function": map[string]string{"name": "append_to_ticket", "arguments": string(appendArgs)},
							}},
						},
					}},
				})
				return
			}
		}

		createArgs, _ := json.Marshal(map[string]any{"title": title, "summary": title})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "mock_create", "type": "function",
						"function": map[string]string{"name": "create_ticket", "arguments": string(createArgs)},
					}},
				},
			}},
		})
	}))
	t.Cleanup(srv.Close)

	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.RoleDefaultProfiles["dispatcher"] = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: srv.URL, APIKey: "secret-key"}
}
