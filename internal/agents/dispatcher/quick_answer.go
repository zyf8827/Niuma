package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"unicode/utf8"

	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/tool"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/store"
)

type kbSearchTool struct {
	kb         *builtin.Service
	projectKey string
}

func (t *kbSearchTool) Name() string { return "kb_search" }
func (t *kbSearchTool) Description() string {
	return "在当前项目公共知识库中检索已知问题、FAQ 与确定解决方案"
}
func (t *kbSearchTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *kbSearchTool) Yields() bool                { return false }
func (t *kbSearchTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"top_k":{"type":"integer","minimum":1,"maximum":10,"default":5}},"required":["query"]}`)
}
func (t *kbSearchTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if strings.TrimSpace(in.Query) == "" {
		return tool.Result{Output: "query is required", IsError: true}, nil
	}
	topK := in.TopK
	if topK <= 0 {
		topK = 5
	}
	if topK > 10 {
		topK = 10
	}
	hits, err := t.kb.Search(t.projectKey, in.Query, topK, false)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	b, _ := json.Marshal(hits)
	return tool.Result{Output: string(b)}, nil
}

type kbReadTool struct {
	kb         *builtin.Service
	projectKey string
}

func (t *kbReadTool) Name() string { return "kb_read" }
func (t *kbReadTool) Description() string {
	return "按路径读取项目知识库完整 Markdown 条目以核对具体解决步骤"
}
func (t *kbReadTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *kbReadTool) Yields() bool                { return false }
func (t *kbReadTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
}
func (t *kbReadTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	raw, _, err := t.kb.Read(t.projectKey, in.Path)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	return tool.Result{Output: raw}, nil
}

type ticketSearchTool struct {
	store         store.Store
	projectID     string
	publicBaseURL string
}

func (t *ticketSearchTool) Name() string { return "ticket_search" }
func (t *ticketSearchTool) Description() string {
	return "按关键词检索本项目已答复、已确认问题或已关闭的相似历史工单，返回非技术处理建议、修复版本与工单链接"
}
func (t *ticketSearchTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *ticketSearchTool) Yields() bool                { return false }
func (t *ticketSearchTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","minLength":1,"maxLength":200},"top_k":{"type":"integer","minimum":1,"maximum":10,"default":5}},"required":["query"],"additionalProperties":false}`)
}

func (t *ticketSearchTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	if t.projectID == "" {
		return tool.Result{}, errors.New("缺少当前项目")
	}
	var in struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: "相似工单检索参数无效", IsError: true}, nil
	}
	query := strings.ToLower(strings.TrimSpace(in.Query))
	if query == "" || utf8.RuneCountInString(query) > 200 {
		return tool.Result{Output: "检索关键词须为 1 至 200 个字符", IsError: true}, nil
	}
	limit := in.TopK
	if limit <= 0 {
		limit = 5
	}
	if limit > 10 {
		limit = 10
	}

	tickets, err := t.store.ListTickets(ctx, store.TicketFilter{ProjectID: t.projectID})
	if err != nil {
		return tool.Result{Output: "无法读取历史工单", IsError: true}, nil
	}

	terms := strings.Fields(query)
	type scoredHit struct {
		score int
		item  struct {
			TicketID     string `json:"ticket_id"`
			TicketNumber string `json:"ticket_number"`
			Title        string `json:"title"`
			Status       string `json:"status"`
			IssueKind    string `json:"issue_kind,omitempty"`
			Summary      string `json:"summary,omitempty"`
			UserAdvice   string `json:"user_advice,omitempty"`
			FixedVersion string `json:"fixed_version,omitempty"`
			URL          string `json:"url,omitempty"`
		}
	}

	var matched []scoredHit
	for _, tk := range tickets {
		if tk == nil || tk.ProjectID != t.projectID {
			continue
		}
		switch tk.Resolution {
		case "invalid", "waiting_info_timeout", "unresolved", "duplicate":
			continue
		}
		if tk.Status != domain.TicketStatusAnswered &&
			tk.Status != domain.TicketStatusConfirmedIssue &&
			tk.Status != domain.TicketStatusClosed {
			continue
		}
		userAdvice := ""
		aiSummary := ""
		if tk.AIConclusion != nil {
			userAdvice = strings.TrimSpace(tk.AIConclusion.UserAdvice)
			aiSummary = strings.TrimSpace(tk.AIConclusion.Summary)
		}
		human := strings.TrimSpace(tk.HumanConclusionMD)
		if userAdvice == "" {
			userAdvice = human
		}
		if userAdvice == "" {
			userAdvice = aiSummary
		}

		haystack := strings.ToLower(strings.Join([]string{
			tk.Number, tk.Title, tk.Summary, userAdvice, aiSummary, tk.FixedVersion,
		}, "\n"))
		score := 0
		if strings.Contains(haystack, query) {
			score += 3
		}
		for _, term := range terms {
			if term != "" && strings.Contains(haystack, term) {
				score++
			}
		}
		if score == 0 {
			continue
		}
		if userAdvice != "" {
			score++
		}

		var sh scoredHit
		sh.score = score
		sh.item.TicketID = tk.ID
		sh.item.TicketNumber = trimRunes(strings.TrimSpace(tk.Number), 80)
		sh.item.Title = trimRunes(strings.TrimSpace(tk.Title), 160)
		sh.item.Status = string(tk.Status)
		if tk.IssueKind != "" && tk.IssueKind != domain.IssueKindNone {
			sh.item.IssueKind = string(tk.IssueKind)
		}
		sh.item.Summary = trimRunes(strings.TrimSpace(tk.Summary), 240)
		sh.item.UserAdvice = trimRunes(userAdvice, 360)
		sh.item.FixedVersion = trimRunes(strings.TrimSpace(tk.FixedVersion), 80)
		sh.item.URL = config.PublicTicketURL(t.publicBaseURL, tk.ID)
		matched = append(matched, sh)
	}

	sort.SliceStable(matched, func(i, j int) bool {
		return matched[i].score > matched[j].score
	})
	if len(matched) > limit {
		matched = matched[:limit]
	}

	out := make([]any, 0, len(matched))
	for _, m := range matched {
		out = append(out, m.item)
	}
	b, _ := json.Marshal(out)
	return tool.Result{Output: string(b)}, nil
}

func trimRunes(value string, maxRunes int) string {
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
