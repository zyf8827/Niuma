package curator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"niuma/internal/agents/kbspec"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/memory"
	"niuma/internal/harness/runtime"
	"niuma/internal/harness/tool"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/repo"
	"niuma/internal/ticket"
)

type RepoChange struct {
	RepoName    string   `json:"repo_name"`
	PrevBranch  string   `json:"prev_branch,omitempty"`
	CurrBranch  string   `json:"curr_branch"`
	PrevCommit  string   `json:"prev_commit,omitempty"`
	CurrCommit  string   `json:"curr_commit"`
	AddedTags   []string `json:"added_tags,omitempty"`
	RemovedTags []string `json:"removed_tags,omitempty"`
	CommitLog   string   `json:"commit_log,omitempty"`
	Changed     bool     `json:"changed"`
}

type UnresolvedDoc struct {
	Path    string `json:"path"`
	Title   string `json:"title"`
	Reason  string `json:"reason"`
	Content string `json:"content"`
}

type ReleaseReviewRequest struct {
	Project          *domain.Project
	ProfileName      string
	ModelName        string
	MaxContextTokens int
	KeepRecentTokens int
	TriggerRatio     float64
	Limits           runtime.Limits
	Repos            *repo.Service
	RepoChanges      []RepoChange
	RepoInventory    []string
	UnresolvedDocs   []UnresolvedDoc
	ConfirmedTickets []*domain.Ticket
	ExtraTools       []tool.Tool
	OnEvent          func(ev *domain.AgentEvent)
}

type ReleaseReviewResult struct {
	RunID          string
	Summary        string
	UpdatedDocs    []string
	FixedTicketIDs []string
	NotedTicketIDs []string
	StopReason     string
}

// DiffRepoStates compares previous and current repository branch snapshots and reports per-repo changes.
func DiffRepoStates(prev, curr []domain.RepoBranchState) ([]RepoChange, bool) {
	prevByName := make(map[string]domain.RepoBranchState, len(prev))
	for _, p := range prev {
		prevByName[p.RepoName] = p
	}
	sortedCurr := slices.Clone(curr)
	slices.SortFunc(sortedCurr, func(a, b domain.RepoBranchState) int {
		return strings.Compare(a.RepoName, b.RepoName)
	})

	changes := make([]RepoChange, 0, len(sortedCurr))
	anyChanged := false
	for _, c := range sortedCurr {
		p, existed := prevByName[c.RepoName]
		if !existed {
			anyChanged = true
			changes = append(changes, RepoChange{
				RepoName:   c.RepoName,
				CurrBranch: c.Branch,
				CurrCommit: c.Commit,
				AddedTags:  slices.Clone(c.Tags),
				Changed:    true,
			})
			continue
		}
		branchChanged := p.Branch != c.Branch
		commitChanged := p.Commit != c.Commit
		addedTags, removedTags := diffSortedStrings(p.Tags, c.Tags)
		changed := branchChanged || commitChanged || len(addedTags) > 0 || len(removedTags) > 0
		if changed {
			anyChanged = true
		}
		changes = append(changes, RepoChange{
			RepoName:    c.RepoName,
			PrevBranch:  p.Branch,
			CurrBranch:  c.Branch,
			PrevCommit:  p.Commit,
			CurrCommit:  c.Commit,
			AddedTags:   addedTags,
			RemovedTags: removedTags,
			Changed:     changed,
		})
	}
	return changes, anyChanged
}

func diffSortedStrings(prev, curr []string) (added, removed []string) {
	pSet := make(map[string]bool, len(prev))
	for _, s := range prev {
		pSet[s] = true
	}
	cSet := make(map[string]bool, len(curr))
	for _, s := range curr {
		cSet[s] = true
		if !pSet[s] {
			added = append(added, s)
		}
	}
	for _, s := range prev {
		if !cSet[s] {
			removed = append(removed, s)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}

var unresolvedKeywords = []string{"未修复", "修复中", "未解决", "待解决", "待修复", "未发版"}

var statusLinePrefixes = []string{"- 状态：", "- 状态:", "* 状态：", "* 状态:", "状态：", "状态:"}

// FindUnresolvedKBDocs collects active, non-suspended KB entries marked as unresolved or pending fix.
func FindUnresolvedKBDocs(kb *builtin.Service, projectKey string) ([]UnresolvedDoc, error) {
	if kb == nil {
		return nil, nil
	}
	docs, err := kb.ListTree(projectKey)
	if err != nil {
		return nil, err
	}
	var out []UnresolvedDoc
	for _, d := range docs {
		if d.Meta.Status == "deprecated" || kb.IsSuspended(projectKey, d.Path) {
			continue
		}
		raw, meta, err := kb.Read(projectKey, d.Path)
		if err != nil {
			continue
		}
		if ok, reason := classifyUnresolvedKBDoc(d.Path, raw); ok {
			title := meta.Title
			if title == "" {
				title = d.Meta.Title
			}
			out = append(out, UnresolvedDoc{
				Path:    d.Path,
				Title:   title,
				Reason:  reason,
				Content: raw,
			})
		}
	}
	return out, nil
}

func classifyUnresolvedKBDoc(path, raw string) (bool, string) {
	var fm struct {
		Type     string `yaml:"type"`
		Title    string `yaml:"title"`
		Status   string `yaml:"status"`
		FixState string `yaml:"fix_state"`
	}
	body := raw
	trimmed := strings.TrimLeft(raw, "\ufeff")
	if strings.HasPrefix(trimmed, "---\n") {
		rest := trimmed[4:]
		if endIdx := strings.Index(rest, "\n---\n"); endIdx >= 0 {
			_ = yaml.Unmarshal([]byte(rest[:endIdx]), &fm)
			body = rest[endIdx+5:]
		}
	}
	if strings.EqualFold(strings.TrimSpace(fm.Status), "deprecated") {
		return false, ""
	}

	switch strings.ToLower(strings.TrimSpace(fm.FixState)) {
	case "open", "fixing":
		return true, "fix_state:" + strings.ToLower(strings.TrimSpace(fm.FixState))
	case "fixed", "by_design", "external":
		return false, ""
	}

	slashPath := filepath.ToSlash(path)
	if strings.HasPrefix(slashPath, "known-issues/") {
		base := filepath.Base(slashPath)
		if strings.HasPrefix(base, "open-") || strings.HasPrefix(base, "fixing-") {
			return true, "filename_prefix"
		}
	}

	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		for _, prefix := range statusLinePrefixes {
			if rest, ok := strings.CutPrefix(t, prefix); ok {
				if containsAnyKeyword(rest, unresolvedKeywords) {
					return true, "body_status"
				}
				break
			}
		}
	}

	if fm.Type == "known_issue" || strings.HasPrefix(slashPath, "known-issues/") {
		if containsAnyKeyword(fm.Title, unresolvedKeywords) {
			return true, "title_status"
		}
	}
	return false, ""
}

func containsAnyKeyword(text string, keywords []string) bool {
	for _, kw := range keywords {
		if strings.Contains(text, kw) {
			return true
		}
	}
	return false
}

// ReviewReleaseIssues runs a multi-step evidence-backed review of unresolved KB entries and
// confirmed_issue tickets after repository branch/tag changes.
func (c *Curator) ReviewReleaseIssues(ctx context.Context, req ReleaseReviewRequest) (*ReleaseReviewResult, error) {
	if req.Project == nil {
		return nil, errors.New("project is required")
	}

	now := time.Now().UTC()
	runID := domain.NewID("arun")
	run := &domain.AgentRun{
		ID:        runID,
		ProjectID: req.Project.ID,
		Role:      domain.AgentRoleCurator,
		Model:     req.ModelName,
		Trigger:   "release.recheck",
		Status:    "running",
		StartedAt: now,
	}
	if err := c.store.CreateAgentRun(ctx, run); err != nil {
		return nil, fmt.Errorf("create agent run: %w", err)
	}

	state := &releaseReviewState{
		projectKey:     req.Project.Key,
		runID:          runID,
		previousByPath: make(map[string]string, len(req.UnresolvedDocs)),
		allowedRepos:   make(map[string]bool, len(req.RepoChanges)),
		candidates:     make(map[string]*domain.Ticket, len(req.ConfirmedTickets)),
	}
	for _, doc := range req.UnresolvedDocs {
		state.previousByPath[doc.Path] = doc.Content
	}
	for _, ch := range req.RepoChanges {
		state.allowedRepos[ch.RepoName] = true
	}
	for _, tk := range req.ConfirmedTickets {
		if tk != nil {
			state.candidates[tk.ID] = tk
		}
	}

	var toolList []tool.Tool
	toolList = append(toolList, req.ExtraTools...)
	if req.Repos != nil && len(req.RepoChanges) > 0 {
		toolList = append(toolList, &releaseGitInspectTool{repos: req.Repos, state: state})
	}
	if c.kb != nil {
		toolList = append(toolList,
			&releaseKBSearchTool{kb: c.kb, projectKey: req.Project.Key},
			&releaseKBReadTool{kb: c.kb, state: state},
			&releaseKBWriteTool{kb: c.kb, state: state},
		)
	}
	if len(req.ConfirmedTickets) > 0 {
		toolList = append(toolList,
			&releaseMarkTicketFixedTool{c: c, state: state},
			&releaseNoteTicketFixingTool{c: c, state: state},
		)
	}
	toolList = append(toolList, &finishReleaseReviewTool{state: state})
	reg := tool.NewRegistry(toolList...)

	limits := req.Limits
	if limits.MaxSteps == 0 {
		limits.MaxSteps = 30
	}
	if limits.MaxTokens == 0 {
		limits.MaxTokens = 400000
	}
	if limits.MaxElapsed <= 0 {
		limits.MaxElapsed = 10 * time.Minute
	}

	compCfg := runtime.CompactionConfig{
		MaxContextTokens: req.MaxContextTokens,
		KeepRecentTokens: req.KeepRecentTokens,
		TriggerRatio:     req.TriggerRatio,
	}

	sysPrompt := c.buildReleaseReviewSystemPrompt(req.Project)
	userPrompt := buildReleaseReviewUserPrompt(req)

	ctx = llm.WithCallAttr(ctx, llm.CallAttr{
		ProjectID: req.Project.ID,
		RunID:     runID,
		Role:      string(domain.AgentRoleCurator),
	})

	runner := runtime.NewRunner(c.provider)
	res, runErr := runner.Run(ctx, runtime.RunRequest{
		RunID:       runID,
		ProfileName: req.ProfileName,
		System:      sysPrompt,
		InitialUser: userPrompt,
		Limits:      limits,
		Compaction:  compCfg,
		Tools:       reg,
		Env: &tool.Env{
			ProjectID: req.Project.ID,
			AgentID:   "release_review_" + req.Project.ID,
		},
		OnEvent: func(ev *domain.AgentEvent) {
			_ = c.store.AppendAgentEvent(ctx, ev)
			if req.OnEvent != nil {
				req.OnEvent(ev)
			}
		},
	})

	ended := time.Now().UTC()
	run.EndedAt = &ended
	if res != nil {
		run.TokensIn = res.TokensIn
		run.TokensOut = res.TokensOut
		run.StopReason = res.StopReason
	}
	if runErr != nil {
		run.Status = "failed"
		if run.StopReason == "" {
			run.StopReason = runErr.Error()
		}
	} else {
		run.Status = "completed"
		if run.StopReason == "" {
			run.StopReason = "completed"
		}
	}
	_ = c.store.UpdateAgentRun(context.WithoutCancel(ctx), run)

	if runErr != nil {
		return nil, runErr
	}

	state.mu.Lock()
	summary := state.summary
	if summary == "" && res != nil {
		summary = strings.TrimSpace(res.FinalText)
	}
	out := &ReleaseReviewResult{
		RunID:          runID,
		Summary:        summary,
		UpdatedDocs:    append([]string(nil), state.updatedDocs...),
		FixedTicketIDs: append([]string(nil), state.fixedTicketIDs...),
		NotedTicketIDs: append([]string(nil), state.notedTicketIDs...),
		StopReason:     run.StopReason,
	}
	state.mu.Unlock()
	return out, nil
}

func (c *Curator) buildReleaseReviewSystemPrompt(prj *domain.Project) string {
	var b strings.Builder
	b.WriteString(`你是 NiuMa 的发版复核与知识沉淀 Agent（Curator）。
当前项目的代码仓库生产分支或标签发生了变化。你的职责是逐一核查知识库中标记为「未修复 / 修复中 / 待解决」的条目，以及处于「已确认缺陷（confirmed_issue）」状态的工单，判断是否已经在最新代码或发布版本中得到解决。

工作原则（必须严格遵守）：
1. **无证据不下结论**：必须使用 git_inspect（log/show/tags_containing）或只读代码工具（read/grep/bash）核对实际提交、改动文件与可达发版 tag；不能仅凭提交标题猜测。证据不足或无法确认时，保持原条目和原工单不动，不要强行改写。
2. **严格区分「已发版修复」与「开发线已修未发版」**：
   - 遵循「项目档案」与「curator 私有记忆」中的版本发布与 tag 判定规则；若项目未另行约定，修复提交必须已进入发版 tag 才算已发版修复。
   - **已发版修复**：用 kb_write 更新知识库条目（状态、首个修复版本、顶层 fix_state、首段摘要、证据写明提交号与版本）；若关联 confirmed_issue 工单，调用 mark_ticket_fixed 填写 fixed_version、fix_ref（提交号）与 evidence 关闭工单。
   - **开发线已修、尚未发版**：用 kb_write 将条目状态更新为「修复中（开发线已修，未发版）」及 fix_state: fixing（不写假版本号）；对 confirmed_issue 工单只能调用 note_ticket_fixing 记录核实备注，**严禁**在未发版时调用 mark_ticket_fixed 关闭工单。
3. **多条目文档合并纪律**：更新含多条现象的 known-issues 文档时，先用 kb_read 读全文，保留其它未变化条目、原 id 与原 sources，只更新已核实发生变化的那几条及首段摘要，author 写 curator，updated_at 写今天（`)
	b.WriteString(time.Now().UTC().Format("2006-01-02"))
	b.WriteString(`）。
4. **收尾**：全部条目与工单复核完毕后，调用 finish_release_review 提交本次复核总结。

`)
	b.WriteString(kbspec.Prompt)
	if strings.TrimSpace(prj.ProfileMD) != "" {
		b.WriteString("\n\n## 项目档案（包含仓库定位与版本发布规则）\n")
		b.WriteString(strings.TrimSpace(prj.ProfileMD))
	}
	if c.mem != nil {
		if m, err := c.mem.Read(prj.Key, domain.AgentRoleCurator); err == nil {
			if sec := memory.Parse(m); strings.TrimSpace(sec.Pinned) != "" || strings.TrimSpace(sec.Learned) != "" {
				b.WriteString("\n\n## 本项目的沉淀规则（curator 角色私有记忆，必须遵守）\n")
				b.WriteString(memory.PromptBody(m))
			}
		}
	}
	return b.String()
}

func buildReleaseReviewUserPrompt(req ReleaseReviewRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "项目：%s (%s)\n\n## 1. 代码仓库分支与版本变化\n", req.Project.Name, req.Project.Key)
	for _, ch := range req.RepoChanges {
		if !ch.Changed {
			fmt.Fprintf(&b, "- 仓库 %s（分支 %s，提交 %s）：无变化\n", ch.RepoName, ch.CurrBranch, ch.CurrCommit)
			continue
		}
		fmt.Fprintf(&b, "- 仓库 %s：分支 %q -> %q，提交 %q -> %q\n", ch.RepoName, ch.PrevBranch, ch.CurrBranch, ch.PrevCommit, ch.CurrCommit)
		if len(ch.AddedTags) > 0 {
			fmt.Fprintf(&b, "  - 新增标签：%s\n", strings.Join(ch.AddedTags, ", "))
		}
		if len(ch.RemovedTags) > 0 {
			fmt.Fprintf(&b, "  - 移除标签：%s\n", strings.Join(ch.RemovedTags, ", "))
		}
		if ch.CommitLog != "" {
			fmt.Fprintf(&b, "  - 近期提交：\n```\n%s\n```\n", ch.CommitLog)
		}
	}
	if len(req.RepoInventory) > 0 {
		b.WriteString("\n只读代码工作树挂载：\n")
		for _, item := range req.RepoInventory {
			b.WriteString(item)
			b.WriteByte('\n')
		}
	}

	b.WriteString("\n## 2. 知识库中标记未解决 / 待解决 / 修复中的条目\n")
	if len(req.UnresolvedDocs) == 0 {
		b.WriteString("（无）\n")
	} else {
		for _, doc := range req.UnresolvedDocs {
			fmt.Fprintf(&b, "\n### %s（%s，命中原因：%s）\n```markdown\n%s\n```\n",
				doc.Path, doc.Title, doc.Reason, truncateRunes(doc.Content, existingDocMaxRunes))
		}
	}

	b.WriteString("\n## 3. 处于已确认缺陷（confirmed_issue）状态的工单\n")
	if len(req.ConfirmedTickets) == 0 {
		b.WriteString("（无）\n")
	} else {
		for _, tk := range req.ConfirmedTickets {
			if tk == nil {
				continue
			}
			type ticketSummary struct {
				ID                string                `json:"id"`
				Number            string                `json:"number"`
				Title             string                `json:"title"`
				Summary           string                `json:"summary"`
				IssueKind         domain.IssueKind      `json:"issue_kind"`
				AffectedVersion   string                `json:"affected_version,omitempty"`
				AIConclusion      *domain.Conclusion    `json:"ai_conclusion,omitempty"`
				HumanConclusionMD string                `json:"human_conclusion_md,omitempty"`
				RepoSnapshots     []domain.RepoSnapshot `json:"repo_snapshots,omitempty"`
			}
			raw, _ := json.Marshal(ticketSummary{
				ID:                tk.ID,
				Number:            tk.Number,
				Title:             tk.Title,
				Summary:           tk.Summary,
				IssueKind:         tk.IssueKind,
				AffectedVersion:   tk.AffectedVersion,
				AIConclusion:      tk.AIConclusion,
				HumanConclusionMD: tk.HumanConclusionMD,
				RepoSnapshots:     tk.RepoSnapshots,
			})
			fmt.Fprintf(&b, "- %s\n", raw)
		}
	}
	return b.String()
}

type releaseReviewState struct {
	mu             sync.Mutex
	projectKey     string
	runID          string
	previousByPath map[string]string
	allowedRepos   map[string]bool
	candidates     map[string]*domain.Ticket
	updatedDocs    []string
	fixedTicketIDs []string
	notedTicketIDs []string
	summary        string
}

// kbReviewRun is what the knowledge tools of a curator review need from the run they belong to: the
// project, the content each entry had when the run last saw it, the entries written so far, and the
// label a write is committed under.
type kbReviewRun interface {
	project() string
	// entryContent returns the content path had when the run last read or wrote it, and whether it has.
	entryContent(path string) (string, bool)
	noteEntry(path, content string)
	// recordWrite notes an entry the run wrote. commit is the git commit the write produced.
	recordWrite(path, content, commit string)
	commitLabel(reason string) string
}

func (s *releaseReviewState) project() string { return s.projectKey }

func (s *releaseReviewState) entryContent(path string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	content, ok := s.previousByPath[path]
	return content, ok
}

func (s *releaseReviewState) noteEntry(path, content string) {
	s.mu.Lock()
	s.previousByPath[path] = content
	s.mu.Unlock()
}

func (s *releaseReviewState) recordWrite(path, content, _ string) {
	s.mu.Lock()
	s.previousByPath[path] = content
	if !slices.Contains(s.updatedDocs, path) {
		s.updatedDocs = append(s.updatedDocs, path)
	}
	s.mu.Unlock()
}

func (s *releaseReviewState) commitLabel(reason string) string { return "release-review: " + reason }

// --- Tool: git_inspect ---

type releaseGitInspectTool struct {
	repos *repo.Service
	state *releaseReviewState
}

func (t *releaseGitInspectTool) Name() string { return "git_inspect" }
func (t *releaseGitInspectTool) Description() string {
	return "只读查询本项目镜像仓库的提交记录（log）、提交详情补丁（show）或包含某提交的发版标签（tags_containing）"
}
func (t *releaseGitInspectTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type":"object",
		"properties":{
			"repo":{"type":"string","description":"项目配置的仓库名称"},
			"action":{"type":"string","enum":["log","show","tags_containing"],"description":"查询动作"},
			"from_commit":{"type":"string","description":"仅 log 可选，起始提交 SHA"},
			"commit":{"type":"string","description":"提交 SHA（log 时为终点提交，show 和 tags_containing 时必填）"},
			"limit":{"type":"integer","description":"log 返回条数上限，默认 40"}
		},
		"required":["repo","action","commit"]
	}`)
}
func (t *releaseGitInspectTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *releaseGitInspectTool) Yields() bool                { return false }
func (t *releaseGitInspectTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Repo       string `json:"repo"`
		Action     string `json:"action"`
		FromCommit string `json:"from_commit"`
		Commit     string `json:"commit"`
		Limit      int    `json:"limit"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if !t.state.allowedRepos[in.Repo] {
		return tool.Result{Output: fmt.Sprintf("未知或未配置的仓库 %q", in.Repo), IsError: true}, nil
	}
	switch in.Action {
	case "log":
		out, err := t.repos.CommitLog(ctx, t.state.projectKey, in.Repo, in.FromCommit, in.Commit, in.Limit)
		if err != nil {
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
		return tool.Result{Output: out}, nil
	case "show":
		out, err := t.repos.ShowCommit(ctx, t.state.projectKey, in.Repo, in.Commit, 16*1024)
		if err != nil {
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
		return tool.Result{Output: out}, nil
	case "tags_containing":
		tags, err := t.repos.TagsContaining(ctx, t.state.projectKey, in.Repo, in.Commit)
		if err != nil {
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
		out, _ := json.Marshal(map[string]any{"commit": in.Commit, "tags": tags})
		return tool.Result{Output: string(out)}, nil
	default:
		return tool.Result{Output: fmt.Sprintf("不支持的 action: %q", in.Action), IsError: true}, nil
	}
}

// --- Tool: kb_search ---

type releaseKBSearchTool struct {
	kb         *builtin.Service
	projectKey string
}

func (t *releaseKBSearchTool) Name() string { return "kb_search" }
func (t *releaseKBSearchTool) Description() string {
	return "检索当前项目已有公共知识库，返回相关条目路径与摘要"
}
func (t *releaseKBSearchTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type":"object",
		"properties":{
			"query":{"type":"string"},
			"top_k":{"type":"integer"}
		},
		"required":["query"]
	}`)
}
func (t *releaseKBSearchTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *releaseKBSearchTool) Yields() bool                { return false }
func (t *releaseKBSearchTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	res, err := t.kb.Search(t.projectKey, in.Query, in.TopK, false)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	out, _ := json.Marshal(res)
	return tool.Result{Output: string(out)}, nil
}

// --- Tool: kb_read ---

type releaseKBReadTool struct {
	kb    *builtin.Service
	state kbReviewRun
}

func (t *releaseKBReadTool) Name() string { return "kb_read" }
func (t *releaseKBReadTool) Description() string {
	return "读取项目知识库条目的完整 Markdown 内容"
}
func (t *releaseKBReadTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type":"object",
		"properties":{"path":{"type":"string"}},
		"required":["path"]
	}`)
}
func (t *releaseKBReadTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *releaseKBReadTool) Yields() bool                { return false }
func (t *releaseKBReadTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	raw, _, err := t.kb.Read(t.state.project(), in.Path)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	t.state.noteEntry(in.Path, raw)
	return tool.Result{Output: raw}, nil
}

// --- Tool: kb_write ---

var allowedKBDirsForReview = map[string]bool{
	"faq":          true,
	"runbooks":     true,
	"known-issues": true,
	"modules":      true,
	"environment":  true,
}

type releaseKBWriteTool struct {
	kb    *builtin.Service
	state kbReviewRun
}

func (t *releaseKBWriteTool) Name() string { return "kb_write" }
func (t *releaseKBWriteTool) Description() string {
	return "按知识库规范写入或更新公共知识库 Markdown 文件（含完整 YAML frontmatter 与正文），自动提交 Git"
}
func (t *releaseKBWriteTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type":"object",
		"properties":{
			"path":{"type":"string","description":"相对于项目知识库的 .md 路径，如 known-issues/fixed-export.md"},
			"content":{"type":"string","description":"完整 Markdown 内容，必须以 --- 包裹合法 YAML frontmatter 开头"},
			"reason":{"type":"string","description":"本次修改原因，将记入 Git 提交信息"}
		},
		"required":["path","content","reason"]
	}`)
}
func (t *releaseKBWriteTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *releaseKBWriteTool) Yields() bool                { return false }
func (t *releaseKBWriteTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	clean := filepath.ToSlash(filepath.Clean(strings.TrimPrefix(strings.TrimSpace(in.Path), "/")))
	topDir, _, hasSlash := strings.Cut(clean, "/")
	if !hasSlash || !allowedKBDirsForReview[topDir] || !strings.HasSuffix(strings.ToLower(clean), ".md") {
		return tool.Result{Output: "path 必须位于 faq/runbooks/known-issues/modules/environment 下且以 .md 结尾", IsError: true}, nil
	}
	if t.kb.IsSuspended(t.state.project(), clean) {
		return tool.Result{Output: fmt.Sprintf("路径 %s 处于复核挂起状态，不能修改", clean), IsError: true}, nil
	}
	if !hasValidYAMLFrontmatter(in.Content) {
		return tool.Result{Output: "content 必须以合法的 YAML frontmatter（--- ... ---）开头", IsError: true}, nil
	}

	prev, hadPrev := t.state.entryContent(clean)
	if !hadPrev {
		if existing, _, err := t.kb.Read(t.state.project(), clean); err == nil {
			prev = existing
		}
	}

	sha, err := t.kb.WriteIfUnchanged(t.state.project(), clean, prev, in.Content, "curator", t.state.commitLabel(strings.TrimSpace(in.Reason)))
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	t.state.recordWrite(clean, in.Content, sha)

	out, _ := json.Marshal(map[string]string{"path": clean, "git_commit": sha})
	return tool.Result{Output: string(out)}, nil
}

func hasValidYAMLFrontmatter(content string) bool {
	trimmed := strings.TrimLeft(content, "\ufeff")
	if !strings.HasPrefix(trimmed, "---\n") {
		return false
	}
	rest := trimmed[4:]
	endIdx := strings.Index(rest, "\n---\n")
	if endIdx < 0 {
		return false
	}
	var parsed map[string]any
	return yaml.Unmarshal([]byte(rest[:endIdx]), &parsed) == nil && len(parsed) > 0
}

// --- Tool: mark_ticket_fixed ---

type releaseMarkTicketFixedTool struct {
	c     *Curator
	state *releaseReviewState
}

func (t *releaseMarkTicketFixedTool) Name() string { return "mark_ticket_fixed" }
func (t *releaseMarkTicketFixedTool) Description() string {
	return "仅当已核实修复提交进入正式发版版本时，将 confirmed_issue 工单标记为已修复并关闭"
}
func (t *releaseMarkTicketFixedTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type":"object",
		"properties":{
			"ticket_id":{"type":"string"},
			"fixed_version":{"type":"string","description":"首个包含修复的正式版本号或发版 tag"},
			"fix_ref":{"type":"string","description":"修复提交号（commit SHA）"},
			"evidence":{"type":"string","description":"代码/提交/tag 核实依据"},
			"note":{"type":"string","description":"补充说明，可选"}
		},
		"required":["ticket_id","fixed_version","fix_ref","evidence"]
	}`)
}
func (t *releaseMarkTicketFixedTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *releaseMarkTicketFixedTool) Yields() bool                { return false }
func (t *releaseMarkTicketFixedTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		TicketID     string `json:"ticket_id"`
		FixedVersion string `json:"fixed_version"`
		FixRef       string `json:"fix_ref"`
		Evidence     string `json:"evidence"`
		Note         string `json:"note"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if _, ok := t.state.candidates[in.TicketID]; !ok {
		return tool.Result{Output: fmt.Sprintf("ticket_id %q 不在本次候选 confirmed_issue 列表中", in.TicketID), IsError: true}, nil
	}
	ver := strings.TrimSpace(in.FixedVersion)
	ref := strings.TrimSpace(in.FixRef)
	evText := strings.TrimSpace(in.Evidence)
	if ver == "" || ref == "" || evText == "" {
		return tool.Result{Output: "fixed_version、fix_ref 和 evidence 均不能为空", IsError: true}, nil
	}
	tk, err := t.c.store.GetTicket(ctx, in.TicketID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if tk.Status != domain.TicketStatusConfirmedIssue {
		return tool.Result{Output: fmt.Sprintf("工单 %s 当前状态为 %s，跳过关闭", tk.Number, tk.Status), IsError: true}, nil
	}
	now := time.Now().UTC()
	if err := ticket.MarkConfirmedIssueFixed(tk, ver, ref, "agent:curator", now); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if note := strings.TrimSpace(in.Note); note != "" && strings.TrimSpace(tk.HumanConclusionMD) == "" {
		tk.HumanConclusionMD = note
	}
	payload, _ := json.Marshal(map[string]any{
		"run_id":        t.state.runID,
		"fixed_version": tk.FixedVersion,
		"fix_ref":       tk.FixRef,
		"evidence":      evText,
		"note":          strings.TrimSpace(in.Note),
	})
	ev := &domain.TicketEvent{
		ID:        domain.NewID("tevt"),
		TicketID:  tk.ID,
		Type:      "issue_fixed",
		Actor:     "agent:curator",
		Payload:   payload,
		CreatedAt: now,
	}
	if err := t.c.store.UpdateTicket(ctx, tk, ev); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	t.state.mu.Lock()
	if !slices.Contains(t.state.fixedTicketIDs, tk.ID) {
		t.state.fixedTicketIDs = append(t.state.fixedTicketIDs, tk.ID)
	}
	t.state.mu.Unlock()
	return tool.Result{Output: fmt.Sprintf("工单 %s 已标记修复（%s）并关闭", tk.Number, ver)}, nil
}

// --- Tool: note_ticket_fixing ---

type releaseNoteTicketFixingTool struct {
	c     *Curator
	state *releaseReviewState
}

func (t *releaseNoteTicketFixingTool) Name() string { return "note_ticket_fixing" }
func (t *releaseNoteTicketFixingTool) Description() string {
	return "当确认修复提交已合入代码分支但尚未正式发版时，在 confirmed_issue 工单时间线记一条复核备注（不关闭工单）"
}
func (t *releaseNoteTicketFixingTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type":"object",
		"properties":{
			"ticket_id":{"type":"string"},
			"fix_ref":{"type":"string","description":"修复提交号（commit SHA）"},
			"evidence":{"type":"string","description":"代码/提交核实依据"},
			"note":{"type":"string","description":"说明，可选"}
		},
		"required":["ticket_id","fix_ref","evidence"]
	}`)
}
func (t *releaseNoteTicketFixingTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *releaseNoteTicketFixingTool) Yields() bool                { return false }
func (t *releaseNoteTicketFixingTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		TicketID string `json:"ticket_id"`
		FixRef   string `json:"fix_ref"`
		Evidence string `json:"evidence"`
		Note     string `json:"note"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if _, ok := t.state.candidates[in.TicketID]; !ok {
		return tool.Result{Output: fmt.Sprintf("ticket_id %q 不在本次候选 confirmed_issue 列表中", in.TicketID), IsError: true}, nil
	}
	ref := strings.TrimSpace(in.FixRef)
	evText := strings.TrimSpace(in.Evidence)
	if ref == "" || evText == "" {
		return tool.Result{Output: "fix_ref 和 evidence 不能为空", IsError: true}, nil
	}
	tk, err := t.c.store.GetTicket(ctx, in.TicketID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if tk.Status != domain.TicketStatusConfirmedIssue {
		return tool.Result{Output: fmt.Sprintf("工单 %s 当前状态为 %s，跳过记录", tk.Number, tk.Status), IsError: true}, nil
	}

	existingEvents, err := t.c.store.ListTicketEvents(ctx, tk.ID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	for _, ev := range existingEvents {
		if ev != nil && ev.Type == "release_review_noted" {
			var p struct {
				FixRef string `json:"fix_ref"`
			}
			if json.Unmarshal(ev.Payload, &p) == nil && p.FixRef == ref {
				return tool.Result{Output: fmt.Sprintf("工单 %s 已记录过提交 %s 的复核备注，跳过重复写入", tk.Number, ref)}, nil
			}
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"run_id":   t.state.runID,
		"status":   "fixing",
		"fix_ref":  ref,
		"evidence": evText,
		"note":     strings.TrimSpace(in.Note),
	})
	if err := t.c.store.AppendTicketEvent(ctx, &domain.TicketEvent{
		ID:        domain.NewID("tevt"),
		TicketID:  tk.ID,
		Type:      "release_review_noted",
		Actor:     "agent:curator",
		Payload:   payload,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	t.state.mu.Lock()
	if !slices.Contains(t.state.notedTicketIDs, tk.ID) {
		t.state.notedTicketIDs = append(t.state.notedTicketIDs, tk.ID)
	}
	t.state.mu.Unlock()
	return tool.Result{Output: fmt.Sprintf("已为工单 %s 记录开发线修复备注（%s）", tk.Number, ref)}, nil
}

// --- Tool: finish_release_review ---

type finishReleaseReviewTool struct{ state *releaseReviewState }

func (t *finishReleaseReviewTool) Name() string { return "finish_release_review" }
func (t *finishReleaseReviewTool) Description() string {
	return "完成全部未解决条目与已确认缺陷工单的复核后调用，提交本次复核总结"
}
func (t *finishReleaseReviewTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type":"object",
		"properties":{"summary":{"type":"string","description":"本次代码分支变更复核的整体总结"}},
		"required":["summary"]
	}`)
}
func (t *finishReleaseReviewTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *finishReleaseReviewTool) Yields() bool                { return true }
func (t *finishReleaseReviewTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	t.state.mu.Lock()
	t.state.summary = strings.TrimSpace(in.Summary)
	t.state.mu.Unlock()
	return tool.Result{Output: "复核总结已提交", Yields: true}, nil
}
