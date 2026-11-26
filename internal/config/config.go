package config

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

type Config struct {
	LDAP      LDAPConfig      `yaml:"ldap" json:"-"`
	Server    ServerConfig    `yaml:"server" json:"server"`
	Database  DatabaseConfig  `yaml:"database" json:"database"`
	Storage   StorageConfig   `yaml:"storage" json:"storage"`
	Sandbox   SandboxConfig   `yaml:"sandbox" json:"sandbox"`
	LLM       LLMConfig       `yaml:"llm" json:"llm"`
	Media     MediaConfig     `yaml:"media" json:"media"`
	Channel   ChannelConfig   `yaml:"channel" json:"channel"`
	Harness   HarnessConfig   `yaml:"harness" json:"harness"`
	Notify    NotifyConfig    `yaml:"notify" json:"notify"`
	Retention RetentionConfig `yaml:"retention" json:"retention"`
}

// MediaConfig controls multimodal preprocessing, long-audio truncation/chunking, and video keyframe extraction.
type MediaConfig struct {
	AutoPreprocessEnabled    bool    `yaml:"auto_preprocess_enabled" json:"auto_preprocess_enabled"`
	ImageVLMDescEnabled      bool    `yaml:"image_vlm_desc_enabled" json:"image_vlm_desc_enabled"`
	MultimodalEmbedEnabled   bool    `yaml:"multimodal_embed_enabled" json:"multimodal_embed_enabled"`
	AudioMaxMinutes          int     `yaml:"audio_max_minutes" json:"audio_max_minutes"`                   // Truncate audio longer than N minutes (default 10)
	AudioSegmentSeconds      int     `yaml:"audio_segment_seconds" json:"audio_segment_seconds"`           // Chunk length sent to vLLM/OpenAI ASR (default 180s)
	VideoSceneThreshold      float64 `yaml:"video_scene_threshold" json:"video_scene_threshold"`           // ffmpeg scene change threshold (default 0.15)
	VideoFallbackIntervalSec int     `yaml:"video_fallback_interval_sec" json:"video_fallback_interval_sec"` // Guaranteed frame interval (default 2s)
	VideoMaxKeyframes        int     `yaml:"video_max_keyframes" json:"video_max_keyframes"`               // Max keyframes extracted on ingest (default 16)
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
	DefaultImage              string `yaml:"default_image" json:"default_image"`
	RunAs                     string `yaml:"run_as" json:"run_as"`
	DefaultCPU                int    `yaml:"default_cpu" json:"default_cpu"`
	DefaultMemoryMB           int    `yaml:"default_memory_mb" json:"default_memory_mb"`
	DefaultPidsLimit          int    `yaml:"default_pids_limit" json:"default_pids_limit"`
	WorkspaceQuotaMB          int    `yaml:"workspace_quota_mb" json:"workspace_quota_mb"`
	BashDefaultTimeoutSec     int    `yaml:"bash_default_timeout_sec" json:"bash_default_timeout_sec"`
	BashMaxTimeoutSec         int    `yaml:"bash_max_timeout_sec" json:"bash_max_timeout_sec"`
	ContainerKeepDaysOnClose  int    `yaml:"container_keep_days_on_close" json:"container_keep_days_on_close"`
	MaxGlobalConcurrentAgents int    `yaml:"max_global_concurrent_agents" json:"max_global_concurrent_agents"`
}

type ChannelConfig struct {
	DingTalkPollIntervalSec       int `yaml:"dingtalk_poll_interval_sec" json:"dingtalk_poll_interval_sec"`
	MentionImmediatePullTimeout   int `yaml:"mention_immediate_pull_timeout_sec" json:"mention_immediate_pull_timeout_sec"`
	UnattributedRetentionDays     int `yaml:"unattributed_retention_days" json:"unattributed_retention_days"`
	BotDisconnectAlertMinutes     int `yaml:"bot_disconnect_alert_minutes" json:"bot_disconnect_alert_minutes"`
	MaxArchiveExtractMB           int `yaml:"max_archive_extract_mb" json:"max_archive_extract_mb"`
	MaxArchiveExtractFiles        int `yaml:"max_archive_extract_files" json:"max_archive_extract_files"`
	MaxArchiveCompressionRatio    int `yaml:"max_archive_compression_ratio" json:"max_archive_compression_ratio"`
	RepoFetchIntervalMinutes      int `yaml:"repo_fetch_interval_minutes" json:"repo_fetch_interval_minutes"`
}

type HarnessConfig struct {
	CompactionTriggerRatio     float64 `yaml:"compaction_trigger_ratio" json:"compaction_trigger_ratio"`
	CompactionKeepRecentTokens int     `yaml:"compaction_keep_recent_tokens" json:"compaction_keep_recent_tokens"`
	MaxInlineOutputKB          int     `yaml:"max_inline_output_kb" json:"max_inline_output_kb"`
	MaxInlineOutputLines       int     `yaml:"max_inline_output_lines" json:"max_inline_output_lines"`
	ToolRetryMax               int     `yaml:"tool_retry_max" json:"tool_retry_max"`
	LLMRetryMax                int     `yaml:"llm_retry_max" json:"llm_retry_max"`
	LLMTimeoutSec              int     `yaml:"llm_timeout_sec" json:"llm_timeout_sec"`
}

type NotifyConfig struct {
	SMTPHost                        string `yaml:"smtp_host" json:"smtp_host"`
	SMTPPort                        int    `yaml:"smtp_port" json:"smtp_port"`
	SMTPUsername                    string `yaml:"smtp_username" json:"smtp_username"`
	SMTPPassword                    string `yaml:"smtp_password" json:"-"`
	SMTPFrom                        string `yaml:"smtp_from" json:"smtp_from"`
	DefaultDedupeMinutes            int    `yaml:"default_dedupe_minutes" json:"default_dedupe_minutes"`
	DefaultTechAssistTimeoutMinutes int    `yaml:"default_tech_assist_timeout_minutes" json:"default_tech_assist_timeout_minutes"`
	DefaultTechAssistOnTimeout      string `yaml:"default_tech_assist_on_timeout" json:"default_tech_assist_on_timeout"` // remind_only | escalate
}

type RetentionConfig struct {
	AgentEventsDays int `yaml:"agent_events_days" json:"agent_events_days"`
	AuditLogsDays   int `yaml:"audit_logs_days" json:"audit_logs_days"`
}

const EmbeddingRole = "embedding"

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
		LDAP: LDAPConfig{UserAttribute: "uid"},
		Server: ServerConfig{
			Addr:          ":18487",
			DevSeed:       true,
			SessionSecret: "mendora-dev-session-secret",
		},
		Storage: StorageConfig{
			DataDir: "./data",
		},
		Sandbox: SandboxConfig{
			DefaultImage:              "mendora-agent-runtime:3.12",
			RunAs:                     "10001:10001",
			DefaultCPU:                2,
			DefaultMemoryMB:           4096,
			DefaultPidsLimit:          512,
			WorkspaceQuotaMB:          5120,
			BashDefaultTimeoutSec:     120,
			BashMaxTimeoutSec:         600,
			ContainerKeepDaysOnClose:  7,
			MaxGlobalConcurrentAgents: 5,
		},
		Channel: ChannelConfig{
			DingTalkPollIntervalSec:     30,
			MentionImmediatePullTimeout: 3,
			UnattributedRetentionDays:   30,
			BotDisconnectAlertMinutes:   5,
			MaxArchiveExtractMB:         1024,
			MaxArchiveExtractFiles:      5000,
			MaxArchiveCompressionRatio:  100,
			RepoFetchIntervalMinutes:    10,
		},
		Harness: HarnessConfig{
			CompactionTriggerRatio:     0.70,
			CompactionKeepRecentTokens: 20000,
			MaxInlineOutputKB:          32,
			MaxInlineOutputLines:       800,
			ToolRetryMax:               2,
			LLMRetryMax:                3,
			LLMTimeoutSec:              120,
		},
		Notify: NotifyConfig{
			SMTPPort:                        587,
			DefaultDedupeMinutes:            10,
			DefaultTechAssistTimeoutMinutes: 60,
			DefaultTechAssistOnTimeout:      "remind_only",
		},
		Retention: RetentionConfig{
			AgentEventsDays: 180,
			AuditLogsDays:   365,
		},
		Media: MediaConfig{
			AutoPreprocessEnabled:    true,
			ImageVLMDescEnabled:      true,
			MultimodalEmbedEnabled:   true,
			AudioMaxMinutes:          10,
			AudioSegmentSeconds:      180,
			VideoSceneThreshold:      0.15,
			VideoFallbackIntervalSec: 2,
			VideoMaxKeyframes:        16,
		},
		LLM: LLMConfig{
			DefaultModelProfile: "strong",
			RoleDefaultProfiles: map[string]string{
				"dispatcher":     "fast",
				"ticket":         "",
				"curator":        "",
				"memory_reflect": "",
				"vision":         "vision",
				"ocr":            "ocr",
				"asr":            "asr",
				EmbeddingRole:   "embed",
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
				"ocr":    {Provider: "dashscope", Model: "qwen-vl-ocr"},
				"asr":    {Provider: "dashscope", Model: "qwen3-asr"},
				"embed":  {Provider: "dashscope", Model: "qwen3-vl-embedding", Dims: 1024},
				"rerank": {Provider: "dashscope", Model: "qwen3-vl-reranker"},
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
	embedding := cfg.LLM.RoleDefaultProfiles[EmbeddingRole]
	profile := cfg.LLM.ModelProfiles[embedding]
	if embedding == "" || strings.TrimSpace(profile.Model) == "" || profile.Dims <= 0 ||
		strings.TrimSpace(cfg.LLM.Providers[profile.Provider].BaseURL) == "" {
		return nil, fmt.Errorf("llm.role_default_profiles.embedding must reference a model with a provider URL and positive dimensions")
	}
	if password := os.Getenv("MENDORA_LDAP_BIND_PASSWORD"); password != "" {
		cfg.LDAP.BindPassword = password
	}
	if err := cfg.LDAP.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}
