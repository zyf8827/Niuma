package domain

import "testing"

func TestTicketAgentConfig_ResolvedClamps(t *testing.T) {
	got := (TicketAgentConfig{}).Resolved()
	def := defaultTicketAgentConfig()
	if got != def {
		t.Fatalf("zero config = %+v, want defaults %+v", got, def)
	}
	got = (TicketAgentConfig{MaxConcurrent: 40}).Resolved()
	if got.MaxConcurrent != 20 {
		t.Fatalf("clamp = %+v", got)
	}
}

func TestKBMigratorConfig_ResolvedClamps(t *testing.T) {
	got := (KBMigratorConfig{}).Resolved()
	if got != defaultKBMigratorConfig() {
		t.Fatalf("zero config = %+v", got)
	}
	got = KBMigratorConfig{MaxStepsPerRun: 500, MaxTokensPerRun: 9_000_000, MaxMinutesPerRun: 400}.Resolved()
	if got.MaxStepsPerRun != 200 || got.MaxTokensPerRun != 5_000_000 || got.MaxMinutesPerRun != 120 {
		t.Fatalf("clamp = %+v", got)
	}
}
