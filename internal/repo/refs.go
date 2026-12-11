package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	// ErrRefNotFound is returned for a name that is neither a branch, a tag nor a commit of the mirror.
	ErrRefNotFound = errors.New("ref not found in repository mirror")
	// ErrPathNotFound is returned for a path that commit does not have.
	ErrPathNotFound = errors.New("path not found in commit")
	// ErrInvalidPath is returned for a path that cannot name a file inside a repository.
	ErrInvalidPath = errors.New("invalid repository path")
	// ErrInvalidPattern is returned for a search pattern that cannot be passed to git grep.
	ErrInvalidPattern = errors.New("invalid search pattern")
)

// maxRangeCommits bounds how many commits one RangeCommits call returns.
const maxRangeCommits = 500

// ResolveRef returns the commit that ref points at in the local mirror. ref is a branch name, a tag
// name or a commit hash. A name is only ever looked up under refs/heads/ and refs/tags/, and a hash
// has to be hex, so neither can be read as a git option or as a wider revision expression. Branches
// and tags win over an abbreviated hash of the same spelling, as they do in git.
func (s *Service) ResolveRef(ctx context.Context, projectKey, repoName, ref string) (string, error) {
	name := strings.TrimSpace(ref)
	mirror := s.mirrorPath(projectKey, repoName)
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
	if validGitObjectName(name) {
		if commit, err := mirrorRevParse(ctx, mirror, name+"^{commit}"); err == nil {
			return commit, nil
		}
	}
	if _, err := os.Stat(mirror); err != nil {
		return "", fmt.Errorf("%w: %q, repository mirror is not synchronized yet", ErrRefNotFound, name)
	}
	return "", fmt.Errorf("%w: %q", ErrRefNotFound, name)
}

// Commit is one commit of a version range, laid out for a model to read.
type Commit struct {
	SHA     string    `json:"sha"`
	Author  string    `json:"author,omitempty"`
	Date    time.Time `json:"date"`
	Subject string    `json:"subject"`
	Body    string    `json:"body,omitempty"`
}

// RangeCommits returns the non-merge commits reachable from toCommit but not from fromCommit, newest
// first, starting after the first offset. At most limit come back; the bool says whether the range holds
// more than offset+limit.
func (s *Service) RangeCommits(ctx context.Context, projectKey, repoName, fromCommit, toCommit string, offset, limit int) ([]Commit, bool, error) {
	if err := validateCommitRange(fromCommit, toCommit); err != nil {
		return nil, false, err
	}
	if offset < 0 {
		offset = 0
	} else if offset > maxRangeOffset {
		offset = maxRangeOffset
	}
	if limit <= 0 {
		limit = 100
	} else if limit > maxRangeCommits {
		limit = maxRangeCommits
	}
	// One commit more than asked for tells whether the range continues past this page.
	out, err := runGit(ctx, s.mirrorPath(projectKey, repoName), "log", "--no-merges", "--format="+rangeCommitFormat,
		fmt.Sprintf("--skip=%d", offset), fmt.Sprintf("-n%d", limit+1), fromCommit+".."+toCommit)
	if err != nil {
		return nil, false, err
	}
	commits := parseRangeCommits(out)
	truncated := len(commits) > limit
	if truncated {
		commits = commits[:limit]
	}
	return commits, truncated, nil
}

// maxRangeOffset is as far into a range as one page may start; past it the commits are better found by
// narrowing the range itself.
const maxRangeOffset = 10000

// rangeCommitFormat separates fields with the unit separator and commits with the record separator,
// so a message that holds newlines or tabs still splits cleanly.
const rangeCommitFormat = "%H%x1f%an%x1f%aI%x1f%s%x1f%b%x1e"

func parseRangeCommits(out string) []Commit {
	var commits []Commit
	for _, record := range strings.Split(out, "\x1e") {
		parts := strings.Split(strings.TrimSpace(record), "\x1f")
		if len(parts) < 5 || parts[0] == "" {
			continue
		}
		date, _ := time.Parse(time.RFC3339, parts[2])
		commits = append(commits, Commit{
			SHA:     parts[0],
			Author:  cutBytes(parts[1], 200),
			Date:    date,
			Subject: cutBytes(strings.TrimSpace(parts[3]), 500),
			Body:    cutBytes(strings.TrimSpace(strings.Join(parts[4:], "\x1f")), 2000),
		})
	}
	return commits
}

// CountCommits returns how many non-merge commits lie in fromCommit..toCommit.
func (s *Service) CountCommits(ctx context.Context, projectKey, repoName, fromCommit, toCommit string) (int, error) {
	if err := validateCommitRange(fromCommit, toCommit); err != nil {
		return 0, err
	}
	out, err := runGit(ctx, s.mirrorPath(projectKey, repoName), "rev-list", "--count", "--no-merges", fromCommit+".."+toCommit)
	if err != nil {
		return 0, err
	}
	count, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("parse commit count %q: %w", strings.TrimSpace(out), err)
	}
	return count, nil
}

// DiffStat returns the diffstat from fromCommit to toCommit, bounded to maxBytes.
func (s *Service) DiffStat(ctx context.Context, projectKey, repoName, fromCommit, toCommit string, maxBytes int) (string, error) {
	if err := validateCommitRange(fromCommit, toCommit); err != nil {
		return "", err
	}
	if maxBytes <= 0 {
		maxBytes = 12 * 1024
	}
	out, err := runGit(ctx, s.mirrorPath(projectKey, repoName), "diff", "--no-color", "--stat=200", "--stat-count=200", fromCommit, toCommit, "--")
	if err != nil {
		return "", err
	}
	return boundOutput(out, maxBytes), nil
}

// DiffPaths returns the patch from fromCommit to toCommit for the given paths, bounded to maxBytes.
func (s *Service) DiffPaths(ctx context.Context, projectKey, repoName, fromCommit, toCommit string, paths []string, maxBytes int) (string, error) {
	if err := validateCommitRange(fromCommit, toCommit); err != nil {
		return "", err
	}
	args := []string{"diff", "--no-color", "--no-ext-diff", "--unified=3", fromCommit, toCommit, "--"}
	for _, path := range paths {
		if !validTreePath(strings.Trim(path, "/")) {
			return "", fmt.Errorf("%w: %q", ErrInvalidPath, path)
		}
		args = append(args, strings.Trim(path, "/"))
	}
	if len(paths) == 0 {
		return "", fmt.Errorf("%w: no path given", ErrInvalidPath)
	}
	if maxBytes <= 0 {
		maxBytes = 24 * 1024
	}
	out, err := runGit(ctx, s.mirrorPath(projectKey, repoName), args...)
	if err != nil {
		return "", err
	}
	return boundOutput(out, maxBytes), nil
}

// maxBlobBytes is the largest file ShowFile returns; anything bigger is not something a model should
// read whole anyway.
const maxBlobBytes = 1 << 22

// ShowFile returns the content of path as it stands in commit, bounded to maxBytes.
func (s *Service) ShowFile(ctx context.Context, projectKey, repoName, commit, path string, maxBytes int) (string, error) {
	if !validGitObjectName(commit) {
		return "", fmt.Errorf("invalid commit: %q", commit)
	}
	path = strings.Trim(path, "/")
	if !validTreePath(path) {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, path)
	}
	mirror := s.mirrorPath(projectKey, repoName)
	sizeOut, err := runGit(ctx, mirror, "cat-file", "-s", commit+":"+path)
	if err != nil {
		return "", fmt.Errorf("%w: %q in %s", ErrPathNotFound, path, commit)
	}
	if size, err := strconv.Atoi(strings.TrimSpace(sizeOut)); err == nil && size > maxBlobBytes {
		return "", fmt.Errorf("%w: %q is %d bytes", ErrInvalidPath, path, size)
	}
	out, err := runGit(ctx, mirror, "show", commit+":"+path)
	if err != nil {
		return "", err
	}
	if strings.IndexByte(out[:min(len(out), 8000)], 0) >= 0 {
		return "（二进制文件，内容未显示）", nil
	}
	if maxBytes <= 0 {
		maxBytes = 32 * 1024
	}
	return boundOutput(out, maxBytes), nil
}

// GrepAt searches the tree of commit for pattern, under path when one is given, and returns the
// matching lines, bounded to maxBytes. No match is an empty string, not an error.
func (s *Service) GrepAt(ctx context.Context, projectKey, repoName, commit, pattern, path string, maxBytes int) (string, error) {
	if !validGitObjectName(commit) {
		return "", fmt.Errorf("invalid commit: %q", commit)
	}
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || len(pattern) > 200 || strings.ContainsAny(pattern, "\x00\n") {
		return "", fmt.Errorf("%w: pattern %q", ErrInvalidPattern, pattern)
	}
	path = strings.Trim(path, "/")
	if path != "" && !validTreePath(path) {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, path)
	}
	args := []string{"grep", "-n", "-I", "--max-count=50", "-e", pattern, commit, "--"}
	if path != "" {
		args = append(args, path)
	}
	mirror := s.mirrorPath(projectKey, repoName)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = mirror
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", nil
		}
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	if maxBytes <= 0 {
		maxBytes = 16 * 1024
	}
	// git grep starts every match with the tree it searched; that commit is the same on each line and
	// already known to the caller.
	return boundOutput(strings.ReplaceAll(stdout.String(), commit+":", ""), maxBytes), nil
}

func validateCommitRange(fromCommit, toCommit string) error {
	if !validGitObjectName(fromCommit) {
		return fmt.Errorf("invalid fromCommit: %q", fromCommit)
	}
	if !validGitObjectName(toCommit) {
		return fmt.Errorf("invalid toCommit: %q", toCommit)
	}
	return nil
}

// validRefName reports whether name can only be a plain branch or tag name: no revision syntax, no
// option-like prefix, and nothing git forbids inside a reference name.
func validRefName(name string) bool {
	if name == "" || len(name) > 200 || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") ||
		strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") ||
		strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{") {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool {
		return r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r)
	})
}

// validTreePath reports whether path can be passed after `--` to name a file in the tree.
func validTreePath(path string) bool {
	if path == "" || len(path) > 300 || strings.HasPrefix(path, "-") || strings.HasPrefix(path, ":") {
		return false
	}
	return !strings.ContainsFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func mirrorRevParse(ctx context.Context, mirror, rev string) (string, error) {
	out, err := runGit(ctx, mirror, "rev-parse", "--verify", "--quiet", rev)
	if err != nil {
		return "", err
	}
	commit := strings.TrimSpace(out)
	if !validGitObjectName(commit) {
		return "", fmt.Errorf("rev-parse %s returned %q, not a commit hash", rev, commit)
	}
	return commit, nil
}

// cutBytes returns the first maxBytes of out, cut at a rune boundary.
func cutBytes(out string, maxBytes int) string {
	if len(out) <= maxBytes {
		return out
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return out[:cut]
}

// boundOutput is cutBytes for text handed to a model: what it cuts ends in a note, so the model knows
// the output continues.
func boundOutput(out string, maxBytes int) string {
	if len(out) <= maxBytes {
		return out
	}
	return cutBytes(out, maxBytes) + "\n…(truncated)"
}
