package repo

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Config struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	URL         string    `json:"url"`
	ProdBranch  string    `json:"prod_branch"`
	AuthType    string    `json:"auth_type,omitempty"`
	Username    string    `json:"username,omitempty"`
	Secret      string    `json:"-"`
	GuidePath   string    `json:"guide_path"` // default AGENTS.md
	LastFetched time.Time `json:"last_fetched_at,omitempty"`
	LastCommit  string    `json:"last_commit_sha,omitempty"`
}

type Service struct {
	dataDir string
	mu      sync.Mutex
}

func NewService(dataDir string) *Service {
	return &Service{dataDir: dataDir}
}

func (s *Service) mirrorPath(projectKey, repoName string) string {
	return filepath.Join(s.dataDir, "repos", strings.ToUpper(projectKey), repoName+".git")
}

// WorktreeRoot returns the host root directory holding all checked-out repo worktrees for a ticket.
func (s *Service) WorktreeRoot(ticketNumber string) string {
	return filepath.Join(s.dataDir, "worktrees", ticketNumber)
}

func (s *Service) worktreePath(ticketNumber, repoName string) string {
	return filepath.Join(s.WorktreeRoot(ticketNumber), repoName)
}

// SyncMirror clones a bare mirror if missing or fetches latest refs with prune.
func (s *Service) SyncMirror(ctx context.Context, projectKey string, cfg Config) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	mirror := s.mirrorPath(projectKey, cfg.Name)
	if err := os.MkdirAll(filepath.Dir(mirror), 0o755); err != nil {
		return "", err
	}
	env := gitAuthEnv(cfg)
	if _, err := os.Stat(mirror); os.IsNotExist(err) {
		if _, err := runGitWithEnv(ctx, "", env, "clone", "--mirror", cfg.URL, mirror); err != nil {
			return "", fmt.Errorf("clone mirror %s: %w", cfg.Name, err)
		}
	} else {
		if _, err := runGitWithEnv(ctx, mirror, env, "fetch", "--prune"); err != nil {
			return "", fmt.Errorf("fetch mirror %s: %w", cfg.Name, err)
		}
	}
	branch := cfg.ProdBranch
	if branch == "" {
		branch = "main"
	}
	sha, err := runGit(ctx, mirror, "rev-parse", "refs/heads/"+branch)
	if err != nil {
		// Fallback to HEAD if branch name differs
		sha, err = runGit(ctx, mirror, "rev-parse", "HEAD")
		if err != nil {
			return "", err
		}
	}
	return strings.TrimSpace(sha), nil
}

// CreateWorktree checks out a detached read-only worktree pinned to the ticket's snapshot commit.
func (s *Service) CreateWorktree(ctx context.Context, projectKey, ticketNumber, repoName, commitSHA string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	mirror := s.mirrorPath(projectKey, repoName)
	wt := s.worktreePath(ticketNumber, repoName)
	if _, err := os.Stat(wt); err == nil {
		return wt, nil
	}
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		return "", err
	}
	if _, err := runGit(ctx, mirror, "worktree", "add", "--detach", wt, commitSHA); err != nil {
		return "", fmt.Errorf("worktree add %s@%s: %w", repoName, commitSHA, err)
	}
	return wt, nil
}

func (s *Service) RemoveWorktree(ctx context.Context, projectKey, ticketNumber, repoName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	mirror := s.mirrorPath(projectKey, repoName)
	wt := s.worktreePath(ticketNumber, repoName)
	_, err := runGit(ctx, mirror, "worktree", "remove", "--force", wt)
	return err
}

func (s *Service) ReadGuideFile(worktreePath, guidePath string) string {
	if guidePath == "" {
		guidePath = "AGENTS.md"
	}
	b, err := os.ReadFile(filepath.Join(worktreePath, guidePath))
	if err != nil {
		return ""
	}
	return string(b)
}

func gitAuthEnv(cfg Config) []string {
	env := []string{"GIT_TERMINAL_PROMPT=0"}
	if cfg.Secret == "" || (cfg.AuthType != "http_basic" && cfg.AuthType != "token") {
		return env
	}
	user := cfg.Username
	if user == "" && cfg.AuthType == "token" {
		user = "oauth2"
	}
	token := base64.StdEncoding.EncodeToString([]byte(user + ":" + cfg.Secret))
	return append(env,
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+token,
	)
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	return runGitWithEnv(ctx, dir, nil, args...)
}

func runGitWithEnv(ctx context.Context, dir string, extraEnv []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
