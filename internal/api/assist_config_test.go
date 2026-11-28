package api

import (
	"encoding/json"
	"strings"
	"testing"

	"mendora/internal/domain"
)

func TestAssistTargets_PreservesSecretsAndRedactsProject(t *testing.T) {
	old := []domain.TechAssistTarget{{ID: "group", Type: "dingtalk_group",
		WebhookURL: "https://oapi.dingtalk.com/robot/send?access_token=test-value", SignSecret: "test-sign"}}
	edit := []domain.TechAssistTarget{{ID: "group", Type: "dingtalk_group", Keyword: "技术协助"}}
	targets, err := applyAssistTargets(&old, &edit)
	if err != nil || (*targets)[0].SignSecret != old[0].SignSecret || (*targets)[0].WebhookURL != old[0].WebhookURL {
		t.Fatalf("update failed: %v", err)
	}
	project := &domain.Project{AgentConfig: domain.ProjectAgentConfig{NotifyPolicy: domain.ProjectNotifyPolicy{TechAssistTargets: targets}}}
	view := publicProject(project)
	b, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "test-value") || strings.Contains(string(b), "test-sign") ||
		!strings.Contains(string(b), `"has_webhook":true`) || !strings.Contains(string(b), `"has_sign_secret":true`) {
		t.Fatal("project view must redact credentials and indicate configured values")
	}
	if (*project.AgentConfig.NotifyPolicy.TechAssistTargets)[0].SignSecret == "" {
		t.Fatal("redaction mutated stored config")
	}
	explicitEmpty := []domain.TechAssistTarget{}
	targets, err = applyAssistTargets(&old, &explicitEmpty)
	if err != nil || targets == nil || len(*targets) != 0 {
		t.Fatalf("explicit disable was lost: %v", err)
	}
}
