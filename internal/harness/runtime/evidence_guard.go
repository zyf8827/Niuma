package runtime

import (
	"errors"
	"fmt"
	"strings"

	"mendora/internal/domain"
	"mendora/internal/harness/tool"
)

var (
	ErrNoEvidence          = errors.New("conclusion rejected: at least one verifiable objective evidence item is required (guessing is forbidden)")
	ErrHighConfWithGaps    = errors.New("conclusion rejected: confidence cannot be 'high' while unverified_gaps is non-empty")
	ErrLowConfDirectAnswer = errors.New("conclusion rejected: low-confidence conclusions must not be sent as answers; use request_info, request_tech_assist, or request_escalation")
	ErrMissingSummary      = errors.New("conclusion rejected: summary describing the outcome is required")
	ErrMissingUserAdvice   = errors.New("conclusion rejected: user_advice (non-technical actionable advice) is required")
)

// ValidateConclusion enforces D33 (no guessing, verifiable objective evidence) and D34 (non-technical user advice).
func ValidateConclusion(c *domain.Conclusion, env *tool.Env) error {
	if c == nil {
		return ErrNoEvidence
	}
	if len(c.Evidence) == 0 {
		return ErrNoEvidence
	}
	if strings.TrimSpace(c.UserAdvice) == "" {
		return ErrMissingUserAdvice
	}
	if c.Confidence == "high" && len(c.UnverifiedGaps) > 0 {
		return ErrHighConfWithGaps
	}
	if c.Confidence == "low" {
		return ErrLowConfDirectAnswer
	}

	if strings.TrimSpace(c.Summary) == "" {
		return ErrMissingSummary
	}

	for i, ev := range c.Evidence {
		switch ev.Type {
		case "code":
			if strings.TrimSpace(ev.Repo) == "" || strings.TrimSpace(ev.Path) == "" {
				return fmt.Errorf("evidence[%d]: code evidence requires repo and path", i)
			}
			if env != nil && env.CodeSnapshotExists != nil && !env.CodeSnapshotExists(ev.Repo, ev.Path) {
				return fmt.Errorf("evidence[%d]: code path %s/%s does not exist in ticket snapshot", i, ev.Repo, ev.Path)
			}
		case "log", "media":
			if strings.TrimSpace(ev.FileID) == "" {
				return fmt.Errorf("evidence[%d]: %s evidence requires file_id", i, ev.Type)
			}
			if env != nil && env.AttachmentExists != nil && !env.AttachmentExists(ev.FileID) {
				return fmt.Errorf("evidence[%d]: attachment %s does not belong to this ticket", i, ev.FileID)
			}
		case "kb", "sql", "ticket", "tech_assist":
			if strings.TrimSpace(ev.Path) == "" && strings.TrimSpace(ev.Source) == "" && strings.TrimSpace(ev.TicketNumber) == "" && strings.TrimSpace(ev.Excerpt) == "" {
				return fmt.Errorf("evidence[%d]: %s evidence requires concrete reference or excerpt", i, ev.Type)
			}
		default:
			return fmt.Errorf("evidence[%d]: unsupported evidence type %q", i, ev.Type)
		}
	}
	return nil
}
