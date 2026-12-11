package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"niuma/internal/domain"
)

const (
	// WorkspaceDir is the ONLY persistent read-write directory inside the sandbox container.
	// Each agent instance gets its own isolated host workspace directory mounted here.
	ContainerWorkspaceDir = "/workspace"

	// ContainerReadOnlyRoot is the single fixed read-only root under which all source code,
	// attachments, knowledge base, and external read-only files are mounted.
	ContainerReadOnlyRoot = "/readonly"

	MaxInlineOutputBytes = 16 * 1024
	MaxInlineOutputLines = 400
	SpillHeadBytes       = 4 * 1024
	SpillTailBytes       = 4 * 1024
)

var (
	ErrWriteOutsideWorkspace = errors.New("write rejected: agent may only write inside its isolated /workspace directory")
	ErrInvalidMountName      = errors.New("invalid read-only mount name")
)

type ReadOnlyMount struct {
	HostPath string // Absolute host path (file or directory)
	Name     string // Mounted under /readonly/external/<Name>
}

type MountSpec struct {
	// Per-agent isolated host workspace -> mounted rw at /workspace
	WorkspaceDir string

	// All read-only inputs mounted strictly under /readonly/...:ro
	ReposDir      string          // -> /readonly/repos:ro
	AttachDir     string          // -> /readonly/attachments:ro (includes tech_assist/)
	KBDir         string          // -> /readonly/kb:ro
	ExtraReadOnly []ReadOnlyMount // -> /readonly/external/<Name>:ro
	GitViewDir    string
	GitRepos      []GitRepo
}

type ContainerSpec struct {
	ProjectKey string
	AgentID    string // Unique per-agent identifier (e.g. ticket number ERP-102 or agent instance ID)
	Image      string
	RunAs      string
	CPUs       int
	MemoryMB   int
	PidsLimit  int
	Mounts     MountSpec
}

func (s ContainerSpec) Name() string {
	return fmt.Sprintf("niuma-%s-%s", s.ProjectKey, s.AgentID)
}

// ValidateWorkspaceWritePath guarantees that any file write/edit operation stays strictly inside /workspace.
func ValidateWorkspaceWritePath(containerPath string) (string, error) {
	cleaned := path.Clean(containerPath)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = path.Clean(path.Join(ContainerWorkspaceDir, cleaned))
	}
	if cleaned != ContainerWorkspaceDir && !strings.HasPrefix(cleaned, ContainerWorkspaceDir+"/") {
		return "", fmt.Errorf("%w: %s", ErrWriteOutsideWorkspace, containerPath)
	}
	return cleaned, nil
}

func absMountPath(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// BuildRunArgs produces fixed, hardened Docker arguments:
// - Root filesystem is --read-only; ONLY /workspace is writable (per-agent isolated).
// - All source code and external files are mounted strictly read-only under /readonly/...
// - --network=none, non-root 10001:10001, CPU/memory/pids caps.
func BuildRunArgs(s ContainerSpec) ([]string, error) {
	if strings.TrimSpace(s.Mounts.WorkspaceDir) == "" {
		return nil, fmt.Errorf("per-agent WorkspaceDir is required")
	}
	img := s.Image
	if img == "" {
		img = "niuma-agent-runtime:3.12"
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
	pids := s.PidsLimit
	if pids <= 0 {
		pids = 512
	}
	if pids > 4096 {
		pids = 4096
	}

	args := []string{
		"run", "-d",
		"--name", s.Name(),
		"--network=none",
		"--read-only",
		"--tmpfs", "/tmp:rw,noexec,nosuid,size=512m",
		"--user", runAs,
		"--group-add", strconv.Itoa(SharedGroupID()),
		"--cpus", fmt.Sprintf("%d", cpus),
		"--memory", fmt.Sprintf("%dm", mem),
		"--pids-limit", fmt.Sprintf("%d", pids),
		"-w", ContainerWorkspaceDir,
		"-v", absMountPath(s.Mounts.WorkspaceDir) + ":" + ContainerWorkspaceDir + ":rw",
	}

	if s.Mounts.ReposDir != "" {
		args = append(args, "-v", absMountPath(s.Mounts.ReposDir)+":"+ContainerReadOnlyRoot+"/repos:ro")
	}
	if s.Mounts.GitViewDir != "" {
		root := ContainerReadOnlyRoot + "/git"
		args = append(args, "-e", "GIT_CONFIG_GLOBAL="+root+"/safe.config",
			"-v", absMountPath(s.Mounts.GitViewDir)+":"+root+":ro")
		for _, repo := range s.Mounts.GitRepos {
			if !validGitRepoName(repo.Name) {
				return nil, fmt.Errorf("%w: %q", ErrInvalidMountName, repo.Name)
			}
			args = append(args,
				"-v", filepath.Join(absMountPath(s.Mounts.GitViewDir), repo.Name, "gitfile")+":"+ContainerReadOnlyRoot+"/repos/"+repo.Name+"/.git:ro",
				"-v", filepath.Join(absMountPath(repo.MirrorDir), "objects")+":"+root+"/"+repo.Name+"/objects:ro")
			for _, entry := range []string{"refs", "packed-refs"} {
				source := filepath.Join(repo.MirrorDir, entry)
				if _, err := os.Stat(source); err == nil {
					args = append(args, "-v", absMountPath(source)+":"+root+"/"+repo.Name+"/"+entry+":ro")
				}
			}
		}
	}
	if s.Mounts.AttachDir != "" {
		args = append(args, "-v", absMountPath(s.Mounts.AttachDir)+":"+ContainerReadOnlyRoot+"/attachments:ro")
	}
	if s.Mounts.KBDir != "" {
		args = append(args, "-v", absMountPath(s.Mounts.KBDir)+":"+ContainerReadOnlyRoot+"/kb:ro")
	}
	for _, extra := range s.Mounts.ExtraReadOnly {
		cleanName := path.Clean("/" + strings.TrimSpace(extra.Name))
		cleanName = strings.TrimPrefix(cleanName, "/")
		if cleanName == "" || cleanName == "." || strings.Contains(cleanName, "..") {
			return nil, fmt.Errorf("%w: %q", ErrInvalidMountName, extra.Name)
		}
		args = append(args, "-v", absMountPath(extra.HostPath)+":"+ContainerReadOnlyRoot+"/external/"+cleanName+":ro")
	}

	args = append(args, img, "sleep", "infinity")
	return args, nil
}

// SharedGroupID is the group shared by the server and its sandbox processes.
func SharedGroupID() int {
	if gid := os.Getegid(); gid != 0 {
		return gid
	}
	return 10001
}

func prepareWorkspace(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("workspace is not a directory: %s", dir)
	}
	if info.Mode()&os.ModeSetgid != 0 && info.Mode().Perm() == 0o770 {
		return nil
	}
	// Existing workspaces used host-only write permissions; upgrade them once without following links.
	err = filepath.WalkDir(dir, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == dir || (!entry.IsDir() && !entry.Type().IsRegular()) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if err := os.Chown(name, -1, SharedGroupID()); err != nil {
			return err
		}
		mode := info.Mode().Perm() | 0o060
		if entry.IsDir() {
			mode |= os.ModeSetgid | 0o070
		}
		return os.Chmod(name, mode)
	})
	if err != nil {
		return err
	}
	if err := os.Chown(dir, -1, SharedGroupID()); err != nil {
		return err
	}
	return os.Chmod(dir, os.ModeSetgid|0o770)
}

func (m *Manager) StartContainer(ctx context.Context, spec ContainerSpec) error {
	if spec.Image == "" {
		spec.Image = m.cfg.DefaultImage
	}
	if spec.RunAs == "" {
		spec.RunAs = m.cfg.RunAs
	}
	if spec.Mounts.WorkspaceDir != "" {
		if err := prepareWorkspace(spec.Mounts.WorkspaceDir); err != nil {
			return err
		}
	}
	if _, err := runCmd(ctx, "docker", "inspect", spec.Name()); err == nil {
		_, err = runCmd(ctx, "docker", "start", spec.Name())
		return err
	}
	args, err := BuildRunArgs(spec)
	if err != nil {
		return err
	}
	_, err = runCmd(ctx, "docker", args...)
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

// BuildWorkspaceCleanupArgs returns hardened docker run arguments for clearing files created by
// the sandbox user inside one workspace directory.
func BuildWorkspaceCleanupArgs(image, runAs, workspaceDir string) ([]string, error) {
	if strings.TrimSpace(workspaceDir) == "" {
		return nil, fmt.Errorf("per-agent WorkspaceDir is required")
	}
	if image == "" {
		image = "niuma-agent-runtime:3.12"
	}
	if runAs == "" {
		runAs = "10001:10001"
	}
	return []string{
		"run", "--rm",
		"--network=none",
		"--read-only",
		"--tmpfs", "/tmp:rw,noexec,nosuid,size=64m",
		"--user", runAs,
		"--group-add", strconv.Itoa(SharedGroupID()),
		"--cpus", "1",
		"--memory", "256m",
		"--pids-limit", "64",
		"-w", ContainerWorkspaceDir,
		"-v", absMountPath(workspaceDir) + ":" + ContainerWorkspaceDir + ":rw",
		image,
		"bash", "-lc", "chmod -R u+rwX,g+rwX /workspace 2>/dev/null || true; find /workspace -mindepth 1 -delete 2>/dev/null || true",
	}, nil
}

// ClearWorkspace uses the sandbox user to restore group-write permissions and remove contents
// inside workspaceDir when the host process cannot delete subdirectories extracted with 0755 or
// stricter permissions.
func (m *Manager) ClearWorkspace(ctx context.Context, workspaceDir string) error {
	info, err := os.Lstat(workspaceDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("workspace is not a directory: %s", workspaceDir)
	}
	args, err := BuildWorkspaceCleanupArgs(m.cfg.DefaultImage, m.cfg.RunAs, workspaceDir)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, err = runCmd(cctx, "docker", args...)
	return err
}

// Exec runs a bash command inside the sandbox container with timeout and line/UTF-8 safe truncation.
func (m *Manager) Exec(ctx context.Context, containerName, hostWorkspaceDir, command string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	// Caller applies the admin bash max. This only stops a runaway above the settings UI cap.
	if timeout > 30*time.Minute {
		timeout = 30 * time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cctx, "docker", "exec", containerName, "bash", "-lc", "umask 0002\n"+command)
	out, err := cmd.CombinedOutput()
	if cctx.Err() != nil {
		err = cctx.Err()
	}
	return TruncateOrSpill(string(out), hostWorkspaceDir), err
}

// TruncateOrSpill follows pi's truncate.ts discipline with the fixed default limits:
// - Dual threshold: MaxInlineOutputLines (400 lines) OR MaxInlineOutputBytes (16KB).
// - Strictly aligns on complete lines and valid UTF-8 boundaries (never splits a CJK rune or mid-line).
// - Spills full output to /workspace/.out/<id>.txt when truncated.
func TruncateOrSpill(output, hostWorkspaceDir string) string {
	return TruncateOrSpillWith(output, hostWorkspaceDir, MaxInlineOutputBytes, MaxInlineOutputLines)
}

// TruncateOrSpillWith is TruncateOrSpill with caller-supplied limits. A zero limit falls back to
// the fixed default, so callers that have no configured value keep the built-in behaviour.
func TruncateOrSpillWith(output, hostWorkspaceDir string, maxBytes, maxLines int) string {
	if maxBytes <= 0 {
		maxBytes = MaxInlineOutputBytes
	}
	if maxLines <= 0 {
		maxLines = MaxInlineOutputLines
	}
	totalBytes := len(output)
	lines := strings.Split(output, "\n")
	totalLines := len(lines)
	if totalBytes <= maxBytes && totalLines <= maxLines {
		return output
	}

	id := domain.NewID("out") + ".txt"
	spillNote := "full output unavailable"
	if SaveWorkspaceOutput(hostWorkspaceDir, id, output) {
		spillNote = "full output saved to " + ContainerWorkspaceDir + "/.out/" + id
	}

	head := takeHeadLinesUTF8(lines, SpillHeadBytes)
	tail := takeTailLinesUTF8(lines, SpillTailBytes)
	return fmt.Sprintf("%s\n\n... [output truncated: %d bytes / %d lines; %s] ...\n\n%s",
		head, totalBytes, totalLines, spillNote, tail)
}

// SaveWorkspaceOutput confines spill files to the shared workspace.
func SaveWorkspaceOutput(workspace, name, output string) bool {
	if workspace == "" {
		return false
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return false
	}
	defer root.Close()
	if err := root.Mkdir(".out", 0o750); err != nil && !errors.Is(err, os.ErrExist) {
		return false
	}
	file, err := root.OpenFile(filepath.Join(".out", name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return false
	}
	_, writeErr := file.WriteString(output)
	return errors.Join(writeErr, file.Close()) == nil
}

func takeHeadLinesUTF8(lines []string, maxBytes int) string {
	var out []string
	used := 0
	for i, line := range lines {
		add := len(line)
		if i > 0 {
			add++
		}
		if used+add > maxBytes {
			if i == 0 {
				return safeUTF8Prefix(line, maxBytes)
			}
			break
		}
		out = append(out, line)
		used += add
	}
	return strings.Join(out, "\n")
}

func takeTailLinesUTF8(lines []string, maxBytes int) string {
	var rev []string
	used := 0
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		add := len(line)
		if len(rev) > 0 {
			add++
		}
		if used+add > maxBytes {
			if len(rev) == 0 {
				return safeUTF8Suffix(line, maxBytes)
			}
			break
		}
		rev = append(rev, line)
		used += add
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return strings.Join(rev, "\n")
}

func safeUTF8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func safeUTF8Suffix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}
