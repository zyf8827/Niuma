package kbmigrator

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"niuma/internal/agents/kbspec"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/tool"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/store"
)

func createTestZip(t *testing.T, entries map[string][]byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "import.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file close: %v", err)
	}
	return p
}

func TestExtractArchive_ExtractsTextAndSkipsBinary(t *testing.T) {
	zp := createTestZip(t, map[string][]byte{
		"old-wiki/export-error.md": []byte("# 导出报错\n超过 5 万行超时\n"),
		"old-wiki/page.html":       []byte("<html><body><h1>登录失败</h1><p>检查 Redis</p></body></html>"),
		"__MACOSX/._export.md":     []byte("junk"),
		"images/logo.png":          {0x89, 0x50, 0x4E, 0x47, 0x00, 0x01},
	})
	dest := filepath.Join(t.TempDir(), "out")
	files, warnings, err := ExtractArchive(zp, dest, DefaultExtractLimits())
	if err != nil {
		t.Fatalf("ExtractArchive failed: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 text files, got %d (%+v)", len(files), files)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "logo.png") {
		t.Fatalf("expected 1 warning about logo.png, got %+v", warnings)
	}
}

func TestExtractArchive_BlocksZipSlip(t *testing.T) {
	zp := createTestZip(t, map[string][]byte{
		"../../evil.md": []byte("pwned"),
	})
	_, _, err := ExtractArchive(zp, filepath.Join(t.TempDir(), "out"), DefaultExtractLimits())
	if !errors.Is(err, ErrArchivePathSlip) {
		t.Fatalf("expected ErrArchivePathSlip, got %v", err)
	}
}

type scriptedProvider struct {
	turns    []*llm.ChatResponse
	requests []llm.ChatRequest
	idx      int
}

func (s *scriptedProvider) Chat(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	s.requests = append(s.requests, req)
	if s.idx >= len(s.turns) {
		return &llm.ChatResponse{
			Message:      llm.Message{Role: "assistant", Content: "done"},
			FinishReason: "stop",
		}, nil
	}
	resp := s.turns[s.idx]
	s.idx++
	return resp, nil
}

func TestMigrator_MultiStepMigrationAndMerge(t *testing.T) {
	tmp := t.TempDir()
	st := store.NewMemoryStore()
	kb := builtin.NewService(tmp)

	prj := &domain.Project{
		ID:          domain.NewID("prj"),
		Key:         "ERP",
		Name:        "ERP 核心系统",
		ProfileMD:   "负责订单、库存与财务结算。",
		AgentConfig: domain.DefaultProjectAgentConfig(),
		Status:      "active",
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if err := st.CreateProject(context.Background(), prj); err != nil {
		t.Fatalf("create project: %v", err)
	}

	// Pre-populate an existing KB doc to test smart merge/update.
	existingDoc := "---\nid: kb_existing\ntype: faq\ntitle: 订单导出超时\nstatus: active\nconfidence: high\nsources:\n  - ERP-1\n---\n\n旧版说明：限制 5 万行。\n"
	if _, err := kb.Write(prj.Key, "faq/order-export-timeout.md", existingDoc, "seed", "init"); err != nil {
		t.Fatalf("seed kb: %v", err)
	}

	zp := createTestZip(t, map[string][]byte{
		"confluence/order-export.html": []byte("<h1>订单导出报错</h1><p>504 超时请使用异步导出，支持 50 万行。</p>"),
		"notes/draft-empty.txt":        []byte("TODO"),
	})
	srcDir := filepath.Join(tmp, "staging")
	srcFiles, warnings, err := ExtractArchive(zp, srcDir, DefaultExtractLimits())
	if err != nil {
		t.Fatalf("extract archive: %v", err)
	}

	job := &domain.KBImportJob{
		ID:          domain.NewID("kbimp"),
		ProjectID:   prj.ID,
		Filename:    "old-kb.zip",
		ArchiveSize: 1024,
		Status:      domain.KBImportStatusQueued,
		Actor:       "human:admin",
		SourceFiles: srcFiles,
		Warnings:    warnings,
		CreatedAt:   time.Now().UTC(),
	}
	if err := st.CreateKBImportJob(context.Background(), job); err != nil {
		t.Fatalf("create job: %v", err)
	}

	prov := &scriptedProvider{
		turns: []*llm.ChatResponse{
			{
				FinishReason: "tool_calls",
				TokensIn:     200,
				TokensOut:    50,
				Message: llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{
						{ID: "c1", Type: "function", Function: llm.ToolCallFunction{Name: "list_source_files", Arguments: `{}`}},
						{ID: "c2", Type: "function", Function: llm.ToolCallFunction{Name: "list_target_kb", Arguments: `{}`}},
					},
				},
			},
			{
				FinishReason: "tool_calls",
				TokensIn:     300,
				TokensOut:    60,
				Message: llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{
						{ID: "c3", Type: "function", Function: llm.ToolCallFunction{Name: "read_source_file", Arguments: `{"path":"confluence/order-export.html"}`}},
						{ID: "c4", Type: "function", Function: llm.ToolCallFunction{Name: "read_target_kb", Arguments: `{"path":"faq/order-export-timeout.md"}`}},
					},
				},
			},
			{
				FinishReason: "tool_calls",
				TokensIn:     400,
				TokensOut:    120,
				Message: llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{
						{
							ID:   "c5",
							Type: "function",
							Function: llm.ToolCallFunction{
								Name:      "write_kb_doc",
								Arguments: `{"path":"faq/order-export-timeout.md","type":"faq","title":"订单导出 504 超时排查与异步导出","tags":["订单","导出"],"modules":["order"],"symptoms":["504","导出超时"],"confidence":"high","source_files":["confluence/order-export.html"],"body_md":"## 现象\n导出大批量订单返回 504。\n\n## 解决方案\n同步导出上限 5 万行，超出请改用异步导出（支持 50 万行）。\n\n## 出处\n\n素材 confluence/order-export.html（已脱敏提炼）。","reason":"合并旧文档与新异步导出方案"}`,
							},
						},
					},
				},
			},
			{
				FinishReason: "tool_calls",
				TokensIn:     250,
				TokensOut:    80,
				Message: llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{
						{
							ID:   "c6",
							Type: "function",
							Function: llm.ToolCallFunction{
								Name:      "finish_migration",
								Arguments: `{"summary":"完成 2 个源文件的阅读与分析，合并更新 1 篇 FAQ，跳过 1 篇空白草稿。","skipped_items":[{"source_path":"notes/draft-empty.txt","reason":"仅为 TODO 占位草稿，无有效知识"}],"warnings":[]}`,
							},
						},
					},
				},
			},
		},
	}

	var eventCount atomic.Int32
	mig := New(st, kb, prov, func(_ *domain.AgentEvent) { eventCount.Add(1) })
	doneJob, err := mig.Run(context.Background(), MigrateRequest{
		Job:              job,
		Project:          prj,
		SourceDir:        srcDir,
		ProfileName:      "strong",
		ModelName:        "mock-model",
		MaxContextTokens: 128000,
	})
	if err != nil {
		t.Fatalf("Migrator.Run failed: %v", err)
	}
	if doneJob.Status != domain.KBImportStatusCompleted {
		t.Fatalf("expected status completed, got %s (err=%s)", doneJob.Status, doneJob.Error)
	}
	if len(doneJob.WrittenDocs) != 1 {
		t.Fatalf("expected 1 written doc, got %d", len(doneJob.WrittenDocs))
	}
	if doneJob.WrittenDocs[0].Op != "updated" {
		t.Fatalf("expected merged doc op=updated, got %s", doneJob.WrittenDocs[0].Op)
	}
	if len(doneJob.SkippedItems) != 1 || doneJob.SkippedItems[0].SourcePath != "notes/draft-empty.txt" {
		t.Fatalf("unexpected skipped items: %+v", doneJob.SkippedItems)
	}
	if eventCount.Load() == 0 {
		t.Fatalf("expected agent events to be emitted")
	}

	raw, meta, err := kb.Read(prj.Key, "faq/order-export-timeout.md")
	if err != nil {
		t.Fatalf("read merged kb doc: %v", err)
	}
	if meta.ID != "kb_existing" {
		t.Fatalf("expected preserved doc ID kb_existing, got %s", meta.ID)
	}
	if !strings.Contains(raw, "异步导出") || !strings.Contains(raw, "ERP-1") {
		t.Fatalf("expected merged content and preserved source ERP-1, got:\n%s", raw)
	}
	if strings.Contains(raw, "出处") || strings.Contains(raw, "已脱敏提炼") {
		t.Fatalf("expected provenance section stripped from merged doc, got:\n%s", raw)
	}
	var sawStripNote bool
	for _, req := range prov.requests {
		for _, msg := range req.Messages {
			if msg.Role == "tool" && strings.Contains(msg.Content, "已剥离正文中的出处章节（出处）") {
				sawStripNote = true
			}
		}
	}
	if !sawStripNote {
		t.Fatalf("expected write_kb_doc to tell the model the provenance section was stripped")
	}
}

func TestMigrator_SystemPromptsEmbedKBSpec(t *testing.T) {
	prj := &domain.Project{Key: "ERP", Name: "ERP 核心系统", ProfileMD: "负责订单、库存与财务结算。"}

	for name, prompt := range map[string]string{
		"buildSystemPrompt":          buildSystemPrompt(prj),
		"buildWorkspaceSystemPrompt": buildWorkspaceSystemPrompt(prj),
	} {
		if !strings.Contains(prompt, kbspec.Prompt) {
			t.Fatalf("%s must carry the knowledge base spec, got %q", name, prompt)
		}
		if !strings.Contains(prompt, "通过 write_kb_doc 落实规范") {
			t.Fatalf("%s must map the spec onto write_kb_doc, got %q", name, prompt)
		}
		if strings.Contains(prompt, "降低 confidence（medium 或 low）") || !strings.Contains(prompt, "不要试图降低 confidence") {
			t.Fatalf("%s must keep confidence high for unverified content, got %q", name, prompt)
		}
		if !strings.Contains(prompt, prj.ProfileMD) {
			t.Fatalf("%s must still append the project profile, got %q", name, prompt)
		}
	}
}

// runWriteKBDoc calls the write tool directly and returns its result.
func runWriteKBDoc(t *testing.T, kb *builtin.Service, args string) tool.Result {
	t.Helper()
	res, err := (&writeKBDocTool{kb: kb, state: &migrationState{projectKey: "ERP", jobID: "job1"}}).Run(
		context.Background(), json.RawMessage(args), nil)
	if err != nil {
		t.Fatalf("write_kb_doc failed: %v", err)
	}
	return res
}

// headLines returns the frontmatter lines of raw, without the --- fences.
func headLines(t *testing.T, raw string) []string {
	t.Helper()
	trimmed := strings.TrimLeft(raw, "\ufeff")
	if !strings.HasPrefix(trimmed, "---\n") {
		t.Fatalf("expected the document to start with frontmatter, got %q", raw)
	}
	end := strings.Index(trimmed[4:], "\n---\n")
	if end == -1 {
		t.Fatalf("expected a closed frontmatter block, got %q", raw)
	}
	return strings.Split(strings.TrimSuffix(trimmed[4:4+end], "\n"), "\n")
}

func TestWriteKBDoc_RendersHeadInSpecOrder(t *testing.T) {
	kb := builtin.NewService(t.TempDir())

	res := runWriteKBDoc(t, kb, `{"path":"faq/order-export-timeout.md","type":"faq","title":"订单导出超时","tags":["订单","导出"],"modules":["order"],"symptoms":["导出超时","导出报错"],"source_files":["confluence/order-export.html"],"body_md":"超过 5 万行请改用异步导出。","reason":"新条目"}`)
	if res.IsError {
		t.Fatalf("write_kb_doc returned an error: %s", res.Output)
	}
	raw, meta, err := kb.Read("ERP", "faq/order-export-timeout.md")
	if err != nil {
		t.Fatalf("read written doc: %v", err)
	}
	if meta.Confidence != "high" {
		t.Fatalf("expected confidence high when the model omits it, got %q", meta.Confidence)
	}
	want := []string{
		"id: kb_", "type: faq", "title: 订单导出超时", "tags: [订单, 导出]",
		"symptoms: [导出超时, 导出报错]", "modules: [order]", "status: active", "confidence: high",
		"sources: ['import:job1:confluence/order-export.html']", "author: kb_migrator",
		`updated_at: "` + time.Now().UTC().Format("2006-01-02") + `"`,
	}
	got := headLines(t, raw)
	if len(got) != len(want) || !strings.HasPrefix(got[0], want[0]) {
		t.Fatalf("unexpected head, got:\n%s", strings.Join(got, "\n"))
	}
	for i := 1; i < len(want); i++ {
		if got[i] != want[i] {
			t.Fatalf("expected head line %d to be %q, got:\n%s", i, want[i], strings.Join(got, "\n"))
		}
	}
}

func TestWriteKBDoc_KeepsConfidenceHigh(t *testing.T) {
	kb := builtin.NewService(t.TempDir())

	res := runWriteKBDoc(t, kb, `{"path":"faq/order-export-timeout.md","type":"faq","title":"订单导出超时","confidence":"low","body_md":"超过 5 万行请改用异步导出。","reason":"新条目"}`)
	if res.IsError {
		t.Fatalf("write_kb_doc returned an error: %s", res.Output)
	}
	if !strings.Contains(res.Output, "confidence 已写为 high") {
		t.Fatalf("expected the model to be told its lower confidence was not written, got %s", res.Output)
	}
	raw, _, err := kb.Read("ERP", "faq/order-export-timeout.md")
	if err != nil {
		t.Fatalf("read written doc: %v", err)
	}
	if !strings.Contains(raw, "confidence: high\n") || strings.Contains(raw, "confidence: low") {
		t.Fatalf("expected confidence high whatever the model passed, got:\n%s", raw)
	}
}

func TestWriteKBDoc_RendersFixState(t *testing.T) {
	kb := builtin.NewService(t.TempDir())

	res := runWriteKBDoc(t, kb, `{"path":"known-issues/fixed-export-timeout.md","type":"known_issue","title":"导出超时已修复","tags":["导出"],"fix_state":"fixed","body_md":"## 导出大批量订单超时\n- 状态：已修复，首个版本 2.5.0\n- 处置：升级到 2.5.0 或更新即可。\n","reason":"新条目"}`)
	if res.IsError {
		t.Fatalf("write_kb_doc returned an error: %s", res.Output)
	}
	raw, _, err := kb.Read("ERP", "known-issues/fixed-export-timeout.md")
	if err != nil {
		t.Fatalf("read written doc: %v", err)
	}
	got := headLines(t, raw)
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "confidence: high\nfix_state: fixed\nsources: ['import:job1']\nauthor: kb_migrator") {
		t.Fatalf("expected fix_state between confidence and author, got:\n%s", joined)
	}
}

func TestWriteKBDoc_RejectsFixStateOutsideKnownIssue(t *testing.T) {
	kb := builtin.NewService(t.TempDir())

	res := runWriteKBDoc(t, kb, `{"path":"faq/order-export-timeout.md","type":"faq","title":"订单导出超时","fix_state":"fixed","body_md":"超过 5 万行请改用异步导出。","reason":"新条目"}`)
	if !res.IsError {
		t.Fatalf("expected fix_state on a faq to be rejected, got %s", res.Output)
	}
	if _, _, err := kb.Read("ERP", "faq/order-export-timeout.md"); !errors.Is(err, builtin.ErrNotFound) {
		t.Fatalf("expected no document after the rejected write, got err=%v", err)
	}
}

func TestWriteKBDoc_UpdateKeepsExtensionFields(t *testing.T) {
	kb := builtin.NewService(t.TempDir())
	existing := "---\nid: kb_existing\ntype: known_issue\ntitle: 录音开录失败后卡住\ntags: [录音]\nstatus: active\nconfidence: high\nfix_state: fixed\nfirst_fixed_in: \"2.4.1\"\naffects: \"2.4.0 及之前\"\nowner: 客户端\nverified_at: \"2026-12-05\"\nsources: []\nauthor: human:admin\nupdated_at: \"2026-12-06\"\n---\n## 开录失败后卡住\n- 状态：已修复，首个版本 2.4.1\n- 处置：升级到 2.4.1 或更新即可。\n"
	if _, err := kb.Write("ERP", "known-issues/fixed-recording-start.md", existing, "seed", "init"); err != nil {
		t.Fatalf("seed kb: %v", err)
	}

	res := runWriteKBDoc(t, kb, `{"path":"known-issues/fixed-recording-start.md","type":"known_issue","title":"录音开录失败后卡住（2.4.1 起修复）","tags":["录音","开录"],"fix_state":"fixed","body_md":"## 开录失败后卡住\n- 状态：已修复，首个版本 2.4.1\n- 处置：升级到 2.4.1 或更新即可。\n\n## 录完再建笔录不弹录音确认\n- 状态：已修复，首个版本 2.4.1\n- 处置：升级到 2.4.1 或更新即可。\n","reason":"合并新条目"}`)
	if res.IsError {
		t.Fatalf("write_kb_doc returned an error: %s", res.Output)
	}
	raw, _, err := kb.Read("ERP", "known-issues/fixed-recording-start.md")
	if err != nil {
		t.Fatalf("read merged doc: %v", err)
	}
	got := strings.Join(headLines(t, raw), "\n")
	want := "confidence: high\nfix_state: fixed\nfirst_fixed_in: \"2.4.1\"\naffects: \"2.4.0 及之前\"\nowner: 客户端\nverified_at: \"2026-12-05\"\nsources: ['import:job1']\nauthor: kb_migrator"
	if !strings.Contains(got, want) {
		t.Fatalf("expected the extension fields kept between fix_state and author, got:\n%s", got)
	}
}

func TestStripProvenanceSections_RemovesTrailingSourceSection(t *testing.T) {
	body := "## 现象\n副屏不亮。\n\n```bash\n# 检查驱动\nlsusb\n```\n\n## 解决方案\n重装 DisplayLink 驱动。\n\n## 出处\n\n产品 FAQ 种子文档 + 素材 1462c23e/3db8a933（已脱敏提炼）。\n"

	got, stripped := stripProvenanceSections(body, "")

	want := "## 现象\n副屏不亮。\n\n```bash\n# 检查驱动\nlsusb\n```\n\n## 解决方案\n重装 DisplayLink 驱动。"
	if got != want {
		t.Fatalf("expected provenance section removed, got:\n%s", got)
	}
	if len(stripped) != 1 || stripped[0] != "出处" {
		t.Fatalf("expected stripped titles [出处], got %v", stripped)
	}
}

func TestStripProvenanceSections_DropsWholeSectionUntilNextHeading(t *testing.T) {
	body := "## 现象\n麦克风无声音。\n\n## 出处\n素材 0a5971b2。\n\n### 补充说明\n\n```\n## 看起来像标题\n```\n\n### 素材来源\n更多素材。\n\n## 解决方案\n检查 USB 供电。\n"

	got, stripped := stripProvenanceSections(body, "")

	want := "## 现象\n麦克风无声音。\n\n## 解决方案\n检查 USB 供电。"
	if got != want {
		t.Fatalf("expected whole provenance section removed, got:\n%s", got)
	}
	if len(stripped) != 1 || stripped[0] != "出处" {
		t.Fatalf("expected stripped titles [出处], got %v", stripped)
	}
}

func TestStripProvenanceSections_MatchesTitleVariants(t *testing.T) {
	body := "## 现象\n卡在 95%。\n\n## 原文出处：\n素材 a.md\n\n## 来源 ##\n素材 b.md\n\n## SOURCES\n素材 c.md\n"

	got, stripped := stripProvenanceSections(body, "")

	want := "## 现象\n卡在 95%。"
	if got != want {
		t.Fatalf("expected every provenance variant removed, got:\n%s", got)
	}
	wantTitles := []string{"原文出处", "来源", "sources"}
	if len(stripped) != len(wantTitles) {
		t.Fatalf("expected stripped titles %v, got %v", wantTitles, stripped)
	}
	for i := range wantTitles {
		if stripped[i] != wantTitles[i] {
			t.Fatalf("expected stripped titles %v, got %v", wantTitles, stripped)
		}
	}
}

func TestStripProvenanceSections_KeepsTitleTheExistingDocAlreadyHad(t *testing.T) {
	existing := "## 现象\n开不了录音。\n\n## 来源\n\n- `dl-ai-officer/docs/agents/录音链路机理.md`\n"
	body := "## 现象\n开不了录音。\n\n## 来源\n\n- `dl-ai-officer/docs/agents/录音链路机理.md`\n\n## 出处\n素材 6fa5d6a8。\n"

	got, stripped := stripProvenanceSections(body, existing)

	want := "## 现象\n开不了录音。\n\n## 来源\n\n- `dl-ai-officer/docs/agents/录音链路机理.md`"
	if got != want {
		t.Fatalf("expected pre-existing source section kept and import provenance removed, got:\n%s", got)
	}
	if len(stripped) != 1 || stripped[0] != "出处" {
		t.Fatalf("expected stripped titles [出处], got %v", stripped)
	}
}

func TestStripProvenanceSections_LeavesOrdinaryBodyUntouched(t *testing.T) {
	body := "## 现行规范来源\n见文档。\n\n## 日志来源\n\n```bash\n# 采集日志\n```\n\n##NOT 标题\n"

	got, stripped := stripProvenanceSections(body, "")

	if got != body || stripped != nil {
		t.Fatalf("expected body returned as is, got stripped=%v and:\n%s", stripped, got)
	}
}

func TestStripProvenanceSections_ReturnsEmptyWhenBodyIsOnlyProvenance(t *testing.T) {
	got, stripped := stripProvenanceSections("## 出处\n素材 a.md\n", "")

	if got != "" || len(stripped) != 1 {
		t.Fatalf("expected empty body and one stripped title, got %q and %v", got, stripped)
	}
}
