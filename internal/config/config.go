package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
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
	Channel   ChannelConfig   `yaml:"channel" json:"channel"`
	Harness   HarnessConfig   `yaml:"harness" json:"harness"`
	Notify    NotifyConfig    `yaml:"notify" json:"notify"`
	Retention RetentionConfig `yaml:"retention" json:"retention"`
}

type ServerConfig struct {
	Addr          string `yaml:"addr" json:"addr"`
	PublicBaseURL string `yaml:"public_base_url" json:"public_base_url"` // External origin behind a reverse proxy. No path.
	DevSeed       bool   `yaml:"dev_seed" json:"dev_seed"`
	SessionSecret string `yaml:"session_secret" json:"-"`
}

// NormalizePublicBaseURL accepts an empty value or an http(s) origin with no user, path, query, or fragment.
func NormalizePublicBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return "", fmt.Errorf("对外地址须是 http 或 https 根地址，例如 https://niuma.example.com")
	}
	if u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("对外地址不能带路径、参数或锚点")
	}
	return u.Scheme + "://" + u.Host, nil
}

// PublicTicketURL returns the absolute ticket page, or "" when the public origin or ticket id is empty.
func PublicTicketURL(publicBase, ticketID string) string {
	base := strings.TrimRight(strings.TrimSpace(publicBase), "/")
	id := strings.TrimSpace(ticketID)
	if base == "" || id == "" {
		return ""
	}
	return base + "/tickets/" + id
}

// DefaultPublicBaseURL is the local origin used when public_base_url is empty.
// The port comes from the listen address; port 80 is omitted. Production must set a real external origin.
func DefaultPublicBaseURL(listenAddr string) string {
	port := ""
	if _, p, err := net.SplitHostPort(strings.TrimSpace(listenAddr)); err == nil {
		port = p
	}
	if port == "" || port == "80" {
		return "http://127.0.0.1"
	}
	return "http://127.0.0.1:" + port
}

// EffectivePublicBaseURL returns the configured origin, or the local default when it is empty.
func EffectivePublicBaseURL(listenAddr, configured string) string {
	if base := strings.TrimRight(strings.TrimSpace(configured), "/"); base != "" {
		return base
	}
	return DefaultPublicBaseURL(listenAddr)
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
	BashDefaultTimeoutSec     int    `yaml:"bash_default_timeout_sec" json:"bash_default_timeout_sec"`
	BashMaxTimeoutSec         int    `yaml:"bash_max_timeout_sec" json:"bash_max_timeout_sec"`
	MaxGlobalConcurrentAgents int    `yaml:"max_global_concurrent_agents" json:"max_global_concurrent_agents"`
}

type ChannelConfig struct {
	DingTalkOpenAPIBase        string `yaml:"dingtalk_openapi_base,omitempty" json:"-"`
	DingTalkPollIntervalSec    int    `yaml:"dingtalk_poll_interval_sec" json:"dingtalk_poll_interval_sec"`
	DwsConfigDir               string `yaml:"dws_config_dir" json:"dws_config_dir"`
	MaxArchiveExtractMB        int    `yaml:"max_archive_extract_mb" json:"max_archive_extract_mb"`
	MaxArchiveExtractFiles     int    `yaml:"max_archive_extract_files" json:"max_archive_extract_files"`
	MaxArchiveCompressionRatio int    `yaml:"max_archive_compression_ratio" json:"max_archive_compression_ratio"`
	RepoFetchIntervalMinutes   int    `yaml:"repo_fetch_interval_minutes" json:"repo_fetch_interval_minutes"`
}

const (
	DwsPollIntervalDefault = 30
	DwsPollIntervalMin     = 10
	DwsPollIntervalMax     = 300
)

func (c ChannelConfig) DwsPollSeconds() int {
	if c.DingTalkPollIntervalSec == 0 {
		return DwsPollIntervalDefault
	}
	return min(max(c.DingTalkPollIntervalSec, DwsPollIntervalMin), DwsPollIntervalMax)
}

type HarnessConfig struct {
	CompactionTriggerRatio     float64 `yaml:"compaction_trigger_ratio" json:"compaction_trigger_ratio"`
	CompactionKeepRecentTokens int     `yaml:"compaction_keep_recent_tokens" json:"compaction_keep_recent_tokens"`
	MaxInlineOutputKB          int     `yaml:"max_inline_output_kb" json:"max_inline_output_kb"`
	MaxInlineOutputLines       int     `yaml:"max_inline_output_lines" json:"max_inline_output_lines"`
	LLMRetryMax                int     `yaml:"llm_retry_max" json:"llm_retry_max"`
	LLMTimeoutSec              int     `yaml:"llm_timeout_sec" json:"llm_timeout_sec"`
	LogLLMCallDetails          bool    `yaml:"log_llm_call_details" json:"log_llm_call_details"`
	SimulatePi                 bool    `yaml:"simulate_pi" json:"simulate_pi"`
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

const DefaultTicketPoolIdleDays = 3

type RetentionConfig struct {
	// AgentEventsDays is the retention window of run detail events, ticket workspaces and
	// non-image ticket attachments alike.
	AgentEventsDays    int `yaml:"agent_events_days" json:"agent_events_days"`
	TicketPoolIdleDays int `yaml:"ticket_pool_idle_days" json:"ticket_pool_idle_days"`
}

// TicketPoolIdleWindow returns the configured idle-day threshold for the ticket agent pool,
// defaulting to DefaultTicketPoolIdleDays when unset or non-positive.
func (c RetentionConfig) TicketPoolIdleWindow() int {
	if c.TicketPoolIdleDays <= 0 {
		return DefaultTicketPoolIdleDays
	}
	return c.TicketPoolIdleDays
}

const EmbeddingRole = "embedding"

const DutyChatRole = "duty_chat"

type ModelKind string

const (
	ModelKindLLM       ModelKind = "llm"
	ModelKindVision    ModelKind = "vision"
	ModelKindOCR       ModelKind = "ocr"
	ModelKindASR       ModelKind = "asr"
	ModelKindEmbedding ModelKind = "embedding"
	ModelKindRerank    ModelKind = "rerank"
)

func ValidModelKind(k ModelKind) bool {
	switch k {
	case "", ModelKindLLM, ModelKindVision, ModelKindOCR, ModelKindASR, ModelKindEmbedding, ModelKindRerank:
		return true
	default:
		return false
	}
}

// ExpectedKindForRole returns the model kind required by a system/project role slot.
func ExpectedKindForRole(role string) ModelKind {
	switch role {
	case "vision":
		return ModelKindVision
	case "ocr":
		return ModelKindOCR
	case "asr":
		return ModelKindASR
	case EmbeddingRole:
		return ModelKindEmbedding
	case "rerank":
		return ModelKindRerank
	default:
		return ModelKindLLM
	}
}

type LLMConfig struct {
	DefaultFallbackProfiles []string                  `yaml:"default_fallback_profiles,omitempty" json:"default_fallback_profiles,omitempty"`
	ProjectFallbackProfiles map[string][]string       `yaml:"-" json:"-"`
	RoleFallbackProfiles    map[string][]string       `yaml:"role_fallback_profiles,omitempty" json:"role_fallback_profiles,omitempty"`
	DefaultModelProfile     string                    `yaml:"default_model_profile" json:"default_model_profile"`
	RoleDefaultProfiles     map[string]string         `yaml:"role_default_profiles" json:"role_default_profiles"`
	Providers               map[string]ProviderConfig `yaml:"providers" json:"providers"`
	ModelProfiles           map[string]ModelProfile   `yaml:"model_profiles" json:"model_profiles"`
}

type ProviderConfig struct {
	Preset    string `yaml:"preset,omitempty" json:"preset,omitempty"`
	Name      string `yaml:"name,omitempty" json:"name,omitempty"`
	BaseURL   string `yaml:"base_url" json:"base_url"`
	APIKeyEnv string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	APIKey    string `yaml:"api_key,omitempty" json:"-"`
	HasAPIKey bool   `yaml:"-" json:"has_api_key"`
}

type ThinkingReplay string

const (
	ThinkingReplayAuto      ThinkingReplay = "auto"
	ThinkingReplayOff       ThinkingReplay = "off"
	ThinkingReplayToolCalls ThinkingReplay = "tool_calls"
	ThinkingReplayAll       ThinkingReplay = "all"
)

func (r ThinkingReplay) Valid() bool {
	switch r {
	case "", ThinkingReplayAuto, ThinkingReplayOff, ThinkingReplayToolCalls, ThinkingReplayAll:
		return true
	default:
		return false
	}
}

type InputModality string

const (
	InputImage InputModality = "image"
	InputAudio InputModality = "audio"
	InputVideo InputModality = "video"
)

func (m InputModality) Valid() bool {
	return m == InputImage || m == InputAudio || m == InputVideo
}

type ModelProfile struct {
	Kind            ModelKind       `yaml:"kind,omitempty" json:"kind"`
	Provider        string          `yaml:"provider" json:"provider"`
	Model           string          `yaml:"model" json:"model"`
	MaxContext      int             `yaml:"max_context,omitempty" json:"max_context,omitempty"`
	SupportsVision  *bool           `yaml:"supports_vision,omitempty" json:"supports_vision,omitempty"`
	InputModalities []InputModality `yaml:"input_modalities,omitempty" json:"input_modalities,omitempty"`
	ThinkingReplay  ThinkingReplay  `yaml:"thinking_replay,omitempty" json:"thinking_replay,omitempty"`
	Dims            int             `yaml:"dims,omitempty" json:"dims,omitempty"`
	Params          map[string]any  `yaml:"params,omitempty" json:"params,omitempty"`
	Fallback        []string        `yaml:"fallback,omitempty" json:"fallback,omitempty"`
}

func (p ModelProfile) EffectiveKind() ModelKind {
	if p.Kind == "" {
		return ModelKindLLM
	}
	return p.Kind
}

func (p ModelProfile) VisionCapable() bool {
	if len(p.InputModalities) != 0 {
		return p.SupportsInput(InputImage)
	}
	if p.SupportsVision != nil {
		return *p.SupportsVision
	}
	k := p.EffectiveKind()
	return k == ModelKindLLM || k == ModelKindVision
}

func (p ModelProfile) SupportsInput(modality InputModality) bool {
	return modality.Valid() && p.EffectiveKind() == ModelKindLLM && slices.Contains(p.InputModalities, modality)
}

// inferKind fills missing Kind on legacy profiles based on role bindings, dims, or profile/model name.
func inferKind(name string, roles map[string]string, p ModelProfile) ModelKind {
	if p.Kind != "" {
		return p.Kind
	}
	for role, profName := range roles {
		if profName == name {
			if k := ExpectedKindForRole(role); k != ModelKindLLM {
				return k
			}
		}
	}
	if p.Dims > 0 {
		return ModelKindEmbedding
	}
	lower := strings.ToLower(name + " " + p.Model)
	switch {
	case strings.Contains(lower, "embed"):
		return ModelKindEmbedding
	case strings.Contains(lower, "rerank"):
		return ModelKindRerank
	case strings.Contains(lower, "asr") || strings.Contains(lower, "whisper") || strings.Contains(lower, "sensevoice"):
		return ModelKindASR
	case strings.Contains(lower, "ocr"):
		return ModelKindOCR
	case name == "vision":
		return ModelKindVision
	default:
		return ModelKindLLM
	}
}

// Sanitized returns a copy of LLMConfig safe for JSON responses with HasAPIKey populated and Kind normalized.
func (c LLMConfig) Sanitized() LLMConfig {
	out := LLMConfig{
		DefaultModelProfile:     c.DefaultModelProfile,
		RoleFallbackProfiles:    c.RoleFallbackProfiles,
		DefaultFallbackProfiles: c.DefaultFallbackProfiles,
		RoleDefaultProfiles:     make(map[string]string, len(c.RoleDefaultProfiles)),
		Providers:               make(map[string]ProviderConfig, len(c.Providers)),
		ModelProfiles:           make(map[string]ModelProfile, len(c.ModelProfiles)),
	}
	for k, v := range c.RoleDefaultProfiles {
		out.RoleDefaultProfiles[k] = v
	}
	for k, p := range c.Providers {
		p.HasAPIKey = strings.TrimSpace(p.APIKey) != ""
		out.Providers[k] = p
	}
	for k, m := range c.ModelProfiles {
		m.Kind = inferKind(k, c.RoleDefaultProfiles, m)
		out.ModelProfiles[k] = m
	}
	return out
}

func Default() *Config {
	return &Config{
		LDAP: LDAPConfig{UserAttribute: "uid"},
		Server: ServerConfig{
			Addr:          ":18487",
			DevSeed:       true,
			SessionSecret: "niuma-dev-session-secret",
		},
		Storage: StorageConfig{
			DataDir: "./data",
		},
		Sandbox: SandboxConfig{
			DefaultImage:              "niuma-agent-runtime:3.12",
			RunAs:                     "10001:10001",
			DefaultCPU:                2,
			DefaultMemoryMB:           4096,
			DefaultPidsLimit:          512,
			BashDefaultTimeoutSec:     120,
			BashMaxTimeoutSec:         600,
			MaxGlobalConcurrentAgents: 5,
		},
		Channel: ChannelConfig{
			DingTalkOpenAPIBase:        "https://api.dingtalk.com",
			DingTalkPollIntervalSec:    DwsPollIntervalDefault,
			MaxArchiveExtractMB:        1024,
			MaxArchiveExtractFiles:     5000,
			MaxArchiveCompressionRatio: 100,
			RepoFetchIntervalMinutes:   10,
		},
		Harness: HarnessConfig{
			CompactionTriggerRatio:     0.70,
			CompactionKeepRecentTokens: 20000,
			MaxInlineOutputKB:          16,
			MaxInlineOutputLines:       400,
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
			AgentEventsDays:    180,
			TicketPoolIdleDays: DefaultTicketPoolIdleDays,
		},
		LLM: LLMConfig{
			DefaultModelProfile: "strong",
			RoleDefaultProfiles: map[string]string{
				"dispatcher":      "fast",
				"ticket":          "",
				"curator":         "",
				"memory_reflect":  "",
				"dws_correlation": "",
				"vision":          "",
				"ocr":             "",
				"asr":             "",
				EmbeddingRole:     "",
				"rerank":          "",
			},
			Providers: map[string]ProviderConfig{
				"dashscope":  {Name: "阿里云百炼 (DashScope)", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", APIKeyEnv: "DASHSCOPE_API_KEY"},
				"deepseek":   {Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", APIKeyEnv: "DEEPSEEK_API_KEY"},
				"glm_coding": {Name: "智谱 GLM Coding Plan", BaseURL: "https://open.bigmodel.cn/api/coding/paas/v4", APIKeyEnv: "GLM_API_KEY"},
				"mimo":       {Name: "小米 MiMo", BaseURL: "https://api.xiaomimimo.com/v1", APIKeyEnv: "MIMO_API_KEY"},
				"kimi":       {Name: "Kimi (Moonshot)", BaseURL: "https://api.moonshot.cn/v1", APIKeyEnv: "MOONSHOT_API_KEY"},
			},
			ModelProfiles: map[string]ModelProfile{
				"fast":   {Kind: ModelKindLLM, Provider: "dashscope", Model: "qwen-plus", MaxContext: 128000},
				"strong": {Kind: ModelKindLLM, Provider: "deepseek", Model: "deepseek-flash", MaxContext: 128000, Fallback: []string{"dashscope/qwen-max"}},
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
	if v := os.Getenv("NIUMA_ADDR"); v != "" {
		cfg.Server.Addr = v
	}
	if v := os.Getenv("NIUMA_PUBLIC_BASE_URL"); v != "" {
		cfg.Server.PublicBaseURL = v
	}
	publicBase, err := NormalizePublicBaseURL(cfg.Server.PublicBaseURL)
	if err != nil {
		return nil, err
	}
	cfg.Server.PublicBaseURL = publicBase
	if v := os.Getenv("NIUMA_DATABASE_URL"); v != "" {
		cfg.Database.URL = v
	}
	if v := os.Getenv("NIUMA_DATA_DIR"); v != "" {
		cfg.Storage.DataDir = v
	}
	if v := os.Getenv("NIUMA_SANDBOX_IMAGE"); v != "" {
		cfg.Sandbox.DefaultImage = v
	}
	if v := os.Getenv("NIUMA_SESSION_SECRET"); v != "" {
		cfg.Server.SessionSecret = v
	}
	if v := os.Getenv("NIUMA_DWS_CONFIG_DIR"); v != "" {
		cfg.Channel.DwsConfigDir = v
	}
	if v := os.Getenv("NIUMA_DINGTALK_OPENAPI_BASE"); v != "" {
		cfg.Channel.DingTalkOpenAPIBase = v
	}
	if strings.TrimSpace(cfg.Channel.DingTalkOpenAPIBase) == "" {
		cfg.Channel.DingTalkOpenAPIBase = "https://api.dingtalk.com"
	}
	for k, p := range cfg.LLM.Providers {
		if p.APIKey == "" && p.APIKeyEnv != "" {
			p.APIKey = os.Getenv(p.APIKeyEnv)
		}
		p.HasAPIKey = strings.TrimSpace(p.APIKey) != ""
		cfg.LLM.Providers[k] = p
	}
	for k, m := range cfg.LLM.ModelProfiles {
		m.Kind = inferKind(k, cfg.LLM.RoleDefaultProfiles, m)
		cfg.LLM.ModelProfiles[k] = m
	}
	if password := os.Getenv("NIUMA_LDAP_BIND_PASSWORD"); password != "" {
		cfg.LDAP.BindPassword = password
	}
	if err := cfg.LDAP.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}
