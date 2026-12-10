package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ErrContextLengthExceeded indicates the provider rejected the request because the prompt exceeded its context window.
var ErrContextLengthExceeded = errors.New("llm context length exceeded")

type providerError struct {
	Code    json.RawMessage `json:"code"`
	Type    string          `json:"type"`
	Param   string          `json:"param"`
	Message string          `json:"message"`
}

func parseProviderError(data []byte) *providerError {
	var envelope struct {
		Error *providerError `json:"error"`
		providerError
	}
	if json.Unmarshal(data, &envelope) != nil {
		return nil
	}
	if envelope.Error != nil {
		return envelope.Error
	}
	if envelope.Message != "" && (len(envelope.Code) != 0 || strings.HasSuffix(envelope.Type, "error") || envelope.Param != "") {
		return &envelope.providerError
	}
	return nil
}

func (*providerError) Error() string {
	return "llm provider returned an error payload"
}

func (e *providerError) codeString() string {
	if e == nil {
		return ""
	}
	code := strings.TrimSpace(strings.Trim(string(e.Code), `"`))
	if code == "null" {
		return ""
	}
	return code
}

func (e *providerError) isContextLength() bool {
	if e == nil {
		return false
	}
	for _, field := range []string{strings.ToLower(e.codeString()), strings.ToLower(e.Type)} {
		switch field {
		case "context_length_exceeded", "string_above_max_length", "model_context_window_exceeded":
			return true
		}
	}
	return isContextLengthText(e.Message)
}

func isContextLengthText(text string) bool {
	msg := strings.ToLower(text)
	for _, marker := range []string{
		"context_length_exceeded",
		"maximum context length",
		"context length",
		"context window",
		"too many tokens",
		"input length",
		"exceeds the maximum",
		"token limit",
		"上下文长度",
		"超过最大长度",
		"超出上下文",
		"超出最大上下文",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func (e *providerError) summary(includeMessage bool, redactSecret string) string {
	if e == nil {
		return ""
	}
	var parts []string
	if code := e.codeString(); code != "" {
		parts = append(parts, "code="+code)
	}
	if typ := strings.TrimSpace(e.Type); typ != "" {
		parts = append(parts, "type="+typ)
	}
	if param := strings.TrimSpace(e.Param); param != "" {
		parts = append(parts, "param="+clipSingleLine(param, redactSecret, 120))
	}
	if includeMessage {
		if msg := clipSingleLine(e.Message, redactSecret, 240); msg != "" {
			parts = append(parts, "message="+msg)
		}
	}
	return strings.Join(parts, " ")
}

func clipSingleLine(s, redactSecret string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if redactSecret != "" {
		s = strings.ReplaceAll(s, redactSecret, "[REDACTED]")
	}
	runes := []rune(s)
	if len(runes) > maxRunes {
		return fmt.Sprintf("%s…", string(runes[:maxRunes]))
	}
	return s
}

func (e *providerError) retryable(status int) bool {
	if e != nil {
		for _, code := range []string{e.codeString(), e.Type} {
			switch strings.ToLower(code) {
			case "insufficient_quota", "billing_hard_limit_reached", "arrearage", "accountoverdueerror", "isv.out_of_service",
				"1113", "1308", "1309", "1310", "1311", "1313", "1314", "1315", "1316", "1317", "1318", "1319", "1320", "1321":
				return false
			}
		}
		msg := strings.ToLower(e.Message)
		for _, marker := range []string{"insufficient balance", "5-hour usage limit", "weekly (7-day) usage limit", "monthly usage limit", "credit balance is insufficient", "extra usage balance has run out", "extra usage limit set for your account", "quota has been exhausted", "free quota exhausted", "allocated quota exceeded", "quota exhausted", "token plan quota exhausted", "额度已用完", "额度已耗尽", "余额不足"} {
			if strings.Contains(msg, marker) {
				return false
			}
		}
	}
	return status == 0 || status == http.StatusRequestTimeout ||
		status == http.StatusTooManyRequests || status >= 500
}
