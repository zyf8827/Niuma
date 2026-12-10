package media

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"niuma/internal/harness/llm"
)

type AudioSegmentPlan struct {
	Index       int
	StartSec    int
	DurationSec int
}

type AudioPlan struct {
	TotalDurationSec int
	EffectiveSec     int
	Truncated        bool
	Segments         []AudioSegmentPlan
}

// PlanAudioSegments enforces a max-minutes truncation and segment-seconds chunking
// so long recordings never exceed vLLM / OpenAI ASR single-request limits. Zero values
// fall back to 10 minutes and 180 seconds.
func PlanAudioSegments(totalDurationSec, maxMinutes, segmentSeconds int) AudioPlan {
	maxMin := maxMinutes
	if maxMin <= 0 {
		maxMin = 10
	}
	segSec := segmentSeconds
	if segSec <= 0 {
		segSec = 180
	}
	maxSec := maxMin * 60
	effective := totalDurationSec
	truncated := false
	if effective > maxSec {
		effective = maxSec
		truncated = true
	}
	if effective <= 0 {
		effective = segSec
	}
	var segs []AudioSegmentPlan
	for idx, start := 0, 0; start < effective; idx, start = idx+1, start+segSec {
		dur := segSec
		if start+dur > effective {
			dur = effective - start
		}
		segs = append(segs, AudioSegmentPlan{Index: idx, StartSec: start, DurationSec: dur})
	}
	return AudioPlan{
		TotalDurationSec: totalDurationSec,
		EffectiveSec:     effective,
		Truncated:        truncated,
		Segments:         segs,
	}
}

// BuildSceneKeyframeArgs builds ffmpeg args combining scene-change detection with a guaranteed fallback interval
// so fleeting mobile UI error toasts are captured without blowing up frame counts. Zero values
// fall back to a 0.15 scene threshold, a 2 second interval and 16 frames.
func BuildSceneKeyframeArgs(videoPath, outPattern string, sceneThreshold float64, fallbackIntervalSec, maxKeyframes int) []string {
	scene := sceneThreshold
	if scene <= 0 {
		scene = 0.15
	}
	interval := fallbackIntervalSec
	if interval <= 0 {
		interval = 2
	}
	maxFrames := maxKeyframes
	if maxFrames <= 0 {
		maxFrames = 16
	}
	filter := fmt.Sprintf("select='gt(scene,%.2f)+isnan(prev_selected_t)+gte(t-prev_selected_t,%d)',scale='min(1280,iw)':-2", scene, interval)
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-i", videoPath,
		"-vf", filter,
		"-vsync", "vfr",
		"-frames:v", fmt.Sprintf("%d", maxFrames),
		outPattern,
	}
}

const rangeFrameLimit = 40

// BuildRangeFrameArgs extracts dense frames in [startSec, endSec] at fps (capped at 5 fps) for Agent deep-dive.
func BuildRangeFrameArgs(videoPath, outPattern string, startSec, endSec, fps float64) []string {
	if startSec < 0 {
		startSec = 0
	}
	if endSec <= startSec {
		endSec = startSec + 5
	}
	if endSec-startSec > 30 {
		endSec = startSec + 30
	}
	if fps <= 0 {
		fps = 2
	}
	if fps > 5 {
		fps = 5
	}
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-ss", fmt.Sprintf("%.2f", startSec),
		"-to", fmt.Sprintf("%.2f", endSec),
		"-i", videoPath,
		"-vf", fmt.Sprintf("fps=%.2f,scale='min(1280,iw)':-2", fps),
		"-frames:v", fmt.Sprint(rangeFrameLimit),
		outPattern,
	}
}

var showinfoPTSTimeRe = regexp.MustCompile(`pts_time:([0-9]+(?:\.[0-9]+)?)`)

// WithShowinfo enables info logging and appends showinfo so ffmpeg prints frame pts_time values.
func WithShowinfo(args []string) []string {
	out := make([]string, len(args))
	copy(out, args)
	for i := 0; i < len(out)-1; i++ {
		if out[i] == "-loglevel" {
			out[i+1] = "info"
		}
		if out[i] == "-vf" {
			out[i+1] += ",showinfo"
		}
	}
	return out
}

// ParseShowinfoTimes extracts pts_time seconds from ffmpeg showinfo output lines.
func ParseShowinfoTimes(ffmpegOutput string) []float64 {
	var times []float64
	for _, line := range strings.Split(ffmpegOutput, "\n") {
		if !strings.Contains(line, "showinfo") {
			continue
		}
		m := showinfoPTSTimeRe.FindStringSubmatch(line)
		if len(m) != 2 {
			continue
		}
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			times = append(times, v)
		}
	}
	return times
}

type ASRClient interface {
	TranscribeAudio(ctx context.Context, profileName, filename string, audioBytes []byte, language string) (*llm.Transcript, error)
}

// TranscribeLongAudio trims audio to maxMinutes, slices into segmentSeconds WAV chunks via ffmpeg,
// sends each chunk to the configured OpenAI/vLLM ASR endpoint, and stitches timestamped output.
func TranscribeLongAudio(ctx context.Context, asr ASRClient, profileName, audioPath string, totalDurationSec int, language string, maxMinutes, segmentSeconds int) (string, error) {
	plan := PlanAudioSegments(totalDurationSec, maxMinutes, segmentSeconds)
	tmpDir, err := os.MkdirTemp("", "niuma-asr-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	var out strings.Builder
	if plan.Truncated {
		fmt.Fprintf(&out, "[音频总长 %s，已自动截断并仅转写前 %d 分钟]\n", formatMMSS(plan.TotalDurationSec), maxMinutes)
	}
	for _, seg := range plan.Segments {
		chunkPath := filepath.Join(tmpDir, fmt.Sprintf("seg_%03d.wav", seg.Index))
		cmd := exec.CommandContext(ctx, "ffmpeg",
			"-hide_banner", "-loglevel", "error", "-y",
			"-ss", fmt.Sprintf("%d", seg.StartSec),
			"-t", fmt.Sprintf("%d", seg.DurationSec),
			"-i", audioPath,
			"-vn", "-ar", "16000", "-ac", "1", "-c:a", "pcm_s16le",
			chunkPath,
		)
		if b, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("ffmpeg audio slice failed: %w (%s)", err, strings.TrimSpace(string(b)))
		}
		raw, err := os.ReadFile(chunkPath)
		if err != nil {
			return "", err
		}
		tr, err := asr.TranscribeAudio(ctx, profileName, filepath.Base(chunkPath), raw, language)
		if err != nil {
			return "", fmt.Errorf("asr segment %d failed: %w", seg.Index, err)
		}
		if strings.TrimSpace(tr.Text) != "" {
			fmt.Fprintf(&out, "[%s - %s] %s\n", formatMMSS(seg.StartSec), formatMMSS(seg.StartSec+seg.DurationSec), strings.TrimSpace(tr.Text))
		}
	}
	return strings.TrimSpace(out.String()), nil
}

func formatMMSS(sec int) string {
	return fmt.Sprintf("%02d:%02d", sec/60, sec%60)
}

// --- Project-isolated Multimodal Attachment Vector Index (Image-to-Historical-Ticket Search) ---

type MediaRecord struct {
	ProjectID    string    `json:"project_id"`
	TicketID     string    `json:"ticket_id"`
	TicketNumber string    `json:"ticket_number"`
	FileID       string    `json:"file_id"`
	Caption      string    `json:"caption"`
	Vector       []float32 `json:"-"`
}

type SimilarMediaHit struct {
	TicketID     string  `json:"ticket_id"`
	TicketNumber string  `json:"ticket_number"`
	FileID       string  `json:"file_id"`
	Caption      string  `json:"caption"`
	Score        float64 `json:"score"`
}

type MediaVectorIndex struct {
	mu       sync.RWMutex
	filePath string
	records  []MediaRecord
}

func NewMediaVectorIndex() *MediaVectorIndex {
	return &MediaVectorIndex{}
}

type persistedMediaRecord struct {
	ProjectID    string    `json:"project_id"`
	TicketID     string    `json:"ticket_id"`
	TicketNumber string    `json:"ticket_number"`
	FileID       string    `json:"file_id"`
	Caption      string    `json:"caption"`
	Vector       []float32 `json:"vector"`
}

// NewMediaVectorIndexWithFile creates a vector index backed by a JSON file on disk.
func NewMediaVectorIndexWithFile(path string) *MediaVectorIndex {
	idx := &MediaVectorIndex{filePath: strings.TrimSpace(path)}
	if idx.filePath != "" {
		if raw, err := os.ReadFile(idx.filePath); err == nil {
			var loaded []persistedMediaRecord
			if json.Unmarshal(raw, &loaded) == nil {
				idx.records = make([]MediaRecord, 0, len(loaded))
				for _, r := range loaded {
					idx.records = append(idx.records, MediaRecord{
						ProjectID:    r.ProjectID,
						TicketID:     r.TicketID,
						TicketNumber: r.TicketNumber,
						FileID:       r.FileID,
						Caption:      r.Caption,
						Vector:       r.Vector,
					})
				}
			}
		}
	}
	return idx
}

func (idx *MediaVectorIndex) Upsert(rec MediaRecord) {
	idx.mu.Lock()
	replaced := false
	for i, r := range idx.records {
		if r.ProjectID == rec.ProjectID && r.FileID == rec.FileID {
			idx.records[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		idx.records = append(idx.records, rec)
	}
	var snap []persistedMediaRecord
	if idx.filePath != "" {
		snap = make([]persistedMediaRecord, 0, len(idx.records))
		for _, r := range idx.records {
			snap = append(snap, persistedMediaRecord{
				ProjectID:    r.ProjectID,
				TicketID:     r.TicketID,
				TicketNumber: r.TicketNumber,
				FileID:       r.FileID,
				Caption:      r.Caption,
				Vector:       r.Vector,
			})
		}
	}
	filePath := idx.filePath
	idx.mu.Unlock()

	if filePath != "" {
		if raw, err := json.Marshal(snap); err == nil {
			_ = os.MkdirAll(filepath.Dir(filePath), 0o755)
			tmp := filePath + ".tmp"
			if os.WriteFile(tmp, raw, 0o600) == nil {
				_ = os.Rename(tmp, filePath)
			}
		}
	}
}

func (idx *MediaVectorIndex) SearchSimilar(projectID string, queryVec []float32, topK int) []SimilarMediaHit {
	if topK <= 0 {
		topK = 5
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()

	var hits []SimilarMediaHit
	for _, r := range idx.records {
		if r.ProjectID != projectID || len(r.Vector) != len(queryVec) || len(queryVec) == 0 {
			continue
		}
		sc := cosineSim(queryVec, r.Vector)
		hits = append(hits, SimilarMediaHit{
			TicketID:     r.TicketID,
			TicketNumber: r.TicketNumber,
			FileID:       r.FileID,
			Caption:      r.Caption,
			Score:        math.Round(sc*10000) / 10000,
		})
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > topK {
		hits = hits[:topK]
	}
	return hits
}

func cosineSim(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		na += fa * fa
		nb += fb * fb
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
