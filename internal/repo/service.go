package repo

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// BranchState holds a local bare mirror snapshot of one repository's configured production branch.
type BranchState struct {
	RepoName string
	Branch   string
	Commit   string
	Tags     []string
}

func validGitObjectName(ref string) bool {
	if len(ref) < 4 || len(ref) > 64 {
		return false
	}
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func splitNonEmptyLinesSorted(out string) []string {
	var items []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			items = append(items, line)
		}
	}
	slices.Sort(items)
	return items
}

// InspectBranch reads the current head commit and reachable tags for branch from the local mirror.
func (s *Service) InspectBranch(ctx context.Context, projectKey, repoName, branch string) (BranchState, error) {
	if branch == "" {
		branch = "main"
	}
	mirror := s.mirrorPath(projectKey, repoName)
	commit, err := mirrorCommit(ctx, mirror, branch)
	if err != nil {
		return BranchState{}, err
	}
	out, err := runGit(ctx, mirror, "tag", "--merged", commit)
	if err != nil {
		return BranchState{}, err
	}
	return BranchState{
		RepoName: repoName,
		Branch:   branch,
		Commit:   commit,
		Tags:     splitNonEmptyLinesSorted(out),
	}, nil
}

// CommitLog returns an oneline commit log up to toCommit (or fromCommit..toCommit when reachable).
func (s *Service) CommitLog(ctx context.Context, projectKey, repoName, fromCommit, toCommit string, limit int) (string, error) {
	if !validGitObjectName(toCommit) {
		return "", fmt.Errorf("invalid toCommit: %q", toCommit)
	}
	if fromCommit != "" && !validGitObjectName(fromCommit) {
		return "", fmt.Errorf("invalid fromCommit: %q", fromCommit)
	}
	if limit <= 0 {
		limit = 40
	} else if limit > 100 {
		limit = 100
	}
	mirror := s.mirrorPath(projectKey, repoName)
	limitArg := fmt.Sprintf("-n%d", limit)
	if fromCommit != "" {
		if out, err := runGit(ctx, mirror, "log", "--no-decorate", "--oneline", limitArg, fromCommit+".."+toCommit); err == nil {
			return strings.TrimSpace(out), nil
		}
	}
	out, err := runGit(ctx, mirror, "log", "--no-decorate", "--oneline", limitArg, toCommit)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// ShowCommit returns the commit metadata, diffstat, and patch for commit, bounded to maxBytes.
func (s *Service) ShowCommit(ctx context.Context, projectKey, repoName, commit string, maxBytes int) (string, error) {
	if !validGitObjectName(commit) {
		return "", fmt.Errorf("invalid commit: %q", commit)
	}
	if maxBytes <= 0 {
		maxBytes = 16 * 1024
	}
	mirror := s.mirrorPath(projectKey, repoName)
	out, err := runGit(ctx, mirror, "show", "--stat", "--patch", commit, "--")
	if err != nil {
		return "", err
	}
	return boundOutput(out, maxBytes), nil
}

// TagsContaining returns all sorted tags whose ancestry includes commit.
func (s *Service) TagsContaining(ctx context.Context, projectKey, repoName, commit string) ([]string, error) {
	if !validGitObjectName(commit) {
		return nil, fmt.Errorf("invalid commit: %q", commit)
	}
	mirror := s.mirrorPath(projectKey, repoName)
	out, err := runGit(ctx, mirror, "tag", "--contains", commit)
	if err != nil {
		return nil, err
	}
	return splitNonEmptyLinesSorted(out), nil
}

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

// mirrorCommit returns the commit that ref points at in the bare mirror at mirror. ref is whatever a
// repository's default branch is set to: a branch name, or the tag name or commit hash that the current
// version holds for the repository. A name is only looked up under refs/heads/ and refs/tags/, and a commit
// only by a hash written out in full, so neither can be read as a git option or as a wider revision
// expression. Branches and tags win over a hash of the same spelling, as they do in git. An empty ref is main.
func mirrorCommit(ctx context.Context, mirror, ref string) (string, error) {
	name := strings.TrimSpace(ref)
	if name == "" {
		name = "main"
	}
	if validRefName(name) {
		for _, prefix := range []string{"refs/heads/", "refs/tags/"} {
			commit, err := mirrorRevParse(ctx, mirror, prefix+name+"^{commit}")
			if err == nil {
				return commit, nil
			}
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
		}
	}
	// A shorter string of hex digits is a branch or tag that is missing, not the start of whichever commit
	// happens to share its digits: a branch called 2026 that was deleted must not resolve to some commit.
	if isFullHash(name) {
		if commit, err := mirrorRevParse(ctx, mirror, name+"^{commit}"); err == nil {
			return commit, nil
		}
	}
	return "", fmt.Errorf("%w: %q", ErrRefNotFound, name)
}

// isFullHash reports whether name is a commit hash written out in full: the 40 hex digits of SHA-1 or the
// 64 of SHA-256, and nothing else.
func isFullHash(name string) bool {
	if len(name) != 40 && len(name) != 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// Branch is one branch or tag head as the remote advertises it. UpdatedAt is the commit time when
// the local mirror already has that commit, and nil otherwise.
type Branch struct {
	Name      string     `json:"name"`
	Commit    string     `json:"commit"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// BranchList is the outcome of one listing. Head is the branch the remote checks out by default; it is
// empty when the remote does not say. Tags holds the tag heads, an annotated tag by the commit it
// points at.
type BranchList struct {
	Head  string   `json:"head,omitempty"`
	Items []Branch `json:"items"`
	Tags  []Branch `json:"tags"`
}

// ListRemoteBranches asks the remote which branches it has, so the list is current whatever the local mirror
// holds and whatever ProdBranch is set to: a wrong default branch must not keep anyone from picking a right
// one. The mirror only contributes commit times, which put recently updated branches first. A mirror that is
// missing or unreadable leaves the order to the names.
func (s *Service) ListRemoteBranches(ctx context.Context, projectKey string, cfg Config) (BranchList, error) {
	cfg.URL = mirrorRemote(cfg.URL)
	out, err := runGitWithEnv(ctx, "", gitAuthEnv(cfg), "ls-remote", "--symref", "--", cfg.URL)
	if err != nil {
		return BranchList{}, errors.New(RedactGitError(err, cfg))
	}
	return parseLsRemote(out, s.mirrorBranchTimes(ctx, projectKey, cfg)), nil
}

// parseLsRemote reads the output of `git ls-remote --symref`, which lists every ref: the heads are what the
// pickers show, and the HEAD symref names the branch the remote checks out by default. times maps a commit to
// its commit time.
func parseLsRemote(out string, times map[string]time.Time) BranchList {
	list := BranchList{Items: []Branch{}, Tags: []Branch{}}
	// An annotated tag is listed twice, as the tag object and as the commit it points at (`<tag>^{}`);
	// the tag is kept by that commit.
	tagIndex := map[string]int{}
	addTag := func(name, commit string) {
		if !utf8.ValidString(name) {
			return
		}
		branch := Branch{Name: name, Commit: commit}
		if committed := times[commit]; !committed.IsZero() {
			branch.UpdatedAt = &committed
		}
		if i, seen := tagIndex[name]; seen {
			list.Tags[i] = branch
			return
		}
		tagIndex[name] = len(list.Tags)
		list.Tags = append(list.Tags, branch)
	}
	for _, line := range strings.Split(out, "\n") {
		left, right, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		// `ref: refs/heads/main<TAB>HEAD`
		if target, isSymref := strings.CutPrefix(left, "ref: "); isSymref {
			if name, isHead := strings.CutPrefix(target, "refs/heads/"); right == "HEAD" && isHead {
				list.Head = name
			}
			continue
		}
		if tag, isTag := strings.CutPrefix(right, "refs/tags/"); isTag {
			addTag(strings.TrimSuffix(tag, "^{}"), left)
			continue
		}
		name, isHead := strings.CutPrefix(right, "refs/heads/")
		// A name that is not valid UTF-8 could not survive JSON and be picked correctly.
		if !isHead || !utf8.ValidString(name) {
			continue
		}
		branch := Branch{Name: name, Commit: left}
		if committed := times[left]; !committed.IsZero() {
			branch.UpdatedAt = &committed
		}
		list.Items = append(list.Items, branch)
	}
	slices.SortStableFunc(list.Items, func(a, b Branch) int {
		if c := cmp.Compare(branchRank(b), branchRank(a)); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	slices.SortStableFunc(list.Tags, func(a, b Branch) int {
		if c := cmp.Compare(branchRank(b), branchRank(a)); c != 0 {
			return c
		}
		return strings.Compare(b.Name, a.Name)
	})
	return list
}

// branchRank orders branches by commit time, newest first, as the forges list them. A branch whose commit the
// mirror does not have was pushed after the mirror's last sync, so it counts as the newest of all.
func branchRank(b Branch) int64 {
	if b.UpdatedAt == nil {
		return math.MaxInt64
	}
	return b.UpdatedAt.Unix()
}

// mirrorBranchTimes reads the commit time of every branch and tag the local mirror has. It is best effort: a
// mirror that is missing or unreadable only costs the order and the timestamps.
func (s *Service) mirrorBranchTimes(ctx context.Context, projectKey string, cfg Config) map[string]time.Time {
	out, err := runGit(ctx, s.mirrorPath(projectKey, cfg.Name), "for-each-ref", "--format=%(objectname) %(committerdate:unix)", "refs/heads", "refs/tags")
	if err != nil {
		return nil
	}
	times := map[string]time.Time{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		sha, seconds, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		if unix, err := strconv.ParseInt(seconds, 10, 64); err == nil {
			times[sha] = time.Unix(unix, 0).UTC()
		}
	}
	return times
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
