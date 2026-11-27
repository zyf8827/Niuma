package llm

import "context"

// CallAttr attributes one model call to an agent run.
// TicketID stays empty for the dispatcher: one turn can touch several tickets.
type CallAttr struct {
	ProjectID string
	TicketID  string
	RunID     string
	Role      string
}

type callAttrKey struct{}

// WithCallAttr marks ctx so a successful Chat is metered.
// Calls without a project or role (connectivity tests) are ignored.
func WithCallAttr(ctx context.Context, attr CallAttr) context.Context {
	return context.WithValue(ctx, callAttrKey{}, attr)
}

func callAttrFrom(ctx context.Context) (CallAttr, bool) {
	attr, ok := ctx.Value(callAttrKey{}).(CallAttr)
	if !ok || (attr.Role == "" && attr.ProjectID == "") {
		return CallAttr{}, false
	}
	return attr, true
}

// CallUsage is one successful chat completion.
type CallUsage struct {
	CallAttr
	Profile        string
	Model          string
	TokensIn       int
	CachedTokensIn int
	TokensOut      int
}

// UsageRecorder persists chat usage. Implementations must not fail the model call.
type UsageRecorder interface {
	RecordLLMCall(ctx context.Context, usage CallUsage)
}
