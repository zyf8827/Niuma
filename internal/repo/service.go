package repo

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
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

func (s *Service) MirrorDir(projectKey, repoName string) string {
	return s.mirrorPath(projectKey, repoName)
}

// WorktreeRoot returns the host directory holding the shared worktrees of a project's repositories.
func (s *Service) WorktreeRoot(projectKey string) string {
	return filepath.Join(s.dataDir, "worktrees", strings.ToUpper(projectKey))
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
	_, err = runGit(ctx, mirror, "update-ref", "refs/niuma/snapshots/"+sha, sha)
	return sha, err
}

// EnsureWorktree returns the shared worktree of one repository: it is created when missing and moved to
// the branch tip when behind. Every ticket of the project reads this single checkout, so nothing else may
// write to it. It returns the absolute host path and the commit that is checked out.
func (s *Service) EnsureWorktree(ctx context.Context, projectKey, repoName, branch string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	mirror := s.mirrorPath(projectKey, repoName)
	tip, err := mirrorCommit(ctx, mirror, branch)
	if err != nil {
		return "", "", err
	}
	wt := filepath.Join(s.WorktreeRoot(projectKey), repoName)
	info, statErr := os.Lstat(wt)
	switch {
	case statErr == nil && !info.IsDir():
		return "", "", fmt.Errorf("existing worktree path is not a directory: %s", wt)
	case statErr != nil && !os.IsNotExist(statErr):
		return "", "", statErr
	}
	if statErr == nil {
		head, verifyErr := runGit(ctx, wt, "rev-parse", "--verify", "HEAD")
		switch {
		case verifyErr != nil:
			// The checkout went stale (mirror rebuilt, creation interrupted): discard it and check out again.
			_, _ = runGit(ctx, mirror, "worktree", "remove", "--force", wt)
			if err := os.RemoveAll(wt); err != nil {
				return "", "", err
			}
			_, _ = runGit(ctx, mirror, "worktree", "prune")
		case strings.TrimSpace(head) == tip:
			return wt, tip, nil
		default:
			if _, err := runGit(ctx, wt, "checkout", "--force", "--detach", tip); err != nil {
				return "", "", fmt.Errorf("worktree checkout %s@%s: %w", repoName, tip, err)
			}
			return wt, tip, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		return "", "", err
	}
	if _, err := runGit(ctx, mirror, "worktree", "add", "--detach", wt, tip); err != nil {
		return "", "", fmt.Errorf("worktree add %s@%s: %w", repoName, tip, err)
	}
	return wt, tip, nil
}

// PruneWorktrees removes every worktree that keep does not claim. The per-ticket worktrees of earlier
// versions are named after a ticket instead of a project key, so they are swept the same way. Only
// directories holding a git worktree are considered; anything else under the worktree root is left alone.
func (s *Service) PruneWorktrees(ctx context.Context, keep func(projectKey, repoName string) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	root := filepath.Join(s.dataDir, "worktrees")
	projects, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, project := range projects {
		if !project.IsDir() {
			continue
		}
		key := project.Name()
		repos, err := os.ReadDir(filepath.Join(root, key))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, repo := range repos {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(errs, err)...)
			}
			wt := filepath.Join(root, key, repo.Name())
			if !repo.IsDir() || !isWorktree(wt) || keep(key, repo.Name()) {
				continue
			}
			// A legacy worktree is registered in another project's mirror, so fall back to deleting the directory.
			if _, err := runGit(ctx, s.mirrorPath(key, repo.Name()), "worktree", "remove", "--force", wt); err != nil {
				if err := os.RemoveAll(wt); err != nil {
					errs = append(errs, err)
					continue
				}
			}
		}
		_ = os.Remove(filepath.Join(root, key))
	}
	// Drop the registrations left behind by the worktrees removed above or deleted by hand.
	mirrors, _ := os.ReadDir(filepath.Join(s.dataDir, "repos"))
	for _, project := range mirrors {
		if !project.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(s.dataDir, "repos", project.Name()))
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasSuffix(entry.Name(), ".git") {
				continue
			}
			if _, err := runGit(ctx, filepath.Join(s.dataDir, "repos", project.Name(), entry.Name()), "worktree", "prune"); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func isWorktree(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil && info.Mode().IsRegular()
}

// AgentGuidePath returns the repository-relative guide path when it resolves to a regular file inside the worktree.
func (s *Service) AgentGuidePath(worktreePath string) string {
	const guidePath = "AGENTS.md"
	root, err := os.OpenRoot(worktreePath)
	if err != nil {
		return ""
	}
	defer root.Close()
	info, err := root.Stat(guidePath)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return guidePath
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
