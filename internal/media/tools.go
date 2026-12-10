package media

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"niuma/internal/config"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/sandbox"
	"niuma/internal/harness/tool"
)

// SandboxOCRTimeout bounds one offline OCR run inside the sandbox: engine start-up plus at most
// ten rendered PDF pages.
const SandboxOCRTimeout = 3 * time.Minute

// DefaultRemoteOCRTimeout bounds a single remote OCR or vision model call inside ocr_parse.
const DefaultRemoteOCRTimeout = 60 * time.Second

// sandboxOCRScript runs inside the agent sandbox image; see ocr_offline.py.
//
//go:embed ocr_offline.py
var sandboxOCRScript string

type ToolDeps struct {
	Gateway           *llm.OpenAICompatGateway
	MediaIndex        *MediaVectorIndex
	OCRProfile        string
	ASRProfile        string
	ActiveChatProfile func(ctx context.Context) (config.ModelProfile, bool)
	RemoteOCRTimeout  time.Duration
	ResolveFile       func(fileID string) (hostPath string, err error)
	WorkspaceDir      string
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

func (t *ocrParseTool) Name() string { return "ocr_parse" }
func (t *ocrParseTool) Description() string {
	return "按受控路由识别工单图片、扫描件 PDF 或 video_extract_frames 登记的 frame_id。" +
		"mode=ocr（默认）按「专用 OCR 模型 → 当前对话模型图片理解 → 沙箱离线 OCR」依次路由并在失败时自动降级，适合报错弹窗、错误码与表格文字；" +
		"mode=vision 优先使用当前多模态大模型理解界面布局、白屏或按钮状态。禁止传入未登记的 /workspace 路径。"
}

// Permission is write_workspace whenever the tool can only run offline OCR in the sandbox,
// so the runtime serializes CPU-bound offline OCR processes.
func (t *ocrParseTool) Permission() tool.Permission {
	if !t.hasAnyRemoteRoute() && t.usesSandbox() {
		return tool.PermWriteWorkspace
	}
	return tool.PermReadOnly
}
func (t *ocrParseTool) Yields() bool { return false }
func (t *ocrParseTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"file_id":{"type":"string","description":"工单附件相对路径，或 video_extract_frames 返回的 frame_id"},"mode":{"type":"string","enum":["ocr","vision"],"description":"ocr（默认）优先提取文字与错误码；vision 优先理解界面布局与视觉状态"},"prompt":{"type":"string"}},"required":["file_id"]}`)
}

func (t *ocrParseTool) hasAnyRemoteRoute() bool {
	return t.deps.Gateway != nil && (t.deps.OCRProfile != "" || t.deps.ActiveChatProfile != nil)
}

func (t *ocrParseTool) usesSandbox() bool {
	return (t.deps.Gateway == nil || t.deps.OCRProfile == "") && t.deps.SandboxExec != nil && t.deps.ResolveSandboxFile != nil
}

func (t *ocrParseTool) canRunSandbox(isFrame bool) bool {
	return t.deps.SandboxExec != nil && (isFrame || t.deps.ResolveSandboxFile != nil)
}

type mediaTarget struct {
	key         string
	isFrame     bool
	frame       FrameEntry
	hostPath    string
	sandboxPath string
}

func (t *ocrParseTool) resolveTarget(fileID string) (mediaTarget, error) {
	trimmed := strings.TrimSpace(fileID)
	if trimmed == "" {
		return mediaTarget{}, errors.New("file_id 不能为空")
	}
	if frame, hostPath, containerPath, ok := LookupFrame(t.deps.WorkspaceDir, trimmed); ok {
		return mediaTarget{
			key:         frame.FrameID,
			isFrame:     true,
			frame:       frame,
			hostPath:    hostPath,
			sandboxPath: containerPath,
		}, nil
	}
	if strings.HasPrefix(trimmed, "/workspace") || strings.HasPrefix(trimmed, "video-frames-") {
		return mediaTarget{}, fmt.Errorf("未登记的工作区媒体路径 %q：请传工单附件 file_id 或 video_extract_frames 返回的 frame_id", trimmed)
	}
	return mediaTarget{key: trimmed}, nil
}

func (t *ocrParseTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		FileID string `json:"file_id"`
		Mode   string `json:"mode"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode != "vision" {
		mode = "ocr"
	}

	target, err := t.resolveTarget(in.FileID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if cached, ok := LoadMediaCache(t.deps.WorkspaceDir, target.key, mode, in.Prompt); ok {
		return tool.Result{Output: cached}, nil
	}

	// Preserve direct sandbox-only fast path without calling host ResolveFile when no remote route exists.
	if !t.hasAnyRemoteRoute() {
		if !t.canRunSandbox(target.isFrame) {
			return tool.Result{Output: "未配置远端 OCR 模型，且当前运行没有可用的沙箱容器，无法识别图片文字", IsError: true}, nil
		}
		res := t.runSandboxRoute(ctx, target, mode, nil)
		if !res.IsError {
			SaveMediaCache(t.deps.WorkspaceDir, target.key, mode, in.Prompt, res.Output)
			t.recordTranscript(target, res.Output)
		}
		return res, nil
	}

	routes := []string{"ocr_profile", "chat_vision", "sandbox_ocr"}
	if mode == "vision" {
		routes = []string{"chat_vision", "ocr_profile", "sandbox_ocr"}
	}

	var rawBytes []byte
	var mediaMIME string
	var isPDF bool
	hostResolved := target.isFrame
	loadHostBytes := func() error {
		if rawBytes != nil {
			return nil
		}
		if !hostResolved {
			if t.deps.ResolveFile == nil {
				return errors.New("附件路径解析未启用")
			}
			p, resolveErr := t.deps.ResolveFile(target.key)
			if resolveErr != nil {
				return resolveErr
			}
			target.hostPath = p
			hostResolved = true
		}
		data, readErr := os.ReadFile(target.hostPath)
		if readErr != nil {
			return readErr
		}
		rawBytes = data
		isPDF = bytes.HasPrefix(data, []byte("%PDF-")) || strings.EqualFold(filepath.Ext(target.hostPath), ".pdf")
		mediaMIME = mime.TypeByExtension(filepath.Ext(target.hostPath))
		if mediaMIME == "" {
			mediaMIME = "image/png"
		}
		return nil
	}

	remoteTimeout := t.deps.RemoteOCRTimeout
	if remoteTimeout <= 0 {
		remoteTimeout = DefaultRemoteOCRTimeout
	}

	var failures []string
	for _, route := range routes {
		if ctx.Err() != nil {
			return tool.Result{Output: fmt.Sprintf("识别已取消: %v", ctx.Err()), IsError: true}, nil
		}
		switch route {
		case "ocr_profile":
			if t.deps.Gateway == nil || t.deps.OCRProfile == "" {
				continue
			}
			if err := loadHostBytes(); err != nil {
				failures = append(failures, "专用OCR读取失败: "+err.Error())
				continue
			}
			if isPDF {
				failures = append(failures, "专用OCR跳过PDF原文件(需沙箱渲染页面)")
				continue
			}
			subCtx, cancel := context.WithTimeout(ctx, remoteTimeout)
			out, callErr := t.deps.Gateway.OCRImage(subCtx, t.deps.OCRProfile, base64.StdEncoding.EncodeToString(rawBytes), mediaMIME, in.Prompt)
			cancel()
			if callErr != nil {
				failures = append(failures, "专用OCR失败: "+callErr.Error())
				continue
			}
			if strings.TrimSpace(out) == "" {
				failures = append(failures, "专用OCR返回空结果")
				continue
			}
			formatted := formatMediaOutput(target, mode, route, failures, out)
			SaveMediaCache(t.deps.WorkspaceDir, target.key, mode, in.Prompt, formatted)
			t.recordTranscript(target, out)
			return tool.Result{Output: formatted}, nil

		case "chat_vision":
			if t.deps.Gateway == nil || t.deps.ActiveChatProfile == nil {
				continue
			}
			prof, ok := t.deps.ActiveChatProfile(ctx)
			if !ok || !prof.SupportsInput(config.InputImage) {
				continue
			}
			if err := loadHostBytes(); err != nil {
				failures = append(failures, "对话模型识图读取失败: "+err.Error())
				continue
			}
			if isPDF {
				failures = append(failures, "对话模型识图跳过PDF原文件(需沙箱渲染页面)")
				continue
			}
			prompt := strings.TrimSpace(in.Prompt)
			if prompt == "" && mode == "vision" {
				prompt = "请描述这张界面截图中的页面区域、控件状态、异常提示及完整报错文字；不要猜测看不清的字段。"
			}
			subCtx, cancel := context.WithTimeout(ctx, remoteTimeout)
			out, callErr := t.deps.Gateway.OCRImageProfile(subCtx, prof, base64.StdEncoding.EncodeToString(rawBytes), mediaMIME, prompt)
			cancel()
			if callErr != nil {
				failures = append(failures, "对话模型识图失败: "+callErr.Error())
				continue
			}
			if strings.TrimSpace(out) == "" {
				failures = append(failures, "对话模型识图返回空结果")
				continue
			}
			formatted := formatMediaOutput(target, mode, route, failures, out)
			SaveMediaCache(t.deps.WorkspaceDir, target.key, mode, in.Prompt, formatted)
			t.recordTranscript(target, out)
			return tool.Result{Output: formatted}, nil

		case "sandbox_ocr":
			if !t.canRunSandbox(target.isFrame) {
				failures = append(failures, "沙箱离线OCR不可用")
				continue
			}
			res := t.runSandboxRoute(ctx, target, mode, failures)
			if !res.IsError {
				SaveMediaCache(t.deps.WorkspaceDir, target.key, mode, in.Prompt, res.Output)
				t.recordTranscript(target, res.Output)
			}
			return res, nil
		}
	}

	if len(failures) == 0 {
		return tool.Result{Output: "没有可用的图片/OCR 识别路径", IsError: true}, nil
	}
	return tool.Result{Output: "媒体识别失败：" + strings.Join(failures, "；"), IsError: true}, nil
}

func (t *ocrParseTool) runSandboxRoute(ctx context.Context, target mediaTarget, mode string, priorFailures []string) tool.Result {
	sandboxPath := target.sandboxPath
	if sandboxPath == "" {
		p, err := t.deps.ResolveSandboxFile(target.key)
		if err != nil {
			return tool.Result{Output: err.Error(), IsError: true}
		}
		sandboxPath = p
	}
	subCtx, cancel := context.WithTimeout(ctx, SandboxOCRTimeout)
	defer cancel()
	out, err := t.deps.SandboxExec(subCtx, BuildSandboxOCRCommand(sandboxPath))
	if err != nil {
		msg := fmt.Sprintf("%s\n\n[沙箱离线 OCR 执行失败: %v]", strings.TrimSpace(out), err)
		if len(priorFailures) > 0 {
			msg = fmt.Sprintf("[前序识别失败: %s]\n%s", strings.Join(priorFailures, "；"), msg)
		}
		return tool.Result{Output: msg, IsError: true}
	}
	trimmed := strings.TrimSpace(out)
	if !target.isFrame && len(priorFailures) == 0 && mode == "ocr" {
		return tool.Result{Output: offlineOCRNote + trimmed}
	}
	return tool.Result{Output: formatMediaOutput(target, mode, "sandbox_ocr", priorFailures, trimmed)}
}

func formatMediaOutput(target mediaTarget, mode, route string, priorFailures []string, body string) string {
	body = strings.TrimSpace(body)
	if !target.isFrame && len(priorFailures) == 0 && route == "ocr_profile" && mode == "ocr" {
		return body
	}
	var header []string
	if target.isFrame {
		header = append(header, fmt.Sprintf("关键帧 %s（来源 %s @ %.2fs）", target.frame.FrameID, target.frame.SourceFileID, target.frame.TimestampSec))
	}
	switch route {
	case "ocr_profile":
		header = append(header, "识别路径: 专用OCR模型")
	case "chat_vision":
		header = append(header, "识别路径: 当前对话大模型视觉理解")
	case "sandbox_ocr":
		header = append(header, "识别路径: 沙箱离线RapidOCR")
	}
	if len(priorFailures) > 0 {
		header = append(header, "降级原因: "+strings.Join(priorFailures, "；"))
	}
	prefix := "[" + strings.Join(header, " | ") + "]\n"
	if mode == "vision" && route != "chat_vision" {
		prefix += "当前无可用多模态视觉理解模型，以下仅返回文字识别结果：\n"
	}
	return prefix + body
}

func (t *ocrParseTool) recordTranscript(target mediaTarget, text string) {
	text = strings.TrimSpace(text)
	if t.deps.WorkspaceDir == "" || text == "" {
		return
	}
	SaveMediaTranscript(t.deps.WorkspaceDir, target.key, text)
	if target.isFrame && target.frame.SourceFileID != "" {
		SaveMediaTranscript(t.deps.WorkspaceDir, target.frame.SourceFileID,
			fmt.Sprintf("[关键帧 %s @ %.2fs]\n%s", target.frame.FrameID, target.frame.TimestampSec, text))
	}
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
	return "从现场录屏视频抽取带时间戳的关键帧并登记受控 frame_id。mode=keyframes（默认）按场景变化全片抽少量关键帧；mode=range 按 start_sec/end_sec 精抽指定片段（每次最多 30 秒、最高 5fps、最多 40 帧）。抽出后用 ocr_parse 传入 frame_id 识别，不要在 bash 中手写 RapidOCR。"
}
func (t *videoRangeFramesTool) Permission() tool.Permission { return tool.PermWriteWorkspace }
func (t *videoRangeFramesTool) Yields() bool                { return false }
func (t *videoRangeFramesTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"file_id":{"type":"string"},"mode":{"type":"string","enum":["keyframes","range"],"description":"keyframes（默认）：按场景变化抽关键帧；range：抽取指定时间段帧"},"start_sec":{"type":"number"},"end_sec":{"type":"number"},"fps":{"type":"number"}},"required":["file_id"]}`)
}
func (t *videoRangeFramesTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		FileID   string  `json:"file_id"`
		Mode     string  `json:"mode"`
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
	if t.deps.WorkspaceDir == "" {
		return tool.Result{Output: "当前工单没有可用的工作区", IsError: true}, nil
	}
	if err := os.MkdirAll(t.deps.WorkspaceDir, 0o755); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	outDir, err := os.MkdirTemp(t.deps.WorkspaceDir, "video-frames-")
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	containerDir, err := sandbox.ValidateWorkspaceWritePath(filepath.Base(outDir))
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	pattern := filepath.Join(outDir, "frame_%03d.jpg")
	useKeyframes := strings.EqualFold(strings.TrimSpace(in.Mode), "keyframes") ||
		(strings.TrimSpace(in.Mode) == "" && in.StartSec == 0 && in.EndSec == 0)
	var baseArgs []string
	if useKeyframes {
		baseArgs = BuildSceneKeyframeArgs(p, pattern, 0, 0, 0)
	} else {
		baseArgs = BuildRangeFrameArgs(p, pattern, in.StartSec, in.EndSec, in.FPS)
	}
	ffArgs := WithShowinfo(baseArgs)
	ffOut, err := exec.CommandContext(ctx, "ffmpeg", ffArgs...).CombinedOutput()
	if err != nil {
		_ = os.RemoveAll(outDir)
		return tool.Result{Output: fmt.Sprintf("ffmpeg extract failed: %v (%s)", err, string(ffOut)), IsError: true}, nil
	}
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if err := os.Chmod(outDir, 0o755); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	ptsTimes := ParseShowinfoTimes(string(ffOut))
	effectiveFPS := in.FPS
	if effectiveFPS <= 0 {
		effectiveFPS = 2
	}
	if effectiveFPS > 5 {
		effectiveFPS = 5
	}
	dirBase := filepath.Base(outDir)
	var frames []FrameEntry
	var lines []string
	for i, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ts := 0.0
		if i < len(ptsTimes) {
			ts = ptsTimes[i]
		} else if !useKeyframes {
			ts = max(0, in.StartSec) + float64(i)/effectiveFPS
		}
		frameID := dirBase + "/" + entry.Name()
		frames = append(frames, FrameEntry{
			FrameID:      frameID,
			SourceFileID: in.FileID,
			TimestampSec: ts,
			RelPath:      filepath.ToSlash(filepath.Join(dirBase, entry.Name())),
		})
		lines = append(lines, fmt.Sprintf("- frame_id=%q (t=%.2fs)", frameID, ts))
	}
	if err := RegisterFrames(t.deps.WorkspaceDir, frames); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}

	var out strings.Builder
	fmt.Fprintf(&out, "Extracted %d frame(s) into %s/", len(frames), containerDir)
	if !useKeyframes && len(frames) == rangeFrameLimit {
		out.WriteString("（达到单次帧数上限。如需确认后段，请另抽取后段。）")
	}
	if len(lines) > 0 {
		out.WriteString("\n已登记关键帧（请用 ocr_parse 传入 frame_id 识别，勿在 bash 中手写 RapidOCR）：\n")
		out.WriteString(strings.Join(lines, "\n"))
	}
	return tool.Result{Output: out.String()}, nil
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
