package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func tagNames(list BranchList) []string {
	names := make([]string, 0, len(list.Tags))
	for _, item := range list.Tags {
		names = append(names, item.Name)
	}
	return names
}

func TestService_ResolveRefAcceptsBranchTagAndCommit(t *testing.T) {
	ctx := context.Background()
	src := initSourceRepo(t, "src-backend", "main")
	c1 := commitFile(t, src, "app.go", "package main\n", "feat: initial")
	if _, err := runGit(ctx, src, "tag", "v1.0.0"); err != nil {
		t.Fatal(err)
	}
	c2 := commitFile(t, src, "export.go", "package main\nfunc export() {}\n", "feat: export")
	if _, err := runGit(ctx, src, "tag", "-a", "v1.1.0", "-m", "release 1.1.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, src, "checkout", "-b", "release/1.1"); err != nil {
		t.Fatal(err)
	}
	c3 := commitFile(t, src, "hotfix.go", "package main\nfunc hotfix() {}\n", "fix: hotfix")

	svc := NewService(t.TempDir())
	if _, err := svc.SyncMirror(ctx, "ERP", Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatalf("SyncMirror failed: %v", err)
	}

	for _, tc := range []struct{ ref, want string }{
		{"main", c2},
		{"release/1.1", c3},
		{"v1.0.0", c1},
		// An annotated tag resolves to the commit it points at, not to the tag object.
		{"v1.1.0", c2},
		{c3, c3},
		{"  main  ", c2},
	} {
		got, err := svc.ResolveRef(ctx, "ERP", "backend", tc.ref)
		if err != nil || got != tc.want {
			t.Fatalf("ResolveRef(%q) = %q, %v; want %s", tc.ref, got, err, tc.want)
		}
	}

	// A branch whose name is spelled like a hash wins over the hash, as it does in git.
	if _, err := runGit(ctx, src, "branch", c2[:8], c1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncMirror(ctx, "ERP", Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.ResolveRef(ctx, "ERP", "backend", c2[:8]); err != nil || got != c1 {
		t.Fatalf("ResolveRef(%q) = %q, %v; want the branch tip %s", c2[:8], got, err, c1)
	}

	// A shortened hash is not a ref: a name made of hex digits that is neither a branch nor a tag is
	// missing, not the start of some commit.
	for _, ref := range []string{"", "no-such-branch", "main~1", "main^{tree}", "--all", "v9.9.9", c3[:8]} {
		got, err := svc.ResolveRef(ctx, "ERP", "backend", ref)
		if !errors.Is(err, ErrRefNotFound) {
			t.Fatalf("ResolveRef(%q) = %q, %v; want ErrRefNotFound", ref, got, err)
		}
	}

	// A repository whose mirror was never synchronized has nothing to resolve either.
	if _, err := svc.ResolveRef(ctx, "ERP", "frontend", "main"); !errors.Is(err, ErrRefNotFound) {
		t.Fatalf("resolving against a missing mirror: %v; want ErrRefNotFound", err)
	}
}

func TestService_RangeCommitsAndChangesBetweenTwoCommits(t *testing.T) {
	ctx := context.Background()
	src := initSourceRepo(t, "src-backend", "main")
	c1 := commitFile(t, src, "app.go", "package main\nfunc main() {}\n", "feat: initial")
	c2 := commitFile(t, src, "export.go", "package main\nfunc export() {}\n", "feat: export\n\nadds paging to export")
	if _, err := runGit(ctx, src, "checkout", "-b", "feature"); err != nil {
		t.Fatal(err)
	}
	c4 := commitFile(t, src, "paging.go", "package paging\nfunc Page() {}\n", "feat: paging")
	if _, err := runGit(ctx, src, "checkout", "main"); err != nil {
		t.Fatal(err)
	}
	c3 := commitFile(t, src, "app.go", "package main\nfunc main() { export() }\n", "fix: call export")
	if _, err := runGit(ctx, src, "merge", "--no-ff", "feature", "-m", "merge feature"); err != nil {
		t.Fatal(err)
	}
	head, err := runGit(ctx, src, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	merge := strings.TrimSpace(head)

	svc := NewService(t.TempDir())
	if _, err := svc.SyncMirror(ctx, "ERP", Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatalf("SyncMirror failed: %v", err)
	}

	// Merge commits carry no change of their own, so only the three real commits come back.
	commits, truncated, err := svc.RangeCommits(ctx, "ERP", "backend", c1, merge, 0, 10)
	if err != nil || truncated || len(commits) != 3 {
		t.Fatalf("RangeCommits = %+v, truncated=%v, err=%v; want 3 commits", commits, truncated, err)
	}
	shas := []string{commits[0].SHA, commits[1].SHA, commits[2].SHA}
	slices.Sort(shas)
	for _, expected := range []string{c2, c3, c4} {
		if !slices.Contains(shas, expected) {
			t.Fatalf("RangeCommits shas = %v, want to contain %s", shas, expected)
		}
	}
	var export Commit
	for _, c := range commits {
		if c.SHA == c2 {
			export = c
		}
	}
	if export.Subject != "feat: export" || export.Body != "adds paging to export" || export.Date.IsZero() || export.Author != "test" {
		t.Fatalf("export commit = %+v, want subject, body, author and date", export)
	}

	// Two commits fewer than the range holds: the range says it continues.
	commits, truncated, err = svc.RangeCommits(ctx, "ERP", "backend", c1, merge, 0, 2)
	if err != nil || !truncated || len(commits) != 2 {
		t.Fatalf("RangeCommits(limit 2) = %d commits, truncated=%v, err=%v; want 2 and truncated", len(commits), truncated, err)
	}
	// The page after those two holds only the oldest commit, and nothing continues past it.
	last, truncated, err := svc.RangeCommits(ctx, "ERP", "backend", c1, merge, 2, 2)
	if err != nil || truncated || len(last) != 1 {
		t.Fatalf("RangeCommits(offset 2) = %+v, truncated=%v, err=%v; want the one remaining commit", last, truncated, err)
	}
	if last[0].SHA == commits[0].SHA || last[0].SHA == commits[1].SHA {
		t.Fatalf("RangeCommits(offset 2) repeated a commit of the first page: first page %v, second %s", []string{commits[0].SHA, commits[1].SHA}, last[0].SHA)
	}
	if lastPage, truncated, err := svc.RangeCommits(ctx, "ERP", "backend", c1, merge, 3, 2); err != nil || truncated || len(lastPage) != 0 {
		t.Fatalf("RangeCommits(offset 3) = %+v, truncated=%v, err=%v; want an empty page", lastPage, truncated, err)
	}

	count, err := svc.CountCommits(ctx, "ERP", "backend", c1, merge)
	if err != nil || count != 3 {
		t.Fatalf("CountCommits = %d, %v; want 3", count, err)
	}

	stat, err := svc.DiffStat(ctx, "ERP", "backend", c1, merge, 8192)
	if err != nil || !strings.Contains(stat, "export.go") || !strings.Contains(stat, "paging.go") {
		t.Fatalf("DiffStat = %q, err=%v; want the new files", stat, err)
	}

	patch, err := svc.DiffPaths(ctx, "ERP", "backend", c1, merge, []string{"app.go"}, 8192)
	if err != nil || !strings.Contains(patch, "+func main() { export() }") || strings.Contains(patch, "paging.go") {
		t.Fatalf("DiffPaths(app.go) = %q, err=%v; want only the change to app.go", patch, err)
	}

	content, err := svc.ShowFile(ctx, "ERP", "backend", merge, "export.go", 8192)
	if err != nil || content != "package main\nfunc export() {}\n" {
		t.Fatalf("ShowFile(export.go) = %q, err=%v", content, err)
	}

	grep, err := svc.GrepAt(ctx, "ERP", "backend", merge, "func export", "", 8192)
	if err != nil || grep != "export.go:2:func export() {}\n" {
		t.Fatalf("GrepAt(func export) = %q, err=%v", grep, err)
	}
	if grep, err := svc.GrepAt(ctx, "ERP", "backend", merge, "no-such-token", "", 8192); err != nil || grep != "" {
		t.Fatalf("GrepAt without a match = %q, err=%v; want empty and no error", grep, err)
	}

	// Missing and malformed inputs are refused before git sees them.
	if _, err := svc.ShowFile(ctx, "ERP", "backend", merge, "missing.go", 8192); !errors.Is(err, ErrPathNotFound) {
		t.Fatalf("ShowFile(missing.go) err = %v; want ErrPathNotFound", err)
	}
	if _, err := svc.ShowFile(ctx, "ERP", "backend", merge, "--stat", 8192); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("ShowFile(--stat) err = %v; want ErrInvalidPath", err)
	}
	if _, err := svc.ShowFile(ctx, "ERP", "backend", "--all", "app.go", 8192); err == nil {
		t.Fatal("ShowFile(--all) must be rejected")
	}
	if _, err := svc.DiffPaths(ctx, "ERP", "backend", c1, merge, nil, 8192); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("DiffPaths() err = %v; want ErrInvalidPath", err)
	}
	if _, err := svc.DiffPaths(ctx, "ERP", "backend", c1, merge, []string{"--stat"}, 8192); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("DiffPaths(--stat) err = %v; want ErrInvalidPath", err)
	}
	if _, err := svc.GrepAt(ctx, "ERP", "backend", merge, "", "", 8192); !errors.Is(err, ErrInvalidPattern) {
		t.Fatalf("GrepAt(empty pattern) err = %v; want ErrInvalidPattern", err)
	}
	if _, _, err := svc.RangeCommits(ctx, "ERP", "backend", "--all", merge, 0, 10); err == nil {
		t.Fatal("RangeCommits(--all) must be rejected")
	}
}

func TestService_ListRemoteBranchesListsTags(t *testing.T) {
	ctx := context.Background()
	src := initSourceRepo(t, "src-backend", "main")
	c1 := commitFile(t, src, "app.go", "package main\n", "feat: initial")
	if _, err := runGit(ctx, src, "tag", "v1.0.0"); err != nil {
		t.Fatal(err)
	}
	c2 := commitFile(t, src, "export.go", "package main\nfunc export() {}\n", "feat: export")
	if _, err := runGit(ctx, src, "tag", "-a", "v1.1.0", "-m", "release 1.1.0"); err != nil {
		t.Fatal(err)
	}

	cfg := Config{Name: "backend", URL: src, ProdBranch: "main"}
	// Without a mirror the tags still list, in name order, each by the commit it points at.
	list, err := NewService(t.TempDir()).ListRemoteBranches(ctx, "ERP", cfg)
	if err != nil {
		t.Fatalf("ListRemoteBranches failed: %v", err)
	}
	if got, want := tagNames(list), []string{"v1.1.0", "v1.0.0"}; !slices.Equal(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	if list.Tags[0].Commit != c2 || list.Tags[1].Commit != c1 {
		t.Fatalf("tag commits = %s, %s; want %s, %s", list.Tags[0].Commit, list.Tags[1].Commit, c2, c1)
	}
	for _, tag := range list.Tags {
		if tag.UpdatedAt != nil {
			t.Fatalf("%s carries a commit time without a mirror: %v", tag.Name, tag.UpdatedAt)
		}
	}

	svc := NewService(t.TempDir())
	if _, err := svc.SyncMirror(ctx, "ERP", cfg); err != nil {
		t.Fatalf("SyncMirror failed: %v", err)
	}
	list, err = svc.ListRemoteBranches(ctx, "ERP", cfg)
	if err != nil {
		t.Fatalf("ListRemoteBranches failed: %v", err)
	}
	for _, tag := range list.Tags {
		if tag.UpdatedAt == nil {
			t.Fatalf("%s has no commit time although the mirror holds its commit", tag.Name)
		}
	}
	// Listing tags must not leak a tag into what the branch pickers read.
	for _, branch := range list.Items {
		if strings.HasPrefix(branch.Name, "v") {
			t.Fatalf("branch %q came from a tag", branch.Name)
		}
	}
}

func TestService_ShowFileRefusesHugeAndBinaryFiles(t *testing.T) {
	ctx := context.Background()
	src := initSourceRepo(t, "src-backend", "main")
	if err := os.MkdirAll(filepath.Join(src, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "assets", "model.bin"), []byte{0x00, 0x01, 0x02, 0x00}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "notes.txt"), []byte(strings.Repeat("注", 300)), 0o644); err != nil {
		t.Fatal(err)
	}
	head := commitFile(t, src, "big.txt", strings.Repeat("x", 1<<22+1), "add big file")
	svc := NewService(t.TempDir())
	if _, err := svc.SyncMirror(ctx, "ERP", Config{Name: "backend", URL: src, ProdBranch: "main"}); err != nil {
		t.Fatalf("SyncMirror failed: %v", err)
	}

	content, err := svc.ShowFile(ctx, "ERP", "backend", head, "assets/model.bin", 8192)
	if err != nil || content != "（二进制文件，内容未显示）" {
		t.Fatalf("ShowFile(binary) = %q, err=%v", content, err)
	}
	if _, err := svc.ShowFile(ctx, "ERP", "backend", head, "big.txt", 8192); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("ShowFile(4 MiB) err = %v; want ErrInvalidPath", err)
	}
	// 100 bytes is not a multiple of the 3-byte character, so the cut has to land between characters.
	if content, err := svc.ShowFile(ctx, "ERP", "backend", head, "notes.txt", 100); err != nil || !strings.HasSuffix(content, "…(truncated)") || !utf8.ValidString(content) {
		t.Fatalf("ShowFile bounded to 100 bytes = %q, err=%v; want a truncated note on a character boundary", content, err)
	}
}
