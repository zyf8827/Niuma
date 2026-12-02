package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"niuma/internal/config"
)

type CheckReport struct {
	Image       string            `json:"image"`
	RunAs       string            `json:"run_as"`
	DockerOK    bool              `json:"docker_ok"`
	ImageExists bool              `json:"image_exists"`
	Tools       map[string]string `json:"tools,omitempty"`
	Error       string            `json:"error,omitempty"`
	CheckedAt   time.Time         `json:"checked_at"`
}

type Manager struct {
	cfg config.SandboxConfig
}

func NewManager(cfg config.SandboxConfig) *Manager {
	return &Manager{cfg: cfg}
}

// CheckEnvironment verifies Docker availability, local pre-built image existence (no runtime pull),
// and core offline tools (python3, node, rg, ffmpeg, 7z, rapidocr).
func (m *Manager) CheckEnvironment(ctx context.Context, overrideImage string) CheckReport {
	img := m.cfg.DefaultImage
	if overrideImage != "" {
		img = overrideImage
	}
	runAs := m.cfg.RunAs
	if runAs == "" {
		runAs = "10001:10001"
	}
	rep := CheckReport{
		Image:     img,
		RunAs:     runAs,
		Tools:     map[string]string{},
		CheckedAt: time.Now().UTC(),
	}

	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	if _, err := runCmd(cctx, "docker", "info", "--format", "{{.ServerVersion}}"); err != nil {
		rep.Error = fmt.Sprintf("docker unavailable: %v", err)
		return rep
	}
	rep.DockerOK = true

	if _, err := runCmd(cctx, "docker", "image", "inspect", img); err != nil {
		rep.Error = fmt.Sprintf("sandbox image %q not found locally (build with 'make sandbox-image' or docker load): %v", img, err)
		return rep
	}
	rep.ImageExists = true

	script := `echo "python=$(python3 --version 2>&1)"; echo "node=$(node -v 2>&1)"; echo "rg=$(rg --version 2>&1 | head -1)"; echo "ffmpeg=$(ffmpeg -version 2>&1 | head -1)"; echo "7z=$(7z i 2>&1 | head -2 | tail -1)"; echo "rapidocr=$(python3 -I -c 'from importlib.metadata import version; from rapidocr import RapidOCR; print(version("rapidocr"))' 2>&1)"`
	out, err := runCmd(cctx, "docker", "run", "--rm", "--network=none", "--read-only", "--user", runAs, img, "bash", "-lc", script)
	if err != nil {
		rep.Error = fmt.Sprintf("container self-check failed: %v", err)
		return rep
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			rep.Tools[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return rep
}

func runCmd(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
