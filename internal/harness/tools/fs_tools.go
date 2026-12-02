package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"niuma/internal/harness/sandbox"
	"niuma/internal/harness/tool"
)

const (
	DefaultReadMaxLines = 2000
	DefaultReadMaxBytes = 50 * 1024 // Aligned with pi's truncate.ts (50KB / 2000 lines)
	DefaultBashMaxLines = 2000
	DefaultBashMaxBytes = 50 * 1024
)

// FSBridge maps container paths (/workspace/... and /readonly/...) to host paths or Docker exec.
// In unit tests or host-fallback mode it operates directly against isolated host directories;
// in production container mode, bash executes via docker exec inside the hardened container.
type FSBridge struct {
	Mounts             sandbox.MountSpec
	ContainerName      string           // When non-empty and Sandbox != nil, bash runs via docker exec
	Sandbox            *sandbox.Manager // Optional
	BashDefaultTimeout time.Duration    // 0 uses 120s
	BashMaxTimeout     time.Duration    // 0 uses 600s
	InlineMaxBytes     int              // 0 uses sandbox.MaxInlineOutputBytes
	InlineMaxLines     int              // 0 uses sandbox.MaxInlineOutputLines
	mu                 sync.Mutex
	fileLocks          map[string]*sync.Mutex
}

func NewFSBridge(mounts sandbox.MountSpec, containerName string, sbx *sandbox.Manager) *FSBridge {
	return &FSBridge{
		Mounts:        mounts,
		ContainerName: containerName,
		Sandbox:       sbx,
		fileLocks:     make(map[string]*sync.Mutex),
	}
}

// truncate applies the bridge's inline output limits to a tool result, spilling the full
// output into the workspace when either limit is exceeded.
func (b *FSBridge) truncate(output string) string {
	return sandbox.TruncateOrSpillWith(output, b.Mounts.WorkspaceDir, b.InlineMaxBytes, b.InlineMaxLines)
}

func (b *FSBridge) lockFile(p string) func() {
	b.mu.Lock()
	l, ok := b.fileLocks[p]
	if !ok {
		l = &sync.Mutex{}
		b.fileLocks[p] = l
	}
	b.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// ResolveReadPath maps a container path (/workspace/... or /readonly/...) to its host path.
func (b *FSBridge) ResolveReadPath(containerPath string) (hostPath string, normalized string, err error) {
	cleaned := path.Clean(containerPath)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = path.Clean(path.Join(sandbox.ContainerWorkspaceDir, cleaned))
	}
	for _, mount := range []struct{ target, source string }{
		{sandbox.ContainerWorkspaceDir, b.Mounts.WorkspaceDir},
		{sandbox.ContainerReadOnlyRoot + "/repos", b.Mounts.ReposDir},
		{sandbox.ContainerReadOnlyRoot + "/attachments", b.Mounts.AttachDir},
		{sandbox.ContainerReadOnlyRoot + "/kb", b.Mounts.KBDir},
	} {
		if cleaned == mount.target || strings.HasPrefix(cleaned, mount.target+"/") {
			if mount.source == "" {
				return "", "", fmt.Errorf("path is not mounted: %s", mount.target)
			}
			hostPath, err := resolveMountedReadPath(mount.source, strings.TrimPrefix(cleaned, mount.target))
			return hostPath, cleaned, err
		}
	}
	switch {
	case strings.HasPrefix(cleaned, sandbox.ContainerReadOnlyRoot+"/external/"):
		rest := strings.TrimPrefix(cleaned, sandbox.ContainerReadOnlyRoot+"/external/")
		for _, ex := range b.Mounts.ExtraReadOnly {
			if rest == ex.Name || strings.HasPrefix(rest, ex.Name+"/") {
				sub := strings.TrimPrefix(rest, ex.Name)
				hostPath, err := resolveMountedReadPath(ex.HostPath, sub)
				return hostPath, cleaned, err
			}
		}
		return "", "", fmt.Errorf("external read-only mount not found: %s", cleaned)
	default:
		return "", "", fmt.Errorf("path outside allowed sandbox roots (/workspace or /readonly): %s", containerPath)
	}
}

func resolveMountedReadPath(root, sub string) (string, error) {
	if root == "" {
		return "", errors.New("path is not mounted")
	}
	hostPath := filepath.Join(root, filepath.FromSlash(sub))
	resolved, err := filepath.EvalSymlinks(hostPath)
	if err != nil {
		return "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("path resolves outside the mounted directory")
	}
	return resolved, nil
}

// ResolveWritePath enforces sandbox.ValidateWorkspaceWritePath so writes can ONLY target /workspace.
func (b *FSBridge) ResolveWritePath(containerPath string) (hostPath string, normalized string, err error) {
	norm, err := sandbox.ValidateWorkspaceWritePath(containerPath)
	if err != nil {
		return "", "", err
	}
	rel := strings.TrimPrefix(norm, sandbox.ContainerWorkspaceDir)
	return filepath.Join(b.Mounts.WorkspaceDir, filepath.FromSlash(rel)), norm, nil
}

func makeWorkspaceDirs(root *os.Root, dir string) error {
	if info, err := root.Stat(dir); err == nil && info.IsDir() {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("workspace path is not a directory: %s", dir)
	}
	if err := makeWorkspaceDirs(root, filepath.Dir(dir)); err != nil {
		return err
	}
	if err := root.Mkdir(dir, 0o770); err != nil {
		return err
	}
	file, err := root.Open(dir)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Chmod(os.ModeSetgid | 0o770)
}

func writeWorkspaceFile(root *os.Root, name string, value []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o660)
	if err == nil {
		if err := f.Chmod(0o660); err != nil {
			_ = f.Close()
			return err
		}
	} else if errors.Is(err, os.ErrExist) {
		f, err = root.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0)
	}
	if err != nil {
		return err
	}
	_, writeErr := f.Write(value)
	return errors.Join(writeErr, f.Close())
}

// StandardToolset returns the 5 pi-inspired core sandbox tools: read, write, edit, grep, bash.
func StandardToolset(bridge *FSBridge) []tool.Tool {
	return []tool.Tool{
		&ReadTool{bridge: bridge},
		&WriteTool{bridge: bridge},
		&EditTool{bridge: bridge},
		&GrepTool{bridge: bridge},
		&BashTool{bridge: bridge},
	}
}

// ReadOnlyToolset returns read and grep tools for degraded environments without a Docker sandbox,
// avoiding host-fallback bash execution.
func ReadOnlyToolset(bridge *FSBridge) []tool.Tool {
	return []tool.Tool{
		&ReadTool{bridge: bridge},
		&GrepTool{bridge: bridge},
	}
}

// --- 1. ReadTool (head truncation + offset/limit continuation, BOM-aware) ---

type ReadTool struct{ bridge *FSBridge }

func (t *ReadTool) Name() string { return "read" }
func (t *ReadTool) Description() string {
	return fmt.Sprintf("Read a file from /workspace or /readonly/... Supports 1-indexed offset/limit. Head-truncated at %d lines or %dKB with continuation hint.", DefaultReadMaxLines, DefaultReadMaxBytes/1024)
}
func (t *ReadTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *ReadTool) Yields() bool                { return false }
func (t *ReadTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer"},"limit":{"type":"integer"}},"required":["path"]}`)
}

func (t *ReadTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	hostPath, norm, err := t.bridge.ResolveReadPath(in.Path)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	raw, err := os.ReadFile(hostPath)
	if err != nil {
		return tool.Result{Output: fmt.Sprintf("read %s failed: %v", norm, err), IsError: true}, nil
	}
	text := strings.TrimPrefix(string(raw), "\ufeff")
	allLines := strings.Split(text, "\n")
	if strings.HasSuffix(text, "\n") && len(allLines) > 0 {
		allLines = allLines[:len(allLines)-1]
	}
	totalLines := len(allLines)

	startIdx := 0
	if in.Offset > 1 {
		startIdx = in.Offset - 1
	}
	if startIdx >= totalLines {
		return tool.Result{Output: fmt.Sprintf("offset %d exceeds file length (%d lines)", in.Offset, totalLines), IsError: true}, nil
	}
	maxLines := DefaultReadMaxLines
	if in.Limit > 0 && in.Limit < maxLines {
		maxLines = in.Limit
	}

	var out []string
	usedBytes := 0
	truncated := false
	for i := startIdx; i < totalLines && len(out) < maxLines; i++ {
		line := allLines[i]
		add := len(line) + 1
		if usedBytes+add > DefaultReadMaxBytes {
			truncated = true
			break
		}
		out = append(out, fmt.Sprintf("%d: %s", i+1, line))
		usedBytes += add
	}
	endLine := startIdx + len(out)
	if endLine < totalLines {
		truncated = true
	}
	res := strings.Join(out, "\n")
	if truncated {
		res += fmt.Sprintf("\n\n[Showing lines %d-%d of %d. Use offset=%d to continue reading.]", startIdx+1, endLine, totalLines, endLine+1)
	}
	return tool.Result{Output: res}, nil
}

// --- 2. WriteTool (strictly restricted to /workspace, per-file mutex) ---

type WriteTool struct{ bridge *FSBridge }

func (t *WriteTool) Name() string { return "write" }
func (t *WriteTool) Description() string {
	return "Write or overwrite a file strictly inside /workspace (creates parent directories automatically). Writing outside /workspace is forbidden."
}
func (t *WriteTool) Permission() tool.Permission { return tool.PermWriteWorkspace }
func (t *WriteTool) Yields() bool                { return false }
func (t *WriteTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"]}`)
}

func (t *WriteTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	hostPath, norm, err := t.bridge.ResolveWritePath(in.Path)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	unlock := t.bridge.lockFile(hostPath)
	defer unlock()
	root, err := os.OpenRoot(t.bridge.Mounts.WorkspaceDir)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	defer root.Close()
	relative := strings.TrimPrefix(norm, sandbox.ContainerWorkspaceDir+"/")
	if err := makeWorkspaceDirs(root, filepath.Dir(relative)); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if err := writeWorkspaceFile(root, relative, []byte(in.Content)); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	return tool.Result{Output: fmt.Sprintf("Wrote %d bytes to %s", len(in.Content), norm)}, nil
}

// --- 3. EditTool (pi-style prepareEditArguments, unique non-overlapping match, BOM & CRLF preservation) ---

type EditOp struct {
	OldText string `json:"oldText"`
	NewText string `json:"newText"`
}

type EditTool struct{ bridge *FSBridge }

func (t *EditTool) Name() string { return "edit" }
func (t *EditTool) Description() string {
	return "Edit a file strictly inside /workspace using exact unique text replacement(s). Preserves BOM and CRLF/LF line endings."
}
func (t *EditTool) Permission() tool.Permission { return tool.PermWriteWorkspace }
func (t *EditTool) Yields() bool                { return false }
func (t *EditTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"edits":{"type":"array","items":{"type":"object","properties":{"oldText":{"type":"string"},"newText":{"type":"string"}},"required":["oldText","newText"]}}},"required":["path","edits"]}`)
}

// prepareEditArgs repairs common LLM argument mistakes (adopted from pi's tools/edit.ts):
// - edits passed as a JSON-encoded string
// - edits passed as a single object instead of array
// - legacy top-level oldText/newText fields
func prepareEditArgs(raw json.RawMessage) (string, []EditOp, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", nil, err
	}
	var p string
	if v, ok := m["path"]; ok {
		_ = json.Unmarshal(v, &p)
	}
	var edits []EditOp
	if v, ok := m["edits"]; ok {
		if err := json.Unmarshal(v, &edits); err != nil {
			// Maybe edits is a JSON-encoded string?
			var s string
			if json.Unmarshal(v, &s) == nil {
				if json.Unmarshal([]byte(s), &edits) != nil {
					var single EditOp
					if json.Unmarshal([]byte(s), &single) == nil && single.OldText != "" {
						edits = []EditOp{single}
					}
				}
			} else {
				// Maybe edits is a single EditOp object?
				var single EditOp
				if json.Unmarshal(v, &single) == nil && single.OldText != "" {
					edits = []EditOp{single}
				}
			}
		}
	}
	// Legacy top-level oldText/newText support
	if oldRaw, okOld := m["oldText"]; okOld {
		if newRaw, okNew := m["newText"]; okNew {
			var o, n string
			if json.Unmarshal(oldRaw, &o) == nil && json.Unmarshal(newRaw, &n) == nil && o != "" {
				edits = append(edits, EditOp{OldText: o, NewText: n})
			}
		}
	}
	if p == "" || len(edits) == 0 {
		return "", nil, errors.New("edit requires path and at least one {oldText, newText} edit")
	}
	return p, edits, nil
}

func (t *EditTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	p, edits, err := prepareEditArgs(args)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	hostPath, norm, err := t.bridge.ResolveWritePath(p)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	unlock := t.bridge.lockFile(hostPath)
	defer unlock()

	root, err := os.OpenRoot(t.bridge.Mounts.WorkspaceDir)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	defer root.Close()
	relative := strings.TrimPrefix(norm, sandbox.ContainerWorkspaceDir+"/")
	raw, err := root.ReadFile(relative)
	if err != nil {
		return tool.Result{Output: fmt.Sprintf("could not read %s: %v", norm, err), IsError: true}, nil
	}
	content := string(raw)
	bom := ""
	if strings.HasPrefix(content, "\ufeff") {
		bom = "\ufeff"
		content = content[len("\ufeff"):]
	}
	useCRLF := strings.Contains(content, "\r\n")
	normalized := strings.ReplaceAll(content, "\r\n", "\n")

	type span struct {
		start int
		end   int
		rep   string
	}
	spans := make([]span, 0, len(edits))
	for i, e := range edits {
		oldNorm := strings.ReplaceAll(e.OldText, "\r\n", "\n")
		newNorm := strings.ReplaceAll(e.NewText, "\r\n", "\n")
		if oldNorm == "" {
			return tool.Result{Output: fmt.Sprintf("edit[%d]: oldText cannot be empty", i), IsError: true}, nil
		}
		first := strings.Index(normalized, oldNorm)
		if first == -1 {
			return tool.Result{Output: fmt.Sprintf("edit[%d]: oldText not found in %s", i, norm), IsError: true}, nil
		}
		if strings.Index(normalized[first+len(oldNorm):], oldNorm) != -1 {
			return tool.Result{Output: fmt.Sprintf("edit[%d]: oldText matched multiple times in %s; provide more context to make it unique", i, norm), IsError: true}, nil
		}
		spans = append(spans, span{start: first, end: first + len(oldNorm), rep: newNorm})
	}
	// Check overlapping spans and apply from end to start
	for i := 0; i < len(spans); i++ {
		for j := i + 1; j < len(spans); j++ {
			if spans[i].start < spans[j].end && spans[j].start < spans[i].end {
				return tool.Result{Output: "overlapping edits are not allowed; merge nearby changes into one edit", IsError: true}, nil
			}
		}
	}
	// Sort descending by start
	for i := 0; i < len(spans); i++ {
		for j := i + 1; j < len(spans); j++ {
			if spans[j].start > spans[i].start {
				spans[i], spans[j] = spans[j], spans[i]
			}
		}
	}
	updated := normalized
	for _, sp := range spans {
		updated = updated[:sp.start] + sp.rep + updated[sp.end:]
	}
	final := updated
	if useCRLF {
		final = strings.ReplaceAll(final, "\n", "\r\n")
	}
	final = bom + final
	if err := writeWorkspaceFile(root, relative, []byte(final)); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	return tool.Result{Output: fmt.Sprintf("Successfully applied %d edit(s) to %s", len(edits), norm)}, nil
}

// --- 4. GrepTool (ripgrep search under /workspace or /readonly) ---

type GrepTool struct{ bridge *FSBridge }

func (t *GrepTool) Name() string { return "grep" }
func (t *GrepTool) Description() string {
	return "Search text/regex using ripgrep inside /readonly/repos, /readonly/attachments, /readonly/kb, or /workspace."
}
func (t *GrepTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *GrepTool) Yields() bool                { return false }
func (t *GrepTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string"},"glob":{"type":"string"}},"required":["pattern"]}`)
}

func (t *GrepTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Glob    string `json:"glob"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	target := in.Path
	if target == "" {
		target = sandbox.ContainerReadOnlyRoot + "/repos"
	}
	hostPath, normalized, err := t.bridge.ResolveReadPath(target)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	rgArgs := []string{"-n", "--no-heading", "--max-count", "50", in.Pattern}
	if in.Glob != "" {
		rgArgs = append(rgArgs, "--glob", in.Glob)
	}
	rgArgs = append(rgArgs, hostPath)

	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "rg", rgArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exit *exec.ExitError
		if cctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1 {
			return tool.Result{Output: "no matches"}, nil
		}
		if len(out) == 0 {
			out = []byte(err.Error())
		}
		return tool.Result{Output: t.bridge.truncate(string(out)), IsError: true}, nil
	}
	hostPrefix := hostPath + string(filepath.Separator)
	lines := strings.Split(string(out), "\n")
	for i, line := range lines {
		if relative, ok := strings.CutPrefix(line, hostPrefix); ok {
			lines[i] = normalized + "/" + relative
		}
	}
	return tool.Result{Output: t.bridge.truncate(strings.Join(lines, "\n"))}, nil
}

// --- 5. BashTool (pi-style tail retention + spill path + structured exitCode) ---

type BashTool struct{ bridge *FSBridge }

func (t *BashTool) Name() string { return "bash" }
func (t *BashTool) Description() string {
	return fmt.Sprintf("Execute a bash command inside the agent's isolated /workspace (network disabled, /readonly is read-only). Retains tail up to %d lines / %dKB and spills full output to /workspace/.out/.", DefaultBashMaxLines, DefaultBashMaxBytes/1024)
}
func (t *BashTool) Permission() tool.Permission { return tool.PermWriteWorkspace }
func (t *BashTool) Yields() bool                { return false }
func (t *BashTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"timeout":{"type":"integer"}},"required":["command"]}`)
}

func bashTimeout(bridge *FSBridge, requestedSec int) time.Duration {
	def := 120 * time.Second
	max := 600 * time.Second
	if bridge != nil {
		if bridge.BashDefaultTimeout > 0 {
			def = bridge.BashDefaultTimeout
		}
		if bridge.BashMaxTimeout > 0 {
			max = bridge.BashMaxTimeout
		}
	}
	if max < def {
		max = def
	}
	timeout := def
	if requestedSec > 0 {
		timeout = time.Duration(requestedSec) * time.Second
	}
	if timeout > max {
		return max
	}
	return timeout
}

func (t *BashTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	timeout := bashTimeout(t.bridge, in.Timeout)

	var out string
	var exitCode int
	var runErr error

	if t.bridge.Sandbox != nil && t.bridge.ContainerName != "" {
		out, runErr = t.bridge.Sandbox.Exec(ctx, t.bridge.ContainerName, t.bridge.Mounts.WorkspaceDir, in.Command, timeout)
		if runErr != nil {
			var exit *exec.ExitError
			exitCode = 1
			if errors.As(runErr, &exit) {
				exitCode = exit.ExitCode()
			}
			out = strings.TrimSpace(out + "\n" + runErr.Error())
		}
	} else {
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(cctx, "bash", "-lc", in.Command)
		cmd.Dir = t.bridge.Mounts.WorkspaceDir
		var combined bytes.Buffer
		cmd.Stdout = &combined
		cmd.Stderr = &combined
		runErr = cmd.Run()
		if runErr != nil {
			var ee *exec.ExitError
			if errors.As(runErr, &ee) {
				exitCode = ee.ExitCode()
			} else {
				exitCode = 1
			}
		}
		out = truncateTailUTF8(combined.String(), DefaultBashMaxLines, DefaultBashMaxBytes, t.bridge.Mounts.WorkspaceDir)
	}

	if exitCode != 0 {
		return tool.Result{
			Output:  fmt.Sprintf("%s\n\n[Command exited with code %d]", out, exitCode),
			IsError: true,
		}, nil
	}
	return tool.Result{Output: out}, nil
}

// truncateTailUTF8 retains the tail of bash output (where errors and final results appear),
// aligned on complete lines and valid UTF-8 boundaries, spilling full output if truncated.
func truncateTailUTF8(output string, maxLines, maxBytes int, hostWorkspaceDir string) string {
	lines := strings.Split(output, "\n")
	if len(output) <= maxBytes && len(lines) <= maxLines {
		return output
	}
	spillNote := ""
	name := fmt.Sprintf("bash_%d.txt", time.Now().UnixNano())
	if sandbox.SaveWorkspaceOutput(hostWorkspaceDir, name, output) {
		spillNote = fmt.Sprintf(" Full output saved to /workspace/.out/%s.", name)
	}
	var rev []string
	used := 0
	for i := len(lines) - 1; i >= 0 && len(rev) < maxLines; i-- {
		line := lines[i]
		add := len(line) + 1
		if used+add > maxBytes {
			if len(rev) == 0 {
				start := len(line) - maxBytes
				if start < 0 {
					start = 0
				}
				for start < len(line) && !utf8.RuneStart(line[start]) {
					start++
				}
				rev = append(rev, line[start:])
			}
			break
		}
		rev = append(rev, line)
		used += add
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return fmt.Sprintf("[Earlier output truncated: showing last %d of %d lines.%s]\n%s",
		len(rev), len(lines), spillNote, strings.Join(rev, "\n"))
}
