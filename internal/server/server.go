package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mr-karan/logchef/internal/alerts"
	"github.com/mr-karan/logchef/internal/askchef"
	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/auth"
	dashcache "github.com/mr-karan/logchef/internal/cache"
	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/metrics"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/updatecheck"
	"github.com/mr-karan/logchef/pkg/models"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	"github.com/gofiber/fiber/v3/middleware/compress"
	"github.com/gofiber/fiber/v3/middleware/etag"
	fiberrecover "github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/gofiber/fiber/v3/middleware/static"
	"github.com/google/uuid"
)

// ServerOptions holds the dependencies required to create a new Server instance.
// This structure reflects the refactored approach using direct dependencies instead of services.
type ServerOptions struct {
	Config        *config.Config
	SQLite        store.Store
	ClickHouse    *clickhouse.Manager
	Datasources   *datasource.Service
	AlertsManager *alerts.Manager    // Alerts manager for manual resolution and notifications.
	OIDCProvider  *auth.OIDCProvider // OIDC provider for authentication flows.
	OAuth         *oauth.Server      // OAuth authorization server; nil when auth.oauth is disabled.
	FS            http.FileSystem    // Filesystem for serving static assets (frontend).
	Logger        *slog.Logger
	BuildInfo     string
	Version       string

	// AskChefChat is the model of Ask Chef; nil disables Ask Chef.
	AskChefChat askchef.ChatModel

	// Audit records the event of every route named after an audit action.
	Audit *audit.Recorder
}

// Server represents the core HTTP server, encapsulating the Fiber app instance
// and necessary dependencies like database connections and configuration.
type Server struct {
	app               *fiber.App
	config            *config.Config
	store             store.Store
	clickhouse        *clickhouse.Manager
	datasources       *datasource.Service
	alertsManager     *alerts.Manager    // Alerts manager for manual resolution and notifications.
	oidcProvider      *auth.OIDCProvider // Handles OIDC authentication logic.
	oauth             *oauth.Server      // nil when auth.oauth is disabled
	authenticateOAuth func(ctx context.Context, bearer string) (*oauth.AccessToken, error)
	fs                http.FileSystem
	indexHTML         []byte // index.html with <base href> set; nil when the UI is not embedded
	log               *slog.Logger
	buildInfo         string
	version           string
	dashCache         *dashcache.Cache // per-dashboard TTL result cache
	askChef           *askchef.Agent   // nil when Ask Chef is disabled
	askChefTurns      askChefTurns
	audit             *audit.Recorder
	reports           *core.ReportRunner
	updates           *updatecheck.Checker // nil when release checks are off

	localLoginLimiter *auth.LoginRateLimiter
	// passwordChangeLimiter bounds self-service password changes per client
	// IP and per account, as localLoginLimiter bounds sign-ins.
	passwordChangeLimiter *auth.LoginRateLimiter
	// signInFailureAudit bounds the failed sign-in events that reach the
	// audit table, the only events an unauthenticated caller can cause.
	signInFailureAudit *auth.WindowLimiter

	listener            net.Listener
	baseCtx             context.Context //nolint:containedctx // Server owns the cancellation and waits for its workers.
	backgroundMu        sync.Mutex
	shutdownOnce        sync.Once
	shutdownErr         error
	backgroundDone      chan struct{}
	exportOwner         models.ExportJobOwner
	queryRecords        chan queryRecord
	queryRecordsDropped atomic.Uint64
	historyDrainCtx     context.Context //nolint:containedctx // Published before the stop channel closes.
	shapes              shapeRecorder
	tokenQueue          chan int
	tokenLastQueued     map[int]time.Time
	tokenDropped        atomic.Uint64
	stop                chan struct{} // closed by Shutdown to stop background maintenance loops

	// activeQueryRuns counts unfinished query runs. Once Shutdown has
	// stopped the HTTP server, so no handler starts another run,
	// queryRunsDone closes when the count reaches zero. The writer accepts
	// records until then, and sets queryRecordsClosed when it stops. All
	// are guarded by backgroundMu.
	activeQueryRuns    int
	httpStopped        bool
	queryRunsDone      chan struct{}
	queryRecordsClosed bool

	// cancelRequests cancels the base context every request runs on (see
	// requestContext).
	cancelRequests context.CancelFunc
	wg             sync.WaitGroup
}

// New creates, configures, and returns a new Server instance.
// It initializes the Fiber application, sets up middleware, injects dependencies,
// and registers all application routes.
func New(opts ServerOptions) *Server {
	if opts.Audit == nil {
		panic("server: ServerOptions.Audit is required")
	}
	log := opts.Logger.With("component", "server")

	// Initialize Fiber app with custom error handler.
	app := fiber.New(fiber.Config{
		AppName: "Logchef API v1",
		// Explorer links carry SQL/LogchefQL in the query string; browsers also
		// send that URL as Referer on API calls. The default 4 KiB buffer rejects
		// these before routing with 431. Keep a finite budget for the request
		// line, cookies and reverse-proxy headers together.
		ReadBufferSize: 64 * 1024,
		ReadTimeout:    opts.Config.Server.HTTPServerTimeout,
		WriteTimeout:   opts.Config.Server.HTTPServerTimeout,
		IdleTimeout:    30 * time.Second, // Free idle keep-alive connection buffers quickly
		// Request bodies here are queries and small JSON payloads, never bulk
		// data, so a few MB is generous. This is a coarse transport-level
		// backstop; the LogchefQL parser additionally enforces its own
		// (much smaller) query length/nesting limits regardless of this cap.
		BodyLimit: 4 * 1024 * 1024, // 4MB
		// Client-IP resolution behind a reverse proxy. With an empty
		// trusted_proxies list Fiber returns the direct peer IP; it reads
		// ProxyHeader only when the direct peer is a configured trusted proxy,
		// so an untrusted caller can't spoof it. EnableIPValidation makes c.IP()
		// skip invalid header entries, reading the chain right to left.
		TrustProxy:         true,
		TrustProxyConfig:   fiber.TrustProxyConfig{Proxies: opts.Config.Server.TrustedProxies},
		ProxyHeader:        opts.Config.Server.ProxyHeader,
		EnableIPValidation: true,
		ErrorHandler: func(c fiber.Ctx, err error) error {
			// Server errors can contain driver details or recovered panic text.
			code, message := fiber.StatusInternalServerError, "Internal server error"
			if e, ok := errors.AsType[*fiber.Error](err); ok {
				code = e.Code
				if code < fiber.StatusInternalServerError {
					message = e.Message
				}
			}
			log.Error("request error", "route", redactedRequestPath(c), "method", c.Method(), "error", err.Error())
			return SendError(c, code, message)
		},
	})

	baseCtx, cancelRequests := context.WithCancel(context.Background())

	// Add essential middleware.
	app.Use(requestContext(baseCtx))
	app.Use(recoverMiddleware(log))
	app.Use(compress.New(compress.Config{
		// SSE streams (live tail) must not be buffered/compressed: the compressor
		// holds the whole body, which never completes for an open stream.
		Next: func(c fiber.Ctx) bool {
			return strings.HasSuffix(c.Path(), "/logs/tail") || strings.HasSuffix(c.Path(), askChefTurnsPath)
		},
		Level: compress.LevelBestSpeed, // Prioritize speed over maximum compression
	})) // Compress responses

	// Add metrics middleware
	app.Use(metrics.Middleware())

	// Add request logging middleware
	app.Use(requestLogger(log))

	// Create the Server instance, injecting dependencies.
	s := &Server{
		audit:         opts.Audit,
		app:           app,
		config:        opts.Config,
		store:         opts.SQLite,
		clickhouse:    opts.ClickHouse,
		datasources:   opts.Datasources,
		alertsManager: opts.AlertsManager,
		oidcProvider:  opts.OIDCProvider,
		oauth:         opts.OAuth,
		fs:            opts.FS,
		log:           opts.Logger,
		buildInfo:     opts.BuildInfo,
		version:       opts.Version,
		dashCache: dashcache.New(dashcache.Config{
			Enabled:            opts.Config.DashboardCache.Enabled,
			DefaultTTL:         opts.Config.DashboardCache.DefaultTTL,
			MaxTTL:             opts.Config.DashboardCache.MaxTTL,
			MaxBytes:           opts.Config.DashboardCache.MaxBytes,
			MaxEntryBytes:      opts.Config.DashboardCache.MaxEntryBytes,
			MaxEntries:         opts.Config.DashboardCache.MaxEntries,
			MaxConcurrentFills: opts.Config.DashboardCache.MaxConcurrentFills,
		}),
		exportOwner:     models.ExportJobOwner{InstanceID: opts.Config.Export.InstanceID, ProcessID: uuid.NewString()},
		baseCtx:         baseCtx,
		backgroundDone:  make(chan struct{}),
		queryRecords:    make(chan queryRecord, 128),
		tokenQueue:      make(chan int, 128),
		tokenLastQueued: make(map[int]time.Time),
		stop:            make(chan struct{}),
		cancelRequests:  cancelRequests,
		queryRunsDone:   make(chan struct{}),
	}

	s.signInFailureAudit = auth.NewGlobalWindowLimiter(time.Minute, failedSignInEventsPerMinute)
	if opts.Config.Auth.Local.Enabled {
		s.localLoginLimiter = auth.NewLoginRateLimiter(time.Minute, 10, 5)
		s.passwordChangeLimiter = auth.NewLoginRateLimiter(time.Minute, 10, 5)
	}

	indexHTML, err := loadIndexHTML(opts.FS, opts.Config.Server.BasePath(), opts.Version)
	if err != nil {
		log.Warn("web UI unavailable", "error", err)
	}
	s.indexHTML = indexHTML

	// After recoverMiddleware, so a panicking handler unwinds through it
	// first and still records its failure.
	app.Use(s.auditMiddleware)
	s.askChef = s.newAskChef(opts.AskChefChat)
	s.updates = newUpdateChecker(opts.Config, opts.Version, opts.Logger)
	s.reports = s.newReportRunner(opts)

	s.reapInterruptedExportJobs(s.exportOwner)
	s.setupRoutes()
	s.startQueryHistoryWorker()
	s.startTokenLastUsedWorker()
	s.startBackgroundCleanup()

	return s
}

// requestContext makes c.Context() the server base context, which
// Shutdown cancels. Handlers pass c.Context(), never c.RequestCtx(), to code
// that takes a context.Context: the fasthttp RequestCtx is recycled after the
// handler returns, and its Done channel is a server field that fasthttp's
// Serve and Shutdown write without synchronization against readers such as
// database driver goroutines.
func requestContext(baseCtx context.Context) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.SetContext(baseCtx)
		return c.Next()
	}
}

// httpHandlerWithRequestContext adapts h like adaptor.HTTPHandler, but runs
// it on c.Context() instead of the fasthttp RequestCtx (see requestContext).
func httpHandlerWithRequestContext(h http.Handler) fiber.Handler {
	return adaptor.HTTPHandlerWithContext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, ok := adaptor.LocalContextFromHTTPRequest(r)
		if !ok {
			http.Error(w, "missing request context", http.StatusInternalServerError)
			return
		}
		h.ServeHTTP(w, r.WithContext(ctx)) //nolint:contextcheck // deliberately c.Context(), not the fasthttp RequestCtx the adaptor put on r
	}))
}

func recoverMiddleware(log *slog.Logger) fiber.Handler {
	return fiberrecover.New(fiberrecover.Config{
		EnableStackTrace: true,
		StackTraceHandler: func(c fiber.Ctx, panicValue any) {
			log.Error("panic recovered",
				"route", redactedRequestPath(c),
				"method", c.Method(),
				"panic", panicValue,
				"stack", string(debug.Stack()),
			)
		},
	})
}

// setupRoutes configures all API endpoints, applying necessary middleware.
func (s *Server) setupRoutes() {
	// Metrics endpoint
	s.app.Get("/metrics", metrics.MetricsHandler())

	api := newOAuthActionRouter(s.app.Group("/api/v1"), s.requireAuth, s.requireOAuthAction)

	// Build rate-limit middleware once so limiter state persists across
	// requests. When disabled, registerLimited adds no middleware.
	var authLimiter, queryLimiter fiber.Handler
	if s.config.RateLimit.Enabled {
		authLimiter = authRateLimitMiddleware(s.config.RateLimit.AuthPerIPPerMinute, s.config.RateLimit.AuthGlobalPerMinute)
		queryLimiter = queryRateLimitMiddleware(s.config.RateLimit.QueryPerUserPerMinute)
	}
	// registerLimited prepends the limiter to a route's handler chain when
	// limiting is enabled. The query limiter runs after the group-level
	// requireAuth, so the user context is populated when it computes its
	// per-user key. Fiber v3 takes the first handler as its own argument.
	registerLimited := func(router fiber.Router, method, path string, limiter fiber.Handler, handlers ...fiber.Handler) fiber.Router {
		chain := make([]any, 0, len(handlers)+1)
		if limiter != nil {
			chain = append(chain, limiter)
		}
		for _, handler := range handlers {
			chain = append(chain, handler)
		}
		return router.Add([]string{method}, path, chain[0], chain[1:]...)
	}

	// --- Public Routes ---
	api.Get("/health", s.handleHealth)
	api.Get("/meta", s.handleGetMeta)
	api.Use(s.enforceDemoReadOnly)

	// --- Authentication Routes ---
	// The unauthenticated auth/token endpoints are rate-limited per client IP
	// (plus an optional global cap) to blunt credential-stuffing / brute force.
	registerLimited(api, fiber.MethodGet, "/auth/login", authLimiter, s.handleLogin)
	registerLimited(api, fiber.MethodPost, "/auth/local/login", authLimiter, s.handleLocalLogin).Name(string(audit.SessionLogin))
	registerLimited(api, fiber.MethodGet, "/auth/callback", authLimiter, s.handleCallback).Name(string(audit.SessionLogin))
	api.Post("/auth/logout", s.handleLogout).Name(string(audit.SessionLogout))

	// --- Current User ("Me") Routes ---
	api.Get("/me", s.requireAuth, s.requireTokenScope(models.TokenScopeProfileRead), s.handleGetCurrentUser)
	api.Get("/me/teams", s.requireAuth, s.requireTokenScope(models.TokenScopeTeamsRead), s.handleListCurrentUserTeams)
	api.Get("/me/preferences", s.requireAuth, s.requireTokenScope(models.TokenScopeProfileRead), s.handleGetUserPreferences)
	api.Put("/me/preferences", s.requireAuth, s.requireTokenScope(models.TokenScopeProfileWrite), s.handleUpdateUserPreferences)
	// Browser session only: the change keeps the calling session and ends the rest.
	api.Put("/me/password", s.requireSessionForPage(uiPagePassword), s.requireBrowserOrigin, s.handleChangeOwnPassword).Name(string(audit.UserPasswordChange))
	api.Get("/me/query-history", s.requireAuth, s.requireTokenScope(models.TokenScopeLogsRead), s.handleListQueryHistory)

	// Share links for ad hoc queries. Share payload access is still scoped by
	// team membership and source linkage in the handler.
	api.Get("/query-shares/:token", s.requireAuth, s.requireTokenScope(models.TokenScopeQuerySharesRead), s.handleGetQueryShare)
	api.Delete("/query-shares/:token", s.requireAuth, s.requireTokenScope(models.TokenScopeQuerySharesWrite), s.handleDeleteQueryShare).Name(string(audit.QueryShareDelete))

	// API Token Management for current user. Listing stays API-token readable;
	// creating and revoking tokens are human-only (RFC 0012 S5).
	api.Get("/me/tokens", s.requireAuth, s.requireTokenScope(models.TokenScopeTokensRead), s.handleListAPITokens)
	api.Post("/me/tokens", s.requireSessionForPage(uiPageProfile), s.requireBrowserOrigin, s.idempotency, s.handleCreateAPIToken).Name(string(audit.APITokenCreate))
	api.Delete("/me/tokens/:tokenID", s.requireSessionForPage(uiPageProfile), s.requireBrowserOrigin, s.handleDeleteAPIToken).Name(string(audit.APITokenDelete))

	// --- User Listing (for team admins to add members) ---
	// This endpoint is accessible to team admins (users who are admin of at least one team)
	// or global admins, to allow them to select users when adding members to their teams.
	api.Get("/users", s.requireAuth, s.requireTokenScope(models.TokenScopeUsersRead), s.requireAnyTeamAdmin, s.handleListUsers)

	// --- Admin Routes ---
	// Global administration endpoints. Reads and Tier B operator writes use
	// registerAdmin (API token or browser session + global admin). Tier C
	// human-only mutations use registerAdminSession (browser session + global
	// admin + Origin check) without requireAuth so bearer tokens receive 401
	// session_required before any token lookup.
	registerAdmin := func(method, path string, handlers ...fiber.Handler) fiber.Router {
		chain := make([]any, 0, len(handlers)+2)
		chain = append(chain, s.requireAuth, s.requireAdmin)
		for _, handler := range handlers {
			chain = append(chain, handler)
		}
		return api.Add([]string{method}, "/admin"+path, chain[0], chain[1:]...)
	}
	registerAdminSession := func(method, path, uiPage string, handlers ...fiber.Handler) fiber.Router {
		chain := make([]any, 0, len(handlers)+3)
		chain = append(chain, s.requireSessionForPage(uiPage), s.requireAdmin, s.requireBrowserOrigin)
		for _, handler := range handlers {
			chain = append(chain, handler)
		}
		return api.Add([]string{method}, "/admin"+path, chain[0], chain[1:]...)
	}

	// User Management
	registerAdmin(fiber.MethodGet, "/users", s.requireTokenScope(models.TokenScopeUsersRead), s.handleListUsers)
	registerAdminSession(fiber.MethodPost, "/users", uiPageUsers, s.idempotency, s.handleCreateUser).Name(string(audit.UserCreate))
	registerAdmin(fiber.MethodGet, "/users/:userID", s.requireTokenScope(models.TokenScopeUsersRead), s.handleGetUser)
	registerAdminSession(fiber.MethodPut, "/users/:userID", uiPageUsers, s.handleUpdateUser).Name(string(audit.UserUpdate))
	registerAdminSession(fiber.MethodDelete, "/users/:userID", uiPageUsers, s.handleDeleteUser).Name(string(audit.UserDelete))
	registerAdminSession(fiber.MethodPost, "/users/:userID/password", uiPageUsers, s.handleSetUserPassword).Name(string(audit.UserPasswordSet))
	registerAdmin(fiber.MethodGet, "/service-accounts", s.requireTokenScope(models.TokenScopeUsersRead), s.handleListServiceAccounts)
	registerAdminSession(fiber.MethodPost, "/service-accounts", uiPageServiceTokens, s.idempotency, s.handleCreateServiceAccount).Name(string(audit.ServiceAccountCreate))
	registerAdminSession(fiber.MethodDelete, "/service-accounts/:userID", uiPageServiceTokens, s.handleDeleteServiceAccount).Name(string(audit.ServiceAccountDelete))
	registerAdmin(fiber.MethodGet, "/service-accounts/:userID/tokens", s.requireTokenScope(models.TokenScopeTokensRead), s.handleListServiceAccountTokens)
	registerAdminSession(fiber.MethodPost, "/service-accounts/:userID/tokens", uiPageServiceTokens, s.idempotency, s.handleCreateServiceAccountToken).Name(string(audit.APITokenCreate))
	registerAdminSession(fiber.MethodDelete, "/service-accounts/:userID/tokens/:tokenID", uiPageServiceTokens, s.handleDeleteServiceAccountToken).Name(string(audit.APITokenDelete))
	registerAdmin(fiber.MethodGet, "/service-accounts/:userID/teams", s.requireTokenScope(models.TokenScopeTeamsRead), s.handleListServiceAccountTeams)
	registerAdminSession(fiber.MethodPost, "/service-accounts/:userID/teams", uiPageServiceTokens, s.idempotency, s.handleAddServiceAccountToTeam).Name(string(audit.TeamMemberAdd))
	registerAdminSession(fiber.MethodDelete, "/service-accounts/:userID/teams/:teamID", uiPageServiceTokens, s.handleRemoveServiceAccountFromTeam).Name(string(audit.TeamMemberRemove))

	// Saved Queries (admin browse): every saved query across all sources, each
	// marked runnable for the caller. The user-facing /saved-queries stays
	// source-access-gated and is untouched.
	registerAdmin(fiber.MethodGet, "/saved-queries", s.requireTokenScope(models.TokenScopeSavedQueriesRead), s.handleAdminListSavedQueries)

	// Pins in shared collections, with the editors a conversion would delegate
	// to. Right after the link-kind migration it lists the links that lost
	// delegation.
	registerAdmin(fiber.MethodGet, "/collection-links/report", s.requireTokenScope(models.TokenScopeCollectionsRead), s.handleCollectionLinkReport)

	// Global Team Management
	registerAdmin(fiber.MethodGet, "/teams", s.requireTokenScope(models.TokenScopeTeamsRead), s.handleListTeams)
	registerAdmin(fiber.MethodGet, "/team-memberships", s.requireTokenScope(models.TokenScopeTeamsRead), s.handleListAllTeamMemberships)
	registerAdmin(fiber.MethodPost, "/teams", s.requireTokenScope(models.TokenScopeTeamsWrite), s.idempotency, s.handleCreateTeam).Name(string(audit.TeamCreate))
	registerAdmin(fiber.MethodDelete, "/teams/:teamID", s.requireTokenScope(models.TokenScopeTeamsWrite), s.requireTeamNotManaged, s.handleDeleteTeam).Name(string(audit.TeamDelete))

	// Global Source Management
	registerAdmin(fiber.MethodGet, "/sources", s.requireTokenScope(models.TokenScopeSourcesRead), s.handleListSources) // Admin endpoint for listing all sources
	registerAdmin(fiber.MethodPost, "/sources", s.requireTokenScope(models.TokenScopeSourcesWrite), s.idempotency, s.handleCreateSource).Name(string(audit.SourceCreate))
	registerAdmin(fiber.MethodPost, "/sources/validate", s.requireTokenScope(models.TokenScopeSourcesWrite), s.handleValidateSourceConnection)
	registerAdmin(fiber.MethodPut, "/sources/:sourceID", s.requireTokenScope(models.TokenScopeSourcesWrite), s.requireSourceNotManaged, s.handleUpdateSource).Name(string(audit.SourceUpdate))
	registerAdmin(fiber.MethodDelete, "/sources/:sourceID", s.requireTokenScope(models.TokenScopeSourcesWrite), s.requireSourceNotManaged, s.handleDeleteSource).Name(string(audit.SourceDelete))
	registerAdmin(fiber.MethodGet, "/sources/:sourceID/stats", s.requireTokenScope(models.TokenScopeSourcesRead), s.handleGetSourceStats)
	registerAdmin(fiber.MethodGet, "/sources/:sourceID/activity", s.requireTokenScope(models.TokenScopeSourcesRead), s.handleGetSourceActivity) // Admin-only recent activity
	// Schema advisor (RFC 0010). Refresh reads ClickHouse under sources:read,
	// as the stats route does.
	registerAdmin(fiber.MethodGet, "/sources/:sourceID/advisor", s.requireTokenScope(models.TokenScopeSourcesRead), s.handleGetSchemaAdvice)
	registerAdmin(fiber.MethodPost, "/sources/:sourceID/advisor/refresh", s.requireTokenScope(models.TokenScopeSourcesRead), s.handleRefreshSchemaAdvice)
	registerAdmin(fiber.MethodPut, "/sources/:sourceID/advisor/schedule", s.requireTokenScope(models.TokenScopeSourcesWrite), s.handleSetSchemaAdviceSchedule).Name(string(audit.SchemaAdvisorScheduleUpdate))
	registerAdmin(fiber.MethodPut, "/sources/:sourceID/advisor/findings/:findingID/dismissal", s.requireTokenScope(models.TokenScopeSourcesWrite), s.handleDismissSchemaFinding).Name(string(audit.SchemaAdvisorDismissalCreate))
	registerAdmin(fiber.MethodDelete, "/sources/:sourceID/advisor/findings/:findingID/dismissal", s.requireTokenScope(models.TokenScopeSourcesWrite), s.handleRestoreSchemaFinding).Name(string(audit.SchemaAdvisorDismissalDelete))

	// Query Activity: usage analytics over the query_stats_daily and
	// query_shape_stats_daily rollups.
	registerAdmin(fiber.MethodGet, "/query-stats", s.requireTokenScope(models.TokenScopeLogsRead), s.handleAdminQueryStats)

	// Audit log (RFC 0009). The export records audit_event.export.
	registerAdmin(fiber.MethodGet, "/audit-events", s.requireTokenScope(models.TokenScopeAuditRead), s.handleListAuditEvents)
	registerAdmin(fiber.MethodGet, "/audit-events/export", s.requireTokenScope(models.TokenScopeAuditRead), s.handleExportAuditEvents).Name(string(audit.AuditEventExport))

	// Provisioning Export
	registerAdmin(fiber.MethodGet, "/provisioning/export", s.requireTokenScope(models.TokenScopeSettingsRead), s.handleExportProvisioning)

	// System Settings Management. Reads stay API-token readable; mutations and
	// test-email are human-only (RFC 0012 S5).
	registerAdmin(fiber.MethodGet, "/settings", s.requireTokenScope(models.TokenScopeSettingsRead), s.handleListSettings)
	registerAdmin(fiber.MethodGet, "/settings/category/:category", s.requireTokenScope(models.TokenScopeSettingsRead), s.handleListSettingsByCategory)
	registerAdmin(fiber.MethodGet, "/settings/:key", s.requireTokenScope(models.TokenScopeSettingsRead), s.handleGetSetting)
	registerAdminSession(fiber.MethodPut, "/settings/:key", uiPageSettings, s.handleUpdateSetting).Name(string(audit.SettingUpdate))
	registerAdminSession(fiber.MethodDelete, "/settings/:key", uiPageSettings, s.handleDeleteSetting).Name(string(audit.SettingDelete))
	registerAdminSession(fiber.MethodPost, "/settings/test-email", uiPageSettings, s.requireAlertsEnabled, s.idempotency, s.handleTestEmail).Name(string(audit.SettingTest))

	// Release check: the cached result only, for the Admin overview notice.
	registerAdmin(fiber.MethodGet, "/update-status", s.requireSession, s.handleGetUpdateStatus)

	// --- Team Routes (Access controlled by team membership) ---
	// Regular users can view teams they belong to, team admins can manage membership and linked sources

	// Team details and members (requires team membership)
	api.Get("/teams/:teamID", s.requireAuth, s.requireTokenScope(models.TokenScopeTeamsRead), s.requireTeamMember, s.handleGetTeam)

	// Team member management (requires team admin or global admin)
	teamMembers := api.Group("/teams/:teamID/members", s.requireAuth, s.requireTeamMember)
	teamMembers.Get("/", s.requireTokenScope(models.TokenScopeTeamsRead), s.handleListTeamMembers) // Any team member can view
	// Team admins can add/remove members even on managed teams (day-to-day operations)
	teamMembers.Post("/", s.requireTokenScope(models.TokenScopeTeamsWrite), s.requireTeamAdminOrGlobalAdmin, s.idempotency, s.handleAddTeamMember).Name(string(audit.TeamMemberAdd))
	teamMembers.Put("/:userID", s.requireTokenScope(models.TokenScopeTeamsWrite), s.requireTeamAdminOrGlobalAdmin, s.handleUpdateTeamMember).Name(string(audit.TeamMemberUpdate))
	teamMembers.Delete("/:userID", s.requireTokenScope(models.TokenScopeTeamsWrite), s.requireTeamAdminOrGlobalAdmin, s.handleRemoveTeamMember).Name(string(audit.TeamMemberRemove))

	// Team settings — managed guard only on structural changes (rename/description)
	api.Put("/teams/:teamID", s.requireAuth, s.requireTokenScope(models.TokenScopeTeamsWrite), s.requireTeamNotManaged, s.requireTeamAdminOrGlobalAdmin, s.handleUpdateTeam).Name(string(audit.TeamUpdate))

	// Collections (cross-team curation lists). Each user gets an auto-created
	// personal collection on first GET /api/v1/collections. Other collections
	// are invite-only (owner/editor/member) and can also be shared with whole
	// teams; a team share grants its current members the member role only.
	collections := api.Group("/collections", s.requireAuth)
	collections.Get("/", s.requireTokenScope(models.TokenScopeCollectionsRead), s.handleListCollections)
	collections.Get("/:collectionID", s.requireTokenScope(models.TokenScopeCollectionsRead), s.handleGetCollection)
	collections.Get("/:collectionID/members", s.requireTokenScope(models.TokenScopeCollectionsRead), s.handleListCollectionMembers)
	collections.Get("/:collectionID/teams", s.requireTokenScope(models.TokenScopeCollectionsRead), s.handleListCollectionTeams)
	collections.Get("/:collectionID/items", s.requireTokenScope(models.TokenScopeCollectionsRead), s.handleListCollectionItems)
	// Ownership-based: any authenticated user can create a collection; all
	// per-collection mutations are gated on the caller's collection role inside
	// core/collections.go (owner manages members/items + delete; editor curates).
	// Collection membership never grants source access — that stays the hard gate.
	collections.Post("/", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.idempotency, s.handleCreateCollection).Name(string(audit.CollectionCreate))
	collections.Put("/:collectionID", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.handleUpdateCollection).Name(string(audit.CollectionUpdate))
	collections.Delete("/:collectionID", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.handleDeleteCollection).Name(string(audit.CollectionDelete))
	collections.Post("/:collectionID/members", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.idempotency, s.handleAddCollectionMember).Name(string(audit.CollectionMemberAdd))
	collections.Put("/:collectionID/members/:userID", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.handleUpdateCollectionMember).Name(string(audit.CollectionMemberUpdate))
	collections.Delete("/:collectionID/members/:userID", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.handleRemoveCollectionMember).Name(string(audit.CollectionMemberRemove))
	collections.Post("/:collectionID/teams", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.idempotency, s.handleAddCollectionTeam).Name(string(audit.CollectionTeamAdd))
	collections.Delete("/:collectionID/teams/:teamID", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.handleRemoveCollectionTeam).Name(string(audit.CollectionTeamRemove))
	collections.Post("/:collectionID/items", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.idempotency, s.handleAddCollectionItem).Name(string(audit.CollectionItemAdd))
	collections.Put("/:collectionID/items/:queryID", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.handleUpdateCollectionItem).Name(string(audit.CollectionItemUpdate))
	collections.Delete("/:collectionID/items/:queryID", s.requireTokenScope(models.TokenScopeCollectionsWrite), s.handleRemoveCollectionItem).Name(string(audit.CollectionItemRemove))

	// Saved Queries (cross-team, source-scoped). Visibility: any user with source
	// access via any team. Edit/delete: creator + global admin (legacy queries
	// without created_by are global-admin-only).
	savedQueries := api.Group("/saved-queries", s.requireAuth)
	savedQueries.Get("/", s.requireTokenScope(models.TokenScopeSavedQueriesRead), s.handleListSavedQueries)
	savedQueries.Post("/", s.requireTokenScope(models.TokenScopeSavedQueriesWrite), s.idempotency, s.handleCreateSavedQuery).Name(string(audit.SavedQueryCreate))
	savedQueries.Get("/:queryID", s.requireTokenScope(models.TokenScopeSavedQueriesRead), s.handleGetSavedQuery)
	savedQueries.Put("/:queryID", s.requireTokenScope(models.TokenScopeSavedQueriesWrite), s.handleUpdateSavedQuery).Name(string(audit.SavedQueryUpdate))
	savedQueries.Delete("/:queryID", s.requireTokenScope(models.TokenScopeSavedQueriesWrite), s.handleDeleteSavedQuery).Name(string(audit.SavedQueryDelete))
	savedQueries.Get("/:queryID/resolve", s.requireTokenScope(models.TokenScopeSavedQueriesRead), s.handleResolveSavedQuery)

	// Team Source Management (linking/unlinking)
	teamSources := api.Group("/teams/:teamID/sources", s.requireAuth, s.requireTeamMember)
	teamSources.Get("/", s.requireTokenScope(models.TokenScopeSourcesRead), s.handleListTeamSources)

	// Only team admins can link/unlink sources
	teamSources.Post("/", s.requireTokenScope(models.TokenScopeTeamsWrite), s.requireTeamAdminOrGlobalAdmin, s.idempotency, s.handleLinkSourceToTeam).Name(string(audit.TeamSourceLink))
	teamSources.Delete("/:sourceID", s.requireTokenScope(models.TokenScopeTeamsWrite), s.requireTeamAdminOrGlobalAdmin, s.handleUnlinkSourceFromTeam).Name(string(audit.TeamSourceUnlink))

	// --- Team Source Operations (requires team membership) ---
	// These endpoints allow team members to interact with a specific source linked to their team
	// No handlers here: teamSources already runs its own for every path below it.
	teamSourceOps := teamSources.Group("/:sourceID")
	// Get detailed source info including connection status and schema
	teamSourceOps.Get("/", s.requireTeamHasSource(models.TokenScopeSourcesRead), s.handleGetTeamSource)
	teamSourceOps.Get("/stats", s.requireTeamHasSource(models.TokenScopeSourcesRead), s.handleGetSourceStats)
	teamSourceOps.Get("/activity", s.requireTeamHasSource(models.TokenScopeSourcesRead), s.handleGetTeamSourceActivity)

	// Query and explore logs. The heavy query/exploration endpoints are
	// rate-limited per authenticated user (queryLimiter runs after the group's
	// requireAuth, so the user context is available).
	registerLimited(teamSourceOps, fiber.MethodPost, "/logs/query", queryLimiter, s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleQueryLogs)
	registerLimited(teamSourceOps, fiber.MethodPost, "/logs/windowed", queryLimiter, s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleWindowedQuery)
	registerLimited(teamSourceOps, fiber.MethodGet, "/logs/stream-fields", queryLimiter, s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleStreamFields)
	teamSourceOps.Get("/logs/tail", s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleTailLogs)
	teamSourceOps.Post("/logs/export", s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleExportLogs).Name(string(audit.LogExportCreate))
	teamSourceOps.Post("/logs/query/:queryID/cancel", s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleCancelQuery)
	teamSourceOps.Post("/exports", s.requireTeamHasSource(models.TokenScopeLogsRead), s.idempotency, s.handleCreateExportJob).Name(string(audit.LogExportCreate))
	teamSourceOps.Get("/exports/:exportID", s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleGetExportJob)
	teamSourceOps.Get("/exports/:exportID/download", s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleDownloadExportJob).Name(string(audit.LogExportDownload))
	teamSourceOps.Get("/schema", s.requireTeamHasSource(models.TokenScopeSourcesRead), s.handleGetSourceSchema)
	registerLimited(teamSourceOps, fiber.MethodPost, "/logs/histogram", queryLimiter, s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleGetHistogram)
	teamSourceOps.Post("/logs/context", s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleGetLogContext)
	teamSourceOps.Post("/generate-sql", s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleGenerateAISQL)
	teamSourceOps.Post("/query-shares", s.requireTeamHasSource(models.TokenScopeQuerySharesWrite), s.idempotency, s.handleCreateQueryShare).Name(string(audit.QueryShareCreate))

	// Saved Explorer views (RFC 0007). Core decides the scope rules.
	teamSourceOps.Get("/views", s.requireTeamHasSource(models.TokenScopeSavedViewsRead), s.handleListSavedViews)
	teamSourceOps.Post("/views", s.requireTeamHasSource(models.TokenScopeSavedViewsWrite), s.idempotency, s.handleCreateSavedView).Name(string(audit.SavedViewCreate))
	teamSourceOps.Get("/views/:viewID", s.requireTeamHasSource(models.TokenScopeSavedViewsRead), s.handleGetSavedView)
	teamSourceOps.Put("/views/:viewID", s.requireTeamHasSource(models.TokenScopeSavedViewsWrite), s.handleUpdateSavedView).Name(string(audit.SavedViewUpdate))
	teamSourceOps.Delete("/views/:viewID", s.requireTeamHasSource(models.TokenScopeSavedViewsWrite), s.handleDeleteSavedView).Name(string(audit.SavedViewDelete))
	teamSourceOps.Put("/views/:viewID/default", s.requireTeamHasSource(models.TokenScopeSavedViewsWrite), s.handleSetSavedViewDefault).Name(string(audit.SavedViewSetDefault))
	teamSourceOps.Delete("/views/:viewID/default", s.requireTeamHasSource(models.TokenScopeSavedViewsWrite), s.handleClearSavedViewDefault).Name(string(audit.SavedViewClearDefault))

	// LogchefQL endpoints - query language parsing and translation
	teamSourceOps.Post("/logchefql/translate", s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleLogchefQLTranslate) // Translate LogchefQL to SQL
	teamSourceOps.Post("/logchefql/validate", s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleLogchefQLValidate)   // Validate LogchefQL syntax
	teamSourceOps.Post("/logchefql/query", s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleLogchefQLQuery)         // Execute LogchefQL query directly

	// Field value exploration for sidebar
	registerLimited(teamSourceOps, fiber.MethodGet, "/fields/values", queryLimiter, s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleGetAllFieldValues)         // Get all LowCardinality field values
	registerLimited(teamSourceOps, fiber.MethodGet, "/fields/:fieldName/values", queryLimiter, s.requireTeamHasSource(models.TokenScopeLogsRead), s.handleGetFieldValues) // Get values for a specific field

	// Ask Chef: browser session only, rate-limited per user like the query
	// routes. The handler checks team and source access, and a new turn
	// preempts the user's running turn.
	askChefOps := api.Group("/ask-chef", s.requireSession)
	registerLimited(askChefOps, fiber.MethodPost, "/turns", queryLimiter, s.handleAskChefTurn)

	// Alerts (cross-team, source-scoped). Visibility: any user with source
	// access via any team. Edit/delete/resolve: creator + global admin
	// (legacy alerts without created_by are global-admin-only).
	alertRoutes := api.Group("/alerts", s.requireAuth, s.requireAlertsEnabled)
	alertRoutes.Get("/", s.requireTokenScope(models.TokenScopeAlertsRead), s.handleListAlerts)
	alertRoutes.Post("/", s.requireTokenScope(models.TokenScopeAlertsWrite), s.idempotency, s.handleCreateAlert).Name(string(audit.AlertCreate))
	alertRoutes.Post("/preview", s.requireTokenScope(models.TokenScopeAlertsWrite), s.handlePreviewCreateAlert)
	alertRoutes.Post("/test", s.requireTokenScope(models.TokenScopeAlertsRead), s.handleTestAlertQuery)
	alertRoutes.Post("/backtest", s.requireTokenScope(models.TokenScopeAlertsRead), s.handleBacktestAlert)
	alertRoutes.Get("/:alertID", s.requireTokenScope(models.TokenScopeAlertsRead), s.handleGetAlert)
	alertRoutes.Put("/:alertID", s.requireTokenScope(models.TokenScopeAlertsWrite), s.handleUpdateAlert).Name(string(audit.AlertUpdate))
	alertRoutes.Put("/:alertID/preview", s.requireTokenScope(models.TokenScopeAlertsWrite), s.handlePreviewUpdateAlert)
	alertRoutes.Delete("/:alertID", s.requireTokenScope(models.TokenScopeAlertsWrite), s.handleDeleteAlert).Name(string(audit.AlertDelete))
	alertRoutes.Get("/:alertID/history", s.requireTokenScope(models.TokenScopeAlertsRead), s.handleListAlertHistory)
	alertRoutes.Get("/:alertID/instances", s.requireTokenScope(models.TokenScopeAlertsRead), s.handleListAlertInstances)
	alertRoutes.Post("/:alertID/resolve", s.requireTokenScope(models.TokenScopeAlertsWrite), s.idempotency, s.handleResolveAlert).Name(string(audit.AlertResolve))

	// Alert silences. Anyone who sees the source lists them and, with
	// alerts:write, creates one; the creator and global admins change them.
	silenceRoutes := api.Group("/alert-silences", s.requireAuth, s.requireAlertsEnabled)
	silenceRoutes.Get("/", s.requireTokenScope(models.TokenScopeAlertsRead), s.handleListSilences)
	silenceRoutes.Post("/", s.requireTokenScope(models.TokenScopeAlertsWrite), s.idempotency, s.handleCreateSilence).Name(string(audit.AlertSilenceCreate))
	silenceRoutes.Put("/:silenceID", s.requireTokenScope(models.TokenScopeAlertsWrite), s.handleUpdateSilence).Name(string(audit.AlertSilenceUpdate))
	silenceRoutes.Delete("/:silenceID", s.requireTokenScope(models.TokenScopeAlertsWrite), s.handleDeleteSilence).Name(string(audit.AlertSilenceDelete))

	// Notification destinations. Not behind requireAlertsEnabled: scheduled
	// reports send to email destinations when alerting is off.
	destinationRoutes := api.Group("/notification-destinations", s.requireAuth)
	destinationRoutes.Get("/", s.requireTokenScope(models.TokenScopeDestinationsRead), s.handleListDestinations)
	destinationRoutes.Post("/", s.requireTokenScope(models.TokenScopeDestinationsWrite), s.idempotency, s.handleCreateDestination).Name(string(audit.NotificationDestinationCreate))
	destinationRoutes.Post("/test", s.requireTokenScope(models.TokenScopeDestinationsWrite), s.idempotency, s.handleTestDestination).Name(string(audit.NotificationDestinationTest))
	destinationRoutes.Put("/:destinationID", s.requireTokenScope(models.TokenScopeDestinationsWrite), s.handleUpdateDestination).Name(string(audit.NotificationDestinationUpdate))
	destinationRoutes.Delete("/:destinationID", s.requireTokenScope(models.TokenScopeDestinationsWrite), s.handleDeleteDestination).Name(string(audit.NotificationDestinationDelete))

	// Dashboard handlers authorize access to the stored panels. Panel queries
	// run through the team-scoped log endpoints.
	dashboardRoutes := api.Group("/dashboards", s.requireAuth)
	dashboardRoutes.Get("/", s.requireTokenScope(models.TokenScopeDashboardsRead), s.handleListDashboards)
	dashboardRoutes.Post("/", s.requireTokenScope(models.TokenScopeDashboardsWrite), s.idempotency, s.handleCreateDashboard).Name(string(audit.DashboardCreate))
	dashboardRoutes.Get("/:dashboardID", s.requireTokenScope(models.TokenScopeDashboardsRead), s.handleGetDashboard)
	dashboardRoutes.Put("/:dashboardID", s.requireTokenScope(models.TokenScopeDashboardsWrite), s.handleUpdateDashboard).Name(string(audit.DashboardUpdate))
	dashboardRoutes.Delete("/:dashboardID", s.requireTokenScope(models.TokenScopeDashboardsWrite), s.handleDeleteDashboard).Name(string(audit.DashboardDelete))

	// Scheduled reports (RFC 0008). A report runs as its owner; who may see
	// and change one is decided in core.
	reportRoutes := api.Group("/reports", s.requireAuth, s.requireReportsEnabled)
	reportRoutes.Get("/", s.requireTokenScope(models.TokenScopeReportsRead), s.handleListReports)
	reportRoutes.Post("/", s.requireTokenScope(models.TokenScopeReportsWrite), s.idempotency, s.handleCreateReport).Name(string(audit.ReportCreate))
	reportRoutes.Get("/recipient-options", s.requireTokenScope(models.TokenScopeReportsRead), s.handleListReportRecipientOptions)
	reportRoutes.Get("/:reportID", s.requireTokenScope(models.TokenScopeReportsRead), s.handleGetReport)
	reportRoutes.Put("/:reportID", s.requireTokenScope(models.TokenScopeReportsWrite), s.handleUpdateReport).Name(string(audit.ReportUpdate))
	reportRoutes.Delete("/:reportID", s.requireTokenScope(models.TokenScopeReportsWrite), s.handleDeleteReport).Name(string(audit.ReportDelete))
	reportRoutes.Post("/:reportID/pause", s.requireTokenScope(models.TokenScopeReportsWrite), s.handlePauseReport).Name(string(audit.ReportPause))
	reportRoutes.Post("/:reportID/resume", s.requireTokenScope(models.TokenScopeReportsWrite), s.handleResumeReport).Name(string(audit.ReportResume))
	reportRoutes.Post("/:reportID/claim", s.requireTokenScope(models.TokenScopeReportsWrite), s.handleClaimReport).Name(string(audit.ReportClaim))
	reportRoutes.Post("/:reportID/run", s.requireTokenScope(models.TokenScopeReportsWrite), s.idempotency, s.handleRunReport)
	registerLimited(reportRoutes, fiber.MethodPost, "/:reportID/preview", queryLimiter, s.requireTokenScope(models.TokenScopeReportsRead), s.requireTokenScope(models.TokenScopeLogsRead), s.handlePreviewReport)
	reportRoutes.Get("/:reportID/runs", s.requireTokenScope(models.TokenScopeReportsRead), s.handleListReportRuns)
	reportRoutes.Delete("/:reportID/recipients/me", s.requireTokenScope(models.TokenScopeReportsWrite), s.handleRemoveMyReportRecipient).Name(string(audit.ReportRecipientRemove))

	// --- OAuth authorization server (only when auth.oauth.enabled) ---
	if s.oauth != nil {
		oauthEndpoints := withAuditRequest(httpHandlerWithRequestContext(s.oauth.Handler()))
		registerLimited(s.app, fiber.MethodGet, oauth.AuthorizePath, authLimiter, oauthEndpoints)
		registerLimited(s.app, fiber.MethodPost, oauth.AuthorizePath, authLimiter, oauthEndpoints)
		registerLimited(s.app, fiber.MethodPost, oauth.TokenPath, authLimiter, oauthEndpoints)
		registerLimited(s.app, fiber.MethodPost, oauth.RevokePath, authLimiter, oauthEndpoints)
		s.app.Get(oauth.AuthorizationServerMetadataPath, s.handleOAuthMetadata)
		s.app.Get(oauth.ProtectedResourceMetadataPath, s.handleMCPResourceMetadata)
		// Clients written against older MCP drafts look for the PRM at the root.
		s.app.Get("/.well-known/oauth-protected-resource", s.handleMCPResourceMetadata)

		// Consent and Connected apps: browser session only. Changes also
		// require the browser Origin.
		api.Get("/oauth/requests/:requestID", s.requireSessionForPage(uiPageOAuthConsent), s.handleGetOAuthRequest)
		api.Post("/oauth/requests/:requestID/decision", s.requireSessionForPage(uiPageOAuthConsent), s.requireBrowserOrigin, s.handleOAuthDecision).Name(string(audit.OAuthConsentApprove))
		api.Get("/me/connected-apps", s.requireSessionForPage(uiPageConnectedApps), s.handleListConnectedApps)
		api.Delete("/me/connected-apps/:grantID", s.requireSessionForPage(uiPageConnectedApps), s.requireBrowserOrigin, s.handleRevokeConnectedApp).Name(string(audit.OAuthGrantRevoke))
		api.Delete("/me/connected-apps/:grantID/writes", s.requireSessionForPage(uiPageConnectedApps), s.requireBrowserOrigin, s.handleRevokeConnectedAppWrites).Name(string(audit.OAuthGrantWritesRevoke))

		s.registerMCPRoutes()
	}

	// --- Static Asset and SPA Handling ---
	s.app.Use("/api/*", s.notFoundHandler) // Catch-all for API 404s
	// Machine endpoints never fall through to the SPA's index.html. Anything
	// not registered above is a 404: unknown well-known URIs (RFC 8615), and
	// /mcp for every method when OAuth is disabled.
	notFound := func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNotFound) }
	s.app.Use("/.well-known", notFound)
	s.app.Use(MCPPath, notFound)
	// Embedded files have no modification time. Drop the zero Last-Modified
	// header so browsers do not revalidate against year 1 and get 304 forever.
	cacheFor := func(cacheControl string) fiber.Handler {
		return func(c fiber.Ctx) error {
			c.Response().Header.Del(fiber.HeaderLastModified)
			c.Set(fiber.HeaderCacheControl, cacheControl)
			return nil
		}
	}
	// Vite names every file here after its content hash. A missing one is a
	// 404, not index.html, so a tab from before a deploy can detect the stale chunk.
	// The 404 is never cached: during a rolling deploy another replica may have the file.
	assetNotFound := func(c fiber.Ctx) error {
		c.Set(fiber.HeaderCacheControl, "no-store")
		return c.SendStatus(fiber.StatusNotFound)
	}
	s.app.Use("/assets", static.New("assets", static.Config{
		FS:              httpFSAdapter{s.fs},
		Browse:          false,
		ModifyResponse:  cacheFor("public, max-age=31536000, immutable"),
		NotFoundHandler: assetNotFound,
	}))
	// Everything below is unhashed and revalidates. Weak, so the compress
	// middleware keeps the tag of the uncompressed body.
	s.app.Use("/", etag.New(etag.Config{Weak: true}))
	// Files at the UI root (logo.svg, ...). "/" and "/index.html" skip this so
	// they get the rendered index.html from handleIndex.
	s.app.Use("/", static.New("", static.Config{
		FS:             httpFSAdapter{s.fs},
		Browse:         false,
		ModifyResponse: cacheFor("no-cache"),
		Next: func(c fiber.Ctx) bool {
			return c.Path() == "/" || c.Path() == "/index.html"
		},
	}))
	// Everything else is a client-side route.
	s.app.Get("/*", s.handleIndex)
}

// Start binds the server to the configured host and port and begins listening.
func (s *Server) Start() error {
	addr := fmt.Sprintf("%s:%d", s.config.Server.Host, s.config.Server.Port)
	s.log.Info("starting http server", "address", addr)
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(s.baseCtx, "tcp", addr)
	if err != nil {
		return err
	}
	s.backgroundMu.Lock()
	select {
	case <-s.stop:
		s.backgroundMu.Unlock()
		_ = listener.Close()
		return nil
	default:
	}
	s.listener = listener
	s.backgroundMu.Unlock()
	s.startUpdateChecker()
	return s.app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true})
}

// Shutdown closes admission, cancels workers, and waits for at most five seconds.
func (s *Server) Shutdown(ctx context.Context) error {
	s.log.Info("shutting down http server")
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s.shutdownOnce.Do(func() {
		s.backgroundMu.Lock()
		s.historyDrainCtx = ctx
		close(s.stop)
		if s.listener != nil {
			_ = s.listener.Close()
		}
		s.cancelRequests()
		s.backgroundMu.Unlock()
		go func() {
			err := s.app.ShutdownWithContext(ctx)
			if err != nil && !errors.Is(err, fiber.ErrNotRunning) && !errors.Is(err, net.ErrClosed) {
				s.shutdownErr = err
				s.log.Warn("HTTP shutdown failed", "error", err)
			}
			s.backgroundMu.Lock()
			s.httpStopped = true
			s.closeIfQueryRunsDone()
			s.backgroundMu.Unlock()
			s.wg.Wait()
			s.logBackgroundDrops()
			if s.dashCache != nil {
				s.dashCache.Close()
			}
			close(s.backgroundDone)
		}()
	})
	select {
	case <-s.backgroundDone:
		return s.shutdownErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) startBackgroundTask(run func()) bool {
	s.backgroundMu.Lock()
	defer s.backgroundMu.Unlock()
	select {
	case <-s.stop:
		return false
	default:
		s.wg.Go(run)
		return true
	}
}
