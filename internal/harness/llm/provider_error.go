package llm

import (
	"encoding/json"
	"net/http"
	"strings"
)

type providerError struct {
	Code    json.RawMessage `json:"code"`
	Type    string          `json:"type"`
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
	if envelope.Message != "" && (len(envelope.Code) != 0 || strings.HasSuffix(envelope.Type, "error")) {
		return &envelope.providerError
	}
	return nil
}

func (*providerError) Error() string {
	return "llm provider returned an error payload"
}

func (e *providerError) retryable(status int) bool {
	if e != nil {
		for _, code := range []string{strings.Trim(string(e.Code), `"`), e.Type} {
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
