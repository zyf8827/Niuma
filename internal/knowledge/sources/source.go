package sources

import (
	"context"

	"mendora/internal/harness/tool"
)

type Mode string

const (
	ModeLive Mode = "live"
	ModeSync Mode = "sync"
	ModeBoth Mode = "both"
)

type Document struct {
	Path    string
	Title   string
	Content string
}

// KnowledgeSource abstracts external knowledge/data sources (MCP, read-only SQL, DingTalk Docs, HTTP KB).
type KnowledgeSource interface {
	ID() string
	Kind() string // mcp | sql | dingtalk_doc | http_kb
	Mode() Mode
	Describe() string
	Tools() []tool.Tool
	Test(ctx context.Context) error
}
