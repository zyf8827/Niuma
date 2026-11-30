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
