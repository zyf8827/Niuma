package media

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"niuma/internal/config"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/tool"
)

func TestVideoRangeFrames_SeparatesSuccessiveRanges(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	dir := t.TempDir()
	video := filepath.Join(dir, "sample.mp4")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=black:s=32x32:r=10:d=4", "-c:v", "mpeg4", video).CombinedOutput(); err != nil {
		t.Fatalf("create video: %v (%s)", err, out)
	}
	extract := &videoRangeFramesTool{deps: ToolDeps{
		WorkspaceDir: dir,
		ResolveFile:  func(string) (string, error) { return video, nil },
	}}
	first, err := extract.Run(t.Context(), json.RawMessage(`{"file_id":"sample.mp4","start_sec":0,"end_sec":4,"fps":2}`), nil)
	if err != nil || first.IsError || !strings.Contains(first.Output, "Extracted 8 frame(s)") {
		t.Fatalf("first extract = %+v, %v", first, err)
	}
	second, err := extract.Run(t.Context(), json.RawMessage(`{"file_id":"sample.mp4","start_sec":2,"end_sec":3,"fps":2}`), nil)
	if err != nil || second.IsError || !strings.Contains(second.Output, "Extracted 2 frame(s)") {
		t.Fatalf("second extract = %+v, %v", second, err)
	}
	dirs, err := filepath.Glob(filepath.Join(dir, "video-frames-*"))
	if err != nil || len(dirs) != 2 {
		t.Fatalf("extract directories = %v, %v", dirs, err)
	}
}

// sandboxOCRStub records what ocr_parse sends to the sandbox and replays a canned answer.
type sandboxOCRStub struct {
	command string
	output  string
	err     error
}

func (s *sandboxOCRStub) exec(_ context.Context, command string) (string, error) {
	s.command = command
	return s.output, s.err
}

func sandboxOnlyDeps(stub *sandboxOCRStub, resolve func(fileID string) (string, error)) ToolDeps {
	return ToolDeps{
		SandboxExec:        stub.exec,
		ResolveSandboxFile: resolve,
		ResolveFile: func(fileID string) (string, error) {
			return "", errors.New("offline OCR must not read the attachment on the host: " + fileID)
		},
	}
}

func TestOCRParseTool_FallsBackToSandboxWithoutRemoteModel(t *testing.T) {
	stub := &sandboxOCRStub{output: "T1000设备已就绪\n请将授权二维码对准扫描框\n"}
	ocr := &ocrParseTool{deps: sandboxOnlyDeps(stub, func(fileID string) (string, error) {
		if fileID != "tech_assist/shot.jfif" {
			return "", errors.New("unexpected file_id " + fileID)
		}
		return "/readonly/attachments/tech_assist/shot.jfif", nil
	})}

	res, err := ocr.Run(t.Context(), json.RawMessage(`{"file_id":"tech_assist/shot.jfif","prompt":"描述界面"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("expected offline OCR result, got error: %s", res.Output)
	}
	if want := offlineOCRNote + "T1000设备已就绪\n请将授权二维码对准扫描框"; res.Output != want {
		t.Fatalf("unexpected result:\n%s", res.Output)
	}
	if want := "python3 -I - '/readonly/attachments/tech_assist/shot.jfif' <<'NIUMA_OFFLINE_OCR'\n"; !strings.HasPrefix(stub.command, want) {
		t.Fatalf("expected command to start with %q, got:\n%s", want, stub.command)
	}
	if !strings.Contains(stub.command, "from rapidocr import RapidOCR") || !strings.HasSuffix(stub.command, "NIUMA_OFFLINE_OCR") {
		t.Fatalf("expected the embedded script inside the heredoc, got:\n%s", stub.command)
	}
}

func TestOCRParseTool_SandboxFailureIsAnError(t *testing.T) {
	stub := &sandboxOCRStub{output: "文件不存在: /readonly/attachments/missing.png", err: errors.New("exit status 2")}
	ocr := &ocrParseTool{deps: sandboxOnlyDeps(stub, func(string) (string, error) {
		return "/readonly/attachments/missing.png", nil
	})}

	res, err := ocr.Run(t.Context(), json.RawMessage(`{"file_id":"missing.png"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("expected an error result, got: %s", res.Output)
	}
	if want := "文件不存在: /readonly/attachments/missing.png\n\n[沙箱离线 OCR 执行失败: exit status 2]"; res.Output != want {
		t.Fatalf("unexpected result:\n%s", res.Output)
	}
}

func TestOCRParseTool_WithoutRemoteModelOrSandbox(t *testing.T) {
	ocr := &ocrParseTool{}

	res, err := ocr.Run(t.Context(), json.RawMessage(`{"file_id":"shot.png"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Output, "未配置远端 OCR 模型") || !strings.Contains(res.Output, "沙箱容器") {
		t.Fatalf("expected an error explaining both are unavailable, got: %+v", res)
	}
}

func TestOCRParseTool_RemoteModelTakesPrecedenceOverSandbox(t *testing.T) {
	attachDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(attachDir, "shot.png"), []byte("not-really-a-png"), 0o644); err != nil {
		t.Fatal(err)
	}
	var gotPrompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
			t.Errorf("decode ocr request: %v (messages=%d)", err, len(req.Messages))
		}
		for _, part := range req.Messages[0].Content {
			if part.Type == "text" {
				gotPrompt = part.Text
			}
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"远端识别结果"}}]}`))
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.LLM.ModelProfiles["ocr"] = config.ModelProfile{Provider: "test", Model: "vl-ocr"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: srv.URL, APIKey: "secret-key"}
	stub := &sandboxOCRStub{output: "不应使用沙箱"}
	ocr := &ocrParseTool{deps: ToolDeps{
		Gateway:            llm.NewGateway(cfg.LLM, nil),
		OCRProfile:         "ocr",
		SandboxExec:        stub.exec,
		ResolveSandboxFile: func(string) (string, error) { return "/readonly/attachments/shot.png", nil },
		ResolveFile:        func(fileID string) (string, error) { return filepath.Join(attachDir, fileID), nil },
	}}

	res, err := ocr.Run(t.Context(), json.RawMessage(`{"file_id":"shot.png","prompt":"描述这张图"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || res.Output != "远端识别结果" {
		t.Fatalf("expected the remote model answer, got: %+v", res)
	}
	if gotPrompt != "描述这张图" {
		t.Fatalf("expected the prompt to reach the remote model, got %q", gotPrompt)
	}
	if stub.command != "" {
		t.Fatalf("sandbox must stay untouched when a remote model is configured, got:\n%s", stub.command)
	}
	if ocr.Permission() != tool.PermReadOnly {
		t.Fatalf("remote OCR does not execute in the sandbox, expected read_only, got %s", ocr.Permission())
	}
}

func TestOCRParseTool_OfflineFallbackRunsSerially(t *testing.T) {
	stub := &sandboxOCRStub{}
	ocr := &ocrParseTool{deps: sandboxOnlyDeps(stub, func(string) (string, error) { return "/readonly/attachments/a.png", nil })}

	if ocr.Permission() != tool.PermWriteWorkspace {
		t.Fatalf("offline OCR executes a command in the sandbox and must not run in a parallel read-only batch, got %s", ocr.Permission())
	}
	if ocr.Yields() {
		t.Fatal("ocr_parse must never end the run")
	}
}

func TestBuildSandboxOCRCommand_ShellPassesPathAndScriptVerbatim(t *testing.T) {
	dir := t.TempDir()
	// A stand-in for the sandbox interpreter: report argument count and the ones after "-I -",
	// then dump the script on stdin.
	fake := "#!/bin/sh\nprintf '%s|%s %s\\n' \"$#\" \"$2\" \"$3\"\ncat\n"
	if err := os.WriteFile(filepath.Join(dir, "python3"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	imagePath := "/readonly/attachments/it's a \"ticket\" $(echo INJECTED) `echo INJECTED` ; | & > < x.png"

	out, err := exec.Command("bash", "-c", "PATH="+dir+":$PATH\n"+BuildSandboxOCRCommand(imagePath)).CombinedOutput()
	if err != nil {
		t.Fatalf("run command: %v (%s)", err, out)
	}
	// Three arguments (-I, -, path) prove the shell kept the path together and expanded nothing in it.
	want := "3|- " + imagePath + "\n" + strings.TrimSuffix(sandboxOCRScript, "\n") + "\n"
	if string(out) != want {
		t.Fatalf("shell mangled the path or script.\nwant:\n%s\ngot:\n%s", want, out)
	}
}

func TestOCRParseTool_RoutingFallbackCacheAndRejection(t *testing.T) {
	attachDir := t.TempDir()
	wsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(attachDir, "err.png"), []byte("png-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attachDir, "scan.pdf"), []byte("%PDF-1.4\n..."), 0o644); err != nil {
		t.Fatal(err)
	}

	var calls []string
	var failOCR, failVision bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		calls = append(calls, req.Model)
		if req.Model == "vl-ocr" && failOCR {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"ocr down"}}`))
			return
		}
		if req.Model == "chat-vl" && failVision {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"vision down"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"识别:` + req.Model + `"}}]}`))
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: srv.URL, APIKey: "k"}
	cfg.LLM.ModelProfiles["ocr"] = config.ModelProfile{Provider: "test", Model: "vl-ocr"}
	chatProfile := config.ModelProfile{Provider: "test", Model: "chat-vl", InputModalities: []config.InputModality{config.InputImage}}
	stub := &sandboxOCRStub{output: "沙箱兜底文本"}

	toolInst := &ocrParseTool{deps: ToolDeps{
		Gateway:            llm.NewGateway(cfg.LLM, nil),
		OCRProfile:         "ocr",
		ActiveChatProfile:  func(context.Context) (config.ModelProfile, bool) { return chatProfile, true },
		WorkspaceDir:       wsDir,
		SandboxExec:        stub.exec,
		ResolveFile:        func(id string) (string, error) { return filepath.Join(attachDir, id), nil },
		ResolveSandboxFile: func(id string) (string, error) { return "/readonly/attachments/" + id, nil },
	}}

	// 1. mode=ocr prefers dedicated OCR over chat vision, and caches result.
	res, err := toolInst.Run(t.Context(), json.RawMessage(`{"file_id":"err.png"}`), nil)
	if err != nil || res.IsError || res.Output != "识别:vl-ocr" {
		t.Fatalf("expected dedicated OCR first, got %+v err=%v", res, err)
	}
	resCached, err := toolInst.Run(t.Context(), json.RawMessage(`{"file_id":"err.png"}`), nil)
	if err != nil || resCached.IsError || resCached.Output != res.Output || len(calls) != 1 {
		t.Fatalf("expected cache hit without second HTTP call, calls=%v res=%+v", calls, resCached)
	}

	// 2. mode=vision prefers active multimodal chat model over dedicated OCR.
	resVis, err := toolInst.Run(t.Context(), json.RawMessage(`{"file_id":"err.png","mode":"vision"}`), nil)
	if err != nil || resVis.IsError || !strings.Contains(resVis.Output, "当前对话大模型视觉理解") || !strings.Contains(resVis.Output, "识别:chat-vl") {
		t.Fatalf("expected vision mode to use active chat model, got %+v err=%v", resVis, err)
	}

	// 3. Dedicated OCR failure automatically falls back to chat vision.
	failOCR = true
	resFB1, err := toolInst.Run(t.Context(), json.RawMessage(`{"file_id":"err.png","prompt":"p2"}`), nil)
	if err != nil || resFB1.IsError || !strings.Contains(resFB1.Output, "当前对话大模型视觉理解") || !strings.Contains(resFB1.Output, "识别:chat-vl") {
		t.Fatalf("expected fallback to chat vision, got %+v err=%v", resFB1, err)
	}

	// 4. Both remote paths fail -> falls back to sandbox offline OCR.
	failVision = true
	resFB2, err := toolInst.Run(t.Context(), json.RawMessage(`{"file_id":"err.png","prompt":"p3"}`), nil)
	if err != nil || resFB2.IsError || !strings.Contains(resFB2.Output, "沙箱离线RapidOCR") || !strings.Contains(resFB2.Output, "沙箱兜底文本") {
		t.Fatalf("expected fallback to sandbox OCR, got %+v err=%v", resFB2, err)
	}

	// 5. Text-only active chat model skips chat vision branch and falls back to sandbox when OCR fails.
	chatProfile.InputModalities = nil
	callsBefore := len(calls)
	resTextFallback, err := toolInst.Run(t.Context(), json.RawMessage(`{"file_id":"err.png","prompt":"p4"}`), nil)
	if err != nil || resTextFallback.IsError || !strings.Contains(resTextFallback.Output, "沙箱兜底文本") {
		t.Fatalf("expected text fallback to sandbox OCR, got %+v err=%v", resTextFallback, err)
	}
	if len(calls) != callsBefore+1 {
		t.Fatalf("expected text-only chat profile to be skipped, calls=%v", calls[callsBefore:])
	}

	// 6. PDF bypasses remote image endpoints and uses sandbox OCR directly.
	failOCR, failVision = false, false
	chatProfile.InputModalities = []config.InputModality{config.InputImage}
	callsBefore = len(calls)
	resPDF, err := toolInst.Run(t.Context(), json.RawMessage(`{"file_id":"scan.pdf"}`), nil)
	if err != nil || resPDF.IsError || len(calls) != callsBefore || !strings.Contains(resPDF.Output, "沙箱兜底文本") {
		t.Fatalf("expected PDF to skip remote image endpoints, calls=%v res=%+v", calls[callsBefore:], resPDF)
	}

	// 7. Arbitrary unregistered /workspace path is rejected.
	resReject, err := toolInst.Run(t.Context(), json.RawMessage(`{"file_id":"/workspace/unregistered.png"}`), nil)
	if err != nil || !resReject.IsError || !strings.Contains(resReject.Output, "未登记的工作区媒体路径") {
		t.Fatalf("expected unregistered /workspace path to be rejected, got %+v err=%v", resReject, err)
	}
}

func TestVideoFramesAndControlledOCR(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	dir := t.TempDir()
	video := filepath.Join(dir, "screen.mp4")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=black:s=64x64:r=10:d=3", "-c:v", "mpeg4", video).CombinedOutput(); err != nil {
		t.Fatalf("create video: %v (%s)", err, out)
	}
	extract := &videoRangeFramesTool{deps: ToolDeps{
		WorkspaceDir: dir,
		ResolveFile:  func(string) (string, error) { return video, nil },
	}}
	res, err := extract.Run(t.Context(), json.RawMessage(`{"file_id":"screen.mp4","mode":"keyframes"}`), nil)
	if err != nil || res.IsError || !strings.Contains(res.Output, "frame_id=") || !strings.Contains(res.Output, "t=") {
		t.Fatalf("keyframe extract = %+v, err=%v", res, err)
	}

	// Extract first frame_id and pass it to ocr_parse using remote model.
	var frameID string
	for _, line := range strings.Split(res.Output, "\n") {
		if strings.Contains(line, "frame_id=") {
			start := strings.Index(line, `"`)
			end := strings.Index(line[start+1:], `"`)
			frameID = line[start+1 : start+1+end]
			break
		}
	}
	if frameID == "" {
		t.Fatalf("could not parse frame_id from %s", res.Output)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"TLS_HANDSHAKE_ERROR"}}]}`))
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: srv.URL, APIKey: "k"}
	cfg.LLM.ModelProfiles["ocr"] = config.ModelProfile{Provider: "test", Model: "vl-ocr"}
	ocr := &ocrParseTool{deps: ToolDeps{
		Gateway:      llm.NewGateway(cfg.LLM, nil),
		OCRProfile:   "ocr",
		WorkspaceDir: dir,
	}}
	ocrRes, err := ocr.Run(t.Context(), json.RawMessage(`{"file_id":"`+frameID+`"}`), nil)
	if err != nil || ocrRes.IsError || !strings.Contains(ocrRes.Output, "screen.mp4 @") || !strings.Contains(ocrRes.Output, "TLS_HANDSHAKE_ERROR") {
		t.Fatalf("expected controlled frame OCR with source & timestamp, got %+v err=%v", ocrRes, err)
	}
	if has, matched := VerifyMediaExcerpt(dir, frameID, "TLS_HANDSHAKE_ERROR"); !has || !matched {
		t.Fatalf("expected transcript match for frameID=%s, got has=%v matched=%v", frameID, has, matched)
	}
	if has, matched := VerifyMediaExcerpt(dir, "screen.mp4", "TLS_HANDSHAKE_ERROR"); !has || !matched {
		t.Fatalf("expected transcript match for source video, got has=%v matched=%v", has, matched)
	}
	if has, matched := VerifyMediaExcerpt(dir, frameID, "FABRICATED_CODE"); !has || matched {
		t.Fatalf("expected fabricated excerpt mismatch, got has=%v matched=%v", has, matched)
	}
}
