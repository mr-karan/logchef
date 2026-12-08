package victorialogs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/pkg/models"
)

const defaultHealthTimeout = models.SourceHealthTimeout
const defaultValidationTimeout = 8 * time.Second

const (
	// dialTimeout bounds TCP connection establishment on every VL call. A
	// black-holed / wedged endpoint (silent packet drop) fails here instead of
	// hanging forever.
	dialTimeout = 5 * time.Second
	// responseHeaderTimeout bounds the wait for response headers (the first
	// byte of the response) on every VL call. This is deliberately a transport
	// setting rather than http.Client.Timeout: the tail path shares this client
	// and streams an unbounded NDJSON body, so a whole-request deadline would
	// kill live tails. VictoriaLogs returns response headers immediately (200)
	// and only then streams the tail body, so this bound covers the pre-header
	// phase for every call — including the tail connect — without ever
	// interrupting an already-streaming body.
	responseHeaderTimeout = 30 * time.Second
)

// reservedHeaderKeys are HTTP headers the provider computes from validated
// auth/tenant config. They must never be overridable via user-supplied custom
// headers, otherwise a custom "Authorization" would replace the validated
// Basic/Bearer credential and a custom "AccountID"/"ProjectID" would replace the
// validated VictoriaLogs tenant scope. Keys are stored lower-cased and compared
// case-insensitively, matching Go's header canonicalisation. "AccountID" and
// "ProjectID" are the exact tenant header names VictoriaLogs reads.
var reservedHeaderKeys = map[string]struct{}{
	"authorization": {},
	"accountid":     {},
	"projectid":     {},
}

// isReservedHeaderKey reports whether a custom header key collides with a
// provider-computed auth/tenant header.
func isReservedHeaderKey(key string) bool {
	_, ok := reservedHeaderKeys[strings.ToLower(strings.TrimSpace(key))]
	return ok
}

type Provider struct {
	client  *http.Client
	log     *slog.Logger
	mu      sync.RWMutex
	sources map[models.SourceID]models.VictoriaLogsConnectionInfo
	// opLocks serialises lifecycle operations (initialize / remove / status
	// check) per source ID. Each of those operations is a read-modify sequence
	// over the sources map; the map is mutex-guarded, but without per-ID
	// serialisation two concurrent operations for the SAME source can interleave
	// and leave stale state (e.g. a connection cached for a source that a
	// concurrent remove already deleted).
	opLocks       keyedMutex
	windowLimits  map[models.SourceID]*windowLimiter
	health        map[models.SourceID]bool
	healthCtx     context.Context //nolint:containedctx // The provider owns cancellation of checks that outlive requests.
	cancelHealth  context.CancelFunc
	healthWG      sync.WaitGroup
	healthStarted bool
	closed        bool
	// beforeCacheFill, when set, runs between a cache miss and the fill
	// that follows. Tests pause a read there.
	beforeCacheFill func(models.SourceID)
}

// keyedMutex hands out one mutex per key, so callers can serialise operations
// for the same key while operations for different keys proceed concurrently.
// Per-key mutexes are created on demand and intentionally never reclaimed: the
// key space here is the set of source IDs, which is small and bounded.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[models.SourceID]chan struct{}
}

func (k *keyedMutex) lock(id models.SourceID) func() {
	unlock, _ := k.lockContext(context.Background(), id)
	return unlock
}

func (k *keyedMutex) lockContext(ctx context.Context, id models.SourceID) (func(), error) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[models.SourceID]chan struct{})
	}
	lock, ok := k.locks[id]
	if !ok {
		lock = make(chan struct{}, 1)
		k.locks[id] = lock
	}
	k.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func NewProvider(log *slog.Logger) *Provider {
	// Clone the stdlib default transport so we keep its proxy/idle-connection
	// behaviour, then bound connection establishment and the wait for response
	// headers. Crucially we do NOT set http.Client.Timeout — the tail path
	// reuses this client for an infinite stream, and a whole-request deadline
	// would sever live tails.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
	}).DialContext
	transport.ResponseHeaderTimeout = responseHeaderTimeout

	healthCtx, cancelHealth := context.WithCancel(context.Background())
	return &Provider{
		client:       &http.Client{Transport: transport},
		log:          log.With("component", "victorialogs_provider"),
		sources:      make(map[models.SourceID]models.VictoriaLogsConnectionInfo),
		health:       make(map[models.SourceID]bool),
		healthCtx:    healthCtx,
		cancelHealth: cancelHealth,
	}
}

func (p *Provider) Type() models.SourceType {
	return models.SourceTypeVictoriaLogs
}

func (p *Provider) Describe() datasource.Descriptor {
	return datasource.Descriptor{
		Capabilities: []datasource.Capability{
			datasource.CapabilitySchemaInspection,
			datasource.CapabilityHistogram,
			datasource.CapabilityFieldValues,
			datasource.CapabilitySourceInspection,
			datasource.CapabilityLiveTail,
			datasource.CapabilityAISQLGeneration,
			datasource.CapabilityLogchefQLAggregation,
		},
		QueryLanguages:        []models.QueryLanguage{models.QueryLanguageLogchefQL, models.QueryLanguageLogsQL},
		SavedQueryEditorModes: []models.SavedQueryEditorMode{models.SavedQueryEditorModeBuilder, models.SavedQueryEditorModeNative},
		AlertEditorModes:      []models.AlertEditorMode{models.AlertEditorModeCondition, models.AlertEditorModeNative},
	}
}

func (p *Provider) PrepareSource(ctx context.Context, req *models.CreateSourceRequest) (*models.Source, error) {
	if req == nil {
		return nil, fmt.Errorf("create source request is required")
	}

	if err := datasource.ValidateCommonSourceFields(req.Name, req.Description, req.TTLDays); err != nil {
		return nil, err
	}

	conn, err := p.connectionFromConfig(req.Connection)
	if err != nil {
		return nil, err
	}
	if err := validateVictoriaLogsConnectionConfig("connection.", conn); err != nil {
		return nil, err
	}

	metaTSField := strings.TrimSpace(req.MetaTSField)
	if metaTSField == "" {
		metaTSField = "_time"
	}
	if !datasource.IsValidIdentifier(metaTSField) {
		return nil, &datasource.ValidationError{Field: "meta_ts_field", Message: "meta timestamp field contains invalid characters"}
	}

	metaSeverityField := strings.TrimSpace(req.MetaSeverityField)
	if metaSeverityField != "" && !datasource.IsValidIdentifier(metaSeverityField) {
		return nil, &datasource.ValidationError{Field: "meta_severity_field", Message: "meta severity field contains invalid characters"}
	}

	source := &models.Source{
		Name:              req.Name,
		MetaIsAutoCreated: false,
		SourceType:        models.SourceTypeVictoriaLogs,
		MetaTSField:       metaTSField,
		MetaSeverityField: metaSeverityField,
		ConnectionConfig:  req.Connection,
		Description:       req.Description,
		TTLDays:           req.TTLDays,
		Timestamps: models.Timestamps{
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		},
	}
	if err := source.SyncConnectionConfig(); err != nil {
		return nil, err
	}

	if err := p.validateConnectionAccess(ctx, conn); err != nil {
		return nil, err
	}

	return source, nil
}

func (p *Provider) ValidateConnection(ctx context.Context, req *models.ValidateConnectionRequest) (*models.ConnectionValidationResult, error) {
	if req == nil {
		return nil, fmt.Errorf("validate connection request is required")
	}

	conn, err := p.connectionFromConfig(req.Connection)
	if err != nil {
		return nil, err
	}
	if err := validateVictoriaLogsConnectionConfig("", conn); err != nil {
		return nil, err
	}

	if err := p.validateConnectionAccess(ctx, conn); err != nil {
		return nil, err
	}

	message := "Connection successful. VictoriaLogs query access is working."
	if strings.TrimSpace(conn.Tenant.AccountID) != "" || strings.TrimSpace(conn.Scope.Query) != "" {
		message = "Connection successful. Credentials, tenant scope, and immutable filters validated."
	}
	return &models.ConnectionValidationResult{Message: message}, nil
}

func (p *Provider) UpdateSource(ctx context.Context, source *models.Source, req *models.UpdateSourceRequest) (*datasource.SourceUpdateResult, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}
	if req == nil {
		return nil, fmt.Errorf("update source request is required")
	}

	changed, err := datasource.ApplyCommonSourceUpdates(source, req)
	if err != nil {
		return nil, err
	}

	connectionChanged := req.HasConnectionChanges()
	if connectionChanged {
		conn, err := p.connectionFromConfig(req.Connection)
		if err != nil {
			return nil, err
		}
		// API responses redact credentials, so edit flows send them blank to
		// mean "keep the existing ones".
		if prev, prevErr := source.VictoriaLogsConnection(); prevErr == nil {
			if err := mergeRedactedConnectionSecrets(&conn, prev); err != nil {
				return nil, err
			}
		}
		if err := validateVictoriaLogsConnectionConfig("connection.", conn); err != nil {
			return nil, err
		}
		if err := p.validateConnectionAccess(ctx, conn); err != nil {
			return nil, err
		}

		merged, err := json.Marshal(conn)
		if err != nil {
			return nil, fmt.Errorf("marshal victorialogs connection config: %w", err)
		}
		source.ConnectionConfig = merged
		changed = true
	}

	if err := source.SyncConnectionConfig(); err != nil {
		return nil, err
	}

	return &datasource.SourceUpdateResult{
		Source:       source,
		Changed:      changed,
		Reinitialize: connectionChanged,
	}, nil
}

func (p *Provider) InitializeSource(ctx context.Context, source *models.Source) error {
	if source == nil {
		return fmt.Errorf("source is required")
	}

	unlock, err := p.opLocks.lockContext(ctx, source.ID)
	if err != nil {
		return err
	}
	defer unlock()

	conn, err := source.VictoriaLogsConnection()
	if err != nil {
		return err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return fmt.Errorf("victorialogs provider is closed")
	}
	p.sources[source.ID] = conn
	p.health[source.ID] = false
	p.mu.Unlock()
	err = p.checkHealth(ctx, source.ID, conn)
	p.recordHealth(source.ID, err == nil)
	return err
}

// CheckCandidate runs the checks InitializeSource runs, parsing the
// connection and calling the health endpoint, without caching the source.
func (p *Provider) CheckCandidate(ctx context.Context, source *models.Source) error {
	if source == nil {
		return fmt.Errorf("source is required")
	}
	conn, err := source.VictoriaLogsConnection()
	if err != nil {
		return err
	}
	return p.checkHealth(ctx, source.ID, conn)
}

func (p *Provider) RemoveSource(sourceID models.SourceID) error {
	defer p.opLocks.lock(sourceID)()

	p.mu.Lock()
	defer p.mu.Unlock()

	delete(p.sources, sourceID)
	delete(p.health, sourceID)
	p.evictIdleWindowLimiter(sourceID)
	return nil
}

func (p *Provider) CheckSourceConnectionStatus(ctx context.Context, source *models.Source) bool {
	if source == nil {
		return false
	}

	unlock, err := p.opLocks.lockContext(ctx, source.ID)
	if err != nil {
		return false
	}
	defer unlock()

	conn, err := p.connectionForSource(source)
	if err != nil {
		return false
	}

	connected := p.checkHealth(ctx, source.ID, conn) == nil
	p.recordHealth(source.ID, connected)
	return connected
}

func (p *Provider) connectionFromConfig(raw json.RawMessage) (models.VictoriaLogsConnectionInfo, error) {
	var conn models.VictoriaLogsConnectionInfo
	if len(raw) == 0 {
		return conn, &datasource.ValidationError{Field: "connection", Message: "connection is required"}
	}
	if err := json.Unmarshal(raw, &conn); err != nil {
		return conn, &datasource.ValidationError{Field: "connection", Message: "invalid victorialogs connection payload", Err: err}
	}
	return conn, nil
}

func (p *Provider) connectionForSource(source *models.Source) (models.VictoriaLogsConnectionInfo, error) {
	p.mu.RLock()
	if p.closed {
		p.mu.RUnlock()
		return models.VictoriaLogsConnectionInfo{}, fmt.Errorf("victorialogs provider is closed")
	}
	conn, ok := p.sources[source.ID]
	p.mu.RUnlock()
	if ok {
		return conn, nil
	}

	conn, err := source.VictoriaLogsConnection()
	if err != nil {
		return models.VictoriaLogsConnectionInfo{}, err
	}
	if p.beforeCacheFill != nil {
		p.beforeCacheFill(source.ID)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return models.VictoriaLogsConnectionInfo{}, fmt.Errorf("victorialogs provider is closed")
	}
	// An entry installed since the miss, by a newer write's
	// InitializeSource, describes a newer row than the caller's.
	if current, ok := p.sources[source.ID]; ok {
		return current, nil
	}
	p.sources[source.ID] = conn
	return conn, nil
}

func (p *Provider) checkHealth(ctx context.Context, sourceID models.SourceID, conn models.VictoriaLogsConnectionInfo) error {
	if strings.TrimSpace(conn.BaseURL) == "" {
		return fmt.Errorf("victorialogs base_url is required")
	}

	healthCtx, cancel := context.WithTimeout(ctx, defaultHealthTimeout)
	defer cancel()

	healthURL, err := url.JoinPath(conn.BaseURL, "/health")
	if err != nil {
		return fmt.Errorf("invalid victorialogs base_url: %w", err)
	}

	req, err := http.NewRequestWithContext(healthCtx, http.MethodGet, healthURL, http.NoBody)
	if err != nil {
		return fmt.Errorf("create victorialogs health request: %w", err)
	}

	applyHeaders(req, conn)

	resp, err := p.client.Do(req)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			p.log.Warn("victorialogs health check failed", "source_id", sourceID, "error", err)
		}
		return fmt.Errorf("victorialogs health check failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		p.log.Warn("victorialogs health check returned non-success status", "source_id", sourceID, "status_code", resp.StatusCode)
		return fmt.Errorf("victorialogs health check returned status %d", resp.StatusCode)
	}

	return nil
}

// mergeRedactedConnectionSecrets carries over credentials and custom headers
// that the edit flow sent blank (redacted) from the previous stored config.
// Credentials honour the NEW auth mode: only the credential that mode uses is
// preserved, so switching modes (e.g. bearer->basic->bearer) cannot resurrect a
// stale token or password, and switching to "none" drops all of them.
func mergeRedactedConnectionSecrets(conn *models.VictoriaLogsConnectionInfo, prev models.VictoriaLogsConnectionInfo) error {
	// A stored secret goes only to the endpoint it was saved for. When
	// base_url changes, every secret the request leaves blank must be sent
	// again, so repointing a source cannot leak the old host's credentials.
	sameEndpoint := conn.BaseURL == prev.BaseURL
	keep := func(field, current, stored string) (string, error) {
		if current != "" || stored == "" {
			return current, nil
		}
		if !sameEndpoint {
			return "", &datasource.ValidationError{Field: field, Message: "Enter the credentials again: the base URL changed"}
		}
		return stored, nil
	}
	var err error
	switch strings.ToLower(strings.TrimSpace(conn.Auth.Mode)) {
	case "none":
		// Auth turned off: drop any stored credentials.
		conn.Auth.Username = ""
		conn.Auth.Password = ""
		conn.Auth.Token = ""
	case "basic":
		// Basic auth never sends a bearer token; keep the password (blank means
		// "keep existing") and drop any carried-over token.
		if conn.Auth.Password, err = keep("connection.auth.password", conn.Auth.Password, prev.Auth.Password); err != nil {
			return err
		}
		conn.Auth.Token = ""
	case "bearer":
		if conn.Auth.Token, err = keep("connection.auth.token", conn.Auth.Token, prev.Auth.Token); err != nil {
			return err
		}
		conn.Auth.Password = ""
	default:
		// Unset/auto-detect mode may use either credential, so preserve
		// blank-means-keep semantics for both.
		if conn.Auth.Password, err = keep("connection.auth.password", conn.Auth.Password, prev.Auth.Password); err != nil {
			return err
		}
		if conn.Auth.Token, err = keep("connection.auth.token", conn.Auth.Token, prev.Auth.Token); err != nil {
			return err
		}
	}

	// Custom headers may hold secrets (e.g. an X-API-Key for a fronting proxy)
	// and are redacted (blanked) in API responses, so a blank value on edit
	// means "keep the existing one".
	for key, value := range conn.Headers {
		if strings.TrimSpace(value) != "" {
			continue
		}
		if conn.Headers[key], err = keep("connection.headers."+key, "", prev.Headers[key]); err != nil {
			return err
		}
	}
	return nil
}

func validateVictoriaLogsConnectionConfig(fieldPrefix string, conn models.VictoriaLogsConnectionInfo) error {
	if conn.Optimizer != nil {
		if err := conn.Optimizer.Validate(); err != nil {
			return &datasource.ValidationError{Field: fieldPrefix + "optimizer", Message: err.Error()}
		}
	}
	if err := datasource.ValidateVictoriaLogsConnection(fieldPrefix, conn.BaseURL); err != nil {
		return err
	}

	authMode := strings.ToLower(strings.TrimSpace(conn.Auth.Mode))
	switch authMode {
	case "", "none":
	case "basic":
		if strings.TrimSpace(conn.Auth.Username) == "" {
			return &datasource.ValidationError{Field: fieldPrefix + "auth.username", Message: "username is required for basic auth"}
		}
		if strings.TrimSpace(conn.Auth.Password) == "" {
			return &datasource.ValidationError{Field: fieldPrefix + "auth.password", Message: "password is required for basic auth"}
		}
	case "bearer":
		if strings.TrimSpace(conn.Auth.Token) == "" {
			return &datasource.ValidationError{Field: fieldPrefix + "auth.token", Message: "token is required for bearer auth"}
		}
	default:
		return &datasource.ValidationError{Field: fieldPrefix + "auth.mode", Message: "auth.mode must be one of none, basic, or bearer"}
	}

	accountID := strings.TrimSpace(conn.Tenant.AccountID)
	projectID := strings.TrimSpace(conn.Tenant.ProjectID)
	if (accountID == "") != (projectID == "") {
		return &datasource.ValidationError{
			Field:   fieldPrefix + "tenant",
			Message: "account_id and project_id must be provided together",
		}
	}
	// VictoriaLogs tenants are (uint32 AccountID, uint32 ProjectID). Reject
	// non-numeric / out-of-range values at config time instead of surfacing a
	// confusing upstream error on the first query.
	if accountID != "" {
		if _, err := strconv.ParseUint(accountID, 10, 32); err != nil {
			return &datasource.ValidationError{Field: fieldPrefix + "tenant.account_id", Message: "account_id must be a numeric uint32 value"}
		}
	}
	if projectID != "" {
		if _, err := strconv.ParseUint(projectID, 10, 32); err != nil {
			return &datasource.ValidationError{Field: fieldPrefix + "tenant.project_id", Message: "project_id must be a numeric uint32 value"}
		}
	}

	// Reserved headers are set automatically from auth/tenant config. Reject any
	// custom header that would collide with them so credentials/tenant scope
	// cannot be silently overridden via the headers map.
	for key := range conn.Headers {
		if isReservedHeaderKey(key) {
			return &datasource.ValidationError{
				Field:   fieldPrefix + "headers",
				Message: fmt.Sprintf("custom header %q is reserved and set automatically from auth/tenant config; remove it", strings.TrimSpace(key)),
			}
		}
	}

	return nil
}

func (p *Provider) validateConnectionAccess(ctx context.Context, conn models.VictoriaLogsConnectionInfo) error {
	if err := p.checkHealth(ctx, 0, conn); err != nil {
		return &datasource.ValidationError{Field: "connection.base_url", Message: "Failed to reach the VictoriaLogs server", Err: err}
	}
	if err := p.validateQueryAccess(ctx, conn); err != nil {
		return err
	}
	return nil
}

func (p *Provider) validateQueryAccess(ctx context.Context, conn models.VictoriaLogsConnectionInfo) error {
	validationCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		validationCtx, cancel = context.WithTimeout(ctx, defaultValidationTimeout)
		defer cancel()
	}

	now := time.Now().UTC()
	start := formatAPITime(now.Add(-5 * time.Minute))
	end := formatAPITime(now)

	// Prove metadata access via field_names.
	fieldForm := url.Values{}
	fieldForm.Set("query", "*")
	fieldForm.Set("start", start)
	fieldForm.Set("end", end)
	fieldForm.Set("ignore_pipes", "1")
	applyScopeFilters(fieldForm, conn)
	if err := p.probeQueryEndpoint(validationCtx, conn, "/select/logsql/field_names", fieldForm); err != nil {
		return err
	}

	// Prove real query access. A proxy ACL can allow /field_names while denying
	// /query, so field_names alone does not guarantee the source is usable.
	// Probe the actual query path with a tiny bounded window and limit=1 (which
	// VictoriaLogs short-circuits) so the failure surfaces at validation instead
	// of on the user's first query. Shares the validation deadline above.
	queryForm := url.Values{}
	queryForm.Set("query", "*")
	queryForm.Set("start", start)
	queryForm.Set("end", end)
	queryForm.Set("limit", "1")
	applyScopeFilters(queryForm, conn)
	return p.probeQueryEndpoint(validationCtx, conn, "/select/logsql/query", queryForm)
}

// probeQueryEndpoint POSTs a form-encoded request to a VictoriaLogs query
// endpoint and maps a non-2xx response to a helpful validation error. A 2xx
// response is treated as success; the body is drained (bounded) so the
// connection can be reused.
func (p *Provider) probeQueryEndpoint(ctx context.Context, conn models.VictoriaLogsConnectionInfo, path string, form url.Values) error {
	endpoint, err := joinBaseURL(conn.BaseURL, path)
	if err != nil {
		return &datasource.ValidationError{Field: "connection.base_url", Message: "invalid VictoriaLogs base URL", Err: err}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return &datasource.ValidationError{Field: "connection.base_url", Message: "failed to create VictoriaLogs validation request", Err: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	applyHeaders(req, conn)

	resp, err := p.client.Do(req)
	if err != nil {
		return &datasource.ValidationError{Field: "connection.base_url", Message: "failed to call the VictoriaLogs query API", Err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// Drain a bounded amount so the keep-alive connection can be reused; the
		// probe only cares about the status code, not the streamed rows.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	detail := sanitizeVictoriaLogsValidationBody(body, resp.Header.Get("Content-Type"), form.Get("query"))
	if detail != "" {
		detail = ": " + detail
	}
	switch resp.StatusCode {
	case http.StatusBadRequest:
		return &datasource.ValidationError{
			Field:   "connection.scope",
			Message: fmt.Sprintf("VictoriaLogs rejected the tenant or immutable scope configuration%s", detail),
		}
	case http.StatusUnauthorized:
		return &datasource.ValidationError{
			Field:   "connection.auth",
			Message: fmt.Sprintf("VictoriaLogs rejected the provided credentials or token%s", detail),
		}
	case http.StatusForbidden:
		return &datasource.ValidationError{
			Field:   "connection.tenant",
			Message: fmt.Sprintf("VictoriaLogs denied access for the provided tenant or credentials%s", detail),
		}
	case http.StatusNotFound:
		return &datasource.ValidationError{
			Field:   "connection.base_url",
			Message: "VictoriaLogs query endpoint was not found. Check the base URL and any path prefix.",
		}
	default:
		return &datasource.ValidationError{
			Field:   "connection",
			Message: fmt.Sprintf("VictoriaLogs returned status %d%s", resp.StatusCode, detail),
		}
	}
}

func sanitizeVictoriaLogsValidationBody(body []byte, contentType, query string) string {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "text/plain" {
		return ""
	}
	text := strings.TrimSpace(strings.ToValidUTF8(string(body), ""))
	if strings.HasPrefix(text, "remoteAddr:") {
		_, remainder, ok := strings.Cut(text, "; requestURI:")
		if !ok {
			return ""
		}
		_, text, ok = strings.Cut(remainder, ";")
		if !ok {
			return ""
		}
	}
	text = strings.TrimPrefix(strings.TrimSpace(text), "cannot parse `query` arg ["+query+"]: ")
	text = strings.Join(strings.Fields(text), " ")
	if strings.ContainsFunc(text, unicode.IsControl) {
		return ""
	}
	const maxDiagnosticRunes = 240
	runes := []rune(text)
	if len(runes) > maxDiagnosticRunes {
		text = string(runes[:maxDiagnosticRunes]) + "..."
	}
	return text
}

func applyHeaders(req *http.Request, conn models.VictoriaLogsConnectionInfo) {
	switch strings.ToLower(strings.TrimSpace(conn.Auth.Mode)) {
	case "none":
		// Auth explicitly disabled: never send credentials, even if stale
		// username/token values linger in the config.
	case "basic":
		req.SetBasicAuth(conn.Auth.Username, conn.Auth.Password)
	case "bearer":
		if strings.TrimSpace(conn.Auth.Token) != "" {
			req.Header.Set("Authorization", "Bearer "+conn.Auth.Token)
		}
	default:
		// Unset mode: best-effort auto-detect (legacy behaviour).
		if strings.TrimSpace(conn.Auth.Token) != "" {
			req.Header.Set("Authorization", "Bearer "+conn.Auth.Token)
		} else if strings.TrimSpace(conn.Auth.Username) != "" {
			req.SetBasicAuth(conn.Auth.Username, conn.Auth.Password)
		}
	}

	if accountID := strings.TrimSpace(conn.Tenant.AccountID); accountID != "" {
		req.Header.Set("AccountID", accountID)
	}
	if projectID := strings.TrimSpace(conn.Tenant.ProjectID); projectID != "" {
		req.Header.Set("ProjectID", projectID)
	}

	for key, value := range conn.Headers {
		if strings.TrimSpace(key) == "" {
			continue
		}
		// Defence in depth: reserved keys carry provider-computed auth/tenant
		// values and are rejected at save time, but skip them here too so a
		// custom header can never override validated auth/tenant on the wire.
		if isReservedHeaderKey(key) {
			continue
		}
		req.Header.Set(key, value)
	}
}
