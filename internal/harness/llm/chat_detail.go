package llm

import "time"

// ChatDetail records one network attempt, including the request body and the response bytes read.
type ChatDetail struct {
	CallAttr          `json:"-"`
	CallID            string    `json:"call_id"`
	Profile           string    `json:"profile"`
	Provider          string    `json:"provider"`
	Model             string    `json:"model"`
	Attempt           int       `json:"attempt"`
	StartedAt         time.Time `json:"started_at"`
	DurationMS        int64     `json:"duration_ms"`
	HTTPStatus        int       `json:"http_status,omitempty"`
	ContentType       string    `json:"response_content_type,omitempty"`
	Outcome           string    `json:"outcome"`
	Retryable         bool      `json:"retryable"`
	FinishReason      string    `json:"finish_reason,omitempty"`
	TokensIn          int       `json:"tokens_in,omitempty"`
	CachedTokensIn    int       `json:"cached_tokens_in,omitempty"`
	TokensOut         int       `json:"tokens_out,omitempty"`
	Request           string    `json:"request,omitempty"`
	Response          string    `json:"response,omitempty"`
	ResponseTruncated bool      `json:"response_truncated,omitempty"`
}
