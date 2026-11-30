package media

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/sandbox"
)

// TestSandboxOCR_EndToEnd runs the embedded script through the real sandbox path (BuildRunArgs
// hardening, Manager.Exec) against the deployed image. Opt in with
// NIUMA_TEST_SANDBOX_IMAGE=<image>; the default test run needs no Docker.
func TestSandboxOCR_EndToEnd(t *testing.T) {
	image := strings.TrimSpace(os.Getenv("NIUMA_TEST_SANDBOX_IMAGE"))
	if image == "" {
		t.Skip("set NIUMA_TEST_SANDBOX_IMAGE to run offline OCR against the real sandbox image")
	}
	mgr := sandbox.NewManager(config.SandboxConfig{DefaultImage: image, RunAs: "10001:10001"})
	spec := sandbox.ContainerSpec{
		ProjectKey: "TEST",
		AgentID:    "ocr-" + domain.NewID("run"),
		Mounts:     sandbox.MountSpec{WorkspaceDir: t.TempDir()},
	}
	ctx := t.Context()
	if err := mgr.StartContainer(ctx, spec); err != nil {
		t.Fatalf("start sandbox container: %v", err)
	}
	defer mgr.RemoveContainer(context.Background(), spec.Name())
	exec := func(ctx context.Context, command string) (string, error) {
		return mgr.Exec(ctx, spec.Name(), spec.Mounts.WorkspaceDir, command, SandboxOCRTimeout)
	}

	// Render the fixture inside the container so the host needs no image tooling.
	const render = `python3 - <<'FIXTURE'
from PIL import Image, ImageDraw, ImageFont
font = ImageFont.truetype("/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc", 32)
img = Image.new("RGB", (900, 260), "white")
draw = ImageDraw.Draw(img)
draw.text((40, 30), "订单号 ORD-2026-0001  状态：卡滞", font=font, fill="black")
draw.text((40, 100), "金额 1,234.56 元    渠道：APP", font=font, fill="black")
draw.text((40, 170), "错误码 0x80070005", font=font, fill="black")
img.save("/workspace/ocr_fixture.png")
FIXTURE
`
	if out, err := exec(ctx, render); err != nil {
		t.Fatalf("render fixture: %v (%s)", err, out)
	}
	ocr := &ocrParseTool{deps: ToolDeps{
		SandboxExec:        exec,
		ResolveSandboxFile: func(string) (string, error) { return "/workspace/ocr_fixture.png", nil },
	}}

	res, err := ocr.Run(ctx, json.RawMessage(`{"file_id":"ocr_fixture.png"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("offline OCR failed in the sandbox:\n%s", res.Output)
	}
	if !strings.HasPrefix(res.Output, offlineOCRNote) {
		t.Fatalf("expected the offline OCR note first, got:\n%s", res.Output)
	}
	for _, want := range []string{"ORD-2026-0001", "1,234.56", "0x80070005", "订单号", "错误码"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("expected %q in the OCR result, got:\n%s", want, res.Output)
		}
	}
	if strings.Contains(res.Output, "onnxruntime") || strings.Contains(res.Output, "Traceback") {
		t.Fatalf("engine noise leaked into the tool result:\n%s", res.Output)
	}
}
