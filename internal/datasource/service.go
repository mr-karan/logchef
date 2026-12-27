package datasource

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/mr-karan/logchef/internal/logchefql"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

type Provider interface {
	Type() models.SourceType
	Describe() Descriptor
	PrepareSource(context.Context, *models.CreateSourceRequest) (*models.Source, error)
	ValidateConnection(context.Context, *models.ValidateConnectionRequest) (*models.ConnectionValidationResult, error)
	UpdateSource(context.Context, *models.Source, *models.UpdateSourceRequest) (*SourceUpdateResult, error)
	PopulateSourceDetails(context.Context, *models.Source) error
	QueryLogs(context.Context, *models.Source, QueryRequest) (*models.QueryResult, error)
	GetSourceSchema(context.Context, *models.Source) ([]models.ColumnInfo, error)
	Histogram(context.Context, *models.Source, HistogramRequest) (*HistogramResult, error)
	GetFieldValues(context.Context, *models.Source, FieldValuesRequest) (*FieldValuesResult, error)
	GetAllFieldValues(context.Context, *models.Source, AllFieldValuesRequest) (AllFieldValuesResult, error)
	InspectSource(context.Context, *models.Source) (*SourceInspection, error)
	EvaluateAlert(context.Context, *models.Source, AlertQueryRequest) (*models.QueryResult, error)
	InitializeSource(context.Context, *models.Source) error
	RemoveSource(models.SourceID) error
	CachedSourceConnectionStatus(models.SourceID) bool
	CheckSourceConnectionStatus(context.Context, *models.Source) bool
}

type Service struct {
	db                store.Store
	log               *slog.Logger
	providers         map[models.SourceType]Provider
	inspectionMu      sync.Mutex
	inspections       map[models.SourceID]inspectionCacheEntry
	activities        map[models.SourceID]activityCacheEntry
	inspectionFill    singleflight.Group
	activityFill      singleflight.Group
	activitySlots     chan struct{}
	advisorRuns       singleflight.Group
	advisorSlots      chan struct{}
	published         *sourcePublisher
	connectionRefresh singleflight.Group
	// committed, when set, runs after a source write commits and before
	// its provider change. Tests pause publication there.
	committed func(models.SourceID)
}

type Capability string

const (
	CapabilitySchemaInspection Capability = "schema_inspection"
	CapabilityHistogram        Capability = "histogram"
	CapabilityFieldValues      Capability = "field_values"
	CapabilitySourceInspection Capability = "source_inspection"
	CapabilityAISQLGeneration  Capability = "ai_sql_generation"
	CapabilityLogContext       Capability = "log_context"
	CapabilityExports          Capability = "exports"
	CapabilityLiveTail         Capability = "live_tail"
	// CapabilityLogchefQLAggregation says that the provider compiles the
	// LogchefQL aggregation pipe.
	CapabilityLogchefQLAggregation Capability = "logchefql_aggregation"
)

// Descriptor is the static feature set of a provider.
type Descriptor struct {
	Capabilities          []Capability
	QueryLanguages        []models.QueryLanguage
	SavedQueryEditorModes []models.SavedQueryEditorMode
	AlertEditorModes      []models.AlertEditorMode
	// LogchefQLNeedsColumns makes CompileLogchefQL resolve column types for a
	// source that has none, since the compiler types comparisons by column.
	LogchefQLNeedsColumns bool
}

func NewService(db store.Store, log *slog.Logger) *Service {
	return &Service{
		db:            db,
		log:           log.With("component", "datasource_service"),
		providers:     make(map[models.SourceType]Provider),
		inspections:   make(map[models.SourceID]inspectionCacheEntry),
		activities:    make(map[models.SourceID]activityCacheEntry),
		activitySlots: make(chan struct{}, 2),
		advisorSlots:  make(chan struct{}, schemaAdvisorMaxRuns),
		published:     newSourcePublisher(),
	}
}

func (s *Service) Register(provider Provider) {
	if provider == nil {
		return
	}
	s.providers[provider.Type()] = provider
}

func (s *Service) ProviderForSourceType(sourceType models.SourceType) (Provider, error) {
	normalized := models.NormalizeSourceType(sourceType)
	provider, ok := s.providers[normalized]
	if !ok {
		return nil, fmt.Errorf("no provider registered for source type %q", normalized)
	}
	return provider, nil
}

func (s *Service) ProviderForSource(source *models.Source) (Provider, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}
	return s.ProviderForSourceType(source.SourceType)
}

func (s *Service) InitializeSource(ctx context.Context, source *models.Source) error {
	provider, err := s.ProviderForSource(source)
	if err != nil {
		return err
	}
	if _, ok := provider.(connectionCacher); !ok {
		return provider.InitializeSource(ctx, source)
	}
	current, err := s.syncSourceConnection(ctx, source, provider)
	if err != nil {
		return err
	}
	if _, checksHealth := provider.(CandidateChecker); checksHealth && !provider.CheckSourceConnectionStatus(ctx, current) {
		return fmt.Errorf("source %d failed its health check", current.ID)
	}
	return nil
}

// CreateSource stores the source from req and adds it to its provider. The
// provider checks the source off-cache first; the row and record, when set,
// share one transaction; the provider entry is built only after the commit.
// Nothing the provider does holds the transaction open across the network,
// and a rolled-back create leaves no entry.
func (s *Service) CreateSource(ctx context.Context, req *models.CreateSourceRequest, record func(tx store.StoreOps, created *models.Source) error) (*models.Source, error) {
	if req == nil {
		return nil, fmt.Errorf("create source request is required")
	}

	provider, err := s.ProviderForSourceType(req.SourceType)
	if err != nil {
		return nil, err
	}

	source, err := provider.PrepareSource(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := checkCandidate(ctx, provider, source); err != nil {
		return nil, fmt.Errorf("initialize source: %w", err)
	}

	var seq uint64
	err = s.db.WithTx(ctx, func(tx store.StoreOps) error {
		existingSource, err := tx.GetSourceByIdentityKey(ctx, source.IdentityKey)
		if err == nil && existingSource != nil {
			return fmt.Errorf("source identity %q already exists (ID: %d): %w", source.IdentityKey, existingSource.ID, ErrSourceAlreadyExists)
		}
		if err != nil && !errors.Is(err, models.ErrNotFound) {
			return fmt.Errorf("check existing source identity: %w", err)
		}
		if err := tx.CreateSource(ctx, source); err != nil {
			return fmt.Errorf("save source configuration: %w", err)
		}
		seq = s.published.take(source.ID, true)
		if record != nil {
			return record(tx, source)
		}
		return nil
	})
	if err != nil {
		s.published.cancel(source.ID, seq)
		return nil, err
	}

	s.publishSource(ctx, provider, source, seq, reinitEntry)
	// Enrichment after the commit cannot undo it, so it only logs.
	if err := s.ApplySourceMetadata(source); err != nil {
		s.log.Warn("failed to apply metadata to a created source", "source_id", source.ID, "error", err)
	}
	source.IsConnected = provider.CachedSourceConnectionStatus(source.ID)
	if _, checksHealth := provider.(CandidateChecker); checksHealth && s.published.connection(source.ID).matches(source) {
		source.IsConnected = provider.CheckSourceConnectionStatus(ctx, source)
	}
	return source, nil
}

// publishSource applies a committed write of source to its provider entry,
// in commit order and on a context the request cannot cancel. It reports
// whether the write still describes the applied connection.
func (s *Service) publishSource(ctx context.Context, provider Provider, source *models.Source, seq uint64, action publishAction) bool {
	if s.committed != nil {
		s.committed(source.ID)
	}
	id := source.ID
	pubCtx := publicationContext(ctx)
	evict := func() { s.forgetSourceConnection(provider, id) }
	if action == evictEntry {
		return s.published.publish(id, seq, action, nil, evict)
	}

	for {
		revision := s.published.revision(id)
		if revision.applied >= seq {
			// Let the publisher discard this write's pending sequence.
			return s.published.publish(id, seq, action, nil, evict)
		}
		current, install, discard, err := s.preparePublication(pubCtx, provider, source, seq, action == reinitEntry)
		if errors.Is(err, errRefreshSuperseded) {
			continue
		}

		lock := s.published.lockFor(id)
		lock.Lock()
		if s.published.revision(id) != revision {
			lock.Unlock()
			if discard != nil {
				discard()
			}
			continue
		}

		apply := func() {
			if err == nil {
				err = install()
			}
			switch {
			case err == nil:
				if _, cached := provider.(connectionCacher); cached {
					s.published.rememberConnection(id, storedConnection(current))
				}
			case errors.Is(err, models.ErrNotFound):
				evict()
			default:
				if current != nil {
					s.published.rememberRefreshFailure(current, err)
				}
				s.log.Warn("datasource connection not established after save", "source_id", id, "error", err)
			}
		}
		applied := s.published.publishLocked(id, seq, action, apply, evict)
		lock.Unlock()
		if discard != nil {
			discard()
		}
		return applied && err == nil && storedConnection(source).matches(current)
	}
}

func (s *Service) preparePublication(ctx context.Context, provider Provider, written *models.Source, seq uint64, reinit bool) (current *models.Source, install func() error, discard func(), err error) {
	current, err = s.readSource(ctx, written.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	verify := reinit || !storedConnection(written).matches(current)
	if !verify && !s.published.supersedesReinit(written.ID, seq) {
		// Any subsequent reinitialization takes a newer sequence, so this
		// write cannot have to install a connection at this revision.
		return current, nil, nil, nil
	}
	install, discard, err = prepareSourceConnection(ctx, current, provider, verify)
	if _, probes := provider.(connectionPreparer); probes && verify && err == nil {
		latest, readErr := s.readSource(ctx, current.ID)
		if readErr != nil {
			err = readErr
		} else if !storedConnection(current).matches(latest) {
			discard()
			return nil, nil, nil, errRefreshSuperseded
		}
	}
	return current, install, discard, err
}

func (s *Service) ValidateConnection(ctx context.Context, req *models.ValidateConnectionRequest) (*models.ConnectionValidationResult, error) {
	if req == nil {
		return nil, fmt.Errorf("validate connection request is required")
	}

	provider, err := s.ProviderForSourceType(req.SourceType)
	if err != nil {
		return nil, err
	}

	return provider.ValidateConnection(ctx, req)
}

func (s *Service) ValidateSavedQuerySupport(ctx context.Context, sourceID models.SourceID, language models.QueryLanguage, mode models.SavedQueryEditorMode) error {
	source, provider, err := s.sourceAndProvider(ctx, sourceID)
	if err != nil {
		return err
	}

	descriptor := provider.Describe()
	normalizedLanguage := models.NormalizeQueryLanguage(language)
	if !slices.Contains(descriptor.QueryLanguages, normalizedLanguage) {
		return fmt.Errorf("%s does not support saved query language %q", source.SourceType, normalizedLanguage)
	}

	normalizedMode := models.NormalizeSavedQueryEditorMode(mode)
	if !slices.Contains(descriptor.SavedQueryEditorModes, normalizedMode) {
		return fmt.Errorf("%s does not support saved query editor mode %q", source.SourceType, normalizedMode)
	}

	return nil
}

func (s *Service) ValidateAlertSupport(ctx context.Context, sourceID models.SourceID, language models.QueryLanguage, mode models.AlertEditorMode) error {
	source, provider, err := s.sourceAndProvider(ctx, sourceID)
	if err != nil {
		return err
	}

	descriptor := provider.Describe()
	normalizedLanguage := models.NormalizeQueryLanguage(language)
	if !slices.Contains(descriptor.QueryLanguages, normalizedLanguage) {
		return fmt.Errorf("%s does not support alert query language %q", source.SourceType, normalizedLanguage)
	}

	normalizedMode := models.NormalizeAlertEditorMode(mode)
	if !slices.Contains(descriptor.AlertEditorModes, normalizedMode) {
		return fmt.Errorf("%s does not support alert editor mode %q", source.SourceType, normalizedMode)
	}

	return nil
}

// ValidateAlertQuery rejects alert SQL that EvaluateAlert would refuse to
// run. It renders the time macros for the source with a fixed sample window.
func ValidateAlertQuery(source *models.Source, language models.QueryLanguage, query string) error {
	if models.NormalizeQueryLanguage(language) != models.QueryLanguageClickHouseSQL {
		return nil
	}
	_, err := renderAlertQuery(source, query, alertSampleTo.Add(-time.Hour), alertSampleTo)
	return err
}

func (s *Service) QueryLogs(ctx context.Context, sourceID models.SourceID, req QueryRequest) (*models.QueryResult, error) {
	source, err := s.loadSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	return s.QueryLogsForSource(ctx, source, req)
}

// QueryLogsForSource is QueryLogs for a source the caller already loaded.
// Callers share source across goroutines, so nothing on this path changes it.
func (s *Service) QueryLogsForSource(ctx context.Context, source *models.Source, req QueryRequest) (*models.QueryResult, error) {
	source, provider, err := s.connectSource(ctx, source)
	if err != nil {
		return nil, err
	}
	if err := ValidateSourceStreamFilters(source.SourceType, req.ExtraStreamFilters); err != nil {
		return nil, err
	}
	return provider.QueryLogs(ctx, source, req)
}

// StreamWriter receives query results as they are read, so the response body
// can be streamed without buffering the full result set in memory. Warnings are
// known at query-build time and delivered up front via SetWarnings; columns
// arrive at Begin (before any row), and final stats at Finish.
type StreamWriter interface {
	SetWarnings(warnings []models.QueryWarning)
	Begin(columns []models.ColumnInfo) error
	WriteRow(row map[string]any) error
	Finish(stats models.QueryStats) error
}

// LogStreamer is an optional interface for providers that can stream query
// results row-by-row instead of buffering the entire result set. Providers that
// don't implement it are reported via ErrOperationNotSupported, so callers fall
// back to the buffered QueryLogs path (same pattern as LogContextProvider /
// LogTailer / LogchefQLCompiler).
type LogStreamer interface {
	QueryLogsStream(ctx context.Context, source *models.Source, req QueryRequest, w StreamWriter) (models.QueryStats, error)
}

// QueryLogsStream streams the query result for sources whose provider supports
// it. Sources whose provider does not implement LogStreamer report
// ErrOperationNotSupported; callers should fall back to QueryLogs.
func (s *Service) QueryLogsStream(ctx context.Context, source *models.Source, req QueryRequest, w StreamWriter) (models.QueryStats, error) {
	source, provider, err := s.connectSource(ctx, source)
	if err != nil {
		return models.QueryStats{}, err
	}
	streamer, ok := provider.(LogStreamer)
	if !ok {
		return models.QueryStats{}, ErrOperationNotSupported
	}
	if err := ValidateSourceStreamFilters(source.SourceType, req.ExtraStreamFilters); err != nil {
		return models.QueryStats{}, err
	}
	return streamer.QueryLogsStream(ctx, source, req, w)
}

func (s *Service) GetSourceSchema(ctx context.Context, sourceID models.SourceID) ([]models.ColumnInfo, error) {
	source, provider, err := s.sourceWithConnection(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	return provider.GetSourceSchema(ctx, source)
}

func (s *Service) Histogram(ctx context.Context, sourceID models.SourceID, req HistogramRequest) (*HistogramResult, error) {
	source, err := s.loadSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	return s.HistogramForSource(ctx, source, req)
}

func (s *Service) HistogramForSource(ctx context.Context, source *models.Source, req HistogramRequest) (*HistogramResult, error) {
	source, provider, err := s.connectSource(ctx, source)
	if err != nil {
		return nil, err
	}
	if err := ValidateSourceStreamFilters(source.SourceType, req.ExtraStreamFilters); err != nil {
		return nil, err
	}
	return provider.Histogram(ctx, source, req)
}

// LogContextProvider is an optional interface for providers that can fetch
// the logs surrounding a specific timestamp (grep -C for logs). Providers that
// don't implement it are reported via ErrOperationNotSupported.
type LogContextProvider interface {
	GetLogContext(ctx context.Context, source *models.Source, req LogContextRequest) (*models.LogContextResponse, error)
}

func (s *Service) GetLogContext(ctx context.Context, sourceID models.SourceID, req LogContextRequest) (*models.LogContextResponse, error) {
	source, provider, err := s.sourceWithConnection(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	lcp, ok := provider.(LogContextProvider)
	if !ok {
		return nil, ErrOperationNotSupported
	}
	return lcp.GetLogContext(ctx, source, req)
}

// TailRequest carries the native query for a live tail stream. Query is the
// provider's native tail input: a LogsQL query for VictoriaLogs, or a
// ClickHouse SQL WHERE-fragment (conditions only) for ClickHouse. PollInterval
// is the ClickHouse poll cadence; VictoriaLogs streams natively and ignores
// both PollInterval and LookbackMargin. LookbackMargin re-scans a trailing
// window behind the cursor on every ClickHouse poll so rows that land after
// the cursor advanced past their timestamp (ingestion lag, batched inserts)
// are still picked up; the provider's dedup set absorbs the resulting overlap.
type TailRequest struct {
	Query          string
	Language       models.QueryLanguage
	PollInterval   time.Duration
	LookbackMargin time.Duration
}

// TailEmitter receives a batch of freshly observed rows. Returning an error
// stops the tail (e.g. the client disconnected).
type TailEmitter func(rows []map[string]any) error

// LogTailer is an optional interface for providers that can stream logs as they
// are ingested. Providers that don't implement it are reported via
// ErrOperationNotSupported (same pattern as LogContextProvider).
type LogTailer interface {
	TailLogs(ctx context.Context, source *models.Source, req TailRequest, emit TailEmitter) error
}

func (s *Service) TailLogs(ctx context.Context, sourceID models.SourceID, req TailRequest, emit TailEmitter) error {
	source, provider, err := s.sourceWithConnection(ctx, sourceID)
	if err != nil {
		return err
	}
	tailer, ok := provider.(LogTailer)
	if !ok {
		return ErrOperationNotSupported
	}
	return tailer.TailLogs(ctx, source, req, emit)
}

// LogchefQLCompileRequest carries the raw LogchefQL query and the transport
// values needed to build an executable native query. Times are passed through
// as accepted by the HTTP handlers (they may be empty for preview-only
// translation); providers that bake the time range into the query interpret
// them, others ignore them.
type LogchefQLCompileRequest struct {
	Query     string
	StartTime string
	EndTime   string
	Timezone  string
	Limit     int
	// Interval is the request interval, the bucket window of a `by time`
	// key that has no window of its own.
	Interval string
	// AllowAggregation accepts an aggregation pipe. The default rejects it
	// with AGGREGATION_NOT_ALLOWED, for callers that need log rows.
	AllowAggregation bool
}

// CompiledLogchefQL is the result of compiling LogchefQL into a provider's
// native query language.
type CompiledLogchefQL struct {
	// Query is the executable native query: full SQL (with time range) for
	// ClickHouse when a complete time window is supplied, the WHERE-only SQL
	// otherwise; the LogsQL query for VictoriaLogs.
	Query string
	// FilterOnly is the WHERE-clause-only SQL for ClickHouse; for VictoriaLogs
	// it is Query without its aggregation pipes.
	FilterOnly string
	Language   models.QueryLanguage
	Valid      bool
	Error      *logchefql.ParseError
	Conditions []logchefql.FilterCondition
	FieldsUsed []string
	// Aggregation describes the result of an aggregated query. Nil for a
	// query that returns log rows.
	Aggregation *logchefql.AggregationInfo
	// Warnings note a query that compiles but may not match what it says.
	Warnings []string
}

// LogchefQLCompiler is an optional interface for providers that can compile
// LogchefQL into their native query language. Providers that don't implement it
// are reported via ErrOperationNotSupported.
//
// On a parse or build failure the implementation returns a non-nil
// CompiledLogchefQL (with Valid/Error populated from the parse pass) together
// with a non-nil error, so callers that only need the translation metadata (the
// translate endpoint) can render it while callers that require an executable
// query (the query endpoint) can surface the failure.
type LogchefQLCompiler interface {
	CompileLogchefQL(ctx context.Context, source *models.Source, req LogchefQLCompileRequest) (*CompiledLogchefQL, error)
}

func (s *Service) CompileLogchefQL(ctx context.Context, sourceID models.SourceID, req LogchefQLCompileRequest) (*CompiledLogchefQL, error) {
	source, err := s.loadSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	return s.CompileLogchefQLForSource(ctx, source, req)
}

func (s *Service) CompileLogchefQLForSource(ctx context.Context, source *models.Source, req LogchefQLCompileRequest) (*CompiledLogchefQL, error) {
	source, provider, err := s.connectSource(ctx, source)
	if err != nil {
		return nil, err
	}
	compiler, ok := provider.(LogchefQLCompiler)
	if !ok {
		return nil, ErrOperationNotSupported
	}
	source, err = s.compileSource(ctx, source, provider)
	if err != nil {
		return nil, err
	}
	return compiler.CompileLogchefQL(ctx, source, req)
}

// compileSource returns source with the column types that LogchefQL
// compilation needs. Share inspection fills with the source page, including
// its revision checks and short schema freshness TTL. Keep enrichment local so
// concurrent compiles never mutate the source.
func (s *Service) compileSource(ctx context.Context, source *models.Source, provider Provider) (*models.Source, error) {
	if !provider.Describe().LogchefQLNeedsColumns || len(source.Columns) > 0 {
		return source, nil
	}
	columns, err := s.compileColumns(ctx, source, provider)
	if err != nil {
		return nil, fmt.Errorf("resolve source schema for LogchefQL compilation: %w", err)
	}
	if len(columns) == 0 {
		return nil, fmt.Errorf("resolve source schema for LogchefQL compilation: schema is unavailable")
	}
	sourceCopy := *source
	sourceCopy.Columns = columns
	return &sourceCopy, nil
}

// compileColumns resolves the column types LogchefQL translation needs from the
// shared inspection cache. Compiling without types silently downgrades typed
// comparisons to string ones, so unavailable metadata is an error.
func (s *Service) compileColumns(ctx context.Context, source *models.Source, provider Provider) ([]models.ColumnInfo, error) {
	inspection, err := s.inspectionForSource(ctx, source, provider, false)
	if err != nil {
		return nil, err
	}
	if inspection != nil && inspection.Schema != nil {
		columns := make([]models.ColumnInfo, len(inspection.Schema.Fields))
		for i, field := range inspection.Schema.Fields {
			columns[i] = models.ColumnInfo{Name: field.Name, Type: field.Type}
		}
		return columns, nil
	}
	return nil, fmt.Errorf("schema is unavailable")
}

// EvaluateAlert runs an alert query for the lookback that ends at req.At. A
// LogchefQL condition is compiled first, at every evaluation, so live
// evaluation, the test route and backtest run the same native query.
func (s *Service) EvaluateAlert(ctx context.Context, sourceID models.SourceID, req AlertQueryRequest) (*models.QueryResult, error) {
	source, provider, err := s.sourceWithConnection(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	if models.NormalizeQueryLanguage(req.Language) != models.QueryLanguageLogchefQL {
		return provider.EvaluateAlert(ctx, source, req)
	}
	condition, err := s.compileAlertCondition(ctx, source, provider, req.Query, req.LookbackSeconds)
	if err != nil {
		return nil, err
	}
	req.Language, req.Query = condition.Language, condition.Query
	result, err := provider.EvaluateAlert(ctx, source, req)
	if err != nil {
		return nil, err
	}
	condition.nameGroups(result)
	return result, nil
}

func (s *Service) GetFieldValues(ctx context.Context, sourceID models.SourceID, req FieldValuesRequest) (*FieldValuesResult, error) {
	source, provider, err := s.sourceWithConnection(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	return provider.GetFieldValues(ctx, source, req)
}

func (s *Service) GetAllFieldValues(ctx context.Context, sourceID models.SourceID, req AllFieldValuesRequest) (AllFieldValuesResult, error) {
	source, provider, err := s.sourceWithConnection(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	return provider.GetAllFieldValues(ctx, source, req)
}

func (s *Service) InspectSource(ctx context.Context, sourceID models.SourceID) (*SourceInspection, error) {
	return s.inspectSource(ctx, sourceID, false)
}

func (s *Service) RefreshSourceInspection(ctx context.Context, sourceID models.SourceID) (*SourceInspection, error) {
	return s.inspectSource(ctx, sourceID, true)
}

func (s *Service) inspectSource(ctx context.Context, sourceID models.SourceID, refresh bool) (*SourceInspection, error) {
	source, provider, err := s.sourceWithConnection(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	return s.inspectionForSource(ctx, source, provider, refresh)
}

func (s *Service) InspectSourceActivity(ctx context.Context, sourceID models.SourceID) (*SourceActivity, error) {
	return s.inspectSourceActivity(ctx, sourceID, false)
}

func (s *Service) RefreshSourceActivity(ctx context.Context, sourceID models.SourceID) (*SourceActivity, error) {
	return s.inspectSourceActivity(ctx, sourceID, true)
}

func (s *Service) inspectSourceActivity(ctx context.Context, sourceID models.SourceID, refresh bool) (*SourceActivity, error) {
	source, provider, err := s.sourceWithConnection(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	return s.activityForSource(ctx, source, provider, refresh)
}

func (s *Service) RemoveSource(source *models.Source) error {
	provider, err := s.ProviderForSource(source)
	if err != nil {
		return err
	}
	lock := s.published.lockFor(source.ID)
	lock.Lock()
	defer lock.Unlock()
	s.published.rememberConnection(source.ID, nil)
	return provider.RemoveSource(source.ID)
}

// CachedSourceConnectionStatus returns the last health result without backend I/O.
func (s *Service) CachedSourceConnectionStatus(source *models.Source) bool {
	provider, err := s.ProviderForSource(source)
	if err != nil {
		return false
	}
	return provider.CachedSourceConnectionStatus(source.ID)
}

func (s *Service) ApplySourceMetadata(source *models.Source) error {
	if source == nil {
		return fmt.Errorf("source is required")
	}

	provider, err := s.ProviderForSource(source)
	if err != nil {
		return err
	}

	descriptor := provider.Describe()
	source.QueryLanguages = descriptor.QueryLanguages
	source.SavedQueryEditorModes = descriptor.SavedQueryEditorModes
	source.AlertEditorModes = descriptor.AlertEditorModes
	source.Capabilities = make([]string, len(descriptor.Capabilities))
	for i, capability := range descriptor.Capabilities {
		source.Capabilities[i] = string(capability)
	}
	return nil
}

func (s *Service) InitializeAllSources(ctx context.Context) error {
	sources, err := s.db.ListSources(ctx)
	if err != nil {
		return fmt.Errorf("list sources: %w", err)
	}

	for _, source := range sources {
		if source == nil {
			continue
		}

		s.log.Info("initializing datasource connection",
			"source_id", source.ID,
			"source_type", source.SourceType,
			"identity_key", source.IdentityKey)

		if err := s.InitializeSource(ctx, source); err != nil {
			s.log.Warn("failed to initialize datasource connection, continuing",
				"source_id", source.ID,
				"source_type", source.SourceType,
				"error", err)
		}
	}

	return nil
}

// StoreError is a metadata-store failure while a datasource operation loads
// its source. Its text is the store's own error, which can describe the
// database, so callers outside the trusted UI log it and show a generic
// message. A missing source is not a StoreError.
type StoreError struct {
	Err error
}

func (e *StoreError) Error() string { return e.Err.Error() }
func (e *StoreError) Unwrap() error { return e.Err }

// loadSource reads a source from the metadata store and marks a failure
// other than not-found as a StoreError.
func (s *Service) loadSource(ctx context.Context, sourceID models.SourceID) (*models.Source, error) {
	source, err := s.readSource(ctx, sourceID)
	if !errors.Is(err, models.ErrNotFound) {
		return source, err
	}
	if _, cached := s.cachedSourceIDs()[sourceID]; !cached {
		return nil, err
	}
	for {
		revision := s.published.revision(sourceID)
		source, err = s.readSource(ctx, sourceID)
		if !errors.Is(err, models.ErrNotFound) {
			return source, err
		}
		lock := s.published.lockFor(sourceID)
		lock.Lock()
		// The database read stays outside the lock. Retry it if a
		// publication changed the state seen by that read.
		if s.published.revision(sourceID) != revision {
			lock.Unlock()
			continue
		}
		s.evictSourceConnection(sourceID)
		lock.Unlock()
		return nil, err
	}
}

func (s *Service) readSource(ctx context.Context, sourceID models.SourceID) (*models.Source, error) {
	source, err := s.db.GetSource(ctx, sourceID)
	if err != nil && !errors.Is(err, models.ErrNotFound) {
		return nil, &StoreError{Err: err}
	}
	return source, err
}

func (s *Service) sourceAndProvider(ctx context.Context, sourceID models.SourceID) (*models.Source, Provider, error) {
	source, err := s.loadSource(ctx, sourceID)
	if err != nil {
		return nil, nil, err
	}

	provider, err := s.ProviderForSource(source)
	if err != nil {
		return nil, nil, err
	}

	return source, provider, nil
}

func (s *Service) sourceWithConnection(ctx context.Context, sourceID models.SourceID) (*models.Source, Provider, error) {
	source, err := s.loadSource(ctx, sourceID)
	if err != nil {
		return nil, nil, err
	}
	return s.connectSource(ctx, source)
}

func (s *Service) connectSource(ctx context.Context, source *models.Source) (*models.Source, Provider, error) {
	provider, err := s.ProviderForSource(source)
	if err != nil {
		return nil, nil, err
	}
	source, err = s.syncSourceConnection(ctx, source, provider)
	return source, provider, err
}
