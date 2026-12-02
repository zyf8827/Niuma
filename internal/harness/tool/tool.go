package tool

import (
	"context"
	"encoding/json"
	"fmt"

	"niuma/internal/config"
	"niuma/internal/harness/llm"
)

type Permission string

const (
	PermReadOnly       Permission = "read_only"
	PermWriteWorkspace Permission = "write_workspace"
	PermExternal       Permission = "external"
	PermIMSend         Permission = "im_send"
	PermTicketMutate   Permission = "ticket_mutate"
)

type Env struct {
	ProjectID      string
	TicketID       string
	AgentID        string
	TicketRevision *int64
	// CodeSnapshotFiles optionally lists files present in the ticket's code snapshot for EvidenceGuard checks.
	CodeSnapshotExists func(repo, path string) bool
	AttachmentExists   func(fileID string) bool
}

type Result struct {
	Output  string
	IsError bool
	Yields  bool
}

type Tool interface {
	Name() string
	Description() string
	Schema() json.RawMessage
	Permission() Permission
	Yields() bool
	Run(ctx context.Context, args json.RawMessage, env *Env) (Result, error)
}

type Registry struct {
	tools map[string]Tool
	order []string
}

func NewRegistry(tools ...Tool) *Registry {
	r := &Registry{tools: make(map[string]Tool)}
	for _, t := range tools {
		r.Register(t)
	}
	return r
}

func (r *Registry) Register(t Tool) {
	if _, exists := r.tools[t.Name()]; !exists {
		r.order = append(r.order, t.Name())
	}
	r.tools[t.Name()] = t
}

func (r *Registry) Get(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

func (r *Registry) Definitions() []llm.ToolDefinition {
	defs := make([]llm.ToolDefinition, 0, len(r.order))
	for _, name := range r.order {
		t := r.tools[name]
		def := llm.ToolDefinition{
			Type: "function",
			Function: llm.ToolDefinitionFunction{
				Name:        t.Name(),
				Description: t.Description(),
				Parameters:  t.Schema(),
			},
		}
		if fallback, ok := t.(interface{ FallbackFor() config.InputModality }); ok {
			def.FallbackFor = fallback.FallbackFor()
		}
		defs = append(defs, def)
	}
	return defs
}

func (r *Registry) Execute(ctx context.Context, name string, args json.RawMessage, env *Env) (Result, error) {
	t, ok := r.tools[name]
	if !ok {
		return Result{Output: fmt.Sprintf("unknown tool: %s", name), IsError: true}, nil
	}
	res, err := t.Run(ctx, args, env)
	if err != nil {
		return Result{Output: err.Error(), IsError: true}, nil
	}
	if t.Yields() && !res.IsError {
		res.Yields = true
	}
	return res, nil
}
