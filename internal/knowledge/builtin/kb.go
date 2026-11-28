package builtin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

var (
	ErrInvalidPath    = errors.New("invalid knowledge base path")
	ErrNotFound       = errors.New("knowledge document not found")
	ErrContentChanged = errors.New("knowledge content changed during review")
)

type DocMeta struct {
	ID         string   `yaml:"id" json:"id"`
	Type       string   `yaml:"type" json:"type"` // faq | runbook | known_issue | module | environment | glossary
	Title      string   `yaml:"title" json:"title"`
	Tags       []string `yaml:"tags" json:"tags,omitempty"`
	Modules    []string `yaml:"modules" json:"modules,omitempty"`
	Symptoms   []string `yaml:"symptoms" json:"symptoms,omitempty"`
	Status     string   `yaml:"status" json:"status"`         // active | deprecated
	Confidence string   `yaml:"confidence" json:"confidence"` // high | medium | low
	Sources    []string `yaml:"sources" json:"sources,omitempty"`
	Author     string   `yaml:"author" json:"author,omitempty"`
	UpdatedAt  string   `yaml:"updated_at" json:"updated_at,omitempty"`
}

type DocSummary struct {
	Path string  `json:"path"`
	Meta DocMeta `json:"meta"`
}

type SearchResult struct {
	Path       string   `json:"path"`
	Title      string   `json:"title"`
	Type       string   `json:"type"`
	Snippet    string   `json:"snippet"`
	Score      float64  `json:"score"`
	Confidence string   `json:"confidence"`
	Status     string   `json:"status"`
	Sources    []string `json:"sources,omitempty"`
}

type CommitEntry struct {
	Commit  string `json:"commit"`
	Date    string `json:"date"`
	Author  string `json:"author"`
	Message string `json:"message"`
}

type Service struct {
	PathSuspended func(projectKey, path string) bool
	baseDir       string
	mu            sync.Mutex
}

func NewService(dataDir string) *Service {
	return &Service{baseDir: filepath.Join(dataDir, "kb")}
}

func (s *Service) repoDir(projectKey string) string {
	return filepath.Join(s.baseDir, strings.ToUpper(projectKey))
}

func (s *Service) safeJoin(projectKey, relPath string) (string, string, error) {
	clean := filepath.ToSlash(filepath.Clean(strings.TrimPrefix(relPath, "/")))
	if clean == "." || clean == "" || strings.HasPrefix(clean, "..") || strings.Contains(clean, "/../") || strings.HasPrefix(clean, ".git") {
		return "", "", ErrInvalidPath
	}
	if !strings.HasSuffix(strings.ToLower(clean), ".md") {
		return "", "", fmt.Errorf("%w: only .md files allowed", ErrInvalidPath)
	}
	return filepath.Join(s.repoDir(projectKey), filepath.FromSlash(clean)), clean, nil
}

func (s *Service) ensureRepo(projectKey string) error {
	dir := s.repoDir(projectKey)
	for _, sub := range []string{"faq", "runbooks", "known-issues", "modules", "environment"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return nil
	}
	if err := runGit(dir, "init"); err != nil {
		return err
	}
	_ = runGit(dir, "config", "user.name", "Mendora KB")
	_ = runGit(dir, "config", "user.email", "kb@mendora.local")
	return nil
}

func ParseFrontmatter(content string) (DocMeta, string) {
	meta := DocMeta{Status: "active", Confidence: "medium"}
	trimmed := strings.TrimLeft(content, "\ufeff")
	if !strings.HasPrefix(trimmed, "---\n") {
		return meta, content
	}
	rest := trimmed[4:]
	endIdx := strings.Index(rest, "\n---\n")
	if endIdx == -1 {
		return meta, content
	}
	_ = yaml.Unmarshal([]byte(rest[:endIdx]), &meta)
	if meta.Status == "" {
		meta.Status = "active"
	}
	if meta.Confidence == "" {
		meta.Confidence = "medium"
	}
	return meta, strings.TrimSpace(rest[endIdx+5:])
}

func (s *Service) ListTree(projectKey string) ([]DocSummary, error) {
	return s.listTree(context.Background(), projectKey, false)
}

func (s *Service) listTree(ctx context.Context, projectKey string, pathsOnly bool) ([]DocSummary, error) {
	dir := s.repoDir(projectKey)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return []DocSummary{}, nil
	}
	var out []DocSummary
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") || d.Name() == "index.md" || d.Name() == "log.md" {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		if pathsOnly {
			if d.Type().IsRegular() {
				out = append(out, DocSummary{Path: filepath.ToSlash(rel)})
			}
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		meta, _ := ParseFrontmatter(string(raw))
		if meta.Title == "" {
			meta.Title = strings.TrimSuffix(filepath.Base(rel), ".md")
		}
		out = append(out, DocSummary{Path: filepath.ToSlash(rel), Meta: meta})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (s *Service) Read(projectKey, relPath string) (string, DocMeta, error) {
	full, _, err := s.safeJoin(projectKey, relPath)
	if err != nil {
		return "", DocMeta{}, err
	}
	raw, err := os.ReadFile(full)
	if errors.Is(err, os.ErrNotExist) {
		return "", DocMeta{}, ErrNotFound
	}
	if err != nil {
		return "", DocMeta{}, err
	}
	meta, _ := ParseFrontmatter(string(raw))
	return string(raw), meta, nil
}

// ReadIMAnswer confines reads to the project and limits answers to active documents.
func (s *Service) ReadIMAnswer(projectKey, relPath string) (DocMeta, string, error) {
	_, clean, err := s.safeJoin(projectKey, relPath)
	if err != nil || slices.Contains(strings.Split(clean, "/"), ".git") {
		return DocMeta{}, "", ErrNotFound
	}
	if s.IsSuspended(projectKey, clean) {
		return DocMeta{}, "", ErrNotFound
	}
	root, err := os.OpenRoot(s.repoDir(projectKey))
	if err != nil {
		return DocMeta{}, "", err
	}
	defer root.Close()
	if info, err := root.Lstat(clean); err != nil || !info.Mode().IsRegular() {
		return DocMeta{}, "", ErrNotFound
	}
	file, err := root.Open(clean)
	if err != nil {
		return DocMeta{}, "", err
	}
	defer file.Close()
	const maxBytes = 256 * 1024
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return DocMeta{}, "", ErrNotFound
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || len(raw) > maxBytes {
		return DocMeta{}, "", ErrNotFound
	}
	meta, body := ParseFrontmatter(string(raw))
	if meta.Status != "active" {
		return DocMeta{}, "", ErrNotFound
	}
	if meta.Title == "" {
		meta.Title = strings.TrimSuffix(filepath.Base(clean), ".md")
	}
	return meta, body, nil
}

func (s *Service) IsSuspended(projectKey, path string) bool {
	_, clean, err := s.safeJoin(projectKey, path)
	return err != nil || (s.PathSuspended != nil && s.PathSuspended(projectKey, clean))
}

func (s *Service) WriteIfUnchanged(projectKey, relPath, previous, content, actor, reason string) (string, error) {
	return s.write(projectKey, relPath, content, actor, reason, &previous)
}

func (s *Service) Write(projectKey, relPath, content, actor, reason string) (string, error) {
	return s.write(projectKey, relPath, content, actor, reason, nil)
}

func (s *Service) write(projectKey, relPath, content, actor, reason string, previous *string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRepo(projectKey); err != nil {
		return "", err
	}
	full, clean, err := s.safeJoin(projectKey, relPath)
	if err != nil {
		return "", err
	}
	if previous != nil {
		current, err := os.ReadFile(full)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if string(current) != *previous && string(current) != content {
			return "", ErrContentChanged
		}
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return "", err
	}
	if err := s.rebuildIndexLocked(projectKey); err != nil {
		return "", err
	}
	dir := s.repoDir(projectKey)
	if err := runGit(dir, "add", "--", clean); err != nil {
		return "", err
	}
	if err := runGit(dir, "diff", "--cached", "--quiet", "--", clean); err == nil {
		return gitHead(dir), nil
	}
	msg := fmt.Sprintf("kb(%s): %s [by %s]", clean, reason, actor)
	if err := runGit(dir, "commit", "-m", msg, "--", clean); err != nil {
		return "", err
	}
	return gitHead(dir), nil
}

func (s *Service) Delete(projectKey, relPath, actor, reason string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRepo(projectKey); err != nil {
		return "", err
	}
	full, clean, err := s.safeJoin(projectKey, relPath)
	if err != nil {
		return "", err
	}
	if err := os.Remove(full); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	}
	_ = s.rebuildIndexLocked(projectKey)
	dir := s.repoDir(projectKey)
	if err := runGit(dir, "add", "-A"); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("kb(delete %s): %s [by %s]", clean, reason, actor)
	if err := runGit(dir, "commit", "-m", msg); err != nil {
		return "", err
	}
	return gitHead(dir), nil
}

func (s *Service) Rollback(projectKey, commitSHA, actor string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.repoDir(projectKey)
	if err := runGit(dir, "revert", "--no-edit", commitSHA); err != nil {
		_ = runGit(dir, "revert", "--abort")
		return "", err
	}
	_ = s.rebuildIndexLocked(projectKey)
	_ = runGit(dir, "add", "index.md")
	if err := runGit(dir, "diff", "--cached", "--quiet"); err != nil {
		_ = runGit(dir, "commit", "--amend", "--no-edit")
	}
	_ = actor
	return gitHead(dir), nil
}

func (s *Service) History(projectKey string, limit int) ([]CommitEntry, error) {
	dir := s.repoDir(projectKey)
	if _, err := os.Stat(filepath.Join(dir, ".git")); errors.Is(err, os.ErrNotExist) {
		return []CommitEntry{}, nil
	}
	if limit <= 0 {
		limit = 30
	}
	cmd := exec.Command("git", "log", fmt.Sprintf("-n%d", limit), "--pretty=format:%h|%aI|%an|%s")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return []CommitEntry{}, nil
	}
	var entries []CommitEntry
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 4)
		if len(parts) == 4 {
			entries = append(entries, CommitEntry{
				Commit: parts[0], Date: parts[1], Author: parts[2], Message: parts[3],
			})
		}
	}
	return entries, nil
}

// Search performs hybrid lexical + CJK-bigram scoring with RRF fusion and confidence weighting.
func (s *Service) Search(projectKey, query string, topK int, includeDeprecated bool) ([]SearchResult, error) {
	return s.search(context.Background(), projectKey, query, topK, includeDeprecated, false)
}

func (s *Service) SearchIMAnswers(ctx context.Context, projectKey, query string, topK int) ([]SearchResult, error) {
	return s.search(ctx, projectKey, query, topK, false, true)
}

func (s *Service) search(ctx context.Context, projectKey, query string, topK int, includeDeprecated, imOnly bool) ([]SearchResult, error) {
	if topK <= 0 {
		topK = 5
	}
	docs, err := s.listTree(ctx, projectKey, imOnly)
	if err != nil {
		return nil, err
	}
	qTerms := tokenize(query)
	if len(qTerms) == 0 {
		return []SearchResult{}, nil
	}

	type scored struct {
		res      SearchResult
		lexScore float64
		metaHit  float64
	}
	var pool []scored
	for _, d := range docs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !includeDeprecated && (d.Meta.Status == "deprecated" || s.IsSuspended(projectKey, d.Path)) {
			continue
		}
		var meta DocMeta
		var body string
		if imOnly {
			var err error
			meta, body, err = s.ReadIMAnswer(projectKey, d.Path)
			if err != nil {
				continue
			}
			meta.Sources = nil
		} else {
			raw, _, err := s.Read(projectKey, d.Path)
			if err != nil {
				continue
			}
			meta, body = ParseFrontmatter(raw)
		}
		headerText := strings.Join(append([]string{meta.Title, meta.Type}, append(meta.Tags, meta.Symptoms...)...), " ")
		bodyTerms := termFreq(tokenize(body))
		headTerms := termFreq(tokenize(headerText))

		var lex, mhit float64
		for _, qt := range qTerms {
			if c := bodyTerms[qt]; c > 0 {
				lex += 1.0 + math.Log(float64(c))
			}
			if c := headTerms[qt]; c > 0 {
				mhit += 2.0 + math.Log(float64(c))
			}
		}
		if lex == 0 && mhit == 0 {
			continue
		}
		snippet := extractSnippet(body, query, 220)
		if !imOnly {
			meta.Title = d.Meta.Title
		}
		pool = append(pool, scored{
			res: SearchResult{
				Path:       d.Path,
				Title:      meta.Title,
				Type:       meta.Type,
				Snippet:    snippet,
				Confidence: meta.Confidence,
				Status:     meta.Status,
				Sources:    meta.Sources,
			},
			lexScore: lex,
			metaHit:  mhit,
		})
	}
	if len(pool) == 0 {
		return []SearchResult{}, nil
	}

	// RRF fusion across body lexical rank and metadata/contextual header rank (k=60).
	byLex := make([]int, len(pool))
	byMeta := make([]int, len(pool))
	for i := range pool {
		byLex[i] = i
		byMeta[i] = i
	}
	sort.Slice(byLex, func(i, j int) bool { return pool[byLex[i]].lexScore > pool[byLex[j]].lexScore })
	sort.Slice(byMeta, func(i, j int) bool { return pool[byMeta[i]].metaHit > pool[byMeta[j]].metaHit })

	rrf := make([]float64, len(pool))
	for rank, idx := range byLex {
		rrf[idx] += 1.0 / float64(60+rank+1)
	}
	for rank, idx := range byMeta {
		rrf[idx] += 1.0 / float64(60+rank+1)
	}
	for i := range pool {
		mult := 1.0
		switch pool[i].res.Confidence {
		case "high":
			mult = 1.15
		case "low":
			mult = 0.85
		}
		pool[i].res.Score = math.Round(rrf[i]*mult*10000) / 10000
	}

	sort.Slice(pool, func(i, j int) bool { return pool[i].res.Score > pool[j].res.Score })
	if len(pool) > topK {
		pool = pool[:topK]
	}
	results := make([]SearchResult, len(pool))
	for i := range pool {
		results[i] = pool[i].res
	}
	return results, nil
}

func (s *Service) rebuildIndexLocked(projectKey string) error {
	docs, err := s.ListTree(projectKey)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s 知识库索引\n\n更新于 %s\n\n", strings.ToUpper(projectKey), time.Now().UTC().Format(time.RFC3339))
	for _, d := range docs {
		fmt.Fprintf(&b, "- [%s](%s) (`%s` · `%s`)\n", d.Meta.Title, d.Path, d.Meta.Type, d.Meta.Confidence)
	}
	return os.WriteFile(filepath.Join(s.repoDir(projectKey), "index.md"), []byte(b.String()), 0o644)
}

func tokenize(s string) []string {
	s = strings.ToLower(s)
	var out []string
	var asciiBuf []rune
	var cjkRunes []rune
	flushASCII := func() {
		if len(asciiBuf) > 0 {
			out = append(out, string(asciiBuf))
			asciiBuf = asciiBuf[:0]
		}
	}
	flushCJK := func() {
		if len(cjkRunes) == 1 {
			out = append(out, string(cjkRunes))
		} else if len(cjkRunes) > 1 {
			for i := 0; i < len(cjkRunes)-1; i++ {
				out = append(out, string(cjkRunes[i:i+2]))
			}
		}
		cjkRunes = cjkRunes[:0]
	}
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			flushASCII()
			cjkRunes = append(cjkRunes, r)
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			flushCJK()
			asciiBuf = append(asciiBuf, r)
		} else {
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return out
}

func termFreq(terms []string) map[string]int {
	m := make(map[string]int, len(terms))
	for _, t := range terms {
		m[t]++
	}
	return m
}

func extractSnippet(body, query string, maxRunes int) string {
	body = strings.TrimSpace(body)
	runes := []rune(body)
	if len(runes) <= maxRunes {
		return body
	}
	lower := strings.ToLower(body)
	q := strings.ToLower(strings.TrimSpace(query))
	if idx := strings.Index(lower, q); idx >= 0 {
		start := len([]rune(body[:idx])) - 30
		if start < 0 {
			start = 0
		}
		end := start + maxRunes
		if end > len(runes) {
			end = len(runes)
		}
		return string(runes[start:end]) + "..."
	}
	return string(runes[:maxRunes]) + "..."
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
