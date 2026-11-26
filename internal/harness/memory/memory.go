package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mendora/internal/domain"
)

const (
	PinnedHeader  = "## 人工置顶规则（Pinned，自学习不可修改或删除）"
	LearnedHeader = "## 自动沉淀经验（Learned，定时自学习可更新，人工亦可编辑）"
)

var (
	ErrMemoryChanged  = errors.New("memory changed during reflection")
	ErrPinnedModified = errors.New("automated reflection cannot modify or delete the Pinned section")
	ErrExceedsMaxSize = errors.New("memory content exceeds max_chars budget")
)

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
	_ = runGit(dir, "config", "user.name", "Mendora Memory")
	_ = runGit(dir, "config", "user.email", "memory@mendora.local")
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
	msg := fmt.Sprintf("memory(%s): auto reflection from [%s]", role, strings.Join(sourceTickets, ", "))
	return m.writeAndCommit(projectKey, role, proposedContent, msg)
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
		return Render(role, 4000,
			"- 所有发往群聊的回复严禁包含代码路径、SQL、堆栈等技术术语，只给清晰可操作的建议。\n- 一旦工单进入转人工状态，彻底停止任何 AI 回复。",
			"- 提问人仅说“系统报错”且无截图时，先礼貌追问所在页面、操作步骤与报错截图。",
			time.Now(),
		)
	case domain.AgentRoleTicket:
		return Render(role, 4000,
			"- 严禁猜测下结论，所有结论必须提供可核验的客观证据（代码位置@commit、日志摘录、实测结果等）。\n- 缺少内部环境信息或内部日志时，优先调用技术协助（HITL）而非直接转人工。",
			"- 遇到纯文字报错截图，优先在沙箱中使用离线 RapidOCR 提取文本以节省视觉模型调用。",
			time.Now(),
		)
	default:
		return Render(role, 4000,
			"- 人工结论权重高于 AI 自动结论；已修复缺陷须同步更新 known-issues 中的解决版本。",
			"- 跳过一次性现场脏数据与无效工单，避免污染公共知识库。",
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
