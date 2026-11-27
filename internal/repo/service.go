package repo

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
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
	fetchMu sync.Mutex
}

func NewService(dataDir string) *Service {
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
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
	s.fetchMu.Lock()
	defer s.fetchMu.Unlock()

	mirror := s.mirrorPath(projectKey, cfg.Name)
	cfg.URL = mirrorRemote(cfg.URL)
	if err := os.MkdirAll(filepath.Dir(mirror), 0o755); err != nil {
		return "", err
	}
	env := gitAuthEnv(cfg)
	if _, err := os.Stat(mirror); os.IsNotExist(err) {
		staging, err := os.MkdirTemp(filepath.Dir(mirror), ".mirror-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(staging)
		if _, err := runGitWithEnv(ctx, "", env, "clone", "--mirror", "--", cfg.URL, staging); err != nil {
			return "", fmt.Errorf("clone mirror %s: %s", cfg.Name, RedactGitError(err, cfg))
		}
		if err := os.Rename(staging, mirror); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	} else {
		// Mirror remote branches directly, including non-fast-forward updates, without pruning local snapshot refs.
		if _, err := runGitWithEnv(ctx, mirror, env, "fetch", "--atomic", "--prune", "--", cfg.URL,
			"+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*"); err != nil {
			return "", fmt.Errorf("fetch mirror %s: %s", cfg.Name, RedactGitError(err, cfg))
		}
		if _, err := runGit(ctx, mirror, "remote", "set-url", "origin", cfg.URL); err != nil {
			return "", fmt.Errorf("update mirror remote %s: %s", cfg.Name, RedactGitError(err, cfg))
		}
	}
	return mirrorCommit(ctx, mirror, cfg.ProdBranch)
}

// RedactGitError strips the remote URL and credential from a git error so the text can be stored or shown.
func RedactGitError(err error, cfg Config) string {
	msg := strings.ReplaceAll(err.Error(), cfg.URL, "[remote]")
	if cfg.Secret != "" {
		msg = strings.ReplaceAll(msg, cfg.Secret, "[redacted]")
	}
	return msg
}

func mirrorRemote(remote string) string {
	if !strings.ContainsAny(remote, ":@") && !filepath.IsAbs(remote) {
		if abs, err := filepath.Abs(remote); err == nil {
			return abs
		}
	}
	return remote
}

func mirrorCommit(ctx context.Context, mirror, branch string) (string, error) {
	if branch == "" {
		branch = "main"
	}
	out, err := runGit(ctx, mirror, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	return strings.TrimSpace(out), err
}

// Snapshot uses the last synchronized branch and keeps its commit reachable after a force-push.
func (s *Service) Snapshot(ctx context.Context, projectKey string, cfg Config) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	mirror := s.mirrorPath(projectKey, cfg.Name)
	remote, err := runGit(ctx, mirror, "config", "--get", "remote.origin.url")
	if err != nil || strings.TrimSpace(remote) != mirrorRemote(cfg.URL) {
		return "", fmt.Errorf("mirror for %s is not synchronized with the configured remote", cfg.Name)
	}
	sha, err := mirrorCommit(ctx, mirror, cfg.ProdBranch)
	if err != nil {
		return "", err
	}
	_, err = runGit(ctx, mirror, "update-ref", "refs/mendora/snapshots/"+sha, sha)
	return sha, err
}

// CreateWorktree checks out a detached read-only worktree pinned to the ticket's snapshot commit.
func (s *Service) CreateWorktree(ctx context.Context, projectKey, ticketNumber, repoName, commitSHA string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	mirror := s.mirrorPath(projectKey, repoName)
	wt := s.worktreePath(ticketNumber, repoName)
	if info, err := os.Lstat(wt); err == nil {
		if !info.IsDir() {
			return "", fmt.Errorf("existing worktree path is not a directory: %s", wt)
		}
		head, verifyErr := runGit(ctx, wt, "rev-parse", "--verify", "HEAD")
		if verifyErr != nil || strings.TrimSpace(head) != commitSHA {
			return "", fmt.Errorf("existing worktree %s does not match snapshot %s", wt, commitSHA)
		}
		return wt, nil
	} else if !os.IsNotExist(err) {
		return "", err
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
	root, err := os.OpenRoot(worktreePath)
	if err != nil {
		return ""
	}
	defer root.Close()
	info, err := root.Stat(guidePath)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := root.Open(guidePath)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 16<<10))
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
