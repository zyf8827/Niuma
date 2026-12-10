package media

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"niuma/internal/harness/sandbox"
)

const mediaMetaDir = ".media"

var mediaMetaMu sync.Mutex

// FrameEntry records a controlled frame extracted by video_extract_frames.
type FrameEntry struct {
	FrameID      string  `json:"frame_id"`
	SourceFileID string  `json:"source_file_id"`
	TimestampSec float64 `json:"timestamp_sec"`
	RelPath      string  `json:"rel_path"`
}

type cachedMediaResult struct {
	Output string `json:"output"`
}

func normalizeMediaKey(id string) string {
	cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(id))))
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func mediaKeyHash(parts ...string) string {
	h := sha256.New()
	for i, part := range parts {
		if i > 0 {
			_, _ = h.Write([]byte{0})
		}
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func safeWorkspaceRelative(workspaceDir, rel string) (string, string, error) {
	if strings.TrimSpace(workspaceDir) == "" {
		return "", "", errors.New("当前工单没有可用的工作区")
	}
	clean := filepath.Clean(filepath.FromSlash(strings.TrimSpace(rel)))
	if !filepath.IsLocal(clean) || clean == "." {
		return "", "", fmt.Errorf("非法的受控媒体路径: %q", rel)
	}
	host := filepath.Join(workspaceDir, clean)
	return filepath.ToSlash(clean), host, nil
}

// RegisterFrames records extracted video frames in <workspace>/.media/manifest.json.
func RegisterFrames(workspaceDir string, entries []FrameEntry) error {
	if len(entries) == 0 || strings.TrimSpace(workspaceDir) == "" {
		return nil
	}
	mediaMetaMu.Lock()
	defer mediaMetaMu.Unlock()

	manifest, err := loadManifestUnlocked(workspaceDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.TrimSpace(entry.FrameID) == "" {
			continue
		}
		rel, _, err := safeWorkspaceRelative(workspaceDir, entry.RelPath)
		if err != nil {
			return err
		}
		entry.RelPath = rel
		entry.SourceFileID = normalizeMediaKey(entry.SourceFileID)
		manifest[entry.FrameID] = entry
	}
	return saveManifestUnlocked(workspaceDir, manifest)
}

// LookupFrame resolves a registered frame_id to its metadata, host path, and sandbox container path.
func LookupFrame(workspaceDir, frameID string) (FrameEntry, string, string, bool) {
	frameID = strings.TrimSpace(frameID)
	if frameID == "" || strings.TrimSpace(workspaceDir) == "" {
		return FrameEntry{}, "", "", false
	}
	mediaMetaMu.Lock()
	defer mediaMetaMu.Unlock()

	manifest, err := loadManifestUnlocked(workspaceDir)
	if err != nil {
		return FrameEntry{}, "", "", false
	}
	entry, ok := manifest[frameID]
	if !ok {
		return FrameEntry{}, "", "", false
	}
	rel, hostPath, err := safeWorkspaceRelative(workspaceDir, entry.RelPath)
	if err != nil {
		return FrameEntry{}, "", "", false
	}
	info, err := os.Stat(hostPath)
	if err != nil || !info.Mode().IsRegular() {
		return FrameEntry{}, "", "", false
	}
	containerPath, err := sandbox.ValidateWorkspaceWritePath(rel)
	if err != nil {
		return FrameEntry{}, "", "", false
	}
	return entry, hostPath, containerPath, true
}

func loadManifestUnlocked(workspaceDir string) (map[string]FrameEntry, error) {
	path := filepath.Join(workspaceDir, mediaMetaDir, "manifest.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]FrameEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	manifest := map[string]FrameEntry{}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, err
	}
	return manifest, nil
}

func saveManifestUnlocked(workspaceDir string, manifest map[string]FrameEntry) error {
	dir := filepath.Join(workspaceDir, mediaMetaDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".manifest-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "manifest.json"))
}

// LoadMediaCache returns a cached recognition result for the same target, mode, and prompt.
func LoadMediaCache(workspaceDir, targetKey, mode, prompt string) (string, bool) {
	if strings.TrimSpace(workspaceDir) == "" {
		return "", false
	}
	key := mediaKeyHash(normalizeMediaKey(targetKey), strings.TrimSpace(mode), strings.TrimSpace(prompt))
	path := filepath.Join(workspaceDir, mediaMetaDir, "cache", key+".json")
	mediaMetaMu.Lock()
	raw, err := os.ReadFile(path)
	mediaMetaMu.Unlock()
	if err != nil {
		return "", false
	}
	var cached cachedMediaResult
	if json.Unmarshal(raw, &cached) != nil || strings.TrimSpace(cached.Output) == "" {
		return "", false
	}
	return cached.Output, true
}

// SaveMediaCache stores a recognition result in the workspace cache.
func SaveMediaCache(workspaceDir, targetKey, mode, prompt, output string) {
	if strings.TrimSpace(workspaceDir) == "" || strings.TrimSpace(output) == "" {
		return
	}
	dir := filepath.Join(workspaceDir, mediaMetaDir, "cache")
	key := mediaKeyHash(normalizeMediaKey(targetKey), strings.TrimSpace(mode), strings.TrimSpace(prompt))
	raw, err := json.Marshal(cachedMediaResult{Output: output})
	if err != nil {
		return
	}
	mediaMetaMu.Lock()
	defer mediaMetaMu.Unlock()
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".cache-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return
	}
	if tmp.Close() == nil {
		_ = os.Rename(tmp.Name(), filepath.Join(dir, key+".json"))
	}
}

// SaveMediaTranscript appends recognized text for targetKey so media evidence excerpts can be verified.
func SaveMediaTranscript(workspaceDir, targetKey, text string) {
	targetKey = normalizeMediaKey(targetKey)
	text = strings.TrimSpace(text)
	if strings.TrimSpace(workspaceDir) == "" || targetKey == "" || text == "" {
		return
	}
	dir := filepath.Join(workspaceDir, mediaMetaDir, "transcripts")
	path := filepath.Join(dir, mediaKeyHash(targetKey)+".txt")
	mediaMetaMu.Lock()
	defer mediaMetaMu.Unlock()
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	existing, _ := os.ReadFile(path)
	if strings.Contains(string(existing), text) {
		return
	}
	var next string
	if len(existing) == 0 {
		next = text
	} else {
		next = strings.TrimRight(string(existing), "\n") + "\n\n" + text
	}
	tmp, err := os.CreateTemp(dir, ".transcript-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(next); err != nil {
		_ = tmp.Close()
		return
	}
	if tmp.Close() == nil {
		_ = os.Rename(tmp.Name(), path)
	}
}

// VerifyMediaExcerpt checks whether targetKey has recorded recognition text and whether excerpt appears in it.
func VerifyMediaExcerpt(workspaceDir, targetKey, excerpt string) (hasTranscript bool, matched bool) {
	targetKey = normalizeMediaKey(targetKey)
	excerpt = strings.TrimSpace(excerpt)
	if strings.TrimSpace(workspaceDir) == "" || targetKey == "" || excerpt == "" {
		return false, false
	}
	candidates := []string{targetKey}
	if !strings.Contains(targetKey, "/") {
		candidates = append(candidates, "tech_assist/"+targetKey)
	}
	mediaMetaMu.Lock()
	defer mediaMetaMu.Unlock()
	for _, key := range candidates {
		path := filepath.Join(workspaceDir, mediaMetaDir, "transcripts", mediaKeyHash(key)+".txt")
		raw, err := os.ReadFile(path)
		if err == nil && len(raw) > 0 {
			hasTranscript = true
			if strings.Contains(string(raw), excerpt) {
				return true, true
			}
		}
	}
	return hasTranscript, false
}
