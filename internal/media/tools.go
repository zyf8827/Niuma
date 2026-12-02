package media

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"niuma/internal/config"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/tool"
)

// SandboxOCRTimeout bounds one offline OCR run inside the sandbox: engine start-up plus at most
// ten rendered PDF pages.
const SandboxOCRTimeout = 3 * time.Minute

// sandboxOCRScript runs inside the agent sandbox image; see ocr_offline.py.
//
//go:embed ocr_offline.py
var sandboxOCRScript string

type ToolDeps struct {
	Gateway      *llm.OpenAICompatGateway
	MediaIndex   *MediaVectorIndex
	OCRProfile   string
	ASRProfile   string
	ResolveFile  func(fileID string) (hostPath string, err error)
	WorkspaceDir string
	// SandboxExec runs one bash command inside the agent sandbox and returns its combined output.
	// nil means the run has no container, so ocr_parse cannot fall back to offline OCR.
	SandboxExec func(ctx context.Context, command string) (output string, err error)
	// ResolveSandboxFile maps a file_id to its path inside the sandbox.
	ResolveSandboxFile func(fileID string) (containerPath string, err error)
}

// MultimodalToolset exposes on-demand Agent deep-dive tools for phone photos, long audio, videos, and visual similarity search.
func MultimodalToolset(deps ToolDeps) []tool.Tool {
	tools := []tool.Tool{
		&ocrParseTool{deps: deps},
		&videoRangeFramesTool{deps: deps},
		&visualSimilarSearchTool{deps: deps},
	}
	if deps.Gateway != nil && deps.ASRProfile != "" {
		tools = append(tools, &audioTranscribeTool{deps: deps})
	}
	return tools
}

type ocrParseTool struct{ deps ToolDeps }

const offlineOCRNote = "[离线 OCR] 未配置远端 OCR 模型，以下文字由沙箱内的离线 RapidOCR 识别：按阅读顺序排列，同一行相距较远的文本用 | 分隔，低置信片段单独列出。" +
	"它不按 prompt 描述界面或表格结构，数字、字母和形近字可能识别有误，引用前请结合上下文复核。\n"

func (t *ocrParseTool) Name() string                      { return "ocr_parse" }
func (t *ocrParseTool) FallbackFor() config.InputModality { return config.InputImage }
func (t *ocrParseTool) Description() string {
	return "识别图片（模糊拍屏、报错弹窗、复杂表格）和扫描件 PDF 中的文字。配置了远端视觉 OCR 模型时由它按 prompt 识别；" +
		"未配置时自动改用沙箱内的离线 RapidOCR，只返回按阅读顺序排列的文字并标出低置信片段，不能按 prompt 描述界面。" +
		"必须手动处理裁剪图片时，沙箱安装的是 rapidocr 3.x，可用 from rapidocr import RapidOCR。"
}

// Permission is write_workspace whenever the tool will execute the offline OCR script in the
// sandbox: like bash it runs a command there, so the runtime serialises it instead of starting
// several CPU-bound OCR processes at once.
func (t *ocrParseTool) Permission() tool.Permission {
	if t.usesSandbox() {
		return tool.PermWriteWorkspace
	}
	return tool.PermReadOnly
}
func (t *ocrParseTool) Yields() bool { return false }
func (t *ocrParseTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"file_id":{"type":"string"},"prompt":{"type":"string"}},"required":["file_id"]}`)
}
func (t *ocrParseTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		FileID string `json:"file_id"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if t.usesSandbox() {
		return t.runOffline(ctx, in.FileID)
	}
	if t.deps.Gateway == nil || t.deps.OCRProfile == "" {
		return tool.Result{Output: "未配置远端 OCR 模型，且当前运行没有可用的沙箱容器，无法识别图片文字", IsError: true}, nil
	}
	p, err := t.deps.ResolveFile(in.FileID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	mt := mime.TypeByExtension(filepath.Ext(p))
	if mt == "" {
		mt = "image/png"
	}
	out, err := t.deps.Gateway.OCRImage(ctx, t.deps.OCRProfile, base64.StdEncoding.EncodeToString(raw), mt, in.Prompt)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	return tool.Result{Output: out}, nil
}

// usesSandbox reports whether OCR runs offline in the sandbox: only when no remote OCR model is
// configured and the run actually has a container to execute the script in.
func (t *ocrParseTool) usesSandbox() bool {
	return (t.deps.Gateway == nil || t.deps.OCRProfile == "") && t.deps.SandboxExec != nil && t.deps.ResolveSandboxFile != nil
}

func (t *ocrParseTool) runOffline(ctx context.Context, fileID string) (tool.Result, error) {
	p, err := t.deps.ResolveSandboxFile(fileID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	out, err := t.deps.SandboxExec(ctx, BuildSandboxOCRCommand(p))
	if err != nil {
		return tool.Result{
			Output:  fmt.Sprintf("%s\n\n[沙箱离线 OCR 执行失败: %v]", strings.TrimSpace(out), err),
			IsError: true,
		}, nil
	}
	return tool.Result{Output: offlineOCRNote + strings.TrimSpace(out)}, nil
}

// BuildSandboxOCRCommand feeds the embedded script to python3 over a quoted heredoc, so the
// sandbox shell interprets neither the script nor the path, which travels as a single-quoted
// argv. Isolated mode (-I) keeps the agent-writable /workspace off sys.path.
func BuildSandboxOCRCommand(containerPath string) string {
	return "python3 -I - " + shellQuote(containerPath) + " <<'NIUMA_OFFLINE_OCR'\n" +
		strings.TrimSuffix(sandboxOCRScript, "\n") + "\nNIUMA_OFFLINE_OCR"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

type audioTranscribeTool struct{ deps ToolDeps }

func (t *audioTranscribeTool) Name() string                      { return "audio_transcribe" }
func (t *audioTranscribeTool) FallbackFor() config.InputModality { return config.InputAudio }
func (t *audioTranscribeTool) Permission() tool.Permission       { return tool.PermReadOnly }
func (t *audioTranscribeTool) Yields() bool                      { return false }
func (t *audioTranscribeTool) Description() string {
	return "使用配置的语音转写模型识别工单音频附件中的讲话内容，单个文件最多 24 MiB。"
}
func (t *audioTranscribeTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"file_id":{"type":"string"}},"required":["file_id"]}`)
}
func (t *audioTranscribeTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		FileID string `json:"file_id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	path, err := t.deps.ResolveFile(in.FileID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".wav", ".mp3", ".m4a", ".aac", ".flac", ".ogg", ".opus", ".amr", ".webm":
	default:
		return tool.Result{Output: "附件格式不支持语音转写", IsError: true}, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return tool.Result{}, err
	}
	defer file.Close()
	// shortcut: submit one file within the upload limit; use the audio slicing pipeline for longer recordings.
	const maxBytes = 24 << 20
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return tool.Result{}, err
	}
	if len(data) == 0 || len(data) > maxBytes {
		return tool.Result{Output: "音频为空或超过 24 MiB，请提供较短的音频", IsError: true}, nil
	}
	tr, err := t.deps.Gateway.TranscribeAudio(ctx, t.deps.ASRProfile, "attachment"+strings.ToLower(filepath.Ext(path)), data, "")
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Result{Output: tr.Text}, nil
}

type videoRangeFramesTool struct{ deps ToolDeps }

func (t *videoRangeFramesTool) Name() string                      { return "video_extract_frames" }
func (t *videoRangeFramesTool) FallbackFor() config.InputModality { return config.InputVideo }
func (t *videoRangeFramesTool) Description() string {
	return "对现场录屏视频的指定时间段 [start_sec, end_sec] 按高帧率（最高 5fps）加密抽帧至 /workspace/frames/，用于捕捉一闪而过的报错弹窗。"
}
func (t *videoRangeFramesTool) Permission() tool.Permission { return tool.PermWriteWorkspace }
func (t *videoRangeFramesTool) Yields() bool                { return false }
func (t *videoRangeFramesTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"file_id":{"type":"string"},"start_sec":{"type":"number"},"end_sec":{"type":"number"},"fps":{"type":"number"}},"required":["file_id","start_sec","end_sec"]}`)
}
func (t *videoRangeFramesTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		FileID   string  `json:"file_id"`
		StartSec float64 `json:"start_sec"`
		EndSec   float64 `json:"end_sec"`
		FPS      float64 `json:"fps"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	p, err := t.deps.ResolveFile(in.FileID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	outDir := filepath.Join(t.deps.WorkspaceDir, "frames", in.FileID)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	pattern := filepath.Join(outDir, "frame_%03d.jpg")
	ffArgs := BuildRangeFrameArgs(p, pattern, in.StartSec, in.EndSec, in.FPS)
	if b, err := exec.CommandContext(ctx, "ffmpeg", ffArgs...).CombinedOutput(); err != nil {
		return tool.Result{Output: fmt.Sprintf("ffmpeg extract failed: %v (%s)", err, string(b)), IsError: true}, nil
	}
	entries, _ := os.ReadDir(outDir)
	return tool.Result{Output: fmt.Sprintf("Extracted %d frame(s) into /workspace/frames/%s/", len(entries), in.FileID)}, nil
}

type visualSimilarSearchTool struct{ deps ToolDeps }

func (t *visualSimilarSearchTool) Name() string { return "visual_similar_search" }
func (t *visualSimilarSearchTool) Description() string {
	return "使用多模态 Embedding（如 Qwen3-VL-Embedding / EmbeddingGemma-2）以图搜图，在当前 Project 历史工单附图中检索长相最相似的现场报错图。"
}
func (t *visualSimilarSearchTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *visualSimilarSearchTool) Yields() bool                { return false }
func (t *visualSimilarSearchTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"file_id":{"type":"string"},"query_text":{"type":"string"},"top_k":{"type":"integer"}}}`)
}
func (t *visualSimilarSearchTool) Run(ctx context.Context, args json.RawMessage, env *tool.Env) (tool.Result, error) {
	var in struct {
		FileID    string `json:"file_id"`
		QueryText string `json:"query_text"`
		TopK      int    `json:"top_k"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if t.deps.Gateway == nil || t.deps.MediaIndex == nil {
		return tool.Result{Output: "多模态附图向量索引未启用"}, nil
	}
	embIn := llm.EmbedInput{Text: in.QueryText}
	if in.FileID != "" {
		p, err := t.deps.ResolveFile(in.FileID)
		if err != nil {
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
		embIn.ImageBase64 = base64.StdEncoding.EncodeToString(raw)
		embIn.ImageMIME = mime.TypeByExtension(filepath.Ext(p))
	}
	vecs, err := t.deps.Gateway.EmbedMultimodal(ctx, []llm.EmbedInput{embIn})
	if err != nil || len(vecs) == 0 {
		return tool.Result{Output: fmt.Sprintf("multimodal embed failed: %v", err), IsError: true}, nil
	}
	projectID := ""
	if env != nil {
		projectID = env.ProjectID
	}
	hits := t.deps.MediaIndex.SearchSimilar(projectID, vecs[0], in.TopK)
	b, _ := json.Marshal(hits)
	return tool.Result{Output: string(b)}, nil
}
