package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// runtimeOverrides holds the subset of Config editable via the admin Web UI.
// Database URL, DataDir, Addr, and SessionSecret remain controlled by startup config/env.
type runtimeOverrides struct {
	PublicBaseURL string           `yaml:"public_base_url,omitempty"`
	LDAP          *LDAPConfig      `yaml:"ldap,omitempty"`
	LLM           *LLMConfig       `yaml:"llm,omitempty"`
	Sandbox       *SandboxConfig   `yaml:"sandbox,omitempty"`
	Channel       *ChannelConfig   `yaml:"channel,omitempty"`
	Harness       *HarnessConfig   `yaml:"harness,omitempty"`
	Notify        *NotifyConfig    `yaml:"notify,omitempty"`
	Retention     *RetentionConfig `yaml:"retention,omitempty"`
}

// RuntimeConfigPath returns the path where UI-edited system settings are persisted.
func RuntimeConfigPath(dataDir string) string {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "system_config.yaml")
}

// SaveRuntimeConfig atomically persists UI-editable system settings (including provider keys,
// channel/SMTP secrets, and the LDAP bind password) under DataDir with 0600 permissions.
func SaveRuntimeConfig(dataDir string, cfg *Config) error {
	path := RuntimeConfigPath(dataDir)
	if path == "" || cfg == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create runtime config dir: %w", err)
	}
	ldapCopy := cfg.LDAP
	llmCopy := cfg.LLM
	sbxCopy := cfg.Sandbox
	chCopy := cfg.Channel
	harnessCopy := cfg.Harness
	notifyCopy := cfg.Notify
	retCopy := cfg.Retention
	ov := runtimeOverrides{
		PublicBaseURL: cfg.Server.PublicBaseURL,
		LDAP:          &ldapCopy,
		LLM:           &llmCopy,
		Sandbox:       &sbxCopy,
		Channel:       &chCopy,
		Harness:       &harnessCopy,
		Notify:        &notifyCopy,
		Retention:     &retCopy,
	}
	raw, err := yaml.Marshal(ov)
	if err != nil {
		return fmt.Errorf("marshal runtime config: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write runtime config tmp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("commit runtime config: %w", err)
	}
	return nil
}

// ApplyRuntimeConfig loads persisted UI system settings from DataDir if present and merges them into cfg.
func ApplyRuntimeConfig(dataDir string, cfg *Config) error {
	path := RuntimeConfigPath(dataDir)
	if path == "" || cfg == nil {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read runtime config: %w", err)
	}
	var ov runtimeOverrides
	if err := yaml.Unmarshal(raw, &ov); err != nil {
		return fmt.Errorf("parse runtime config: %w", err)
	}
	cfg.Server.PublicBaseURL = ov.PublicBaseURL
	if ov.LLM != nil {
		llmCfg := *ov.LLM
		if llmCfg.Providers == nil {
			llmCfg.Providers = map[string]ProviderConfig{}
		}
		if llmCfg.ModelProfiles == nil {
			llmCfg.ModelProfiles = map[string]ModelProfile{}
		}
		if llmCfg.RoleDefaultProfiles == nil {
			llmCfg.RoleDefaultProfiles = map[string]string{}
		}
		for k, p := range llmCfg.Providers {
			if p.APIKey == "" && p.APIKeyEnv != "" {
				p.APIKey = os.Getenv(p.APIKeyEnv)
			}
			p.HasAPIKey = strings.TrimSpace(p.APIKey) != ""
			llmCfg.Providers[k] = p
		}
		cfg.LLM = llmCfg
	}
	if ov.Sandbox != nil {
		cfg.Sandbox = *ov.Sandbox
	}
	if ov.Channel != nil {
		cfg.Channel = *ov.Channel
	}
	if ov.Harness != nil {
		cfg.Harness = *ov.Harness
	}
	if ov.Notify != nil {
		cfg.Notify = *ov.Notify
	}
	if ov.Retention != nil {
		ret := *ov.Retention
		if ret.TicketPoolIdleDays <= 0 {
			ret.TicketPoolIdleDays = cfg.Retention.TicketPoolIdleWindow()
		}
		cfg.Retention = ret
	}
	// The LDAP section replaces the startup one as a whole. It is applied last so that an
	// invalid entry leaves the other sections in place and the caller keeps the YAML/env
	// LDAP settings.
	if ov.LDAP != nil {
		if err := ov.LDAP.Validate(); err != nil {
			return fmt.Errorf("persisted ldap config: %w", err)
		}
		cfg.LDAP = *ov.LDAP
	}
	return nil
}
