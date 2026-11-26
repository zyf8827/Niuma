package media

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"os"
	"os/exec"
	"path/filepath"

	"mendora/internal/config"
	"mendora/internal/harness/llm"
	"mendora/internal/harness/tool"
)

type ToolDeps struct {
	Gateway      *llm.OpenAICompatGateway
	MediaIndex   *MediaVectorIndex
	MediaCfg     config.MediaConfig
	OCRProfile   string
	ASRProfile   string
	EmbedProfile string
	ResolveFile  func(fileID string) (hostPath string, err error)
	WorkspaceDir string
}

// MultimodalToolset exposes on-demand Agent deep-dive tools for phone photos, long audio, videos, and visual similarity search.
func MultimodalToolset(deps ToolDeps) []tool.Tool {
	return []tool.Tool{
		&ocrParseTool{deps: deps},
		&videoRangeFramesTool{deps: deps},
		&visualSimilarSearchTool{deps: deps},
	}
}

type ocrParseTool struct{ deps ToolDeps }

func (t *ocrParseTool) Name() string { return "ocr_parse" }
func (t *ocrParseTool) Description() string {
	return "调用高精度视觉 OCR 模型（OpenAI/vLLM 协议，如 DeepSeek-OCR/PaddleOCR-VL/Qwen-VL-OCR）解析模糊拍屏或复杂表格；若未配置远端 OCR 模型，提示使用沙箱离线 RapidOCR。"
}
func (t *ocrParseTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *ocrParseTool) Yields() bool                { return false }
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
	if t.deps.Gateway == nil || t.deps.OCRProfile == "" {
		return tool.Result{Output: "未配置远端 OCR 模型，请在沙箱 /workspace 中直接使用离线 RapidOCR（并可先用 ImageMagick/Pillow 裁切去反光后再识别）。"}, nil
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

type videoRangeFramesTool struct{ deps ToolDeps }

func (t *videoRangeFramesTool) Name() string { return "video_extract_frames" }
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
	if t.deps.Gateway == nil || t.deps.MediaIndex == nil || t.deps.EmbedProfile == "" {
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
	vecs, err := t.deps.Gateway.EmbedMultimodal(ctx, t.deps.EmbedProfile, []llm.EmbedInput{embIn}, 0)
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
