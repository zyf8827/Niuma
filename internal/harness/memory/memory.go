package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"niuma/internal/domain"
)

const (
	PinnedHeader  = "## 人工置顶规则（Pinned，自学习不可修改或删除）"
	LearnedHeader = "## 自动沉淀经验（Learned，定时自学习可更新，人工亦可编辑）"
)

var (
	ErrMemoryChanged  = errors.New("memory changed during reflection")
	ErrPinnedModified = errors.New("automated reflection cannot modify or delete the Pinned section")
	ErrExceedsMaxSize = errors.New("memory content exceeds max_chars budget")
	ErrInvalidCommit  = errors.New("commit must be a hex object name")
	ErrCommitNotFound = errors.New("commit not found in memory repository")
)

// commitPattern accepts only hex object names, so a caller cannot pass a
// revision range, a ref name or a git option where a commit is expected.
var commitPattern = regexp.MustCompile(`^[0-9a-f]{4,40}$`)

type Sections struct {
	Frontmatter string
	Pinned      string
	Learned     string
}

// Parse splits MEMORY.md into Frontmatter, Pinned, and Learned sections.
func Parse(md string) Sections {
	s := Sections{}
	pinnedIdx := strings.Index(md, PinnedHeader)
	learnedIdx := strings.Index(md, LearnedHeader)
	if pinnedIdx == -1 && learnedIdx == -1 {
		s.Learned = strings.TrimSpace(md)
		return s
	}
	if pinnedIdx != -1 {
		s.Frontmatter = strings.TrimSpace(md[:pinnedIdx])
		if learnedIdx != -1 && learnedIdx > pinnedIdx {
			s.Pinned = strings.TrimSpace(md[pinnedIdx+len(PinnedHeader) : learnedIdx])
			s.Learned = strings.TrimSpace(md[learnedIdx+len(LearnedHeader):])
		} else {
			s.Pinned = strings.TrimSpace(md[pinnedIdx+len(PinnedHeader):])
		}
	} else {
		s.Frontmatter = strings.TrimSpace(md[:learnedIdx])
		s.Learned = strings.TrimSpace(md[learnedIdx+len(LearnedHeader):])
	}
	return s
}

// PromptBody strips frontmatter metadata (such as updated_at and max_chars) so role memory
// injected into LLM system prompts stays byte-stable across days and metadata-only edits.
func PromptBody(md string) string {
	sec := Parse(md)
	hasPinned := strings.TrimSpace(sec.Pinned) != ""
	hasLearned := strings.TrimSpace(sec.Learned) != ""
	switch {
	case hasPinned && hasLearned:
		return PinnedHeader + "\n" + sec.Pinned + "\n\n" + LearnedHeader + "\n" + sec.Learned
	case hasPinned:
		return PinnedHeader + "\n" + sec.Pinned
	case hasLearned:
		return LearnedHeader + "\n" + sec.Learned
	default:
		return ""
	}
}

func Render(role domain.AgentRole, maxChars int, pinned, learned string, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\nrole: %s\nupdated_at: %s\nmax_chars: %d\n---\n\n", role, now.Format("2006-01-02"), maxChars)
	b.WriteString(PinnedHeader + "\n")
	if strings.TrimSpace(pinned) != "" {
		b.WriteString(strings.TrimSpace(pinned) + "\n")
	}
	b.WriteString("\n" + LearnedHeader + "\n")
	if strings.TrimSpace(learned) != "" {
		b.WriteString(strings.TrimSpace(learned) + "\n")
	}
	return b.String()
}

type Manager struct {
	baseDir string
	mu      sync.Mutex
}

func NewManager(dataDir string) *Manager {
	return &Manager{baseDir: filepath.Join(dataDir, "memory")}
}

func (m *Manager) repoDir(projectKey string) string {
	return filepath.Join(m.baseDir, strings.ToUpper(projectKey))
}

func (m *Manager) filePath(projectKey string, role domain.AgentRole) string {
	return filepath.Join(m.repoDir(projectKey), string(role), "MEMORY.md")
}

func (m *Manager) ensureRepo(projectKey string) error {
	dir := m.repoDir(projectKey)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return nil
	}
	if err := runGit(dir, "init"); err != nil {
		return err
	}
	_ = runGit(dir, "config", "user.name", "NiuMa Memory")
	_ = runGit(dir, "config", "user.email", "memory@niuma.local")
	return nil
}

func (m *Manager) Read(projectKey string, role domain.AgentRole) (string, error) {
	p := m.filePath(projectKey, role)
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultTemplate(role), nil
	}
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// SaveHuman allows human administrators to edit both Pinned and Learned sections.
func (m *Manager) SaveHuman(_ context.Context, projectKey string, role domain.AgentRole, content, actor, summary string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ensureRepo(projectKey); err != nil {
		return "", err
	}
	return m.writeAndCommit(projectKey, role, content, fmt.Sprintf("memory(%s): %s [by %s]", role, summary, actor))
}

// SaveReflection updates ONLY the Learned section, enforcing byte-identical Pinned protection and max_chars.
func (m *Manager) SaveReflection(_ context.Context, projectKey string, role domain.AgentRole, expectedContent, proposedContent string, maxChars int, sourceTickets []string) (string, error) {
	return m.saveLearned(projectKey, role, expectedContent, proposedContent, maxChars,
		fmt.Sprintf("memory(%s): auto reflection from [%s]", role, strings.Join(sourceTickets, ", ")))
}

// SaveReview rewrites ONLY the Learned section on behalf of a version review, under the same
// byte-identical Pinned protection and max_chars budget as SaveReflection.
func (m *Manager) SaveReview(_ context.Context, projectKey string, role domain.AgentRole, expectedContent, proposedContent string, maxChars int, version string) (string, error) {
	return m.saveLearned(projectKey, role, expectedContent, proposedContent, maxChars,
		fmt.Sprintf("memory(%s): version review of [%s] [by curator]", role, version))
}

func (m *Manager) saveLearned(projectKey string, role domain.AgentRole, expectedContent, proposedContent string, maxChars int, commitMsg string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ensureRepo(projectKey); err != nil {
		return "", err
	}
	existing, err := m.Read(projectKey, role)
	if err != nil {
		return "", err
	}
	if existing != expectedContent {
		return "", ErrMemoryChanged
	}
	oldSec := Parse(existing)
	newSec := Parse(proposedContent)
	if oldSec.Pinned != newSec.Pinned {
		return "", ErrPinnedModified
	}
	if before, _, ok := strings.Cut(existing, LearnedHeader); ok {
		_, learned, _ := strings.Cut(proposedContent, LearnedHeader)
		proposedContent = before + LearnedHeader + learned
	}
	if maxChars > 0 && len([]rune(proposedContent)) > maxChars {
		return "", fmt.Errorf("%w: %d > %d", ErrExceedsMaxSize, len([]rune(proposedContent)), maxChars)
	}
	return m.writeAndCommit(projectKey, role, proposedContent, commitMsg)
}

type CommitRecord struct {
	Commit  string `json:"commit"`
	Date    string `json:"date"`
	Author  string `json:"author"`
	Message string `json:"message"`
}

// History returns recent Git commits for a specific role's MEMORY.md.
func (m *Manager) History(projectKey string, role domain.AgentRole, limit int) ([]CommitRecord, error) {
	dir := m.repoDir(projectKey)
	if _, err := os.Stat(filepath.Join(dir, ".git")); errors.Is(err, os.ErrNotExist) {
		return []CommitRecord{}, nil
	}
	if limit <= 0 {
		limit = 20
	}
	rel := filepath.Join(string(role), "MEMORY.md")
	cmd := exec.Command("git", "log", fmt.Sprintf("-n%d", limit), "--pretty=format:%h|%aI|%an|%s", "--", rel)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return []CommitRecord{}, nil
	}
	var records []CommitRecord
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 4)
		if len(parts) == 4 {
			records = append(records, CommitRecord{Commit: parts[0], Date: parts[1], Author: parts[2], Message: parts[3]})
		}
	}
	return records, nil
}

// CommitDiff is the change one commit made to a role's MEMORY.md.
type CommitDiff struct {
	CommitRecord
	Diff string `json:"diff"` // unified diff; empty when the commit left the file untouched
}

// Diff returns the unified diff a commit applied to the role's MEMORY.md.
func (m *Manager) Diff(ctx context.Context, projectKey string, role domain.AgentRole, commitSHA string) (CommitDiff, error) {
	if !commitPattern.MatchString(commitSHA) {
		return CommitDiff{}, ErrInvalidCommit
	}
	dir := m.repoDir(projectKey)
	if _, err := os.Stat(filepath.Join(dir, ".git")); errors.Is(err, os.ErrNotExist) {
		return CommitDiff{}, ErrCommitNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "show", "--format=%h|%aI|%an|%s", "--no-color", "--no-ext-diff",
		"--unified=3", commitSHA, "--", filepath.Join(string(role), "MEMORY.md"))
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return CommitDiff{}, ctx.Err()
		}
		return CommitDiff{}, fmt.Errorf("%w: %s", ErrCommitNotFound, strings.TrimSpace(stderr.String()))
	}
	head, diff, _ := strings.Cut(stdout.String(), "\n\n")
	var rec CommitRecord
	if parts := strings.SplitN(head, "|", 4); len(parts) == 4 {
		rec = CommitRecord{Commit: parts[0], Date: parts[1], Author: parts[2], Message: parts[3]}
	}
	return CommitDiff{CommitRecord: rec, Diff: strings.TrimSpace(diff)}, nil
}

// Rollback reverts a specific commit in the project's memory Git repository.
func (m *Manager) Rollback(_ context.Context, projectKey, commitSHA string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dir := m.repoDir(projectKey)
	if err := runGit(dir, "revert", "--no-edit", commitSHA); err != nil {
		_ = runGit(dir, "revert", "--abort")
		return "", err
	}
	return gitHead(dir), nil
}

// AppendEpisode records a timestamped episodic reflection entry into role/episodes.md (tiered memory).
func (m *Manager) AppendEpisode(_ context.Context, projectKey string, role domain.AgentRole, ticketNumber, note string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ensureRepo(projectKey); err != nil {
		return err
	}
	epPath := filepath.Join(m.repoDir(projectKey), string(role), "episodes.md")
	if err := os.MkdirAll(filepath.Dir(epPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(epPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintf(f, "- [%s][%s] %s\n", time.Now().UTC().Format("2006-01-02 15:04"), ticketNumber, strings.TrimSpace(note))
	_ = f.Close()
	return werr
}

func (m *Manager) writeAndCommit(projectKey string, role domain.AgentRole, content, commitMsg string) (string, error) {
	p := m.filePath(projectKey, role)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		return "", err
	}
	dir := m.repoDir(projectKey)
	rel := filepath.Join(string(role), "MEMORY.md")
	if err := runGit(dir, "add", rel); err != nil {
		return "", err
	}
	// Commit only if staged changes exist
	if err := runGit(dir, "diff", "--cached", "--quiet"); err == nil {
		return gitHead(dir), nil
	}
	if err := runGit(dir, "commit", "-m", commitMsg); err != nil {
		return "", err
	}
	return gitHead(dir), nil
}

func DefaultTemplate(role domain.AgentRole) string {
	switch role {
	case domain.AgentRoleDispatcher:
		return Render(role, domain.DefaultMemoryMaxCharsPerRole,
			"- 所有发往群聊或单聊的回复严禁包含代码路径、表名、SQL、堆栈等技术术语，只给清晰可操作的业务建议。\n- 一旦工单进入转人工/人工接管（handling_mode=human），彻底停止任何 AI 回复，补充消息仅静默归档。\n- 测试消息、钉钉调试台消息、纯打招呼/寒暄、内部闲聊与纯礼貌致谢一律不得建单。",
			"- 群聊中先发图片/视频后补文字，或多人接力讨论同一现象时，结合回溯窗口合并判断，避免拆成多张重复工单。\n- 单独发一张图片/视频且无文字说明、又无法归属到进行中工单时，先静默等待下文，不急于建单或打扰群聊。\n- 提问人明确说“报错了/打不开”时，即使现象不完整也先受理，由工单 Agent 按需追问。\n- 群聊补充信息归并到已有工单时，非明确追问进度则不必每次回复刷屏。",
			time.Now(),
		)
	case domain.AgentRoleTicket:
		return Render(role, domain.DefaultMemoryMaxCharsPerRole,
			"- 严禁猜测下结论，所有结论必须提供可核验的客观证据（知识库原文、代码位置@commit、日志/附件摘录或技术协助回复）；历史工单检索只作线索不作证据。\n- 缺少内部环境/日志/配置信息时，优先调用技术协助（HITL，request_tech_assist）而非直接转人工。\n- 提交结论时 user_advice 面向非技术用户，严禁泄露代码路径、SQL、堆栈或内部服务名。",
			"- 排查顺序：先查项目知识库与历史相似工单，再查附件与代码快照，避免一上来全库盲目搜索。\n- 遇到多仓库项目（客户端/前端/服务端），先根据报错现象锁定责任端再精准 grep。\n- 遇到纯文字报错截图，优先在沙箱中使用离线 OCR/文本提取以节省视觉模型调用。\n- 调用 request_info 追问现场人员时，一次合并问清最关键的 1–3 个问题（版本、系统环境、复现步骤或截图）。",
			time.Now(),
		)
	default:
		return Render(role, domain.DefaultMemoryMaxCharsPerRole,
			"- 人工结论与解决版本（fixed_version）权重高于 AI 自动结论；已修复缺陷须同步更新 known-issues 中的解决版本。\n- 宁缺毋滥：测试工单、一次性现场脏数据、无确凿根因的无效工单必须 NOOP，严禁污染公共知识库。\n- 知识条目严禁写入客户隐私信息、账号密码或密钥凭证。",
			"- 已有同主题知识条目时优先 UPDATE 合并更新并保留原有有效内容，避免产生重复碎片文档。\n- 将用户常说的口语化现象与高频报错关键词写入 symptoms 字段，提升后续检索召回率。",
			time.Now(),
		)
	}
}

func runGit(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func gitHead(dir string) string {
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
