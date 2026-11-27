package kbmigrator

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"mendora/internal/domain"
)

var (
	ErrArchiveTooLarge  = errors.New("archive extracted size exceeds limit")
	ErrArchiveTooMany   = errors.New("archive file count exceeds limit")
	ErrArchiveRatio     = errors.New("archive compression ratio exceeds limit")
	ErrArchivePathSlip  = errors.New("archive contains unsafe path")
	ErrArchiveNoTextDoc = errors.New("archive contains no readable text documents")
)

// ExtractLimits guards against zip bombs and oversized imports.
type ExtractLimits struct {
	MaxBytes            int64
	MaxFiles            int
	MaxCompressionRatio int
}

func DefaultExtractLimits() ExtractLimits {
	return ExtractLimits{
		MaxBytes:            256 << 20, // 256 MB
		MaxFiles:            2000,
		MaxCompressionRatio: 100,
	}
}

var supportedTextExts = map[string]bool{
	".md":       true,
	".markdown": true,
	".txt":      true,
	".rst":      true,
	".adoc":     true,
	".html":     true,
	".htm":      true,
	".json":     true,
	".yaml":     true,
	".yml":      true,
	".csv":      true,
	".tsv":      true,
	".log":      true,
	".ini":      true,
	".conf":     true,
	".xml":      true,
}

// ExtractArchive safely extracts readable text documents from a zip archive into destDir,
// enforcing zip-slip protection, file count, total extracted size, and compression ratio limits.
func ExtractArchive(zipPath, destDir string, limits ExtractLimits) ([]domain.KBImportSourceFile, []string, error) {
	return extractArchive(zipPath, destDir, limits, false)
}

// ExtractArchiveForWorkspace safely extracts all non-ignored files (including images, PDFs, Office docs)
// into destDir for a sandboxed Workspace Agent, while enforcing zip-slip, count, size, and ratio limits.
func ExtractArchiveForWorkspace(zipPath, destDir string, limits ExtractLimits) ([]domain.KBImportSourceFile, []string, error) {
	return extractArchive(zipPath, destDir, limits, true)
}

func extractArchive(zipPath, destDir string, limits ExtractLimits, includeBinary bool) ([]domain.KBImportSourceFile, []string, error) {
	def := DefaultExtractLimits()
	if limits.MaxBytes <= 0 {
		limits.MaxBytes = def.MaxBytes
	}
	if limits.MaxFiles <= 0 {
		limits.MaxFiles = def.MaxFiles
	}
	if limits.MaxCompressionRatio <= 0 {
		limits.MaxCompressionRatio = def.MaxCompressionRatio
	}

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, nil, fmt.Errorf("open zip archive: %w", err)
	}
	defer zr.Close()

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return nil, nil, err
	}

	var files []domain.KBImportSourceFile
	var warnings []string
	var totalBytes int64
	fileCount := 0

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		norm := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(f.Name, "\\", "/")))
		norm = strings.TrimPrefix(norm, "./")
		if norm == "" || norm == "." || strings.HasPrefix(norm, "/") || strings.HasPrefix(norm, "..") || strings.Contains(norm, "/../") {
			return nil, nil, fmt.Errorf("%w: %s", ErrArchivePathSlip, f.Name)
		}
		if shouldIgnoreEntry(norm) {
			continue
		}

		fileCount++
		if fileCount > limits.MaxFiles {
			return nil, nil, fmt.Errorf("%w (max %d)", ErrArchiveTooMany, limits.MaxFiles)
		}

		ext := strings.ToLower(filepath.Ext(norm))
		if !includeBinary && !supportedTextExts[ext] {
			warnings = append(warnings, fmt.Sprintf("跳过非文本/暂不支持直接解析的文件: %s", norm))
			continue
		}

		targetPath := filepath.Join(absDest, filepath.FromSlash(norm))
		absTarget, err := filepath.Abs(targetPath)
		if err != nil || !strings.HasPrefix(absTarget, absDest+string(filepath.Separator)) {
			return nil, nil, fmt.Errorf("%w: %s", ErrArchivePathSlip, f.Name)
		}

		rc, err := f.Open()
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("无法读取压缩包条目 %s: %v", norm, err))
			continue
		}

		remaining := limits.MaxBytes - totalBytes
		if remaining <= 0 {
			_ = rc.Close()
			return nil, nil, fmt.Errorf("%w (max %d bytes)", ErrArchiveTooLarge, limits.MaxBytes)
		}

		data, err := io.ReadAll(io.LimitReader(rc, remaining+1))
		_ = rc.Close()
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("读取条目失败 %s: %v", norm, err))
			continue
		}
		if int64(len(data)) > remaining {
			return nil, nil, fmt.Errorf("%w (max %d bytes)", ErrArchiveTooLarge, limits.MaxBytes)
		}
		if f.CompressedSize64 > 0 && int64(len(data)) > int64(f.CompressedSize64)*int64(limits.MaxCompressionRatio) && len(data) > 1<<20 {
			return nil, nil, fmt.Errorf("%w: %s", ErrArchiveRatio, norm)
		}
		isBinary := bytes.IndexByte(data, 0) >= 0 || !supportedTextExts[ext]
		if !includeBinary && isBinary {
			warnings = append(warnings, fmt.Sprintf("跳过包含二进制内容的条目: %s", norm))
			continue
		}

		if err := os.MkdirAll(filepath.Dir(absTarget), 0o755); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(absTarget, data, 0o644); err != nil {
			return nil, nil, err
		}

		totalBytes += int64(len(data))
		lines := 0
		if !isBinary {
			lines = countLines(data)
		}
		files = append(files, domain.KBImportSourceFile{
			Path:      norm,
			SizeBytes: int64(len(data)),
			Lines:     lines,
			Ext:       ext,
		})
	}

	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	if len(files) == 0 {
		return nil, warnings, ErrArchiveNoTextDoc
	}
	return files, warnings, nil
}

func shouldIgnoreEntry(norm string) bool {
	parts := strings.Split(norm, "/")
	for _, p := range parts {
		if p == "__MACOSX" || p == ".git" || p == ".DS_Store" || p == "Thumbs.db" {
			return true
		}
		if strings.HasPrefix(p, "._") {
			return true
		}
	}
	return false
}

func countLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte{'\n'})
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

var (
	reScriptStyle = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	reBlockTag    = regexp.MustCompile(`(?i)</?(p|div|br|li|tr|h[1-6]|section|article|blockquote|pre|hr)[^>]*>`)
	reAnyTag      = regexp.MustCompile(`<[^>]+>`)
	reMultiBlank  = regexp.MustCompile(`\n{3,}`)
)

// StripHTML converts exported HTML knowledge docs (e.g., Confluence/Notion) into clean readable text.
func StripHTML(raw string) string {
	s := reScriptStyle.ReplaceAllString(raw, "\n")
	s = reBlockTag.ReplaceAllString(s, "\n")
	s = reAnyTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	var cleaned []string
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t != "" {
			cleaned = append(cleaned, t)
		}
	}
	return reMultiBlank.ReplaceAllString(strings.Join(cleaned, "\n"), "\n\n")
}
