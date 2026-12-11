package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"niuma/internal/harness/tool"
)

type DingTalkDocConfig struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	ConfigDir   string `json:"config_dir"` // dws assistant config directory
	SpaceID     string `json:"space_id,omitempty"`
}

// DingTalkDocSource reads DingTalk documents via official `dws` CLI.
type DingTalkDocSource struct {
	cfg    DingTalkDocConfig
	binary string
}

func NewDingTalkDocSource(cfg DingTalkDocConfig) *DingTalkDocSource {
	return &DingTalkDocSource{cfg: cfg, binary: "dws"}
}

func (d *DingTalkDocSource) ID() string       { return d.cfg.ID }
func (d *DingTalkDocSource) Kind() string     { return "dingtalk_doc" }
func (d *DingTalkDocSource) Mode() Mode       { return ModeBoth }
func (d *DingTalkDocSource) Describe() string { return d.cfg.Description }

func (d *DingTalkDocSource) Test(ctx context.Context) error {
	_, err := d.run(ctx, "auth", "status", "--format", "json")
	return err
}

func (d *DingTalkDocSource) ReadDoc(ctx context.Context, docID string) (string, error) {
	out, err := d.run(ctx, "doc", "read", "--id", docID, "--format", "json")
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func (d *DingTalkDocSource) Tools() []tool.Tool {
	return []tool.Tool{&dingTalkDocTool{src: d}}
}

func (d *DingTalkDocSource) run(ctx context.Context, args ...string) ([]byte, error) {
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tctx, d.binary, args...)
	cmd.Env = cmd.Environ()
	if d.cfg.ConfigDir != "" {
		cmd.Env = append(cmd.Env, "DWS_CONFIG_DIR="+d.cfg.ConfigDir)
	}
	if strings.TrimSpace(os.Getenv("DWS_AUDIT")) == "" {
		// Same default as the dws client in channel/dingtalk: the CLI's audit log stays off.
		cmd.Env = append(cmd.Env, "DWS_AUDIT=off")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("dws %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

type dingTalkDocTool struct{ src *DingTalkDocSource }

func (t *dingTalkDocTool) Name() string { return "dingtalk_doc_" + t.src.cfg.Name }
func (t *dingTalkDocTool) Description() string {
	return fmt.Sprintf("读取钉钉文档数据源 %s 中的指定文档：%s", t.src.cfg.Name, t.src.cfg.Description)
}
func (t *dingTalkDocTool) Permission() tool.Permission { return tool.PermExternal }
func (t *dingTalkDocTool) Yields() bool                { return false }
func (t *dingTalkDocTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"doc_id":{"type":"string"}},"required":["doc_id"]}`)
}
func (t *dingTalkDocTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct{ DocID string `json:"doc_id"` }
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	out, err := t.src.ReadDoc(ctx, in.DocID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	return tool.Result{Output: out}, nil
}
