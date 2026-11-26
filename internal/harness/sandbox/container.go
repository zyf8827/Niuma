package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"mendora/internal/domain"
)

const (
	MaxInlineOutputBytes = 16 * 1024
	SpillHeadBytes       = 4 * 1024
	SpillTailBytes       = 4 * 1024
)

type MountSpec struct {
	ReposDir      string // Host path mounted read-only at /repos
	AttachDir     string // Host path mounted read-only at /attachments (includes tech_assist/)
	KBDir         string // Host path mounted read-only at /kb
	WorkspaceDir  string // Host path mounted read-write at /workspace
}

type ContainerSpec struct {
	ProjectKey   string
	TicketNumber string
	Image        string
	RunAs        string
	CPUs         int
	MemoryMB     int
	Mounts       MountSpec
}

func (s ContainerSpec) Name() string {
	return fmt.Sprintf("mendora-%s-%s", s.ProjectKey, s.TicketNumber)
}

// BuildRunArgs produces fixed, hardened Docker arguments (network=none, read-only rootfs, non-root, resource caps).
func BuildRunArgs(s ContainerSpec) []string {
	img := s.Image
	if img == "" {
		img = "mendora-agent-runtime:3.12"
	}
	runAs := s.RunAs
	if runAs == "" {
		runAs = "10001:10001"
	}
	cpus := s.CPUs
	if cpus <= 0 {
		cpus = 2
	}
	mem := s.MemoryMB
	if mem <= 0 {
		mem = 4096
	}

	args := []string{
		"run", "-d",
		"--name", s.Name(),
		"--network=none",
		"--read-only",
		"--tmpfs", "/tmp:rw,noexec,nosuid,size=512m",
		"--user", runAs,
		"--cpus", fmt.Sprintf("%d", cpus),
		"--memory", fmt.Sprintf("%dm", mem),
		"--pids-limit", "512",
		"-w", "/workspace",
	}
	if s.Mounts.ReposDir != "" {
		args = append(args, "-v", s.Mounts.ReposDir+":/repos:ro")
	}
	if s.Mounts.AttachDir != "" {
		args = append(args, "-v", s.Mounts.AttachDir+":/attachments:ro")
	}
	if s.Mounts.KBDir != "" {
		args = append(args, "-v", s.Mounts.KBDir+":/kb:ro")
	}
	if s.Mounts.WorkspaceDir != "" {
		args = append(args, "-v", s.Mounts.WorkspaceDir+":/workspace:rw")
	}
	args = append(args, img, "sleep", "infinity")
	return args
}

func (m *Manager) StartContainer(ctx context.Context, spec ContainerSpec) error {
	if spec.Image == "" {
		spec.Image = m.cfg.DefaultImage
	}
	if spec.RunAs == "" {
		spec.RunAs = m.cfg.RunAs
	}
	if spec.Mounts.WorkspaceDir != "" {
		_ = os.MkdirAll(spec.Mounts.WorkspaceDir, 0o755)
	}
	// If already exists, start it (resume from hibernation)
	if _, err := runCmd(ctx, "docker", "inspect", spec.Name()); err == nil {
		_, err = runCmd(ctx, "docker", "start", spec.Name())
		return err
	}
	_, err := runCmd(ctx, "docker", BuildRunArgs(spec)...)
	return err
}

func (m *Manager) StopContainer(ctx context.Context, name string) error {
	_, err := runCmd(ctx, "docker", "stop", "-t", "5", name)
	return err
}

func (m *Manager) RemoveContainer(ctx context.Context, name string) error {
	_, err := runCmd(ctx, "docker", "rm", "-f", name)
	return err
}

// Exec runs a bash command inside the sandbox container with timeout and 16KB spill-to-disk truncation.
func (m *Manager) Exec(ctx context.Context, containerName, hostWorkspaceDir, command string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	if timeout > 600*time.Second {
		timeout = 600 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out, err := runCmd(cctx, "docker", "exec", containerName, "bash", "-lc", command)
	truncated := TruncateOrSpill(out, hostWorkspaceDir)
	return truncated, err
}

// TruncateOrSpill keeps outputs <= 16KB inline; larger outputs are written to /workspace/.out/<id>.txt
// and replaced with head 4KB + tail 4KB + path hint (03-spec §5.3).
func TruncateOrSpill(output, hostWorkspaceDir string) string {
	b := []byte(output)
	if len(b) <= MaxInlineOutputBytes {
		return output
	}
	id := domain.NewID("out") + ".txt"
	containerPath := "/workspace/.out/" + id
	if hostWorkspaceDir != "" {
		outDir := filepath.Join(hostWorkspaceDir, ".out")
		if os.MkdirAll(outDir, 0o755) == nil {
			_ = os.WriteFile(filepath.Join(outDir, id), b, 0o644)
		}
	}
	lines := bytes.Count(b, []byte("\n")) + 1
	return fmt.Sprintf("%s\n\n... [output truncated: %d bytes / %d lines; full output saved to %s] ...\n\n%s",
		string(b[:SpillHeadBytes]), len(b), lines, containerPath, string(b[len(b)-SpillTailBytes:]))
}
