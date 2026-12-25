package config

import (
	"fmt"
	"log"
	"net"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/toml/v2"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"

	"github.com/mr-karan/logchef/internal/ai"
)

// Config represents the application configuration
type Config struct {
	Server         ServerConfig         `koanf:"server"`
	Database       DatabaseConfig       `koanf:"database"`
	SQLite         SQLiteConfig         `koanf:"sqlite"`
	Postgres       PostgresConfig       `koanf:"postgres"`
	Clickhouse     ClickhouseConfig     `koanf:"clickhouse"`
	OIDC           OIDCConfig           `koanf:"oidc"`
	Auth           AuthConfig           `koanf:"auth"`
	Logging        LoggingConfig        `koanf:"logging"`
	AI             AIConfig             `koanf:"ai"`
	Alerts         AlertsConfig         `koanf:"alerts"`
	Jobs           JobsConfig           `koanf:"jobs"`
	Query          QueryConfig          `koanf:"query"`
	Export         ExportConfig         `koanf:"export"`
	Tail           TailConfig           `koanf:"tail"`
	Shares         SharesConfig         `koanf:"shares"`
	RateLimit      RateLimitConfig      `koanf:"rate_limit"`
	DashboardCache DashboardCacheConfig `koanf:"dashboard_cache"`
	Provisioning   ProvisioningConfig   `koanf:"provisioning"`
	Demo           DemoConfig           `koanf:"demo"`
	Audit          AuditConfig          `koanf:"audit"`
	Reports        ReportsConfig        `koanf:"reports"`
}

// ReportsConfig controls scheduled reports (RFC 0008).
type ReportsConfig struct {
	// Enabled serves the report routes; when false they answer 503.
	Enabled bool `koanf:"enabled"`
	// QueryBudget bounds the queries of one run, from 1 to 30 minutes. The
	// run's handler deadline is this plus 5 minutes.
	QueryBudget time.Duration `koanf:"query_budget"`
	// MaxConcurrentRuns bounds the runs this replica executes at once.
	// Later runs wait inside their own deadline.
	MaxConcurrentRuns int `koanf:"max_concurrent_runs"`
	// MaxAttachmentBytes bounds a CSV attachment before encoding. A larger
	// file ends at the last whole row that fits.
	MaxAttachmentBytes int `koanf:"max_attachment_bytes"`
}

// AuditConfig bounds the audit_events table and controls the audit log line.
// It lives in the config file, not in system_settings, so an admin session
// cannot shorten the retention from the UI.
type AuditConfig struct {
	// RetentionDays deletes events older than this many days; 0 keeps every event.
	RetentionDays int `koanf:"retention_days"`
	// MaxRows deletes the oldest events above this count; 0 removes the bound.
	MaxRows int `koanf:"max_rows"`
	// LogEvents writes each event as one "audit" JSON log line.
	LogEvents bool `koanf:"log_events"`
}

// DemoConfig controls the public-demo safety mode. When ReadOnly is enabled,
// Logchef continues to serve authentication, exploration, and query requests,
// but rejects metadata mutations before they reach a handler. It is disabled
// by default and should only be enabled deliberately by public demo operators.
type DemoConfig struct {
	ReadOnly             bool   `koanf:"read_only"`
	ShowLoginCredentials bool   `koanf:"show_login_credentials"`
	ProvisioningToken    string `koanf:"provisioning_token"`
}

// DashboardCacheConfig controls the per-dashboard server-side result cache, a
// byte-bounded LRU+TTL that collapses N panels x M viewers into one backend
// query per TTL window. Only requests carrying a dashboard cache directive are
// eligible; explorer/ad-hoc queries are never cached. Caching is skipped
// entirely when Enabled is false.
type DashboardCacheConfig struct {
	Enabled bool `koanf:"enabled"`
	// DefaultTTL mirrors the client default; informational + fallback.
	DefaultTTL time.Duration `koanf:"default_ttl"`
	// MaxTTL is the hard clamp applied to any client-requested TTL.
	MaxTTL time.Duration `koanf:"max_ttl"`
	// MaxBytes caps the total encoded bytes held across all entries.
	MaxBytes int64 `koanf:"max_bytes"`
	// MaxEntryBytes caps a single cached response; larger results bypass the cache.
	MaxEntryBytes int `koanf:"max_entry_bytes"`
	// MaxEntries caps the number of cached entries.
	MaxEntries int `koanf:"max_entries"`
	// MaxConcurrentFills bounds concurrent distinct datasource fills globally
	// and is also the per-user admission cap for fills, capping
	// worst-case in-flight buffering at MaxConcurrentFills × MaxEntryBytes so a
	// burst of unique cache-directive queries cannot exhaust memory.
	MaxConcurrentFills int `koanf:"max_concurrent_fills"`
}

// RateLimitConfig controls fixed-window request rate limiting for the
// unauthenticated auth/token endpoints (per client IP, plus an optional global
// cap) and the authenticated query endpoints (per user). Limiting is skipped
// entirely when Enabled is false.
type RateLimitConfig struct {
	Enabled bool `koanf:"enabled"`
	// AuthPerIPPerMinute caps requests per client IP per minute on the
	// unauthenticated auth/token endpoints.
	AuthPerIPPerMinute int `koanf:"auth_per_ip_per_minute"`
	// AuthGlobalPerMinute caps total requests per minute across all clients on
	// the auth/token endpoints. 0 disables the global cap.
	AuthGlobalPerMinute int `koanf:"auth_global_per_minute"`
	// QueryPerUserPerMinute caps query-endpoint requests per authenticated user
	// per minute.
	QueryPerUserPerMinute int `koanf:"query_per_user_per_minute"`
}

// QueryConfig contains settings for query execution
type QueryConfig struct {
	// MaxLimit is a deprecated alias for MaxPreviewLimit.
	MaxLimit int `koanf:"max_limit"`
	// DefaultPreviewLimit is applied when a preview query does not specify LIMIT.
	DefaultPreviewLimit int `koanf:"default_preview_limit"`
	// MaxPreviewLimit caps browser preview query results.
	MaxPreviewLimit int `koanf:"max_preview_limit"`
	// MaxResponseBytes caps approximate preview response payload size.
	MaxResponseBytes int `koanf:"max_response_bytes"`
	// DefaultTimeoutSeconds is the default ClickHouse max_execution_time for preview queries.
	DefaultTimeoutSeconds int `koanf:"default_timeout_seconds"`
	// MaxTimeoutSeconds caps preview query timeout requests.
	MaxTimeoutSeconds int `koanf:"max_timeout_seconds"`
	// MCPCallTimeoutSeconds bounds one whole MCP tool call. fasthttp gives no
	// per-request disconnect signal, so this is what ends abandoned calls and
	// frees their admission slots. The effective value is at most
	// MaxTimeoutSeconds. The HTTP API is not affected.
	MCPCallTimeoutSeconds int `koanf:"mcp_call_timeout_seconds"`
	// MaxConcurrentPerUser limits active queries per user, counted separately
	// for each interactive class (preview, histogram).
	MaxConcurrentPerUser int `koanf:"max_concurrent_per_user"`
	// MaxConcurrentGlobal limits active queries globally, per class.
	MaxConcurrentGlobal int `koanf:"max_concurrent_global"`
	// AggregationMaxMemoryBytes is the ClickHouse max_memory_usage of a
	// LogchefQL aggregation. A lower limit of the source or the ClickHouse
	// user wins.
	AggregationMaxMemoryBytes int64 `koanf:"aggregation_max_memory_bytes"`
}

// ExportConfig contains settings for streaming result exports.
type ExportConfig struct {
	// InstanceID must be unique per live replica and stable across restarts.
	InstanceID            string        `koanf:"instance_id"`
	MaxRows               int           `koanf:"max_rows"`
	DefaultTimeoutSeconds int           `koanf:"default_timeout_seconds"`
	MaxTimeoutSeconds     int           `koanf:"max_timeout_seconds"`
	MaxConcurrentPerUser  int           `koanf:"max_concurrent_per_user"`
	MaxConcurrentGlobal   int           `koanf:"max_concurrent_global"`
	ArtifactTTL           time.Duration `koanf:"artifact_ttl"`
	Formats               []string      `koanf:"formats"`
}

// TailConfig contains settings for live log tailing (SSE streams).
type TailConfig struct {
	// PollInterval is the ClickHouse poll cadence; VictoriaLogs streams natively.
	PollInterval time.Duration `koanf:"poll_interval"`
	// MaxPerUser limits concurrent active tail streams per user.
	MaxPerUser int `koanf:"max_per_user"`
	// MaxGlobal limits concurrent active tail streams globally.
	MaxGlobal int `koanf:"max_global"`
	// SessionTTL is the hard lifetime of a tail stream before it is closed.
	// The practical upper bound is [server] http_server_timeout: fasthttp sets
	// a single write deadline for the entire streamed response when it starts
	// writing, so a Flush blocked on a slow/stalled client can still hold the
	// connection open past SessionTTL — but never past http_server_timeout.
	// Keep SessionTTL comfortably under http_server_timeout so the TTL is the
	// one that normally fires.
	SessionTTL time.Duration `koanf:"session_ttl"`
	// MaxRowsPerSec is the per-stream row-rate ceiling; excess rows are dropped.
	MaxRowsPerSec int `koanf:"max_rows_per_sec"`
	// LookbackMargin is the window behind the cursor that ClickHouse and Loki
	// polls rescan to catch late arrivals. The window starts at or after the
	// tail session start. Unset, zero and negative values use 5s, so the
	// rescan cannot be turned off. VictoriaLogs streams natively and ignores this.
	LookbackMargin time.Duration `koanf:"lookback_margin"`
}

// SharesConfig contains settings for ad hoc query share links.
type SharesConfig struct {
	DefaultTTL        time.Duration `koanf:"default_ttl"`
	MaxQueryTextBytes int           `koanf:"max_query_text_bytes"`
}

// ServerConfig contains HTTP server settings
type ServerConfig struct {
	Port              int           `koanf:"port"`
	Host              string        `koanf:"host"`
	FrontendURL       string        `koanf:"frontend_url"`
	HTTPServerTimeout time.Duration `koanf:"http_server_timeout"`
	// SecureCookie controls the Secure flag on auth cookies.
	// Set to false for local development over HTTP. Defaults to true.
	SecureCookie *bool `koanf:"secure_cookie"`
	// TrustedProxies lists proxy IPs/CIDRs whose ProxyHeader is trusted for
	// client-IP resolution. Empty (default) trusts no proxy, so c.IP() is the
	// direct peer — safe out of the box. Set to your reverse proxy's address(es)
	// to resolve the real client behind it (e.g. for per-IP rate limiting).
	TrustedProxies []string `koanf:"trusted_proxies"`
	// ProxyHeader is the forwarding header read for the client IP when the
	// direct peer is a trusted proxy. Defaults to X-Forwarded-For.
	ProxyHeader string `koanf:"proxy_header"`
	// PublicURL is the canonical external URL of this Logchef instance, with
	// no trailing slash. It is the OAuth issuer and the base of the OAuth
	// resource identifiers. Required when auth.oauth.enabled is true.
	PublicURL string `koanf:"public_url"`
	// BrowserURL is the origin browsers use, when it differs from PublicURL
	// (for example a UI host behind an SSO proxy and an API host without
	// it). OAuth advertises its authorization endpoint and serves consent on
	// this origin; the issuer, token endpoint and resources stay on
	// PublicURL. Optional; defaults to PublicURL.
	BrowserURL string `koanf:"browser_url"`
	// CheckUpdates makes a stable release build ask updates.logchef.app for
	// the latest release about once a day and show newer ones to global
	// admins. Read at startup. Defaults to true.
	CheckUpdates bool `koanf:"check_updates"`
}

// IsSecureCookie returns whether cookies should have the Secure flag set.
func (s *ServerConfig) IsSecureCookie() bool {
	if s.SecureCookie == nil {
		return true
	}
	return *s.SecureCookie
}

// BasePath returns the URL path the web UI is served under: the path of
// FrontendURL with a leading and trailing slash, or "/" when FrontendURL has
// no path. A reverse proxy serving Logchef under this path must strip it
// before forwarding requests.
func (s *ServerConfig) BasePath() string {
	u, err := url.Parse(s.FrontendURL)
	if err != nil {
		// Unreachable: validateConfig and the settings API reject unparseable URLs.
		return "/"
	}
	p := strings.Trim(u.EscapedPath(), "/")
	if p == "" {
		return "/"
	}
	return "/" + p + "/"
}

// CookiePath returns the Path attribute for auth cookies: BasePath without its
// trailing slash, so a Logchef on a shared domain does not send its session
// cookie to other applications on that domain.
func (s *ServerConfig) CookiePath() string {
	if p := s.BasePath(); p != "/" {
		return strings.TrimSuffix(p, "/")
	}
	return "/"
}

// DatabaseConfig selects which metadata backend logchef uses.
type DatabaseConfig struct {
	// Driver is "sqlite" (default, single-binary) or "postgres" (multi-replica).
	Driver string `koanf:"driver"`
}

// SQLiteConfig contains SQLite database settings
type SQLiteConfig struct {
	Path string `koanf:"path"`
}

// PostgresConfig contains settings for the Postgres metadata backend. Only used
// when database.driver = "postgres".
type PostgresConfig struct {
	// DSN is the full connection string, e.g.
	// postgres://user:pass@host:5432/db?sslmode=disable. Required when the
	// postgres driver is selected.
	DSN             string        `koanf:"dsn"`
	MaxOpenConns    int           `koanf:"max_open_conns"`
	MaxIdleConns    int           `koanf:"max_idle_conns"`
	ConnMaxLifetime time.Duration `koanf:"conn_max_lifetime"`
}

// ClickhouseConfig contains Clickhouse database settings
type ClickhouseConfig struct {
	Host     string `koanf:"host"`
	Port     int    `koanf:"port"`
	Database string `koanf:"database"`
	Username string `koanf:"username"`
	Password string `koanf:"password"`
}

// OIDCConfig contains OpenID Connect settings
type OIDCConfig struct {
	// Provider URL for OIDC discovery
	ProviderURL string `koanf:"provider_url"` // Base URL for OIDC provider discovery
	// Different endpoints for OIDC flow
	AuthURL  string `koanf:"auth_url"`  // URL for browser auth redirects
	TokenURL string `koanf:"token_url"` // URL for token exchange (server-to-server)

	ClientID     string   `koanf:"client_id"`
	ClientSecret string   `koanf:"client_secret"`
	RedirectURL  string   `koanf:"redirect_url"`
	Scopes       []string `koanf:"scopes"`

	// SkipEmailVerifiedCheck disables the email_verified claim check during
	// OIDC authentication. Set to true only if your OIDC provider does not
	// include the email_verified claim but the email address is verified by
	// other means (e.g. Cloudflare Access, corporate SSO).
	// Default: false
	SkipEmailVerifiedCheck bool `koanf:"skip_email_verified_check"`

	// AllowedIssuers optionally overrides which token issuers (the `iss` claim)
	// are accepted during ID-token verification. When empty (the default), the
	// verifier accepts only the single issuer advertised by the provider's
	// discovery document (i.e. provider_url) — this is the safe default for
	// single-provider deployments. Set this to an explicit list only for
	// multi-realm / multi-tenant IdPs that share one JWKS across issuers, or
	// when the discovery issuer legitimately differs from the token issuer
	// (e.g. distinct internal vs external URLs).
	AllowedIssuers []string `koanf:"allowed_issuers"`
}

// AuthConfig contains authentication settings
type AuthConfig struct {
	AdminEmails           []string      `koanf:"admin_emails"`
	SessionDuration       time.Duration `koanf:"session_duration"`
	MaxConcurrentSessions int           `koanf:"max_concurrent_sessions"`
	APITokenSecret        string        `koanf:"api_token_secret"`
	DefaultTokenExpiry    time.Duration `koanf:"default_token_expiry"`
	// Local enables email+password authentication alongside (or instead of)
	// OIDC — so Logchef can run without an external identity provider.
	Local LocalAuthConfig `koanf:"local"`
	// AutoProvision enables just-in-time user creation on first OIDC login
	// from an allowed company domain, instead of failing with "user not found".
	AutoProvision AutoProvisionConfig `koanf:"auto_provision"`
	// OAuth turns Logchef into an OAuth authorization server for the CLI and
	// MCP hosts. Disabled by default.
	OAuth OAuthConfig `koanf:"oauth"`
}

// OAuthConfig configures Logchef's own OAuth authorization server. When
// Enabled is false, no OAuth route or metadata exists.
type OAuthConfig struct {
	Enabled bool `koanf:"enabled"`
	// AllowWrites is the static config floor for OAuth step-up write grants.
	// When false, OAuth write grants are disabled regardless of the
	// oauth.writes_enabled system setting. Defaults to true.
	AllowWrites *bool `koanf:"allow_writes"`
	// WriteGrantTTL is how long an approved OAuth write grant stays active
	// before expiring back to read-only. Default 24h, maximum 72h.
	WriteGrantTTL time.Duration `koanf:"write_grant_ttl"`
	// Clients are the pre-registered public web clients (for example an MCP
	// host). The native "logchef-cli" client is built in and is not listed here.
	Clients []OAuthClientConfig `koanf:"clients"`
	// MCPAllowedOrigins are browser origins, besides server.public_url, that
	// may call /mcp (for example a browser-based MCP inspector). A request
	// without an Origin header is always allowed.
	MCPAllowedOrigins []string `koanf:"mcp_allowed_origins"`
}

// WritesAllowed reports whether the static config floor permits OAuth write
// grants. Nil defaults to true so zero-value test configs work as expected.
func (c OAuthConfig) WritesAllowed() bool {
	if c.AllowWrites == nil {
		return true
	}
	return *c.AllowWrites
}

// EffectiveWriteGrantTTL returns the configured write-grant TTL, defaulting
// to 24h and capping at 72h.
func (c OAuthConfig) EffectiveWriteGrantTTL() time.Duration {
	if c.WriteGrantTTL <= 0 {
		return defaultOAuthWriteGrantTTL
	}
	if c.WriteGrantTTL > maxOAuthWriteGrantTTL {
		return maxOAuthWriteGrantTTL
	}
	return c.WriteGrantTTL
}

// OAuthClientConfig is one pre-registered hosted (web) OAuth client. It may
// only obtain tokens for /mcp. Copy each redirect URI exactly from the host's
// management page; matching is exact. Known hosted redirect URIs:
//
//   - Claude.ai and Claude Desktop custom connectors: https://claude.ai/api/mcp/auth_callback
//   - ChatGPT connectors: https://chatgpt.com/connector_platform_oauth_redirect
//   - Cursor web agents: https://www.cursor.com/agents/mcp/oauth/callback
//
// Local MCP hosts (Claude Code, Codex CLI, Cursor desktop) use the built-in
// OAuthMCPClientID instead.
type OAuthClientConfig struct {
	ID           string   `koanf:"id"`
	Name         string   `koanf:"name"`
	RedirectURIs []string `koanf:"redirect_uris"`
}

// Built-in native OAuth clients. Both redirect to a loopback listener. They
// differ only in the resource they may obtain tokens for.
const (
	// OAuthCLIClientID is the Logchef CLI. Its tokens are for /api only.
	OAuthCLIClientID = "logchef-cli"
	// OAuthMCPClientID is for local MCP hosts such as Claude Code, Codex CLI
	// and Cursor desktop. Its tokens are for /mcp only.
	OAuthMCPClientID = "logchef-mcp"
)

// AutoProvisionConfig controls JIT (just-in-time) user provisioning on first
// OIDC login. When Enabled, a user authenticating via OIDC for the first time
// from an allowed domain is created automatically (as a regular, unmanaged
// member) instead of being rejected as "user not found".
type AutoProvisionConfig struct {
	Enabled bool `koanf:"enabled"`
	// AllowedDomains is the list of email domains eligible for auto-provisioning.
	// Matching is an exact, case-insensitive comparison against the domain part
	// of the OIDC email claim — no subdomain/wildcard matching. Required
	// (non-empty) when Enabled is true.
	AllowedDomains []string `koanf:"allowed_domains"`
	// DefaultTeamIDs are the team IDs an auto-provisioned user is added to as
	// role "member". Best-effort: a nonexistent team ID is logged and skipped,
	// it never fails the login.
	DefaultTeamIDs []int `koanf:"default_team_ids"`
}

// LocalAuthConfig configures built-in email+password authentication.
type LocalAuthConfig struct {
	Enabled bool `koanf:"enabled"`
	// AdminEmail/AdminPassword bootstrap a local admin at startup (idempotent).
	// Typically supplied via LOGCHEF_AUTH__LOCAL__ADMIN_PASSWORD rather than
	// checked into a config file.
	AdminEmail    string `koanf:"admin_email"`
	AdminPassword string `koanf:"admin_password"`
}

// LoggingConfig contains logging settings
type LoggingConfig struct {
	// Level sets the minimum log level (debug, info, warn, error)
	Level string `koanf:"level"`
}

// AIConfig contains AI service settings.
type AIConfig struct {
	// Provider selects the AI transport: "openai" (default when empty) or "bedrock".
	Provider string `koanf:"provider"`
	// Region is the AWS region for the bedrock provider (e.g. "us-east-1").
	// Required only when provider = "bedrock".
	Region string `koanf:"region"`
	// OpenAI API key (used by the openai provider).
	APIKey string `koanf:"api_key"`
	// Model to use for AI SQL generation (default: gpt-6-luna for the openai provider)
	Model string `koanf:"model"`
	// MaxTokens is the maximum number of tokens to generate (default: 1024)
	MaxTokens int `koanf:"max_tokens"`
	// Temperature controls randomness in generation (0.0-1.0, default: 0.1)
	Temperature float32 `koanf:"temperature"`
	// ReasoningEffort tunes how much a reasoning-capable model thinks before
	// answering: "none", "low", "medium", "high", "xhigh" or "max". Empty leaves
	// the model default. The bedrock provider sends a set value to any model;
	// only reasoning-capable ones (e.g. openai.gpt-5.6-*) accept it. The openai
	// provider sends it only to reasoning models (gpt-5*, gpt-6*, o1*, o3*, o4*,
	// after any "provider/" prefix) and then omits the temperature unless it is
	// "none". With it empty, the default model on OpenAI's API gets "none".
	ReasoningEffort string `koanf:"reasoning_effort"`
	// Enabled indicates whether AI features are enabled
	Enabled bool `koanf:"enabled"`
	// BaseURL for OpenAI API (default: "", which uses the standard OpenAI API endpoint)
	BaseURL string `koanf:"base_url"`
	// AskChefModel is the model of Ask Chef, the investigation assistant: a
	// Bedrock model id, or a model name of the OpenAI-compatible endpoint.
	// Empty disables Ask Chef.
	AskChefModel string `koanf:"ask_chef_model"`
}

// AskChefEnabled reports whether Ask Chef can run: AI is enabled, an Ask Chef
// model is set, and the provider is Bedrock or an OpenAI-compatible endpoint
// with an API key.
func (c AIConfig) AskChefEnabled() bool {
	if !c.Enabled || c.AskChefModel == "" {
		return false
	}
	switch c.Provider {
	case "bedrock":
		return true
	case "", "openai":
		return c.APIKey != ""
	}
	return false
}

// JobsConfig controls the background job runner. A replica with Enabled
// false serves HTTP and claims no jobs.
type JobsConfig struct {
	Enabled      bool          `koanf:"enabled"`
	PollInterval time.Duration `koanf:"poll_interval"`
}

// AlertsConfig controls evaluation and webhook network access for alert rules.
// Each rule's job carries its own frequency. SMTP and other delivery settings
// are stored in the database and managed via Admin UI.
type AlertsConfig struct {
	Enabled bool `koanf:"enabled"`
	// MaxConcurrentEvaluations bounds the quick rules, and separately the slow
	// ones, that this replica evaluates at once.
	MaxConcurrentEvaluations int              `koanf:"max_concurrent_evaluations"`
	DefaultLookback          time.Duration    `koanf:"default_lookback"`
	HistoryLimit             int              `koanf:"history_limit"`
	WebhookAllowedHosts      []string         `koanf:"webhook_allowed_hosts"`
	WebhookAllowlist         WebhookAllowlist `koanf:"-"`
}

const (
	envPrefix = "LOGCHEF_"

	defaultServerPort         = 8125
	defaultServerHost         = "0.0.0.0"
	defaultHTTPServerTimeout  = 15 * time.Minute
	defaultServerSecureCookie = true
	defaultServerCheckUpdates = true
	defaultDatabaseDriver     = "sqlite"
	defaultSQLitePath         = "local.db"
	defaultLoggingLevel       = "info"

	defaultPostgresMaxOpenConns    = 25
	defaultPostgresMaxIdleConns    = 5
	defaultPostgresConnMaxLifetime = 30 * time.Minute

	defaultAlertsEnabled                  = true
	defaultAlertsMaxConcurrentEvaluations = 4
	defaultAlertsDefaultLookback          = 5 * time.Minute
	defaultAlertsHistoryLimit             = 50

	defaultJobsEnabled      = true
	defaultJobsPollInterval = 2 * time.Second

	defaultAIEnabled     = true
	defaultAIBaseURL     = "https://api.openai.com/v1"
	defaultAIModel       = ai.DefaultOpenAIModel
	defaultAIMaxTokens   = 1024
	defaultAITemperature = 0.1

	defaultAuthSessionDuration       = 8 * time.Hour
	defaultAuthMaxConcurrentSessions = 1
	defaultAuthDefaultTokenExpiry    = 2160 * time.Hour
	defaultOAuthAllowWrites          = true
	defaultOAuthWriteGrantTTL        = 24 * time.Hour
	maxOAuthWriteGrantTTL            = 72 * time.Hour

	defaultQueryDefaultPreviewLimit  = 1000
	defaultQueryMaxPreviewLimit      = 100000
	defaultQueryMaxResponseBytes     = 64 * 1024 * 1024
	defaultQueryDefaultTimeoutSecs   = 30
	defaultQueryMaxTimeoutSecs       = 300
	defaultQueryMCPCallTimeoutSecs   = 60
	defaultQueryMaxConcurrentPerUser = 3
	defaultQueryMaxConcurrentGlobal  = 30
	defaultQueryAggregationMaxMemory = 2 << 30

	defaultExportMaxRows              = 1000000
	defaultExportDefaultTimeoutSecs   = 120
	defaultExportMaxTimeoutSecs       = 600
	defaultExportMaxConcurrentPerUser = 1
	defaultExportMaxConcurrentGlobal  = 5
	defaultExportArtifactTTL          = 24 * time.Hour

	defaultTailPollInterval   = 2 * time.Second
	defaultTailMaxPerUser     = 2
	defaultTailMaxGlobal      = 20
	defaultTailSessionTTL     = 14 * time.Minute
	defaultTailMaxRowsPerSec  = 100
	defaultTailLookbackMargin = 5 * time.Second

	defaultSharesDefaultTTL        = 720 * time.Hour
	defaultSharesMaxQueryTextBytes = 1024 * 1024

	defaultReportsEnabled     = true
	defaultReportsQueryBudget = 5 * time.Minute
	defaultReportsMaxRuns     = 2
	defaultReportsAttachment  = 5 << 20
	minReportsQueryBudget     = time.Minute
	maxReportsQueryBudget     = 30 * time.Minute

	defaultAuditRetentionDays = 30
	defaultAuditMaxRows       = 1_000_000
	defaultAuditLogEvents     = true

	// Opt-in: the per-IP auth limiter needs the real client IP, which requires
	// trusted-proxy / X-Forwarded-For config when running behind a reverse proxy
	// (e.g. Warpgate). Defaulting on there would collapse all traffic to one IP
	// bucket and throttle auth globally. Operators enable it deliberately.
	defaultRateLimitEnabled               = false
	defaultRateLimitAuthPerIPPerMinute    = 20
	defaultRateLimitAuthGlobalPerMinute   = 300
	defaultRateLimitQueryPerUserPerMinute = 120

	defaultDashboardCacheEnabled            = true
	defaultDashboardCacheDefaultTTL         = 10 * time.Minute
	defaultDashboardCacheMaxTTL             = time.Hour
	defaultDashboardCacheMaxBytes           = 64 * 1024 * 1024 // 64 MiB
	defaultDashboardCacheMaxEntryBytes      = 4 * 1024 * 1024  // 4 MiB
	defaultDashboardCacheMaxEntries         = 1024
	defaultDashboardCacheMaxConcurrentFills = 8

	defaultProxyHeader = "X-Forwarded-For"
)

var defaultExportFormats = []string{"csv", "ndjson"}

var defaultOIDCScopes = []string{"openid", "email", "profile"}

// ValidReasoningEfforts are the effort levels accepted for reasoning-capable
// models on OpenAI and Bedrock.
var ValidReasoningEfforts = []string{"none", "low", "medium", "high", "xhigh", "max"}

// Load reads case-insensitive TOML schema keys and LOGCHEF_ environment overrides.
// Missing, unreadable or malformed files and case-colliding schema keys are errors.
// An empty path uses only environment variables, such as LOGCHEF_SERVER__PORT.
func Load(path string) (*Config, error) {
	k := koanf.New(".")

	// An empty path means environment-only configuration.
	if path != "" {
		scratch := koanf.New(".")
		if err := scratch.Load(file.Provider(path), toml.Parser()); err != nil {
			return nil, fmt.Errorf("error loading config file %q: %w", path, err)
		}
		normalized, err := lowercaseKeys(scratch.Raw(), "", reflect.TypeFor[Config]())
		if err != nil {
			return nil, fmt.Errorf("error loading config file %q: %w", path, err)
		}
		if err := k.Load(configMap(normalized), nil); err != nil {
			return nil, fmt.Errorf("error loading config file %q: %w", path, err)
		}
		log.Printf("loaded configuration from file: %s", path)
	} else {
		log.Printf("no config file, using environment variables only")
	}

	// Load environment variables with the prefix LOGCHEF_.
	// Env vars will override values from the config file if they exist.
	if err := k.Load(env.Provider(".", env.Opt{
		Prefix: envPrefix,
		TransformFunc: func(key, value string) (string, any) {
			// LOGCHEF_SERVER__PORT -> server.port
			return strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(key, envPrefix)), "__", "."), value
		},
	}), nil); err != nil {
		// If loading env vars fails, it's a more critical issue for config setup.
		log.Printf("error loading config from environment variables: %v", err)
		return nil, err
	}
	log.Printf("loaded configuration from environment variables with prefix %s", envPrefix)

	cfg := defaultConfig()
	if err := k.Unmarshal("", &cfg); err != nil {
		log.Printf("error unmarshaling config: %v", err)
		return nil, err
	}
	normalize(k, &cfg)

	// Load separate provisioning file if specified.
	if cfg.Provisioning.File != "" {
		if err := loadProvisioningFile(&cfg, path); err != nil {
			return nil, err
		}
	}

	if err := validateConfig(&cfg); err != nil {
		return nil, err
	}

	return &cfg, nil
}

type configMap map[string]any

func (m configMap) Read() (map[string]any, error) {
	return m, nil
}

func (m configMap) ReadBytes() ([]byte, error) {
	return nil, fmt.Errorf("config map does not support reading bytes")
}

func lowercaseKeys(value map[string]any, path string, schema reflect.Type) (map[string]any, error) {
	fields := make(map[string]reflect.Type, schema.NumField())
	for field := range schema.Fields() {
		key, _, _ := strings.Cut(field.Tag.Get("koanf"), ",")
		if key != "" && key != "-" {
			fields[strings.ToLower(key)] = field.Type
		}
	}
	normalized := make(map[string]any, len(value))
	for key, child := range value {
		lower := strings.ToLower(key)
		field, exists := fields[lower]
		if !exists {
			normalized[key] = child
			continue
		}
		childPath := lower
		if path != "" {
			childPath = path + "." + lower
		}
		if _, exists := normalized[lower]; exists {
			return nil, fmt.Errorf("case collision at config key %q", childPath)
		}
		var err error
		normalized[lower], err = lowercaseValue(child, childPath, field)
		if err != nil {
			return nil, err
		}
	}
	return normalized, nil
}

func lowercaseValue(value any, path string, schema reflect.Type) (any, error) {
	for schema.Kind() == reflect.Pointer {
		schema = schema.Elem()
	}
	switch schema.Kind() {
	case reflect.Struct:
		if value, ok := value.(map[string]any); ok {
			return lowercaseKeys(value, path, schema)
		}
	case reflect.Slice:
		if value, ok := value.([]any); ok {
			normalized := make([]any, len(value))
			for i, child := range value {
				var err error
				normalized[i], err = lowercaseValue(child, fmt.Sprintf("%s[%d]", path, i), schema.Elem())
				if err != nil {
					return nil, err
				}
			}
			return normalized, nil
		}
	default:
		return value, nil
	}
	return value, nil
}

// loadProvisioningFile loads cfg.Provisioning.File (resolved relative to the
// main config file's directory) and unmarshals it into cfg.Provisioning.
func loadProvisioningFile(cfg *Config, mainConfigPath string) error {
	provPath := cfg.Provisioning.File
	// Resolve relative paths against the config file directory.
	if !filepath.IsAbs(provPath) {
		provPath = filepath.Join(filepath.Dir(mainConfigPath), provPath)
	}
	pk := koanf.New(".")
	if err := pk.Load(file.Provider(provPath), toml.Parser()); err != nil {
		return fmt.Errorf("error loading provisioning file %q: %w", provPath, err)
	}
	log.Printf("loaded provisioning config from: %s", provPath)
	// Unmarshal from root — the standalone file uses top-level keys
	// (manage_sources, [[sources]], [[teams]]) without a [provisioning] prefix.
	if err := pk.Unmarshal("", &cfg.Provisioning); err != nil {
		return fmt.Errorf("error parsing provisioning file: %w", err)
	}
	// Preserve the file path
	cfg.Provisioning.File = provPath
	return nil
}

// validateConfig checks the required/interdependent configuration fields
// once defaults and provisioning have been applied.
// validateTrustedProxies ensures each server.trusted_proxies entry is a valid IP
// or CIDR and rejects the "trust everyone" wildcards (which would make the
// forwarding header spoofable). Fiber only warns on a bad CIDR, so fail fast.
func validateTrustedProxies(proxies []string) error {
	for _, p := range proxies {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if p == "0.0.0.0/0" || p == "::/0" {
			return fmt.Errorf("server.trusted_proxies must not contain %q — trusting every peer makes the forwarding header spoofable", p)
		}
		if net.ParseIP(p) == nil {
			if _, _, err := net.ParseCIDR(p); err != nil {
				return fmt.Errorf("server.trusted_proxies entry %q is not a valid IP or CIDR", p)
			}
		}
	}
	return nil
}

// validateOAuth checks the OAuth server settings. It runs only when OAuth is
// enabled, so a disabled block never stops startup.
func validateOAuth(cfg *OAuthConfig, publicURL, browserURL string) error {
	if !cfg.Enabled {
		return nil
	}
	if publicURL == "" {
		return fmt.Errorf("server.public_url is required when auth.oauth.enabled is true (either in file or %sSERVER__PUBLIC_URL)", envPrefix)
	}
	if err := validateOAuthOrigin("server.public_url", publicURL); err != nil {
		return err
	}
	if browserURL != "" {
		if err := validateOAuthOrigin("server.browser_url", browserURL); err != nil {
			return err
		}
	}
	if err := validateMCPAllowedOrigins(cfg.MCPAllowedOrigins); err != nil {
		return err
	}
	if cfg.WriteGrantTTL <= 0 || cfg.WriteGrantTTL > maxOAuthWriteGrantTTL {
		return fmt.Errorf("auth.oauth.write_grant_ttl must be greater than 0 and at most %s, got %s", maxOAuthWriteGrantTTL, cfg.WriteGrantTTL)
	}
	return validateOAuthClients(cfg.Clients)
}

func validateOAuthClients(clients []OAuthClientConfig) error {
	seen := make(map[string]struct{}, len(clients))
	for i, client := range clients {
		if client.ID == "" {
			return fmt.Errorf("auth.oauth.clients[%d].id is required", i)
		}
		if client.ID == OAuthCLIClientID || client.ID == OAuthMCPClientID {
			return fmt.Errorf("auth.oauth.clients[%d].id %q is reserved for a built-in client", i, client.ID)
		}
		if _, dup := seen[client.ID]; dup {
			return fmt.Errorf("auth.oauth.clients[%d].id %q is not unique", i, client.ID)
		}
		seen[client.ID] = struct{}{}
		if client.Name == "" {
			return fmt.Errorf("auth.oauth.clients[%d].name is required", i)
		}
		if len(client.RedirectURIs) == 0 {
			return fmt.Errorf("auth.oauth.clients[%d].redirect_uris must not be empty", i)
		}
		for _, raw := range client.RedirectURIs {
			u, err := url.Parse(raw)
			if err != nil || u.Scheme != "https" || u.Host == "" || u.Fragment != "" || strings.Contains(raw, "#") {
				return fmt.Errorf("auth.oauth.clients[%d].redirect_uris entry %q must be an absolute https URL without a fragment", i, raw)
			}
		}
	}
	return nil
}

// validateMCPAllowedOrigins requires each entry to be an exact browser origin.
func validateMCPAllowedOrigins(origins []string) error {
	for i, origin := range origins {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Scheme+"://"+u.Host != origin {
			return fmt.Errorf("auth.oauth.mcp_allowed_origins[%d] %q must be an origin: scheme://host[:port] with no path", i, origin)
		}
	}
	return nil
}

// validateOAuthOrigin requires an origin: scheme, host and optional port, with
// no path, trailing slash, query or fragment. It must be https, except on a
// loopback host for local development. key names the setting in errors.
func validateOAuthOrigin(key, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#") || strings.HasSuffix(raw, "/") {
		return fmt.Errorf("%s %q must be an absolute URL with no trailing slash, query or fragment", key, raw)
	}
	// RFC 8414 path-inserted discovery is not implemented, so an issuer with a
	// path would advertise metadata that clients cannot find.
	if u.Path != "" || u.RawPath != "" || u.Opaque != "" || u.User != nil {
		return fmt.Errorf("%s %q must be an origin only (scheme, host and optional port); a base path is not supported with OAuth", key, raw)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && isLoopbackHost(u.Hostname()):
	default:
		return fmt.Errorf("%s %q must use https (http is allowed only for localhost, 127.0.0.1 and ::1)", key, raw)
	}
	// Browsers send Origin in canonical form: lowercase scheme and host, no
	// default port. The origin is compared as a string, so require that form.
	if canonical := canonicalOrigin(u); raw != canonical {
		return fmt.Errorf("%s %q is not in canonical form; use %q (lowercase scheme and host, no default port)", key, raw, canonical)
	}
	return nil
}

// canonicalOrigin serializes an origin the way browsers send it in Origin.
func canonicalOrigin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host
}

// isLoopbackHost reports whether host is localhost or a loopback IP.
func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validateConfig(cfg *Config) error { //nolint:gocyclo // config validation is a flat sequence of independent required-field checks
	allowlist, err := ParseWebhookAllowlist(cfg.Alerts.WebhookAllowedHosts)
	if err != nil {
		return err
	}
	cfg.Alerts.WebhookAllowlist = allowlist
	// Validate the metadata backend selection.
	switch cfg.Database.Driver {
	case "sqlite":
		// SQLite path defaults are always applied; nothing further required.
	case "postgres":
		if cfg.Postgres.DSN == "" {
			return fmt.Errorf("postgres.dsn is required when database.driver is \"postgres\" (set it in file or %sPOSTGRES__DSN)", envPrefix)
		}
	default:
		return fmt.Errorf("database.driver must be \"sqlite\" or \"postgres\", got %q", cfg.Database.Driver)
	}

	if err := validateTrustedProxies(cfg.Server.TrustedProxies); err != nil {
		return err
	}

	if _, err := url.Parse(cfg.Server.FrontendURL); err != nil {
		return fmt.Errorf("server.frontend_url is not a valid URL: %w", err)
	}

	// Validate required configurations
	if len(cfg.Auth.AdminEmails) == 0 {
		return fmt.Errorf("admin_emails is required in auth configuration (either in file or %sAUTH__ADMIN_EMAILS)", envPrefix)
	}

	// Validate API token secret
	if cfg.Auth.APITokenSecret == "" {
		return fmt.Errorf("api_token_secret is required in auth configuration (either in file or %sAUTH__API_TOKEN_SECRET)", envPrefix)
	}
	if len(cfg.Auth.APITokenSecret) < 32 {
		return fmt.Errorf("api_token_secret must be at least 32 characters long for security")
	}

	if err := validateOAuth(&cfg.Auth.OAuth, cfg.Server.PublicURL, cfg.Server.BrowserURL); err != nil {
		return err
	}

	if cfg.Reports.QueryBudget < minReportsQueryBudget || cfg.Reports.QueryBudget > maxReportsQueryBudget {
		return fmt.Errorf("reports.query_budget must be from %s to %s, got %s", minReportsQueryBudget, maxReportsQueryBudget, cfg.Reports.QueryBudget)
	}

	if cfg.Demo.ShowLoginCredentials && !cfg.Demo.ReadOnly {
		return fmt.Errorf("demo.show_login_credentials requires demo.read_only=true")
	}
	if cfg.Demo.ShowLoginCredentials && !cfg.Auth.Local.Enabled {
		return fmt.Errorf("demo.show_login_credentials requires auth.local.enabled=true")
	}
	if cfg.Demo.ShowLoginCredentials && (cfg.Auth.Local.AdminEmail == "" || cfg.Auth.Local.AdminPassword == "") {
		return fmt.Errorf("demo.show_login_credentials requires non-empty auth.local.admin_email and auth.local.admin_password")
	}

	// Validate local auth configuration
	if cfg.Auth.Local.Enabled && cfg.Auth.Local.AdminEmail != "" && len(cfg.Auth.Local.AdminPassword) < 10 {
		return fmt.Errorf("auth.local.admin_password must be at least 10 characters (set it via %sAUTH__LOCAL__ADMIN_PASSWORD)", envPrefix)
	}

	// Validate auto-provisioning configuration: an allowed domain list is
	// required when enabled, otherwise every OIDC domain would be eligible.
	if cfg.Auth.AutoProvision.Enabled && len(cfg.Auth.AutoProvision.AllowedDomains) == 0 {
		return fmt.Errorf("auth.auto_provision.allowed_domains must be non-empty when auth.auto_provision.enabled is true (either in file or %sAUTH__AUTO_PROVISION__ALLOWED_DOMAINS)", envPrefix)
	}

	// Validate AI configuration: the bedrock provider needs an AWS region and an
	// explicit model id. The default model (gpt-6-luna) is only valid for OpenAI;
	// Bedrock model ids look like "anthropic.claude-3-5-sonnet-20241022-v2:0", so
	// fail fast rather than sending an invalid id on the first Converse call.
	if cfg.AI.Enabled && cfg.AI.Provider == "bedrock" {
		if cfg.AI.Region == "" {
			return fmt.Errorf("ai.region is required when ai.provider is \"bedrock\" (either in file or %sAI__REGION)", envPrefix)
		}
		if cfg.AI.Model == "" {
			return fmt.Errorf("ai.model is required when ai.provider is \"bedrock\" (a Bedrock model id, e.g. \"anthropic.claude-3-5-sonnet-20241022-v2:0\")")
		}
	}

	// A misspelled reasoning effort is only rejected by the API at request time,
	// which would surface as a broken AI assistant long after startup.
	if cfg.AI.Enabled && cfg.AI.ReasoningEffort != "" && !slices.Contains(ValidReasoningEfforts, cfg.AI.ReasoningEffort) {
		return fmt.Errorf("ai.reasoning_effort must be one of %v, got %q", ValidReasoningEfforts, cfg.AI.ReasoningEffort)
	}

	// Validate OIDC configuration. When local auth is enabled, OIDC becomes
	// optional: skip these checks entirely if no provider_url is set, so
	// Logchef can run without an external identity provider.
	if cfg.Auth.Local.Enabled && cfg.OIDC.ProviderURL == "" {
		return nil
	}
	if cfg.OIDC.ProviderURL == "" {
		return fmt.Errorf("provider_url is required in OIDC configuration (either in file or %sOIDC__PROVIDER_URL; alternatively enable [auth.local] to run without OIDC)", envPrefix)
	}
	if cfg.OIDC.AuthURL == "" {
		return fmt.Errorf("auth_url is required in OIDC configuration (either in file or %sOIDC__AUTH_URL)", envPrefix)
	}
	if cfg.OIDC.TokenURL == "" {
		return fmt.Errorf("token_url is required in OIDC configuration (either in file or %sOIDC__TOKEN_URL)", envPrefix)
	}
	if cfg.OIDC.ClientID == "" {
		return fmt.Errorf("client_id is required in OIDC configuration (either in file or %sOIDC__CLIENT_ID)", envPrefix)
	}
	if cfg.OIDC.RedirectURL == "" {
		return fmt.Errorf("redirect_url is required in OIDC configuration (either in file or %sOIDC__REDIRECT_URL)", envPrefix)
	}

	return nil
}

// defaultConfig returns the configuration every key falls back to. Load
// unmarshals the file and environment over it, so an explicit zero in a file
// overrides a default and an absent key keeps it. Unmarshaling replaces a
// slice, so an explicit empty list clears its default.
func defaultConfig() Config {
	secureCookie := defaultServerSecureCookie
	oauthAllowWrites := defaultOAuthAllowWrites
	return Config{
		Server: ServerConfig{
			Port:              defaultServerPort,
			Host:              defaultServerHost,
			HTTPServerTimeout: defaultHTTPServerTimeout,
			SecureCookie:      &secureCookie,
			ProxyHeader:       defaultProxyHeader,
			CheckUpdates:      defaultServerCheckUpdates,
		},
		OIDC:     OIDCConfig{Scopes: slices.Clone(defaultOIDCScopes)},
		Database: DatabaseConfig{Driver: defaultDatabaseDriver},
		SQLite:   SQLiteConfig{Path: defaultSQLitePath},
		Postgres: PostgresConfig{
			MaxOpenConns:    defaultPostgresMaxOpenConns,
			MaxIdleConns:    defaultPostgresMaxIdleConns,
			ConnMaxLifetime: defaultPostgresConnMaxLifetime,
		},
		Logging: LoggingConfig{Level: defaultLoggingLevel},
		Alerts: AlertsConfig{
			Enabled:                  defaultAlertsEnabled,
			MaxConcurrentEvaluations: defaultAlertsMaxConcurrentEvaluations,
			DefaultLookback:          defaultAlertsDefaultLookback,
			HistoryLimit:             defaultAlertsHistoryLimit,
		},
		Jobs: JobsConfig{
			Enabled:      defaultJobsEnabled,
			PollInterval: defaultJobsPollInterval,
		},
		AI: AIConfig{
			Enabled:     defaultAIEnabled,
			BaseURL:     defaultAIBaseURL,
			MaxTokens:   defaultAIMaxTokens,
			Temperature: defaultAITemperature,
		},
		Auth: AuthConfig{
			SessionDuration:       defaultAuthSessionDuration,
			MaxConcurrentSessions: defaultAuthMaxConcurrentSessions,
			DefaultTokenExpiry:    defaultAuthDefaultTokenExpiry,
			OAuth: OAuthConfig{
				AllowWrites:   &oauthAllowWrites,
				WriteGrantTTL: defaultOAuthWriteGrantTTL,
			},
		},
		Query: QueryConfig{
			DefaultPreviewLimit:       defaultQueryDefaultPreviewLimit,
			MaxPreviewLimit:           defaultQueryMaxPreviewLimit,
			MaxResponseBytes:          defaultQueryMaxResponseBytes,
			DefaultTimeoutSeconds:     defaultQueryDefaultTimeoutSecs,
			MaxTimeoutSeconds:         defaultQueryMaxTimeoutSecs,
			MCPCallTimeoutSeconds:     defaultQueryMCPCallTimeoutSecs,
			MaxConcurrentPerUser:      defaultQueryMaxConcurrentPerUser,
			MaxConcurrentGlobal:       defaultQueryMaxConcurrentGlobal,
			AggregationMaxMemoryBytes: defaultQueryAggregationMaxMemory,
		},
		Export: ExportConfig{
			MaxRows:               defaultExportMaxRows,
			DefaultTimeoutSeconds: defaultExportDefaultTimeoutSecs,
			MaxTimeoutSeconds:     defaultExportMaxTimeoutSecs,
			MaxConcurrentPerUser:  defaultExportMaxConcurrentPerUser,
			MaxConcurrentGlobal:   defaultExportMaxConcurrentGlobal,
			ArtifactTTL:           defaultExportArtifactTTL,
		},
		Tail: TailConfig{
			PollInterval:   defaultTailPollInterval,
			MaxPerUser:     defaultTailMaxPerUser,
			MaxGlobal:      defaultTailMaxGlobal,
			SessionTTL:     defaultTailSessionTTL,
			MaxRowsPerSec:  defaultTailMaxRowsPerSec,
			LookbackMargin: defaultTailLookbackMargin,
		},
		Shares: SharesConfig{
			DefaultTTL:        defaultSharesDefaultTTL,
			MaxQueryTextBytes: defaultSharesMaxQueryTextBytes,
		},
		Reports: ReportsConfig{
			Enabled:            defaultReportsEnabled,
			QueryBudget:        defaultReportsQueryBudget,
			MaxConcurrentRuns:  defaultReportsMaxRuns,
			MaxAttachmentBytes: defaultReportsAttachment,
		},
		Audit: AuditConfig{
			RetentionDays: defaultAuditRetentionDays,
			MaxRows:       defaultAuditMaxRows,
			LogEvents:     defaultAuditLogEvents,
		},
		RateLimit: RateLimitConfig{
			Enabled:               defaultRateLimitEnabled,
			AuthPerIPPerMinute:    defaultRateLimitAuthPerIPPerMinute,
			AuthGlobalPerMinute:   defaultRateLimitAuthGlobalPerMinute,
			QueryPerUserPerMinute: defaultRateLimitQueryPerUserPerMinute,
		},
		DashboardCache: DashboardCacheConfig{
			Enabled:            defaultDashboardCacheEnabled,
			DefaultTTL:         defaultDashboardCacheDefaultTTL,
			MaxTTL:             defaultDashboardCacheMaxTTL,
			MaxBytes:           defaultDashboardCacheMaxBytes,
			MaxEntryBytes:      defaultDashboardCacheMaxEntryBytes,
			MaxEntries:         defaultDashboardCacheMaxEntries,
			MaxConcurrentFills: defaultDashboardCacheMaxConcurrentFills,
		},
	}
}

// normalize resolves what defaultConfig cannot express: defaults that depend
// on other keys, values where zero or less is invalid and falls back to the
// default, and cross-field limits. It uses k only where an explicit value
// differs from an absent one.
func normalize(k *koanf.Koanf, cfg *Config) { //nolint:gocyclo // flat per-key table
	cfg.Database.Driver = strings.ToLower(strings.TrimSpace(cfg.Database.Driver))

	// Default the model only for the OpenAI provider — the OpenAI model is not
	// a valid Bedrock model id, so leaving it empty lets validateConfig fail fast
	// and require an explicit Bedrock model id.
	if !k.Exists("ai.model") && cfg.AI.Provider != "bedrock" {
		cfg.AI.Model = defaultAIModel
	}

	// query.max_limit is the deprecated alias of query.max_preview_limit.
	if !k.Exists("query.max_preview_limit") && cfg.Query.MaxLimit > 0 {
		cfg.Query.MaxPreviewLimit = cfg.Query.MaxLimit
	}
	if cfg.Query.MaxLimit == 0 {
		cfg.Query.MaxLimit = cfg.Query.MaxPreviewLimit
	}
	if cfg.Query.DefaultPreviewLimit <= 0 {
		cfg.Query.DefaultPreviewLimit = defaultQueryDefaultPreviewLimit
	}
	if cfg.Query.MaxPreviewLimit <= 0 {
		cfg.Query.MaxPreviewLimit = defaultQueryMaxPreviewLimit
	}
	if cfg.Query.DefaultPreviewLimit > cfg.Query.MaxPreviewLimit {
		cfg.Query.DefaultPreviewLimit = cfg.Query.MaxPreviewLimit
	}
	if cfg.Query.MaxTimeoutSeconds <= 0 {
		cfg.Query.MaxTimeoutSeconds = defaultQueryMaxTimeoutSecs
	}
	if cfg.Query.DefaultTimeoutSeconds <= 0 {
		cfg.Query.DefaultTimeoutSeconds = defaultQueryDefaultTimeoutSecs
	}
	if cfg.Query.DefaultTimeoutSeconds > cfg.Query.MaxTimeoutSeconds {
		cfg.Query.DefaultTimeoutSeconds = cfg.Query.MaxTimeoutSeconds
	}
	if cfg.Query.MCPCallTimeoutSeconds <= 0 {
		cfg.Query.MCPCallTimeoutSeconds = defaultQueryMCPCallTimeoutSecs
	}
	if cfg.Query.MCPCallTimeoutSeconds > cfg.Query.MaxTimeoutSeconds {
		cfg.Query.MCPCallTimeoutSeconds = cfg.Query.MaxTimeoutSeconds
	}
	if cfg.Query.AggregationMaxMemoryBytes <= 0 {
		cfg.Query.AggregationMaxMemoryBytes = defaultQueryAggregationMaxMemory
	}

	if cfg.Export.MaxRows <= 0 {
		cfg.Export.MaxRows = defaultExportMaxRows
	}
	if cfg.Export.MaxTimeoutSeconds <= 0 {
		cfg.Export.MaxTimeoutSeconds = defaultExportMaxTimeoutSecs
	}
	if cfg.Export.DefaultTimeoutSeconds <= 0 {
		cfg.Export.DefaultTimeoutSeconds = defaultExportDefaultTimeoutSecs
	}
	if cfg.Export.DefaultTimeoutSeconds > cfg.Export.MaxTimeoutSeconds {
		cfg.Export.DefaultTimeoutSeconds = cfg.Export.MaxTimeoutSeconds
	}
	if cfg.Export.ArtifactTTL <= 0 {
		cfg.Export.ArtifactTTL = defaultExportArtifactTTL
	}
	if len(cfg.Export.Formats) == 0 {
		cfg.Export.Formats = append([]string(nil), defaultExportFormats...)
	}

	if cfg.Jobs.PollInterval <= 0 {
		cfg.Jobs.PollInterval = defaultJobsPollInterval
	}
	if cfg.Alerts.MaxConcurrentEvaluations <= 0 {
		cfg.Alerts.MaxConcurrentEvaluations = defaultAlertsMaxConcurrentEvaluations
	}

	if cfg.Tail.PollInterval <= 0 {
		cfg.Tail.PollInterval = defaultTailPollInterval
	}
	if cfg.Tail.MaxPerUser <= 0 {
		cfg.Tail.MaxPerUser = defaultTailMaxPerUser
	}
	if cfg.Tail.MaxGlobal <= 0 {
		cfg.Tail.MaxGlobal = defaultTailMaxGlobal
	}
	if cfg.Tail.SessionTTL <= 0 {
		cfg.Tail.SessionTTL = defaultTailSessionTTL
	}
	if cfg.Tail.MaxRowsPerSec <= 0 {
		cfg.Tail.MaxRowsPerSec = defaultTailMaxRowsPerSec
	}
	// The polling providers apply the default to an explicit zero margin.
	if cfg.Tail.LookbackMargin < 0 {
		cfg.Tail.LookbackMargin = defaultTailLookbackMargin
	}

	if cfg.Shares.DefaultTTL <= 0 {
		cfg.Shares.DefaultTTL = defaultSharesDefaultTTL
	}
	if cfg.Shares.MaxQueryTextBytes <= 0 {
		cfg.Shares.MaxQueryTextBytes = defaultSharesMaxQueryTextBytes
	}

	if cfg.Reports.MaxConcurrentRuns <= 0 {
		cfg.Reports.MaxConcurrentRuns = defaultReportsMaxRuns
	}
	if cfg.Reports.MaxAttachmentBytes <= 0 {
		cfg.Reports.MaxAttachmentBytes = defaultReportsAttachment
	}

	// Zero disables an audit bound; only a negative value is invalid.
	if cfg.Audit.RetentionDays < 0 {
		cfg.Audit.RetentionDays = defaultAuditRetentionDays
	}
	if cfg.Audit.MaxRows < 0 {
		cfg.Audit.MaxRows = defaultAuditMaxRows
	}

	if strings.TrimSpace(cfg.Server.ProxyHeader) == "" {
		cfg.Server.ProxyHeader = defaultProxyHeader
	}

	if cfg.RateLimit.AuthPerIPPerMinute <= 0 {
		cfg.RateLimit.AuthPerIPPerMinute = defaultRateLimitAuthPerIPPerMinute
	}
	// AuthGlobalPerMinute == 0 intentionally disables the global cap; only a
	// negative value is invalid and falls back to the default.
	if cfg.RateLimit.AuthGlobalPerMinute < 0 {
		cfg.RateLimit.AuthGlobalPerMinute = defaultRateLimitAuthGlobalPerMinute
	}
	if cfg.RateLimit.QueryPerUserPerMinute <= 0 {
		cfg.RateLimit.QueryPerUserPerMinute = defaultRateLimitQueryPerUserPerMinute
	}

	if cfg.DashboardCache.DefaultTTL <= 0 {
		cfg.DashboardCache.DefaultTTL = defaultDashboardCacheDefaultTTL
	}
	if cfg.DashboardCache.MaxTTL <= 0 {
		cfg.DashboardCache.MaxTTL = defaultDashboardCacheMaxTTL
	}
	if cfg.DashboardCache.MaxBytes <= 0 {
		cfg.DashboardCache.MaxBytes = defaultDashboardCacheMaxBytes
	}
	if cfg.DashboardCache.MaxEntryBytes <= 0 {
		cfg.DashboardCache.MaxEntryBytes = defaultDashboardCacheMaxEntryBytes
	}
	if cfg.DashboardCache.MaxEntries <= 0 {
		cfg.DashboardCache.MaxEntries = defaultDashboardCacheMaxEntries
	}
	if cfg.DashboardCache.MaxConcurrentFills <= 0 {
		cfg.DashboardCache.MaxConcurrentFills = defaultDashboardCacheMaxConcurrentFills
	}
}
