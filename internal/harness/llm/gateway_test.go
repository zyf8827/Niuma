package llm

import (
	"testing"

	"mendora/internal/config"
	"mendora/internal/domain"
)

func TestResolveModel_Inheritance(t *testing.T) {
	sys := config.Default().LLM

	// 1. Project role override wins
	res, err := ResolveModel(domain.AgentRoleDispatcher, domain.ProjectModelConfig{
		Default:    "strong",
		Dispatcher: "strong",
	}, sys)
	if err != nil || res.ProfileName != "strong" || res.Source != "project_role" {
		t.Fatalf("expected project_role strong, got %+v err=%v", res, err)
	}

	// 2. Project default overrides system role default
	res, err = ResolveModel(domain.AgentRoleDispatcher, domain.ProjectModelConfig{
		Default: "strong",
	}, sys)
	if err != nil || res.ProfileName != "strong" || res.Source != "project_default" {
		t.Fatalf("expected project_default strong, got %+v err=%v", res, err)
	}

	// 3. System role default when project leaves blank
	res, err = ResolveModel(domain.AgentRoleDispatcher, domain.ProjectModelConfig{}, sys)
	if err != nil || res.ProfileName != "fast" || res.Source != "system_role" {
		t.Fatalf("expected system_role fast, got %+v err=%v", res, err)
	}

	// 4. System global default when both project and system role are blank
	res, err = ResolveModel(domain.AgentRoleTicket, domain.ProjectModelConfig{}, sys)
	if err != nil || res.ProfileName != "strong" || res.Source != "system_default" {
		t.Fatalf("expected system_default strong, got %+v err=%v", res, err)
	}
}
