package ticketagent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"unicode/utf8"

	"niuma/internal/domain"
	"niuma/internal/harness/tool"
	"niuma/internal/store"
)

type ticketSearchTool struct {
	store     store.Store
	projectID string
	ticketID  string
	seen      *sync.Map
}

func (t *ticketSearchTool) Name() string { return "ticket_search" }
func (t *ticketSearchTool) Description() string {
	return "按字面关键词查找本项目已关闭的历史工单，mode=similar_resolved 按现象查找已解决工单，返回有限的结论摘要与解决版本。结果只是排查线索，不能作为结论证据"
}
func (t *ticketSearchTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *ticketSearchTool) Yields() bool                { return false }
func (t *ticketSearchTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string","enum":["similar_resolved"]},"query":{"type":"string","minLength":1,"maxLength":200},"top_k":{"type":"integer","minimum":1,"maximum":10,"default":5}},"required":["query"],"additionalProperties":false}`)
}

func (t *ticketSearchTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	if t.projectID == "" {
		return tool.Result{}, errors.New("缺少当前项目")
	}
	var in struct {
		Query string `json:"query"`
		Mode  string `json:"mode"`
		TopK  int    `json:"top_k"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{}, errors.New("历史工单检索参数无效")
	}
	query := strings.ToLower(strings.TrimSpace(in.Query))
	if query == "" || utf8.RuneCountInString(query) > 200 {
		return tool.Result{}, errors.New("检索关键词须为 1 至 200 个字符")
	}
	if in.TopK <= 0 {
		in.TopK = 5
	}
	limit := min(in.TopK, 10)
	if in.Mode == "similar_resolved" {
		hits, err := t.similarResolved(ctx, query, limit)
		if err != nil {
			return tool.Result{}, err
		}
		for _, hit := range hits {
			if t.seen != nil {
				t.seen.Store(hit.ID, hit)
			}
		}
		output, err := json.Marshal(hits)
		return tool.Result{Output: string(output)}, err
	}

	// shortcut: scans project history, switch to an indexed query when needed for large histories.
	// TicketFilter.Query stays empty: store query is not a literal match and also searches reporter names.
	tickets, err := t.store.ListTickets(ctx, store.TicketFilter{ProjectID: t.projectID, Status: domain.TicketStatusClosed})
	if err != nil {
		return tool.Result{}, errors.New("无法读取历史工单")
	}
	type hit struct {
		Number       string `json:"number"`
		Title        string `json:"title"`
		Summary      string `json:"summary,omitempty"`
		Conclusion   string `json:"conclusion,omitempty"`
		FixedVersion string `json:"fixed_version,omitempty"`
	}
	hits := make([]hit, 0, limit)
	for _, tk := range tickets {
		if tk.ProjectID != t.projectID || tk.Status != domain.TicketStatusClosed || tk.ID == t.ticketID {
			continue
		}
		number := strings.TrimSpace(tk.Number)
		title := strings.TrimSpace(tk.Title)
		summary := strings.TrimSpace(tk.Summary)
		fixed := strings.TrimSpace(tk.FixedVersion)
		human := strings.TrimSpace(tk.HumanConclusionMD)
		aiSummary, phenomenon := "", ""
		if tk.AIConclusion != nil {
			aiSummary = strings.TrimSpace(tk.AIConclusion.Summary)
			phenomenon = strings.TrimSpace(tk.AIConclusion.ProblemPhenomenon)
		}
		// Show the human conclusion when it exists. The AI summary remains searchable, but root cause and other private notes do not.
		conclusion := human
		if conclusion == "" {
			conclusion = aiSummary
		}
		if !historyFieldMatch(query, number, title, summary, phenomenon, human, aiSummary, fixed) {
			continue
		}
		if phenomenon != "" {
			summary = phenomenon
		}
		hits = append(hits, hit{
			Number:       historyExcerpt(number, 80),
			Title:        historyExcerpt(title, 160),
			Summary:      historyExcerpt(summary, 280),
			Conclusion:   historyExcerpt(conclusion, 320),
			FixedVersion: historyExcerpt(fixed, 80),
		})
		if len(hits) == limit {
			break
		}
	}
	output, err := json.Marshal(hits)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Result{Output: string(output)}, nil
}

func historyFieldMatch(query string, fields ...string) bool {
	for _, field := range fields {
		if field != "" && strings.Contains(strings.ToLower(field), query) {
			return true
		}
	}
	return false
}

// historyExcerpt keeps at most maxRunes, using the last rune for an ellipsis when it must cut.
func historyExcerpt(value string, maxRunes int) string {
	count := 0
	for i := range value {
		if count == maxRunes-1 {
			_, width := utf8.DecodeRuneInString(value[i:])
			if i+width < len(value) {
				return value[:i] + "…"
			}
			break
		}
		count++
	}
	return value
}
