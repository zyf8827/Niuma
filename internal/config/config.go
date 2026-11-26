package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server   ServerConfig   `yaml:"server" json:"server"`
	Database DatabaseConfig `yaml:"database" json:"database"`
	Storage  StorageConfig  `yaml:"storage" json:"storage"`
	Sandbox  SandboxConfig  `yaml:"sandbox" json:"sandbox"`
	LLM      LLMConfig      `yaml:"llm" json:"llm"`
}

type ServerConfig struct {
	Addr          string `yaml:"addr" json:"addr"`
	DevSeed       bool   `yaml:"dev_seed" json:"dev_seed"`
	SessionSecret string `yaml:"session_secret" json:"-"`
}

type DatabaseConfig struct {
	URL string `yaml:"url" json:"url"`
}

type StorageConfig struct {
	DataDir string `yaml:"data_dir" json:"data_dir"`
}

type SandboxConfig struct {
	DefaultImage    string `yaml:"default_image" json:"default_image"`
	RunAs           string `yaml:"run_as" json:"run_as"`
	DefaultCPU      int    `yaml:"default_cpu" json:"default_cpu"`
	DefaultMemoryMB int    `yaml:"default_memory_mb" json:"default_memory_mb"`
}

type LLMConfig struct {
	DefaultModelProfile string                    `yaml:"default_model_profile" json:"default_model_profile"`
	RoleDefaultProfiles map[string]string         `yaml:"role_default_profiles" json:"role_default_profiles"`
	Providers           map[string]ProviderConfig `yaml:"providers" json:"providers"`
	ModelProfiles       map[string]ModelProfile   `yaml:"model_profiles" json:"model_profiles"`
}

type ProviderConfig struct {
	BaseURL   string `yaml:"base_url" json:"base_url"`
	APIKeyEnv string `yaml:"api_key_env" json:"api_key_env"`
	APIKey    string `yaml:"api_key" json:"-"`
}

type ModelProfile struct {
	Provider   string   `yaml:"provider" json:"provider"`
	Model      string   `yaml:"model" json:"model"`
	MaxContext int      `yaml:"max_context" json:"max_context"`
	Dims       int      `yaml:"dims,omitempty" json:"dims,omitempty"`
	Fallback   []string `yaml:"fallback,omitempty" json:"fallback,omitempty"`
}

func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Addr:          ":8080",
			DevSeed:       true,
			SessionSecret: "mendora-dev-session-secret",
		},
		Storage: StorageConfig{
			DataDir: "./data",
		},
		Sandbox: SandboxConfig{
			DefaultImage:    "mendora-agent-runtime:3.12",
			RunAs:           "10001:10001",
			DefaultCPU:      2,
			DefaultMemoryMB: 4096,
		},
		LLM: LLMConfig{
			DefaultModelProfile: "strong",
			RoleDefaultProfiles: map[string]string{
				"dispatcher":     "fast",
				"ticket":         "",
				"curator":        "",
				"memory_reflect": "",
				"vision":         "vision",
				"asr":            "asr",
				"embedding":      "embed",
				"rerank":         "rerank",
			},
			Providers: map[string]ProviderConfig{
				"dashscope": {BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", APIKeyEnv: "DASHSCOPE_API_KEY"},
				"deepseek":  {BaseURL: "https://api.deepseek.com/v1", APIKeyEnv: "DEEPSEEK_API_KEY"},
			},
			ModelProfiles: map[string]ModelProfile{
				"fast":   {Provider: "dashscope", Model: "qwen-plus", MaxContext: 128000},
				"strong": {Provider: "deepseek", Model: "deepseek-chat", MaxContext: 128000, Fallback: []string{"dashscope/qwen-max"}},
				"vision": {Provider: "dashscope", Model: "qwen-vl-max"},
				"asr":    {Provider: "dashscope", Model: "paraformer-v2"},
				"embed":  {Provider: "dashscope", Model: "text-embedding-v3", Dims: 1024},
				"rerank": {Provider: "dashscope", Model: "gte-rerank"},
			},
		},
	}
}

func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config %s: %w", path, err)
		}
		if err := yaml.Unmarshal(raw, cfg); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}
	if v := os.Getenv("MENDORA_ADDR"); v != "" {
		cfg.Server.Addr = v
	}
	if v := os.Getenv("MENDORA_DATABASE_URL"); v != "" {
		cfg.Database.URL = v
	}
	if v := os.Getenv("MENDORA_DATA_DIR"); v != "" {
		cfg.Storage.DataDir = v
	}
	if v := os.Getenv("MENDORA_SANDBOX_IMAGE"); v != "" {
		cfg.Sandbox.DefaultImage = v
	}
	if v := os.Getenv("MENDORA_SESSION_SECRET"); v != "" {
		cfg.Server.SessionSecret = v
	}
	for k, p := range cfg.LLM.Providers {
		if p.APIKey == "" && p.APIKeyEnv != "" {
			p.APIKey = os.Getenv(p.APIKeyEnv)
			cfg.LLM.Providers[k] = p
		}
	}
	return cfg, nil
}
