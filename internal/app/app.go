package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/mr-karan/logchef/internal/ai"
	"github.com/mr-karan/logchef/internal/alerts"
	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/auth"
	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/jobs"
	"github.com/mr-karan/logchef/internal/loki"
	"github.com/mr-karan/logchef/internal/metrics"
	"github.com/mr-karan/logchef/internal/notify"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/provisioning"
	"github.com/mr-karan/logchef/internal/server"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/postgres"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/internal/victorialogs"
	"github.com/mr-karan/logchef/pkg/logger"
	"github.com/mr-karan/logchef/pkg/models"
)

// App represents the core application context, holding dependencies and configuration.
type App struct {
	Config       *config.Config
	SQLite       store.Store
	ClickHouse   *clickhouse.Manager
	VictoriaLogs *victorialogs.Provider
	Loki         *loki.Provider
	Datasources  *datasource.Service
	Logger       *slog.Logger
	server       *server.Server
	WebFS        http.FileSystem
	BuildInfo    string
	Version      string
	Alerts       *alerts.Manager
	Audit        *audit.Recorder
	// Jobs is nil on a replica with jobs.enabled = false.
	Jobs *jobs.Runner

	senders map[models.DestinationType]notify.Sender
}

// Options contains configuration needed when creating a new App instance.
type Options struct {
	ConfigPath string
	WebFS      http.FileSystem // Web filesystem for serving static files.
	BuildInfo  string
	Version    string
}

// New creates and configures a new App instance.
func New(opts Options) (*App, error) {
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}

	app := &App{
		Config:    cfg,
		Logger:    logger.New(cfg.Logging.Level == "debug"),
		WebFS:     opts.WebFS,
		BuildInfo: opts.BuildInfo,
		Version:   opts.Version,
	}

	slog.SetDefault(app.Logger)

	return app, nil
}

// Initialize sets up application components like database connections,
// the OIDC provider, and the HTTP server.
func (a *App) Initialize(ctx context.Context) error {
	var err error

	// Initialize the metadata backend selected by config. SQLite is the default
	// single-binary backend; Postgres is opt-in for multi-replica deployments.
	// The field is named SQLite for historical reasons but holds a store.Store.
	switch a.Config.Database.Driver {
	case "postgres":
		a.SQLite, err = postgres.New(ctx, postgres.Options{
			Config: a.Config.Postgres,
			Logger: a.Logger,
		})
		if err != nil {
			return fmt.Errorf("failed to initialize postgres: %w", err)
		}
	default: // "sqlite" (config validation guarantees one of these two)
		a.SQLite, err = sqlite.New(ctx, sqlite.Options{
			Config: a.Config.SQLite,
			Logger: a.Logger,
		})
		if err != nil {
			return fmt.Errorf("failed to initialize sqlite: %w", err)
		}
	}

	a.Audit = audit.New(audit.Options{
		Store:        a.SQLite,
		Logger:       a.Logger,
		LogEvents:    a.Config.Audit.LogEvents,
		DemoReadOnly: a.Config.Demo.ReadOnly,
	})

	// Initialize admin users based on configuration.
	if err := core.InitAdminUsers(ctx, a.SQLite, a.Audit, a.Logger, a.Config.Auth.AdminEmails); err != nil {
		a.Logger.Error("failed to initialize admin users", "error", err)
		return fmt.Errorf("failed to initialize admin users: %w", err)
	}

	// Seed system settings from config.toml on first boot (if database is empty).
	if err := a.seedSystemSettings(ctx); err != nil {
		// Don't fail initialization - migration defaults will be used.
		a.Logger.Warn("failed to seed system settings from config", "error", err)
	}

	// Load runtime configuration: merge static config.toml with database settings.
	// Database settings override config.toml for non-essential settings.
	a.Config = config.LoadRuntimeConfig(ctx, a.Config, a.SQLite)
	a.Logger.Info("runtime configuration loaded from database and config.toml")

	// Initialize ClickHouse connection manager.
	a.ClickHouse = clickhouse.NewManager(a.Logger)
	a.Datasources = datasource.NewService(a.SQLite, a.Logger)
	a.Datasources.Register(datasource.NewClickHouseProvider(a.ClickHouse, a.Logger))
	a.VictoriaLogs = victorialogs.NewProvider(a.Logger)
	a.Datasources.Register(a.VictoriaLogs)
	a.Loki = loki.NewProvider(a.Logger)
	a.Datasources.Register(a.Loki)

	// OIDC is optional only with local auth and no provider_url (enforced by
	// config validation). Once configured, a failed discovery aborts startup so
	// the supervisor restarts us instead of silently dropping SSO.
	var oidcProvider *auth.OIDCProvider
	if a.Config.OIDC.ProviderURL != "" {
		oidcProvider, err = auth.NewOIDCProvider(ctx, &a.Config.OIDC, a.Logger)
		if err != nil {
			return fmt.Errorf("failed to initialize OIDC provider: %w", err)
		}
	} else {
		a.Logger.Info("OIDC not configured, using local auth only")
	}

	// The OAuth authorization server exists only when enabled; nil otherwise.
	var oauthServer *oauth.Server
	if a.Config.Auth.OAuth.Enabled {
		oauthServer, err = oauth.New(a.Config, a.SQLite, a.Audit, a.Logger)
		if err != nil {
			return fmt.Errorf("failed to initialize OAuth server: %w", err)
		}
		a.Logger.Info("OAuth authorization server enabled", "issuer", oauthServer.Issuer())
	}

	// Bootstrap the local-auth admin when configured (idempotent).
	if err := ensureLocalAdmin(ctx, a.Config, a.SQLite, a.Audit, a.Logger); err != nil {
		return fmt.Errorf("failed to bootstrap local auth admin: %w", err)
	}

	// Fill the derived dashboard list columns that a migration or an older
	// binary left stale. Idempotent, and a failure blocks the start like a
	// failed migration does.
	repaired, err := core.BackfillDashboardSummaries(ctx, a.SQLite, a.Logger)
	if err != nil {
		return fmt.Errorf("failed to backfill dashboard summaries: %w", err)
	}
	if repaired > 0 {
		a.Logger.Info("dashboard summaries backfilled", "rows", repaired)
	}

	// Run declarative provisioning reconciliation if configured.
	if a.Config.Provisioning.Enabled() {
		a.Logger.Info("running provisioning reconciliation",
			"manage_sources", a.Config.Provisioning.ManageSources,
			"manage_teams", a.Config.Provisioning.ManageTeams,
			"prune", a.Config.Provisioning.Prune,
			"dry_run", a.Config.Provisioning.DryRun,
		)
		if err := provisioning.Reconcile(ctx, &a.Config.Provisioning, a.SQLite, a.Datasources, a.Audit, a.Logger, a.Config.Auth.AdminEmails); err != nil {
			return fmt.Errorf("provisioning reconciliation failed: %w", err)
		}
	}

	// Load existing sources from SQLite into their registered datasource providers
	// to establish connections for querying.
	if err := a.Datasources.InitializeAllSources(ctx); err != nil {
		return fmt.Errorf("failed to initialize datasource connections: %w", err)
	}

	a.ClickHouse.StartBackgroundHealthChecks(0, a.reconcileDeletedSources)
	a.VictoriaLogs.StartBackgroundHealthChecks(0)
	a.Loki.StartBackgroundHealthChecks(0)

	a.initAlerts()

	// Initialize HTTP server with alerts manager for manual resolution.
	serverOpts := server.ServerOptions{
		Config:        a.Config,
		SQLite:        a.SQLite,
		ClickHouse:    a.ClickHouse,
		Datasources:   a.Datasources,
		AlertsManager: a.Alerts,
		OIDCProvider:  oidcProvider,
		OAuth:         oauthServer,
		FS:            a.WebFS,
		Logger:        a.Logger,
		BuildInfo:     a.BuildInfo,
		Version:       a.Version,
		Audit:         a.Audit,
	}
	if a.Config.AI.AskChefEnabled() {
		if a.Config.AI.Provider == ai.ProviderBedrock {
			chat, err := ai.NewBedrockChat(ctx, a.Config.AI.Region)
			if err != nil {
				return fmt.Errorf("error initializing Ask Chef: %w", err)
			}
			serverOpts.AskChefChat = chat
		} else {
			chat, err := ai.NewOpenAIChat(a.Config.AI.BaseURL, a.Config.AI.APIKey)
			if err != nil {
				return fmt.Errorf("error initializing Ask Chef: %w", err)
			}
			serverOpts.AskChefChat = chat
		}
		a.Logger.Info("ask chef enabled", "provider", a.Config.AI.Provider, "model", a.Config.AI.AskChefModel)
	}
	a.server = server.New(serverOpts) //nolint:contextcheck // starts an app-lifetime cleanup janitor with its own timeout context; no request ctx to propagate

	return a.startJobs(ctx)
}

// initAlerts builds the notification senders, the job runner when this
// replica runs jobs, and the alerts manager, which kicks the delivery drain
// through that runner.
func (a *App) initAlerts() {
	// The senders read their settings from the database at each send.
	web := notify.NewDynamicWebhookSender(a.SQLite, notify.WebhookSenderOptions{Logger: a.Logger, AllowedHosts: a.Config.Alerts.WebhookAllowlist})
	a.senders = map[models.DestinationType]notify.Sender{
		models.DestinationTypeEmail:        notify.NewEmailSender(a.SQLite),
		models.DestinationTypeWebhook:      web,
		models.DestinationTypeSlack:        notify.NewSlackSender(web, a.Logger),
		models.DestinationTypePagerDuty:    notify.NewPagerDutySender(web, a.Logger),
		models.DestinationTypeAlertmanager: notify.NewAlertmanagerSender(web, a.Logger),
	}
	alertOpts := alerts.Options{
		Config:      a.Config.Alerts,
		DB:          a.SQLite,
		Datasources: a.Datasources,
		Logger:      a.Logger,
		Senders:     a.senders,
	}
	if a.Config.Jobs.Enabled {
		a.Jobs = jobs.New(jobs.Options{Store: a.SQLite, Logger: a.Logger, PollInterval: a.Config.Jobs.PollInterval})
		alertOpts.Jobs = a.Jobs
	}
	a.Alerts = alerts.NewManager(alertOpts)
}

// startJobs starts the job runner. Every replica with jobs enabled claims due
// jobs; a claim makes one replica run each tick. A demo instance sends no
// scheduled reports.
func (a *App) startJobs(ctx context.Context) error {
	if a.Jobs == nil {
		a.Logger.Info("job runner disabled; this replica runs no background jobs")
		return nil
	}
	if a.Config.Alerts.Enabled {
		if err := a.SQLite.WithTx(ctx, func(tx store.StoreOps) error { return jobs.Upsert(ctx, tx, notify.DrainJob()) }); err != nil {
			return fmt.Errorf("failed to store the delivery drain job: %w", err)
		}
		a.Jobs.Register(a.Alerts.EvaluationKind())
		drainer := notify.NewDrainer(notify.DrainerOptions{Store: a.SQLite, Senders: a.senders, Hold: a.Alerts.HoldDelivery,
			Keep: map[string]time.Duration{alerts.ResendProducer: alerts.KeepResends}, Logger: a.Logger})
		metrics.RegisterNotificationDeliveriesPending(drainer.Pending)
		a.Jobs.Register(drainer.Kind())
	}
	if a.Config.Reports.Enabled && !a.Config.Demo.ReadOnly {
		if err := core.SyncReportJobs(ctx, a.SQLite); err != nil {
			return fmt.Errorf("failed to schedule reports: %w", err)
		}
		a.Jobs.Register(a.server.ReportJobKind())
	}
	a.Jobs.Register(core.SchemaAdviceJobKind(a.SQLite, a.Datasources))
	a.Jobs.Start(ctx)
	return nil
}

// Start begins the application's main execution loop (starts the HTTP server).
func (a *App) Start() error {
	if a.server == nil {
		return fmt.Errorf("server not initialized")
	}
	a.Logger.Info("starting server")
	return a.server.Start()
}

func (a *App) reconcileDeletedSources(ctx context.Context) {
	if err := a.Datasources.ReconcileDeletedSources(ctx); err != nil {
		a.Logger.Warn("failed to reconcile deleted sources", "error", err)
	}
}

// Shutdown gracefully stops all application components with timeouts.
//
//nolint:contextcheck // Shutdown receives its own context from caller (e.g., signal handler)
func (a *App) Shutdown(ctx context.Context) error {
	a.Logger.Info("shutting down application")
	if a.VictoriaLogs != nil {
		defer func() {
			if err := a.VictoriaLogs.Close(); err != nil {
				a.Logger.Error("error closing victorialogs provider", "error", err)
			}
		}()
	}
	if a.Loki != nil {
		defer func() {
			if err := a.Loki.Close(); err != nil {
				a.Logger.Error("error closing loki provider", "error", err)
			}
		}()
	}

	// Ensure a shutdown context with timeout exists.
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
	}

	// Create derived contexts with shorter timeouts for each component
	serverCtx, serverCancel := context.WithTimeout(ctx, 5*time.Second)
	defer serverCancel()

	clickhouseCtx, clickhouseCancel := context.WithTimeout(ctx, 8*time.Second)
	defer clickhouseCancel()

	jobsDone := make(chan error, 1)
	if a.Jobs != nil {
		go func() { jobsDone <- a.Jobs.Stop(serverCtx) }()
	} else {
		jobsDone <- nil
	}

	var shutdownErr error
	if a.server != nil {
		if err := a.server.Shutdown(serverCtx); err != nil {
			shutdownErr = fmt.Errorf("error shutting down server: %w", err)
		}
	}
	if err := <-jobsDone; err != nil {
		shutdownErr = errors.Join(shutdownErr, fmt.Errorf("error stopping jobs: %w", err))
	}
	if shutdownErr != nil {
		return shutdownErr
	}

	// Close ClickHouse manager (stops health checks and closes clients).
	if a.ClickHouse != nil {
		a.Logger.Info("shutting down ClickHouse connections")

		clickhouseDone := make(chan error, 1)
		go func() {
			clickhouseDone <- a.ClickHouse.Close()
		}()

		// Wait for ClickHouse shutdown or timeout
		select {
		case err := <-clickhouseDone:
			if err != nil {
				a.Logger.Error("error closing clickhouse manager", "error", err)
			} else {
				a.Logger.Info("ClickHouse connections closed successfully")
			}
		case <-clickhouseCtx.Done():
			a.Logger.Warn("timeout closing ClickHouse connections, continuing")
		}
	}

	// Close database connections.
	if a.SQLite != nil {
		a.Logger.Info("closing SQLite connection")
		// SQLite should close almost instantly, no need for a separate goroutine
		if err := a.SQLite.Close(); err != nil {
			a.Logger.Error("error closing SQLite", "error", err)
		} else {
			a.Logger.Info("SQLite connection closed successfully")
		}
	}

	a.Logger.Info("application shutdown complete")
	return nil
}

// seedSystemSettings populates the system_settings table from config.toml on first boot.
// This allows users to customize default settings via config.toml before first deployment.
// After seeding, database becomes the source of truth and config.toml can be simplified.
func (a *App) seedSystemSettings(ctx context.Context) error {
	// Check if settings already exist
	settings, err := a.SQLite.ListSettings(ctx)
	if err != nil {
		return fmt.Errorf("failed to check existing settings: %w", err)
	}

	// If settings exist, skip seeding (already initialized or migrated)
	if len(settings) > 0 {
		a.Logger.Info("system settings already exist, skipping seeding from config.toml")
		return nil
	}

	a.Logger.Info("seeding system settings from config.toml (first boot)")

	// Seed alerts settings
	alertsSettings := map[string]struct {
		value       string
		valueType   string
		description string
		isSensitive bool
	}{
		"alerts.enabled": {
			value:       fmt.Sprintf("%t", a.Config.Alerts.Enabled),
			valueType:   "boolean",
			description: "Enable or disable alert evaluation",
			isSensitive: false,
		},
		"alerts.default_lookback": {
			value:       a.Config.Alerts.DefaultLookback.String(),
			valueType:   "duration",
			description: "Default lookback window for alert queries",
			isSensitive: false,
		},
		"alerts.history_limit": {
			value:       fmt.Sprintf("%d", a.Config.Alerts.HistoryLimit),
			valueType:   "number",
			description: "Maximum number of alert history entries to keep per alert",
			isSensitive: false,
		},
		"alerts.smtp_host": {
			value:       "",
			valueType:   "string",
			description: "SMTP host for alert emails",
			isSensitive: false,
		},
		"alerts.smtp_port": {
			value:       "587",
			valueType:   "number",
			description: "SMTP port for alert emails",
			isSensitive: false,
		},
		"alerts.smtp_username": {
			value:       "",
			valueType:   "string",
			description: "SMTP username for alert emails",
			isSensitive: false,
		},
		"alerts.smtp_password": {
			value:       "",
			valueType:   "string",
			description: "SMTP password for alert emails",
			isSensitive: true,
		},
		"alerts.smtp_from": {
			value:       "",
			valueType:   "string",
			description: "From address for alert emails",
			isSensitive: false,
		},
		"alerts.smtp_reply_to": {
			value:       "",
			valueType:   "string",
			description: "Reply-to address for alert emails",
			isSensitive: false,
		},
		"alerts.smtp_security": {
			value:       "starttls",
			valueType:   "string",
			description: "SMTP security mode (none, starttls, tls)",
			isSensitive: false,
		},
		"alerts.external_url": {
			value:       "",
			valueType:   "string",
			description: "External URL for backend API access",
			isSensitive: false,
		},
		"alerts.frontend_url": {
			value:       "",
			valueType:   "string",
			description: "Frontend URL for generating alert links in notifications",
			isSensitive: false,
		},
		"alerts.request_timeout": {
			value:       "5s",
			valueType:   "duration",
			description: "Timeout for alert notification requests",
			isSensitive: false,
		},
		"alerts.tls_insecure_skip_verify": {
			value:       "false",
			valueType:   "boolean",
			description: "Skip TLS certificate verification for alert notifications",
			isSensitive: false,
		},
	}

	for key, setting := range alertsSettings {
		if err := a.SQLite.UpsertSetting(ctx, key, setting.value, setting.valueType, "alerts", setting.description, setting.isSensitive); err != nil {
			a.Logger.Warn("failed to seed alert setting", "key", key, "error", err)
		} else {
			a.Logger.Debug("seeded alert setting", "key", key, "value", setting.value)
		}
	}

	// Seed AI settings
	aiSettings := map[string]struct {
		value       string
		valueType   string
		description string
		isSensitive bool
	}{
		"ai.enabled": {
			value:       fmt.Sprintf("%t", a.Config.AI.Enabled),
			valueType:   "boolean",
			description: "Enable or disable AI-assisted SQL generation",
			isSensitive: false,
		},
		"ai.api_key": {
			value:       a.Config.AI.APIKey,
			valueType:   "string",
			description: "OpenAI API key or compatible provider key",
			isSensitive: true,
		},
		"ai.base_url": {
			value:       a.Config.AI.BaseURL,
			valueType:   "string",
			description: "Base URL for OpenAI-compatible API (empty for default OpenAI)",
			isSensitive: false,
		},
		"ai.model": {
			value:       a.Config.AI.Model,
			valueType:   "string",
			description: "AI model to use for SQL generation",
			isSensitive: false,
		},
		"ai.max_tokens": {
			value:       fmt.Sprintf("%d", a.Config.AI.MaxTokens),
			valueType:   "number",
			description: "Maximum tokens to generate in AI responses",
			isSensitive: false,
		},
		"ai.temperature": {
			value:       fmt.Sprintf("%f", a.Config.AI.Temperature),
			valueType:   "number",
			description: "Temperature for generation (0.0-1.0, lower is more deterministic)",
			isSensitive: false,
		},
		"ai.reasoning_effort": {
			value:       a.Config.AI.ReasoningEffort,
			valueType:   "string",
			description: "Reasoning effort for reasoning-capable models: none, low, medium, high, xhigh, max (empty for model default)",
			isSensitive: false,
		},
	}

	for key, setting := range aiSettings {
		if err := a.SQLite.UpsertSetting(ctx, key, setting.value, setting.valueType, "ai", setting.description, setting.isSensitive); err != nil {
			a.Logger.Warn("failed to seed AI setting", "key", key, "error", err)
		} else {
			a.Logger.Debug("seeded AI setting", "key", key)
		}
	}

	// Seed auth session settings
	authSettings := map[string]struct {
		value       string
		valueType   string
		description string
	}{
		"auth.session_duration": {
			value:       a.Config.Auth.SessionDuration.String(),
			valueType:   "duration",
			description: "Duration of user sessions before expiration",
		},
		"auth.max_concurrent_sessions": {
			value:       fmt.Sprintf("%d", a.Config.Auth.MaxConcurrentSessions),
			valueType:   "number",
			description: "Maximum number of concurrent sessions per user",
		},
		"auth.default_token_expiry": {
			value:       a.Config.Auth.DefaultTokenExpiry.String(),
			valueType:   "duration",
			description: "Default expiration for API tokens (90 days)",
		},
		"oauth.writes_enabled": {
			value:       fmt.Sprintf("%t", a.Config.Auth.OAuth.WritesAllowed()),
			valueType:   "boolean",
			description: "Allow OAuth CLI and MCP sign-ins to request and exercise temporary write scopes",
		},
		"oauth.allow_dcr_writes": {
			value:       "false",
			valueType:   "boolean",
			description: "Allow dynamically registered OAuth clients to request and exercise temporary write scopes",
		},
	}

	for key, setting := range authSettings {
		if err := a.SQLite.UpsertSetting(ctx, key, setting.value, setting.valueType, "auth", setting.description, false); err != nil {
			a.Logger.Warn("failed to seed auth setting", "key", key, "error", err)
		} else {
			a.Logger.Debug("seeded auth setting", "key", key, "value", setting.value)
		}
	}

	// Seed server settings
	if err := a.SQLite.UpsertSetting(ctx, "server.frontend_url", a.Config.Server.FrontendURL, "string", "server", "URL of the frontend application for CORS configuration", false); err != nil {
		a.Logger.Warn("failed to seed server.frontend_url", "error", err)
	} else {
		a.Logger.Debug("seeded server.frontend_url", "value", a.Config.Server.FrontendURL)
	}

	// Seed the report external-recipient settings: off, with no domain.
	for _, setting := range []struct{ key, value, valueType, description string }{
		{core.SettingReportsExternalRecipients, "false", "boolean", "Send reports to email addresses that belong to no Logchef user"},
		{core.SettingReportsAllowedEmailDomains, "", "string", "Domains, separated by commas, that external report recipients may use; * allows every domain"},
	} {
		if err := a.SQLite.UpsertSetting(ctx, setting.key, setting.value, setting.valueType, "reports", setting.description, false); err != nil {
			a.Logger.Warn("failed to seed report setting", "key", setting.key, "error", err)
		}
	}

	a.Logger.Info("system settings seeded from config.toml successfully")
	return nil
}

// ensureLocalAdmin creates or updates the bootstrap admin for local
// email+password auth. Idempotent: safe to run on every startup. Creating the
// admin, with its password, and changing its password each store their audit
// event by the system actor in the same transaction; an event that cannot be
// stored rolls the change back and fails startup.
func ensureLocalAdmin(ctx context.Context, cfg *config.Config, db store.Store, rec *audit.Recorder, log *slog.Logger) error {
	local := cfg.Auth.Local
	if !local.Enabled || local.AdminEmail == "" {
		return nil
	}

	user, err := db.GetUserByEmail(ctx, local.AdminEmail)
	if err != nil && !errors.Is(err, models.ErrNotFound) {
		return fmt.Errorf("looking up local admin: %w", err)
	}
	// Only hash when the stored hash doesn't already match the configured
	// password: bcrypt on every boot is wasted work. The hash is made before
	// the transaction, so the write lock is not held across bcrypt.
	if user != nil && auth.VerifyLocalPassword(user.PasswordHash, local.AdminPassword) {
		log.Info("local auth admin ensured", "email", local.AdminEmail)
		return nil
	}
	hash, err := auth.HashLocalPassword(local.AdminPassword)
	if err != nil {
		return fmt.Errorf("hashing local admin password: %w", err)
	}

	actor := audit.Actor{Type: models.AuditActorSystem, Label: "auth.local", AuthMethod: models.AuditAuthStartup}
	var batch *audit.Batch
	err = db.WithTx(ctx, func(tx store.StoreOps) error {
		batch = rec.Batch(tx)
		current, err := tx.GetUserByEmail(ctx, local.AdminEmail)
		if errors.Is(err, models.ErrNotFound) {
			created, err := core.CreateUser(ctx, tx, log, access.SystemPrincipal(), local.AdminEmail, "Local Admin", models.UserRoleAdmin, models.UserStatusActive)
			if err != nil {
				return fmt.Errorf("creating local admin: %w", err)
			}
			if err := tx.SetUserPasswordHash(ctx, created.ID, hash); err != nil {
				return err
			}
			return batch.Add(ctx, audit.Event{
				Action: audit.UserCreate, Outcome: models.AuditOutcomeSuccess, Actor: actor,
				Target: audit.UserTarget(created), After: audit.UserFields(created),
				Detail: audit.NewFields().Set("local_login", true),
			})
		}
		if err != nil {
			return fmt.Errorf("looking up local admin: %w", err)
		}
		// The row may have changed since the read above, which already
		// found the configured password missing. A change since then was
		// another start's, so this one leaves it; bcrypt stays outside the
		// lock.
		locked, err := tx.GetUserForUpdate(ctx, current.ID)
		if err != nil {
			return err
		}
		if user == nil || locked.PasswordHash != user.PasswordHash {
			return nil
		}
		if err := tx.SetUserPasswordHash(ctx, locked.ID, hash); err != nil {
			return err
		}
		return batch.Add(ctx, audit.Event{
			Action: audit.UserPasswordSet, Outcome: models.AuditOutcomeSuccess, Actor: actor,
			Target: audit.UserTarget(locked),
			Detail: audit.NewFields().Set("initial", locked.PasswordHash == ""),
		})
	})
	if err != nil {
		return err
	}
	batch.Publish(ctx)
	log.Info("local auth admin ensured", "email", local.AdminEmail)
	return nil
}
