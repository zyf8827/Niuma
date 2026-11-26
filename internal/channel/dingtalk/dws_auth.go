package dingtalk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"mendora/internal/domain"
)

type DwsAuthStatus struct {
	Installed     bool           `json:"installed"`
	BinaryPath    string         `json:"binary_path,omitempty"`
	Version       string         `json:"version,omitempty"`
	ConfigDir     string         `json:"config_dir"`
	Authenticated bool           `json:"authenticated"`
	Profile       string         `json:"profile,omitempty"`
	CorpName      string         `json:"corp_name,omitempty"`
	CorpID        string         `json:"corp_id,omitempty"`
	UserName      string         `json:"user_name,omitempty"`
	UserID        string         `json:"user_id,omitempty"`
	Message       string         `json:"message,omitempty"`
	Hint          string         `json:"hint,omitempty"`
	Raw           map[string]any `json:"raw,omitempty"`
}

type DwsLoginSession struct {
	ID              string     `json:"id"`
	Status          string     `json:"status"` // starting | waiting_user | completed | failed | cancelled
	VerificationURL string     `json:"verification_url,omitempty"`
	UserCode        string     `json:"user_code,omitempty"`
	Output          string     `json:"output,omitempty"`
	Error           string     `json:"error,omitempty"`
	StartedAt       time.Time  `json:"started_at"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
}

func (c *DwsClient) effectiveBinary() string {
	if strings.TrimSpace(c.Binary) == "" {
		return "dws"
	}
	return c.Binary
}

// Status inspects dws CLI availability and the current authentication state for c.ConfigDir.
func (c *DwsClient) Status(ctx context.Context) (*DwsAuthStatus, error) {
	bin := c.effectiveBinary()
	binPath, err := exec.LookPath(bin)
	if err != nil {
		return &DwsAuthStatus{
			Installed: false,
			ConfigDir: c.ConfigDir,
			Message:   "未检测到 dws CLI（请先在运行环境中安装 @dingtalk-real-ai/dws）",
		}, nil
	}
	if c.ConfigDir != "" {
		if err := os.MkdirAll(c.ConfigDir, 0o700); err != nil {
			return nil, fmt.Errorf("create dws config dir: %w", err)
		}
	}

	out, runErr := c.run(ctx, "auth", "status", "--format", "json")
	st := &DwsAuthStatus{
		Installed:  true,
		BinaryPath: binPath,
		ConfigDir:  c.ConfigDir,
	}

	var parsed map[string]any
	if len(out) > 0 && json.Unmarshal(out, &parsed) == nil {
		st.Authenticated = boolField(parsed, "authenticated")
		st.Message = firstStringField(parsed, "message", "msg")
		st.Hint = firstStringField(parsed, "hint")
		st.Profile = firstStringField(parsed, "profile", "current_profile", "currentProfile")
		st.CorpName = firstStringField(parsed, "corp_name", "corpName", "org_name", "orgName")
		st.CorpID = firstStringField(parsed, "corp_id", "corpId", "org_id", "orgId")
		st.UserName = firstStringField(parsed, "user_name", "userName", "nick", "name")
		st.UserID = firstStringField(parsed, "user_id", "userId", "staff_id", "staffId")
		if vc, ok := parsed["version_check"].(map[string]any); ok {
			st.Version = firstStringField(vc, "current", "version")
		}
		if st.Version == "" {
			st.Version = firstStringField(parsed, "version")
		}
		for _, subKey := range []string{"account", "user", "corp", "current"} {
			if sub, ok := parsed[subKey].(map[string]any); ok {
				if st.CorpName == "" {
					st.CorpName = firstStringField(sub, "corp_name", "corpName", "org_name", "orgName", "corp")
				}
				if st.CorpID == "" {
					st.CorpID = firstStringField(sub, "corp_id", "corpId", "org_id", "orgId")
				}
				if st.UserName == "" {
					st.UserName = firstStringField(sub, "user_name", "userName", "nick", "name")
				}
				if st.UserID == "" {
					st.UserID = firstStringField(sub, "user_id", "userId", "staff_id", "staffId")
				}
			}
		}
		st.Raw = sanitizeDwsMap(parsed)
		return st, nil
	}

	if runErr != nil {
		st.Authenticated = false
		st.Message = runErr.Error()
		return st, nil
	}
	return st, nil
}

// Logout clears the cached DingTalk CLI credentials in c.ConfigDir.
func (c *DwsClient) Logout(ctx context.Context, profile string) error {
	args := []string{"auth", "logout", "--yes", "--format", "json"}
	if p := strings.TrimSpace(profile); p != "" {
		args = append(args, "--profile", p)
	}
	_, err := c.run(ctx, args...)
	return err
}

func boolField(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if v, ok := m[k].(bool); ok {
			return v
		}
	}
	return false
}

func firstStringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func sanitizeDwsMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		lower := strings.ToLower(k)
		if strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "password") {
			continue
		}
		if sub, ok := v.(map[string]any); ok {
			out[k] = sanitizeDwsMap(sub)
			continue
		}
		out[k] = v
	}
	return out
}

var (
	ansiEscapeRe   = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	deviceURLRe    = regexp.MustCompile(`https?://[^\s"'<>()]+`)
	labeledCodeRe  = regexp.MustCompile(`(?i)(?:user_code|device_code|授权码|验证码|设备码|代码|code)\s*[:：=]\s*([A-Za-z0-9][A-Za-z0-9_-]{3,24})`)
	jsonUserCodeRe = regexp.MustCompile(`(?i)"user_code"\s*:\s*"([^"]+)"`)
	hyphenCodeRe   = regexp.MustCompile(`\b([A-Z0-9]{4}-[A-Z0-9]{4})\b`)
)

// ParseDeviceFlowOutput extracts the verification URL and user code from `dws auth login --device` output.
func ParseDeviceFlowOutput(output string) (url string, code string) {
	clean := ansiEscapeRe.ReplaceAllString(output, "")
	if m := deviceURLRe.FindString(clean); m != "" {
		url = strings.TrimRight(m, ".,;:!?)")
	}
	if m := jsonUserCodeRe.FindStringSubmatch(clean); len(m) > 1 {
		code = strings.TrimSpace(m[1])
		return url, code
	}
	if m := labeledCodeRe.FindStringSubmatch(clean); len(m) > 1 {
		code = strings.TrimSpace(m[1])
		return url, code
	}
	if m := hyphenCodeRe.FindStringSubmatch(clean); len(m) > 1 {
		code = strings.TrimSpace(m[1])
	}
	return url, code
}

// DwsDeviceLoginManager runs an interactive `dws auth login --device` session in the background
// and exposes its live status, verification URL, and user code to the Web admin UI.
type DwsDeviceLoginManager struct {
	mu        sync.Mutex
	session   *DwsLoginSession
	cancel    context.CancelFunc
	codeReady chan struct{}
}

func NewDwsDeviceLoginManager() *DwsDeviceLoginManager {
	return &DwsDeviceLoginManager{}
}

func (m *DwsDeviceLoginManager) Start(binary, configDir string, intl, recommend bool, onCompleted func()) (*DwsLoginSession, error) {
	if strings.TrimSpace(binary) == "" {
		binary = "dws"
	}
	if _, err := exec.LookPath(binary); err != nil {
		return nil, errors.New("未检测到 dws CLI，请先在运行环境中安装 dws")
	}
	if configDir != "" {
		if err := os.MkdirAll(configDir, 0o700); err != nil {
			return nil, fmt.Errorf("create dws config dir: %w", err)
		}
	}

	args := []string{"auth", "login", "--device", "--no-browser"}
	if intl {
		args = append(args, "--intl")
	}
	if recommend {
		args = append(args, "--recommend")
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	cmd := exec.CommandContext(ctx, binary, args...)
	env := append(os.Environ(), "NO_COLOR=1", "DWS_LANG=zh")
	if configDir != "" {
		env = append(env, "DWS_CONFIG_DIR="+configDir)
	}
	cmd.Env = env
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		cancel()
		_ = pr.Close()
		_ = pw.Close()
		return nil, fmt.Errorf("start dws login: %w", err)
	}
	_ = pw.Close()

	now := time.Now().UTC()
	sess := &DwsLoginSession{
		ID:        domain.NewID("dwslogin"),
		Status:    "starting",
		StartedAt: now,
	}
	readyCh := make(chan struct{})

	m.mu.Lock()
	if m.cancel != nil {
		m.cancel()
	}
	m.session = sess
	m.cancel = cancel
	m.codeReady = readyCh
	snap := *sess
	m.mu.Unlock()

	var readyOnce sync.Once
	markReady := func() { readyOnce.Do(func() { close(readyCh) }) }

	go func() {
		defer cancel()
		defer func() { _ = pr.Close() }()

		var buf strings.Builder
		chunk := make([]byte, 4096)
		for {
			n, readErr := pr.Read(chunk)
			if n > 0 {
				buf.Write(chunk[:n])
				text := ansiEscapeRe.ReplaceAllString(buf.String(), "")
				if len(text) > 16384 {
					text = text[len(text)-16384:]
				}
				u, c := ParseDeviceFlowOutput(text)
				m.mu.Lock()
				if m.session == sess {
					sess.Output = text
					if u != "" {
						sess.VerificationURL = u
					}
					if c != "" {
						sess.UserCode = c
					}
					if (u != "" || c != "") && sess.Status == "starting" {
						sess.Status = "waiting_user"
					}
					if u != "" && c != "" {
						markReady()
					}
				}
				m.mu.Unlock()
			}
			if readErr != nil {
				if readErr != io.EOF {
					m.mu.Lock()
					if m.session == sess && sess.Error == "" {
						sess.Error = readErr.Error()
					}
					m.mu.Unlock()
				}
				break
			}
		}

		waitErr := cmd.Wait()
		ended := time.Now().UTC()

		m.mu.Lock()
		isCurrent := m.session == sess
		if isCurrent {
			sess.EndedAt = &ended
			switch {
			case errors.Is(ctx.Err(), context.Canceled):
				sess.Status = "cancelled"
				if sess.Error == "" {
					sess.Error = "已取消登录"
				}
			case waitErr != nil:
				sess.Status = "failed"
				sess.Error = waitErr.Error()
			default:
				sess.Status = "completed"
				sess.Error = ""
			}
		}
		m.mu.Unlock()
		markReady()

		if isCurrent && waitErr == nil && ctx.Err() == nil && onCompleted != nil {
			onCompleted()
		}
	}()

	return &snap, nil
}

// WaitForCode waits briefly for the verification URL / code (or early completion/failure) before returning the HTTP response.
func (m *DwsDeviceLoginManager) WaitForCode(timeout time.Duration) *DwsLoginSession {
	m.mu.Lock()
	ch := m.codeReady
	m.mu.Unlock()
	if ch != nil && timeout > 0 {
		select {
		case <-ch:
		case <-time.After(timeout):
		}
	}
	return m.Snapshot()
}

func (m *DwsDeviceLoginManager) Snapshot() *DwsLoginSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session == nil {
		return nil
	}
	cp := *m.session
	return &cp
}

func (m *DwsDeviceLoginManager) Cancel() *DwsLoginSession {
	m.mu.Lock()
	cancel := m.cancel
	if m.session != nil && (m.session.Status == "starting" || m.session.Status == "waiting_user") {
		now := time.Now().UTC()
		m.session.Status = "cancelled"
		m.session.Error = "已取消登录"
		m.session.EndedAt = &now
	}
	var cp *DwsLoginSession
	if m.session != nil {
		v := *m.session
		cp = &v
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return cp
}
