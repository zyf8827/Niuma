package curator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/harness/memory"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/store"
)

type Action struct {
	Op      string `json:"op"` // ADD | UPDATE | DELETE | NOOP
	Path    string `json:"path"`
	Content string `json:"content,omitempty"`
	Reason  string `json:"reason"`
}

type Curator struct {
	store    store.Store
	kb       *builtin.Service
	mem      *memory.Manager
	provider llm.Provider
}

func New(st store.Store, kb *builtin.Service, mem *memory.Manager, provider llm.Provider) *Curator {
	return &Curator{store: st, kb: kb, mem: mem, provider: provider}
}

// CurateTicket extracts reusable public knowledge from a closed ticket (Mem0 ADD/UPDATE/DELETE/NOOP).
func (c *Curator) CurateTicket(ctx context.Context, prj *domain.Project, tk *domain.Ticket, profileName string) ([]Action, error) {
	if tk.Kind == "quick" || tk.Resolution == "invalid" {
		return nil, nil
	}
	existing, _ := c.kb.Search(prj.Key, tk.Title+" "+tk.Summary, 5, false)
	existingJSON, _ := json.Marshal(existing)
	tkJSON, _ := json.Marshal(tk)

	sys := "你是 Mendora 的总结 Agent（Curator）。请从已关闭工单中提炼可复用的客观知识（FAQ / Runbook / Known Issue），输出严格 JSON 数组：[{\"op\":\"ADD|UPDATE|DELETE|NOOP\",\"path\":\"faq/xxx.md\",\"content\":\"...\",\"reason\":\"...\"}]。人工结论与解决版本权重最高。"
	user := fmt.Sprintf("工单详情：\n%s\n\n已有相似知识条目：\n%s", tkJSON, existingJSON)

	resp, err := c.provider.Chat(ctx, llm.ChatRequest{
		ProfileName: profileName,
		Messages: []llm.Message{
			{Role: "system", Content: sys},
			{Role: "user", Content: user},
		},
	})
	if err != nil {
		return nil, err
	}

	var actions []Action
	raw := extractJSONArray(resp.Message.Content)
	if err := json.Unmarshal([]byte(raw), &actions); err != nil {
		return nil, fmt.Errorf("parse curator actions: %w", err)
	}

	for _, a := range actions {
		switch strings.ToUpper(a.Op) {
		case "ADD", "UPDATE":
			if a.Path != "" && a.Content != "" {
				_, err = c.kb.Write(prj.Key, a.Path, a.Content, "curator", fmt.Sprintf("%s (%s)", a.Reason, tk.Number))
				if err != nil {
					return actions, err
				}
			}
		case "DELETE":
			if a.Path != "" {
				_, _ = c.kb.Delete(prj.Key, a.Path, "curator", fmt.Sprintf("%s (%s)", a.Reason, tk.Number))
			}
		}
	}
	return actions, nil
}

// ReflectRoleMemory updates ONLY the Learned section of an Agent role's MEMORY.md from recent tickets,
// preserving the Pinned section byte-for-byte via memory.Manager.SaveReflection.
func (c *Curator) ReflectRoleMemory(ctx context.Context, prj *domain.Project, role domain.AgentRole, sampleTickets []*domain.Ticket, profileName string) (string, error) {
	current, err := c.mem.Read(prj.Key, role)
	if err != nil {
		return "", err
	}
	sec := memory.Parse(current)
	maxChars := prj.AgentConfig.Memory.MaxCharsPerRole
	if maxChars <= 0 {
		maxChars = 4000
	}

	var nums, ids []string
	var summaryBuf strings.Builder
	for _, t := range sampleTickets {
		nums = append(nums, t.Number)
		ids = append(ids, t.ID)
		fmt.Fprintf(&summaryBuf, "- %s (%s/%s): %s | 人工结论: %s\n", t.Number, t.Status, t.HandlingMode, t.Title, t.HumanConclusionMD)
	}

	sys := fmt.Sprintf("你是 Mendora 的行为记忆反思器。请根据近期工单样本，更新 %s Agent 的「自动沉淀经验（Learned）」区块。只输出更新后的 Learned 区块纯 Markdown 列表，不要修改或输出 Pinned 区块，总字数控制在 %d 字以内。", role, maxChars/2)
	user := fmt.Sprintf("当前 Learned 区块：\n%s\n\n近期样本工单：\n%s", sec.Learned, summaryBuf.String())

	ctx = llm.WithCallAttr(ctx, llm.CallAttr{
		ProjectID: prj.ID,
		Role:      string(domain.AgentRoleMemoryReflect),
	})
	resp, err := c.provider.Chat(ctx, llm.ChatRequest{
		ProfileName: profileName,
		Messages: []llm.Message{
			{Role: "system", Content: sys},
			{Role: "user", Content: user},
		},
	})
	if err != nil {
		return "", err
	}

	proposed := memory.Render(role, maxChars, sec.Pinned, strings.TrimSpace(resp.Message.Content), time.Now().UTC())
	commit, err := c.mem.SaveReflection(ctx, prj.Key, role, current, proposed, maxChars, nums)
	if err != nil {
		return "", err
	}
	err = c.store.RecordMemoryChange(ctx, &domain.AgentMemoryChange{
		ID:              domain.NewID("mchg"),
		ProjectID:       prj.ID,
		Role:            role,
		GitCommit:       commit,
		SourceTicketIDs: ids,
		Actor:           "reflection",
		Summary:         fmt.Sprintf("反思更新 Learned 区块（基于 %d 单）", len(nums)),
		CreatedAt:       time.Now().UTC(),
	})
	return commit, err
}

func extractJSONArray(s string) string {
	s = strings.TrimSpace(s)
	start := strings.Index(s, "[")
	end := strings.LastIndex(s, "]")
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}
