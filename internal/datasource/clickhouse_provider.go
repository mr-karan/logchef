package datasource

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/logchefql"
	"github.com/mr-karan/logchef/internal/template"
	"github.com/mr-karan/logchef/pkg/models"
)

type ClickHouseProvider struct {
	manager *clickhouse.Manager
	log     *slog.Logger
}

func NewClickHouseProvider(manager *clickhouse.Manager, log *slog.Logger) *ClickHouseProvider {
	return &ClickHouseProvider{
		manager: manager,
		log:     log.With("component", "clickhouse_provider"),
	}
}

func (p *ClickHouseProvider) Type() models.SourceType {
	return models.SourceTypeClickHouse
}

func (p *ClickHouseProvider) Describe() Descriptor {
	return Descriptor{
		Capabilities: []Capability{
			CapabilitySchemaInspection,
			CapabilityHistogram,
			CapabilityFieldValues,
			CapabilitySourceInspection,
			CapabilityAISQLGeneration,
			CapabilityLogContext,
			CapabilityExports,
			CapabilityLiveTail,
			CapabilityLogchefQLAggregation,
		},
		QueryLanguages:        []models.QueryLanguage{models.QueryLanguageLogchefQL, models.QueryLanguageClickHouseSQL},
		SavedQueryEditorModes: []models.SavedQueryEditorMode{models.SavedQueryEditorModeBuilder, models.SavedQueryEditorModeNative},
		AlertEditorModes:      []models.AlertEditorMode{models.AlertEditorModeCondition, models.AlertEditorModeNative},
		LogchefQLNeedsColumns: true,
	}
}

func (p *ClickHouseProvider) PrepareSource(ctx context.Context, req *models.CreateSourceRequest) (*models.Source, error) {
	if req == nil {
		return nil, fmt.Errorf("create source request is required")
	}

	if err := ValidateCommonSourceFields(req.Name, req.Description, req.TTLDays); err != nil {
		return nil, err
	}

	conn, err := p.connectionFromConfig(req.Connection)
	if err != nil {
		return nil, err
	}
	if err := validateClickHouseConnection("connection.", true, conn.Host, conn.Database, conn.TableName); err != nil {
		return nil, err
	}

	metaTSField := strings.TrimSpace(req.MetaTSField)
	if metaTSField == "" {
		metaTSField = "timestamp"
	}
	if metaTSField == "" {
		return nil, &ValidationError{Field: "meta_ts_field", Message: "meta timestamp field is required"}
	}
	if !IsValidIdentifier(metaTSField) {
		return nil, &ValidationError{Field: "meta_ts_field", Message: "meta timestamp field contains invalid characters"}
	}

	metaSeverityField := strings.TrimSpace(req.MetaSeverityField)
	if metaSeverityField != "" && !IsValidIdentifier(metaSeverityField) {
		return nil, &ValidationError{Field: "meta_severity_field", Message: "meta severity field contains invalid characters"}
	}

	source := &models.Source{
		Name:              req.Name,
		MetaIsAutoCreated: req.MetaIsAutoCreated,
		SourceType:        models.SourceTypeClickHouse,
		MetaTSField:       metaTSField,
		MetaSeverityField: metaSeverityField,
		Connection:        conn,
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

	client, err := p.manager.CreateTemporaryClient(ctx, source)
	if err != nil {
		return nil, &ValidationError{Field: "connection", Message: "Failed to connect to the database", Err: err}
	}
	defer client.Close()

	if req.MetaIsAutoCreated {
		schemaToExecute := req.Schema
		if schemaToExecute == "" {
			schemaToExecute = models.OTELLogsTableSchema
			schemaToExecute = strings.ReplaceAll(schemaToExecute, "{{database_name}}", conn.Database)
			schemaToExecute = strings.ReplaceAll(schemaToExecute, "{{table_name}}", conn.TableName)
			if req.TTLDays >= 0 {
				schemaToExecute = strings.ReplaceAll(schemaToExecute, "{{ttl_day}}", strconv.Itoa(req.TTLDays))
			} else {
				schemaToExecute = strings.ReplaceAll(schemaToExecute, " TTL toDateTime(timestamp) + INTERVAL {{ttl_day}} DAY", "")
			}
		}

		if _, err := client.Query(ctx, schemaToExecute); err != nil {
			return nil, &ValidationError{Field: "connection.table_name", Message: "Failed to create table in ClickHouse", Err: err}
		}
	} else {
		if err := client.Ping(ctx, conn.Database, conn.TableName); err != nil {
			return nil, &ValidationError{Field: "connection.table_name", Message: fmt.Sprintf("Table '%s.%s' not found", conn.Database, conn.TableName), Err: err}
		}
		if err := p.validateColumnTypes(ctx, client, conn.Database, conn.TableName, metaTSField, metaSeverityField); err != nil {
			return nil, err
		}
	}

	return source, nil
}

func (p *ClickHouseProvider) ValidateConnection(ctx context.Context, req *models.ValidateConnectionRequest) (*models.ConnectionValidationResult, error) {
	if req == nil {
		return nil, fmt.Errorf("validate connection request is required")
	}

	conn, err := p.connectionFromConfig(req.Connection)
	if err != nil {
		return nil, err
	}
	if err := validateClickHouseConnection("", false, conn.Host, conn.Database, conn.TableName); err != nil {
		return nil, err
	}

	tempSource := &models.Source{SourceType: models.SourceTypeClickHouse, Connection: conn}
	client, err := p.manager.CreateTemporaryClient(ctx, tempSource)
	if err != nil {
		return nil, &ValidationError{Field: "connection", Message: "Failed to connect to the database", Err: err}
	}
	defer client.Close()

	if strings.TrimSpace(req.TimestampField) != "" {
		if strings.TrimSpace(conn.TableName) == "" {
			return nil, &ValidationError{Field: "table_name", Message: "table name is required to validate columns"}
		}
		if !IsValidIdentifier(strings.TrimSpace(req.TimestampField)) {
			return nil, &ValidationError{Field: "timestamp_field", Message: "timestamp field contains invalid characters"}
		}
		if strings.TrimSpace(req.SeverityField) != "" && !IsValidIdentifier(strings.TrimSpace(req.SeverityField)) {
			return nil, &ValidationError{Field: "severity_field", Message: "severity field contains invalid characters"}
		}
		if err := client.Ping(ctx, conn.Database, conn.TableName); err != nil {
			return nil, &ValidationError{Field: "table_name", Message: fmt.Sprintf("Connection successful, but table '%s.%s' not found or inaccessible", conn.Database, conn.TableName), Err: err}
		}
		if err := p.validateColumnTypes(ctx, client, conn.Database, conn.TableName, strings.TrimSpace(req.TimestampField), strings.TrimSpace(req.SeverityField)); err != nil {
			return nil, err
		}
		return &models.ConnectionValidationResult{Message: "Connection and column types validated successfully"}, nil
	}

	if strings.TrimSpace(conn.TableName) != "" {
		if err := client.Ping(ctx, conn.Database, conn.TableName); err != nil {
			return nil, &ValidationError{Field: "table_name", Message: fmt.Sprintf("Connection successful, but table '%s.%s' not found or inaccessible", conn.Database, conn.TableName), Err: err}
		}
	}

	return &models.ConnectionValidationResult{Message: "Connection successful"}, nil
}

// keepStoredPassword fills a blank password from storage. API responses never
// include the password, so edit flows send it blank to mean "keep the existing
// one". A blank username means auth was turned off, so the stored password is
// dropped too. The stored password is only reused for the same host, username
// and TLS setting: it must never be sent to a server the caller just named, or
// in plaintext where it went over TLS.
func keepStoredPassword(conn *models.ConnectionInfo, stored models.ConnectionInfo) error {
	if conn.Password != "" || conn.Username == "" {
		return nil
	}
	if conn.Host != stored.Host || conn.Username != stored.Username || conn.TLSEnable != stored.TLSEnable {
		return &ValidationError{Field: "connection.password", Message: "Enter the password again: the host, username or TLS setting changed"}
	}
	conn.Password = stored.Password
	return nil
}

func (p *ClickHouseProvider) UpdateSource(ctx context.Context, source *models.Source, req *models.UpdateSourceRequest) (*SourceUpdateResult, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}
	if req == nil {
		return nil, fmt.Errorf("update source request is required")
	}

	changed, err := ApplyCommonSourceUpdates(source, req)
	if err != nil {
		return nil, err
	}

	metaChanged := req.MetaTSField != nil || req.MetaSeverityField != nil
	connectionChanged := req.HasConnectionChanges()
	var client *clickhouse.Client

	if connectionChanged {
		conn, err := p.connectionFromConfig(req.Connection)
		if err != nil {
			return nil, err
		}
		if err := keepStoredPassword(&conn, source.Connection); err != nil {
			return nil, err
		}
		if err := validateClickHouseConnection("connection.", true, conn.Host, conn.Database, conn.TableName); err != nil {
			return nil, err
		}

		tempSource := &models.Source{SourceType: models.SourceTypeClickHouse, Connection: conn}
		client, err = p.manager.CreateTemporaryClient(ctx, tempSource)
		if err != nil {
			return nil, &ValidationError{Field: "connection", Message: "Failed to connect with new credentials", Err: err}
		}
		defer client.Close()

		if err := client.Ping(ctx, conn.Database, conn.TableName); err != nil {
			return nil, &ValidationError{
				Field:   "connection",
				Message: fmt.Sprintf("Table '%s.%s' not accessible with new credentials", conn.Database, conn.TableName),
				Err:     err,
			}
		}

		source.Connection = conn
		changed = true
	}

	if metaChanged || connectionChanged {
		if client == nil {
			client, err = p.manager.CreateTemporaryClient(ctx, source)
			if err != nil {
				return nil, fmt.Errorf("get connection for source %d: %w", source.ID, err)
			}
			defer client.Close()
		}

		if err := p.validateColumnTypes(ctx, client, source.Connection.Database, source.Connection.TableName, source.MetaTSField, source.MetaSeverityField); err != nil {
			return nil, err
		}
	}

	if err := source.SyncConnectionConfig(); err != nil {
		return nil, err
	}

	return &SourceUpdateResult{
		Source:       source,
		Changed:      changed,
		Reinitialize: connectionChanged,
	}, nil
}

func (p *ClickHouseProvider) PopulateSourceDetails(ctx context.Context, source *models.Source) error {
	if source == nil {
		return fmt.Errorf("source is required")
	}

	source.Columns = nil
	source.Schema = ""
	source.Engine = ""
	source.EngineParams = nil
	source.SortKeys = nil

	if !source.IsConnected {
		return nil
	}

	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		p.log.Warn("failed to get clickhouse connection for source details", "source_id", source.ID, "error", err)
		return nil
	}
	defer release()

	tableInfo, err := client.GetTableInfo(ctx, source.Connection.Database, source.Connection.TableName)
	if err != nil {
		p.log.Warn("failed to get clickhouse table info", "source_id", source.ID, "error", err)
		return nil
	}

	source.Columns = tableInfo.Columns
	source.Schema = tableInfo.CreateQuery
	source.Engine = tableInfo.Engine
	source.EngineParams = tableInfo.EngineParams
	source.SortKeys = tableInfo.SortKeys
	return nil
}

func (p *ClickHouseProvider) QueryLogs(ctx context.Context, source *models.Source, req QueryRequest) (*models.QueryResult, error) {
	client, release, sql, opts, err := p.buildQuery(source, req)
	if err != nil {
		return nil, err
	}
	defer release()
	result, err := client.QueryWithOptions(ctx, sql, opts)
	return result, queryError(req, err)
}

// queryError explains the bounds of an aggregated query.
func queryError(req QueryRequest, err error) error {
	if err == nil || req.Aggregation == nil {
		return err
	}
	return clickhouse.AggregationError(err)
}

// QueryLogsStream executes the query and streams rows into w instead of
// buffering the full result set. It uses the same limit policy, warnings, and
// query settings as QueryLogs, so the streamed response is equivalent to the
// buffered one — only the server-side memory profile differs (bounded, since no
// []map result slice is materialized). The soft response-byte budget
// (MaxResponseBytes) is intentionally not applied on the streaming path: it was
// a memory mitigation for the buffered []map, which streaming removes; row
// count is still bounded by the applied limit / max_result_rows.
func (p *ClickHouseProvider) QueryLogsStream(ctx context.Context, source *models.Source, req QueryRequest, w StreamWriter) (models.QueryStats, error) {
	client, release, sql, opts, err := p.buildQuery(source, req)
	if err != nil {
		return models.QueryStats{}, err
	}
	defer release()
	// Warnings are known at build time (LIMIT_APPLIED / LIMIT_CAPPED); deliver
	// them up front so the writer can emit them alongside the streamed body.
	w.SetWarnings(opts.Warnings)
	stats, err := client.QueryStream(ctx, sql, opts, w)
	return stats, queryError(req, err)
}

// buildQuery resolves the source's ClickHouse connection and builds the raw
// query with the caller's limit policy, returning the connection, the built
// SQL, and the execution options (settings, limit, warnings) shared by the
// buffered and streaming query paths.
func (p *ClickHouseProvider) buildQuery(source *models.Source, req QueryRequest) (client *clickhouse.Client, release func(), sql string, opts clickhouse.QueryOptions, err error) {
	if source == nil {
		return nil, nil, "", clickhouse.QueryOptions{}, fmt.Errorf("source is required")
	}

	if req.QueryTimeout == nil {
		defaultTimeout := models.DefaultQueryTimeoutSeconds
		req.QueryTimeout = &defaultTimeout
	}

	client, release, err = p.manager.AcquireConnection(source.ID)
	if err != nil {
		return nil, nil, "", clickhouse.QueryOptions{}, fmt.Errorf("error getting database connection for source %d: %w", source.ID, err)
	}

	qb := client.QueryBuilder(source.GetFullTableName(), req.MaxLimit)
	buildResult, err := qb.BuildRawQueryWithLimitPolicy(req.RawQuery, req.Limit, req.DefaultLimit, req.MaxLimit)
	if err != nil {
		release()
		return nil, nil, "", clickhouse.QueryOptions{}, &clickhouse.ValidationError{Message: err.Error()}
	}

	opts = buildResult.QueryOptions(*req.QueryTimeout)
	opts.MaxResponseBytes = req.MaxResponseBytes
	opts.Warnings = queryWarningsForBuildResult(buildResult, req.Aggregation != nil)
	if req.Aggregation != nil {
		opts.AggregationMaxMemoryBytes = req.AggregationMaxMemoryBytes
		if opts.AggregationMaxMemoryBytes <= 0 {
			opts.AggregationMaxMemoryBytes = DefaultAggregationMaxMemoryBytes
		}
	}
	return client, release, buildResult.SQL, opts, nil
}

// An aggregated result gets no LIMIT_APPLIED: the row probe proves a cut, and
// stats.truncation reports it (RFC 0005, "Limits and failure modes").
func queryWarningsForBuildResult(result clickhouse.QueryBuildResult, aggregated bool) []models.QueryWarning {
	warnings := make([]models.QueryWarning, 0, 2)
	if result.LimitAdded && !aggregated {
		warnings = append(warnings, models.QueryWarning{
			Code:    "LIMIT_APPLIED",
			Message: fmt.Sprintf("Showing first %d rows. Use download for larger results.", result.AppliedLimit),
		})
	}
	if result.LimitCapped {
		warnings = append(warnings, models.QueryWarning{
			Code:    "LIMIT_CAPPED",
			Message: fmt.Sprintf("Result limit capped at %d rows.", result.AppliedLimit),
		})
	}
	return warnings
}

func (p *ClickHouseProvider) GetSourceSchema(ctx context.Context, source *models.Source) ([]models.ColumnInfo, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}

	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		return nil, fmt.Errorf("error getting database connection for source %d: %w", source.ID, err)
	}
	defer release()

	tableInfo, err := client.GetTableInfo(ctx, source.Connection.Database, source.Connection.TableName)
	if err != nil {
		return nil, fmt.Errorf("error retrieving schema for source %d: %w", source.ID, err)
	}

	return tableInfo.Columns, nil
}

func (p *ClickHouseProvider) Histogram(ctx context.Context, source *models.Source, req HistogramRequest) (*HistogramResult, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}
	if source.MetaTSField == "" {
		return nil, fmt.Errorf("source %d does not have a timestamp field configured", source.ID)
	}
	if req.Query == "" {
		return nil, fmt.Errorf("query parameter is required for histogram data")
	}
	if req.QueryTimeout == nil {
		defaultTimeout := models.DefaultQueryTimeoutSeconds
		req.QueryTimeout = &defaultTimeout
	}

	window, err := parseTimeWindow(req.Window)
	if err != nil {
		return nil, err
	}

	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		return nil, fmt.Errorf("error getting database connection for source %d: %w", source.ID, err)
	}
	defer release()

	result, err := client.GetHistogramData(ctx, source.GetFullTableName(), source.MetaTSField, clickhouse.HistogramParams{
		Window:       window,
		Query:        req.Query,
		GroupBy:      req.GroupBy,
		Timezone:     req.Timezone,
		QueryTimeout: req.QueryTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("error generating histogram for source %d: %w", source.ID, err)
	}

	data := make([]HistogramBucket, 0, len(result.Data))
	for _, row := range result.Data {
		data = append(data, HistogramBucket{
			Bucket:     row.Bucket,
			LogCount:   row.LogCount,
			GroupValue: row.GroupValue,
			IsOther:    row.IsOther,
			IsNull:     row.IsNull,
		})
	}

	return &HistogramResult{
		Granularity: result.Granularity,
		Data:        data,
		Notice:      result.Notice,
	}, nil
}

func (p *ClickHouseProvider) GetFieldValues(ctx context.Context, source *models.Source, req FieldValuesRequest) (*FieldValuesResult, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}
	filter, err := fieldValuesFilter(req.QueryText, req.ParsedFilter)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.TimestampField) == "" {
		req.TimestampField = source.MetaTSField
	}

	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to source %d: %w", source.ID, err)
	}
	defer release()

	result, err := client.GetFieldDistinctValues(ctx, source.Connection.Database, source.Connection.TableName, clickhouse.FieldValuesParams{
		FieldName:      req.FieldName,
		FieldType:      req.FieldType,
		TimestampField: req.TimestampField,
		StartTime:      req.StartTime,
		EndTime:        req.EndTime,
		Timezone:       req.Timezone,
		Limit:          req.Limit,
		Timeout:        req.Timeout,
		LogchefQL:      filter.Text(),
		ParsedFilter:   filter,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to get field values: %w", err)
	}

	values := make([]FieldValueInfo, 0, len(result.Values))
	for _, value := range result.Values {
		values = append(values, FieldValueInfo{
			Value: value.Value,
			Count: value.Count,
		})
	}

	return &FieldValuesResult{
		FieldName:        result.FieldName,
		FieldType:        result.FieldType,
		IsLowCardinality: result.IsLowCard,
		Values:           values,
		TotalDistinct:    result.TotalDistinct,
	}, nil
}

// fieldValuesFilter reads a field-values filter as LogchefQL, which ClickHouse
// does whatever query_language the request names, and keeps the part in front
// of an aggregation pipe.
func fieldValuesFilter(query string, parsed *logchefql.FieldFilter) (*logchefql.FieldFilter, error) {
	if parsed != nil && parsed.Text() == query {
		return parsed, nil
	}
	filter, perr := logchefql.ParseFieldFilter(query)
	if perr != nil {
		return nil, &ValidationError{Field: "query", Message: "invalid filter: " + perr.Message}
	}
	return filter, nil
}

func (p *ClickHouseProvider) GetAllFieldValues(ctx context.Context, source *models.Source, req AllFieldValuesRequest) (AllFieldValuesResult, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}
	filter, err := fieldValuesFilter(req.QueryText, req.ParsedFilter)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.TimestampField) == "" {
		req.TimestampField = source.MetaTSField
	}

	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to source %d: %w", source.ID, err)
	}
	defer release()

	result, err := client.GetAllFilterableFieldValues(ctx, source.Connection.Database, source.Connection.TableName, clickhouse.AllFieldValuesParams{
		TimestampField: req.TimestampField,
		StartTime:      req.StartTime,
		EndTime:        req.EndTime,
		Timezone:       req.Timezone,
		Limit:          req.Limit,
		Timeout:        req.Timeout,
		LogchefQL:      filter.Text(),
		ParsedFilter:   filter,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to get field values: %w", err)
	}

	mapped := make(AllFieldValuesResult, len(result))
	for fieldName, fieldResult := range result {
		if fieldResult == nil {
			continue
		}
		values := make([]FieldValueInfo, 0, len(fieldResult.Values))
		for _, value := range fieldResult.Values {
			values = append(values, FieldValueInfo{
				Value: value.Value,
				Count: value.Count,
			})
		}
		mapped[fieldName] = &FieldValuesResult{
			FieldName:        fieldResult.FieldName,
			FieldType:        fieldResult.FieldType,
			IsLowCardinality: fieldResult.IsLowCard,
			Values:           values,
			TotalDistinct:    fieldResult.TotalDistinct,
			Error:            fieldResult.Error,
		}
	}

	return mapped, nil
}

func (p *ClickHouseProvider) InspectSource(ctx context.Context, source *models.Source) (*SourceInspection, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}

	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get client for source %d: %w", source.ID, err)
	}
	defer release()

	tableInfo, err := client.GetTableInfo(ctx, source.Connection.Database, source.Connection.TableName)
	if err != nil {
		return nil, fmt.Errorf("inspect table metadata: %w", err)
	}
	ttlExpr := extractTTLFromTableInfo(ctx, client, tableInfo)
	var tableStats *clickhouse.TableStat
	if tableInfo == nil || tableInfo.Engine != "View" {
		statsDB, statsTable := getStatsTableLocation(source, tableInfo)
		var statsErr error
		tableStats, statsErr = client.TableStats(ctx, statsDB, statsTable)
		if statsErr != nil {
			p.log.Warn("failed to inspect table storage", "source_id", source.ID, "error", statsErr)
		}
	}
	return &SourceInspection{
		Details: buildClickHouseInspectionDetails(source, tableInfo),
		Storage: buildClickHouseStorageMetrics(tableStats),
		Schema:  mapClickHouseSchemaInspection(tableInfo, source, ttlExpr),
	}, nil
}

func (p *ClickHouseProvider) InspectSourceActivity(ctx context.Context, source *models.Source) (*SourceActivity, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}
	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		return nil, fmt.Errorf("get client for source %d: %w", source.ID, err)
	}
	defer release()
	info, err := client.GetTableInfo(ctx, source.Connection.Database, source.Connection.TableName)
	if err != nil {
		return nil, fmt.Errorf("inspect activity table metadata: %w", err)
	}
	allow, enforceScanLimits := canInspectSourceActivity(source, info)
	if !allow {
		return nil, ErrSourceActivityUnavailable
	}
	database, table := getStatsTableLocation(source, info)
	var opts clickhouse.IngestionStatsOptions
	if enforceScanLimits {
		opts.EnforceScanLimits = true
		if source.Connection.Activity != nil {
			opts.MaxRowsToRead = source.Connection.Activity.MaxRowsToRead
			opts.MaxBytesToRead = source.Connection.Activity.MaxBytesToRead
		}
	}
	stats, err := client.IngestionStatsWithOptions(ctx, database, table, source.MetaTSField, opts)
	if err != nil {
		return nil, classifyActivityError(err, enforceScanLimits)
	}
	return mapActivityStats(stats), nil
}

// classifyActivityError maps a cap on an activity query to
// ErrSourceActivityLimitExceeded. A timeout counts as a cap only for an
// opted-in View, which runs under a fixed time limit; on other sources it stays
// a timeout, which callers report as retryable.
func classifyActivityError(err error, enforceScanLimits bool) error {
	if clickhouse.IsReadLimitExceededError(err) || (enforceScanLimits && clickhouse.IsTimeoutError(err)) {
		return fmt.Errorf("%w: %w", ErrSourceActivityLimitExceeded, err)
	}
	return err
}

func canInspectSourceActivity(source *models.Source, info *clickhouse.TableInfo) (allow, enforceScanLimits bool) {
	if source == nil || info == nil {
		return false, false
	}
	if hasLeadingTimestampSortKey(info, source.MetaTSField) {
		return true, false
	}
	if info.Engine == "View" && source.Connection.Activity != nil && source.Connection.Activity.AllowView {
		return true, true
	}
	return false, false
}

func hasLeadingTimestampSortKey(info *clickhouse.TableInfo, timestamp string) bool {
	if info == nil || len(info.SortKeys) == 0 || strings.TrimSpace(timestamp) == "" {
		return false
	}
	return strings.Trim(strings.TrimSpace(info.SortKeys[0]), "`") == strings.Trim(strings.TrimSpace(timestamp), "`")
}

// Alerts read a single value; these bounds stop a query such as
// SELECT * FROM logs from buffering the whole table.
const (
	alertMaxRows          = 100
	alertMaxResponseBytes = 1 << 20
)

// formatAlertQuery is the one ClickHouse alert SQL check, shared by save-time
// validation and evaluation so both accept and run the same statement. An
// alert compares a value its query computed, so SETTINGS that let ClickHouse
// end the query early without an error are rejected.
func formatAlertQuery(raw string) (string, error) {
	query, err := clickhouse.FormatSelectQuery(raw)
	if err != nil {
		return "", &ValidationError{Field: "query", Message: "invalid alert query", Err: err}
	}
	if clickhouse.SettingsMayCut(query) {
		return "", &ValidationError{Field: "query", Message: "the alert query's SETTINGS can end it early without an error, so its value may be wrong. Set every overflow mode to 'throw' and leave out max_result_rows, max_result_bytes, limit, offset and skip_unavailable_shards"}
	}
	return query, nil
}

// alertSampleTo ends the fixed window that save-time validation renders the
// time macros with. Any window works: validation checks the statement, not
// its result.
var alertSampleTo = time.Date(2000, time.January, 1, 1, 0, 0, 0, time.UTC)

// renderAlertQuery is the one path from stored alert SQL to the statement
// that runs: it expands the built-in macros for the window [from, to) and
// then applies formatAlertQuery. Validation and evaluation both call it, so
// a query that saves also runs. A query that names no macro skips the
// template step, so alert SQL saved before macros, which may hold "{{" text
// in a string, runs as it did. A user variable has no value and is refused
// up front, because an optional block would otherwise drop its clause.
func renderAlertQuery(source *models.Source, query string, from, to time.Time) (string, error) {
	names := template.ReferencedNames(query)
	if !slices.ContainsFunc(names, template.HasBuiltinPrefix) {
		return formatAlertQuery(query)
	}
	for _, name := range names {
		if !template.HasBuiltinPrefix(name) {
			return "", &ValidationError{Field: "query", Message: "invalid alert query", Err: fmt.Errorf("{{%s}} has no value: an alert takes no variables", name)}
		}
	}
	rendered, err := template.ClickHouseSQL.Substitute(query, nil, template.Builtins{
		From: &from, To: &to, TimestampColumn: source.MetaTSField,
	})
	if err != nil {
		return "", &ValidationError{Field: "query", Message: "invalid alert query", Err: err}
	}
	return formatAlertQuery(rendered)
}

// ReplayError is the reason an alert query cannot be run for a past instant.
type ReplayError struct {
	Reason string
}

func (e *ReplayError) Error() string { return e.Reason }

// alertTimeMacros are the built-ins that put the evaluation window into
// alert SQL.
var alertTimeMacros = []string{"__from", "__to", "__time_filter"}

// CheckAlertReplayable reports whether EvaluateAlert reads the window that
// ends at At, so that a backtest can run the query for past instants. A
// LogsQL query always does: the provider owns the window. ClickHouse SQL
// does only when it names a time macro and reads no current-time function
// such as now(). It returns *ReplayError when the query cannot be replayed,
// and the validation error of a query that would not run at all.
func CheckAlertReplayable(source *models.Source, language models.QueryLanguage, query string) error {
	if models.NormalizeQueryLanguage(language) != models.QueryLanguageClickHouseSQL {
		return nil
	}
	rendered, err := renderAlertQuery(source, query, alertSampleTo.Add(-time.Hour), alertSampleTo)
	if err != nil {
		return err
	}
	current, err := clickhouse.ReadsCurrentTime(rendered)
	if err != nil {
		return &ValidationError{Field: "query", Message: "invalid alert query", Err: err}
	}
	if current {
		return &ReplayError{Reason: "This query reads the current time. Replace the time filter with {{__time_filter}} to backtest it."}
	}
	if !slices.ContainsFunc(template.ReferencedNames(query), func(name string) bool { return slices.Contains(alertTimeMacros, name) }) {
		return &ReplayError{Reason: "This query has no time window. Add {{__time_filter}} to its WHERE clause to backtest it."}
	}
	return nil
}

func (p *ClickHouseProvider) EvaluateAlert(ctx context.Context, source *models.Source, req AlertQueryRequest) (*models.QueryResult, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}
	if language := models.NormalizeQueryLanguage(req.Language); language != "" && language != models.QueryLanguageClickHouseSQL {
		return nil, fmt.Errorf("clickhouse alerts require %q, got %q", models.QueryLanguageClickHouseSQL, language)
	}
	if req.At.IsZero() {
		return nil, fmt.Errorf("alert evaluation needs the instant it stands for")
	}
	query, err := renderAlertQuery(source, req.Query, req.At.Add(-time.Duration(req.LookbackSeconds)*time.Second), req.At)
	if err != nil {
		return nil, err
	}
	if req.QueryTimeout == nil {
		defaultTimeout := models.DefaultQueryTimeoutSeconds
		req.QueryTimeout = &defaultTimeout
	}

	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		return nil, fmt.Errorf("error getting database connection for source %d: %w", source.ID, err)
	}
	defer release()

	result, err := client.QueryWithOptions(ctx, query, clickhouse.QueryOptions{
		TimeoutSeconds:   req.QueryTimeout,
		MaxRows:          alertMaxRows,
		MaxResponseBytes: alertMaxResponseBytes,
	})
	if err != nil {
		return nil, err
	}
	// An alert reads the first row, and a result limit only cuts rows after
	// the first block. An empty truncated result would read as value 0 and
	// drive the alert state.
	if result.Stats.Truncation != models.TruncationNone && len(result.Logs) == 0 {
		return nil, fmt.Errorf("alert query's first row exceeds the %d byte result limit", alertMaxResponseBytes)
	}
	return result, nil
}

func (p *ClickHouseProvider) InitializeSource(ctx context.Context, source *models.Source) error {
	return p.manager.AddSource(ctx, source)
}

func (p *ClickHouseProvider) CacheSourceConnection(ctx context.Context, source *models.Source) error {
	install, discard, err := p.prepareSourceConnection(ctx, source, false)
	if err != nil {
		return err
	}
	defer discard()
	return install()
}

func (p *ClickHouseProvider) prepareSourceConnection(ctx context.Context, source *models.Source, verify bool) (install func() error, discard func(), err error) {
	if verify {
		// New sources still dial on first use. A replacement must connect
		// before it can displace an existing pool.
		_, err := p.manager.GetConnection(source.ID)
		verify = err == nil
	}
	client, err := p.manager.PrepareSource(ctx, source, verify)
	if err != nil {
		return nil, nil, err
	}
	return func() error {
			if err := p.manager.ReplaceSource(client); err != nil {
				return err
			}
			client = nil
			return nil
		}, func() {
			if client != nil {
				_ = client.Close()
			}
		}, nil
}

func (p *ClickHouseProvider) CachedSourceIDs() []models.SourceID {
	return p.manager.CachedSourceIDs()
}

func (p *ClickHouseProvider) RemoveSource(sourceID models.SourceID) error {
	return p.manager.RemoveSource(sourceID)
}

// CachedSourceConnectionStatus returns the manager's last health result without backend I/O.
func (p *ClickHouseProvider) CachedSourceConnectionStatus(sourceID models.SourceID) bool {
	return p.manager.CachedSourceConnectionStatus(sourceID)
}

func (p *ClickHouseProvider) CheckSourceConnectionStatus(ctx context.Context, source *models.Source) bool {
	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		return false
	}
	defer release()
	return client.Ping(ctx, source.Connection.Database, source.Connection.TableName) == nil
}

func (p *ClickHouseProvider) connectionFromConfig(raw json.RawMessage) (models.ConnectionInfo, error) {
	var conn models.ConnectionInfo
	if len(raw) == 0 {
		return conn, &ValidationError{Field: "connection", Message: "connection is required"}
	}
	if err := json.Unmarshal(raw, &conn); err != nil {
		return conn, &ValidationError{Field: "connection", Message: "invalid clickhouse connection payload", Err: err}
	}
	if err := conn.Settings.Validate(); err != nil {
		return conn, &ValidationError{Field: "connection.settings", Message: err.Error()}
	}
	if err := conn.Activity.Validate(); err != nil {
		return conn, &ValidationError{Field: "connection.activity", Message: err.Error()}
	}
	conn.Activity = conn.Activity.Normalized()
	return conn, nil
}

func (p *ClickHouseProvider) validateColumnTypes(ctx context.Context, client *clickhouse.Client, database, tableName, tsField, severityField string) error {
	tsQuery := fmt.Sprintf(
		`SELECT type FROM system.columns WHERE database = '%s' AND table = '%s' AND name = '%s'`,
		database, tableName, tsField,
	)
	tsResult, err := client.Query(ctx, tsQuery)
	if err != nil {
		p.log.Error("failed to query timestamp column type during validation", "error", err, "database", database, "table", tableName, "ts_field", tsField)
		return &ValidationError{Field: "meta_ts_field", Message: "Failed to query timestamp column type", Err: err}
	}
	if len(tsResult.Logs) == 0 {
		return &ValidationError{Field: "meta_ts_field", Message: fmt.Sprintf("Timestamp field '%s' not found in table '%s.%s'", tsField, database, tableName)}
	}
	tsType, ok := tsResult.Logs[0]["type"].(string)
	if !ok {
		return &ValidationError{Field: "meta_ts_field", Message: fmt.Sprintf("Failed to determine type of timestamp field '%s'", tsField)}
	}
	if !strings.HasPrefix(tsType, "DateTime") {
		return &ValidationError{Field: "meta_ts_field", Message: fmt.Sprintf("Timestamp field '%s' must be DateTime or DateTime64, found %s", tsField, tsType)}
	}

	if severityField == "" {
		return nil
	}

	sevQuery := fmt.Sprintf(
		`SELECT type FROM system.columns WHERE database = '%s' AND table = '%s' AND name = '%s'`,
		database, tableName, severityField,
	)
	sevResult, err := client.Query(ctx, sevQuery)
	if err != nil {
		p.log.Error("failed to query severity column type during validation", "error", err, "database", database, "table", tableName, "severity_field", severityField)
		return &ValidationError{Field: "meta_severity_field", Message: "Failed to query severity column type", Err: err}
	}
	if len(sevResult.Logs) == 0 {
		return &ValidationError{Field: "meta_severity_field", Message: fmt.Sprintf("Severity field '%s' not found in table '%s.%s'", severityField, database, tableName)}
	}
	sevType, ok := sevResult.Logs[0]["type"].(string)
	if !ok {
		return &ValidationError{Field: "meta_severity_field", Message: fmt.Sprintf("Failed to determine type of severity field '%s'", severityField)}
	}
	if sevType != "String" && !strings.Contains(sevType, "LowCardinality(String)") {
		return &ValidationError{Field: "meta_severity_field", Message: fmt.Sprintf("Severity field '%s' must be String or LowCardinality(String), found %s", severityField, sevType)}
	}

	return nil
}

func parseTimeWindow(window string) (clickhouse.TimeWindow, error) {
	windowMap := map[string]clickhouse.TimeWindow{
		"1s": clickhouse.TimeWindow1s, "5s": clickhouse.TimeWindow5s,
		"10s": clickhouse.TimeWindow10s, "15s": clickhouse.TimeWindow15s, "30s": clickhouse.TimeWindow30s,
		"1m": clickhouse.TimeWindow1m, "5m": clickhouse.TimeWindow5m,
		"10m": clickhouse.TimeWindow10m, "15m": clickhouse.TimeWindow15m, "30m": clickhouse.TimeWindow30m,
		"1h": clickhouse.TimeWindow1h, "2h": clickhouse.TimeWindow2h, "3h": clickhouse.TimeWindow3h,
		"6h": clickhouse.TimeWindow6h, "12h": clickhouse.TimeWindow12h,
		"24h": clickhouse.TimeWindow24h, "1d": clickhouse.TimeWindow24h,
	}

	if tw, ok := windowMap[window]; ok {
		return tw, nil
	}
	return "", &ValidationError{Field: "window", Message: fmt.Sprintf("invalid histogram window: %s", window)}
}

func extractTTLFromTableInfo(ctx context.Context, client *clickhouse.Client, tableInfo *clickhouse.TableInfo) string {
	if tableInfo == nil || tableInfo.CreateQuery == "" {
		return ""
	}

	if tableInfo.Engine == "Distributed" && len(tableInfo.EngineParams) >= 3 {
		localDB, localTable := tableInfo.EngineParams[1], tableInfo.EngineParams[2]
		localTableInfo, err := client.GetTableInfo(ctx, localDB, localTable)
		if err == nil && localTableInfo != nil {
			return extractTTLFromCreateQuery(localTableInfo.CreateQuery)
		}
		return ""
	}
	return extractTTLFromCreateQuery(tableInfo.CreateQuery)
}

func extractTTLFromCreateQuery(createQuery string) string {
	if createQuery == "" {
		return ""
	}

	ttlIndex := strings.Index(strings.ToUpper(createQuery), " TTL ")
	if ttlIndex == -1 {
		return ""
	}

	return parseTTLExpression(createQuery[ttlIndex+5:])
}

// parseTTLExpression returns the rules of a TTL clause that delete rows. It
// leaves out TO DISK and TO VOLUME rules, which move data, and the table
// settings after the clause.
func parseTTLExpression(ttlPart string) string {
	var (
		rules []string
		start int
		moves bool
		depth int
		quote byte
	)
	endRule := func(end int) {
		rule := strings.TrimSpace(ttlPart[start:end])
		if n := len(rule) - len(" DELETE"); hasPrefixFold(rule[max(n, 0):], " DELETE") {
			rule = strings.TrimSpace(rule[:n])
		}
		if rule != "" && !moves {
			rules = append(rules, rule)
		}
		start, moves = end+1, false
	}
	for i := 0; i < len(ttlPart); i++ {
		c := ttlPart[i]
		switch {
		case quote != 0:
			switch c {
			case '\\':
				i++
			case quote:
				quote = 0
			}
		case c == '\'' || c == '`' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth > 0:
		case c == ',':
			endRule(i)
		case hasPrefixFold(ttlPart[i:], " SETTINGS "):
			endRule(i)
			return strings.Join(rules, ", ")
		case hasPrefixFold(ttlPart[i:], " TO DISK "), hasPrefixFold(ttlPart[i:], " TO VOLUME "):
			moves = true
		}
	}
	endRule(len(ttlPart))
	return strings.Join(rules, ", ")
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func getStatsTableLocation(source *models.Source, tableInfo *clickhouse.TableInfo) (database, table string) {
	if tableInfo != nil && tableInfo.Engine == "Distributed" && len(tableInfo.EngineParams) >= 3 {
		return tableInfo.EngineParams[1], tableInfo.EngineParams[2]
	}
	return source.Connection.Database, source.Connection.TableName
}

func mapActivityStats(stats *clickhouse.IngestionStats) *SourceActivity {
	if stats == nil {
		return nil
	}

	hourly := make([]IngestionBucket, 0, len(stats.HourlyBuckets))
	for _, bucket := range stats.HourlyBuckets {
		hourly = append(hourly, IngestionBucket{
			Bucket: bucket.Bucket,
			Rows:   bucket.Rows,
		})
	}

	return &SourceActivity{
		Rows1h:        stats.Rows1h,
		Rows24h:       stats.Rows24h,
		LatestTS:      stats.LatestTS,
		HourlyBuckets: hourly,
	}
}

func buildClickHouseInspectionDetails(source *models.Source, tableInfo *clickhouse.TableInfo) []InspectionDetail {
	details := []InspectionDetail{
		{Key: "backend", Label: "Backend", Value: "ClickHouse"},
		{Key: "host", Label: "Host", Value: source.Connection.Host, Monospace: true},
		{Key: "database", Label: "Database", Value: source.Connection.Database, Monospace: true},
		{Key: "table", Label: "Table", Value: source.Connection.TableName, Monospace: true},
		{Key: "timestamp_field", Label: "Timestamp Field", Value: source.MetaTSField, Monospace: true},
	}

	if source.MetaSeverityField != "" {
		details = append(details, InspectionDetail{
			Key: "severity_field", Label: "Severity Field", Value: source.MetaSeverityField, Monospace: true,
		})
	}
	if tableInfo != nil && tableInfo.Engine != "" {
		details = append(details, InspectionDetail{
			Key: "engine", Label: "Engine", Value: tableInfo.Engine,
		})
	}
	if tableInfo != nil && tableInfo.Engine == "Distributed" {
		details = append(details, InspectionDetail{Key: "storage_scope", Label: "Storage totals", Value: "Connected local replica only, not cluster-wide"})
	}
	return details
}

func buildClickHouseStorageMetrics(stat *clickhouse.TableStat) []InspectionMetric {
	if stat == nil {
		return nil
	}
	return []InspectionMetric{
		{Key: "rows", Label: "Rows", Value: strconv.FormatUint(stat.Rows, 10)},
		{Key: "parts", Label: "Parts", Value: strconv.FormatUint(stat.PartCount, 10)},
		{Key: "compression_ratio", Label: "Compression Ratio", Value: fmt.Sprintf("%.2fx", stat.ComprRate)},
		{Key: "compressed", Label: "Compressed Size", Value: stat.Compressed},
		{Key: "uncompressed", Label: "Uncompressed Size", Value: stat.Uncompressed},
	}
}

func mapClickHouseSchemaInspection(
	tableInfo *clickhouse.TableInfo,
	source *models.Source,
	ttlExpr string,
) *SourceSchemaInspection {
	if tableInfo == nil && source == nil {
		return nil
	}

	schema := &SourceSchemaInspection{
		TTL: ttlExpr,
	}
	if tableInfo != nil {
		schema.SortKeys = append(schema.SortKeys, tableInfo.SortKeys...)
		schema.CreateQuery = tableInfo.CreateQuery
		if len(tableInfo.ExtColumns) > 0 {
			schema.Fields = make([]SourceSchemaField, 0, len(tableInfo.ExtColumns))
			for _, col := range tableInfo.ExtColumns {
				schema.Fields = append(schema.Fields, SourceSchemaField{
					Name:              col.Name,
					Type:              col.Type,
					IsNullable:        col.IsNullable,
					IsPrimaryKey:      col.IsPrimaryKey,
					DefaultExpression: col.DefaultExpression,
					Comment:           col.Comment,
				})
			}
			return schema
		}

		schema.Fields = make([]SourceSchemaField, 0, len(tableInfo.Columns))
		for _, col := range tableInfo.Columns {
			schema.Fields = append(schema.Fields, SourceSchemaField{
				Name: col.Name,
				Type: col.Type,
			})
		}
		return schema
	}

	if source != nil && len(source.Columns) > 0 {
		schema.Fields = make([]SourceSchemaField, 0, len(source.Columns))
		for _, col := range source.Columns {
			schema.Fields = append(schema.Fields, SourceSchemaField{
				Name: col.Name,
				Type: col.Type,
			})
		}
	}

	return schema
}

// GetLogContext fetches logs surrounding a target timestamp via the ClickHouse
// surrounding-logs query pair.
func (p *ClickHouseProvider) GetLogContext(ctx context.Context, source *models.Source, req LogContextRequest) (*models.LogContextResponse, error) {
	if source.MetaTSField == "" {
		return nil, &ValidationError{Field: "meta_ts_field", Message: "source does not have a timestamp field configured"}
	}

	if req.BeforeLimit <= 0 {
		req.BeforeLimit = 10
	}
	if req.AfterLimit <= 0 {
		req.AfterLimit = 10
	}
	if req.QueryTimeout == nil {
		defaultTimeout := models.DefaultQueryTimeoutSeconds
		req.QueryTimeout = &defaultTimeout
	}

	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		return nil, fmt.Errorf("error getting database connection for source %d: %w", source.ID, err)
	}
	defer release()

	targetTime := time.UnixMilli(req.TargetTimestamp)
	if req.TargetTime != nil {
		targetTime = req.TargetTime.UTC()
	}
	result, err := client.GetSurroundingLogs(ctx, source.GetFullTableName(), source.MetaTSField, clickhouse.LogContextParams{
		TargetTime:      targetTime,
		BeforeLimit:     req.BeforeLimit,
		AfterLimit:      req.AfterLimit,
		BeforeOffset:    req.BeforeOffset,
		AfterOffset:     req.AfterOffset,
		ExcludeBoundary: req.ExcludeBoundary,
	}, req.QueryTimeout)
	if err != nil {
		return nil, fmt.Errorf("error fetching log context for source %d: %w", source.ID, err)
	}

	return &models.LogContextResponse{
		TargetTimestamp: req.TargetTimestamp,
		BeforeLogs:      result.BeforeLogs,
		TargetLogs:      result.TargetLogs,
		AfterLogs:       result.AfterLogs,
		Stats:           result.Stats,
	}, nil
}

// buildLogchefQLSchema builds a LogchefQL schema (name -> type) from the
// source's columns for type-aware SQL generation. Returns nil when no column
// metadata is available; the translator handles a nil schema gracefully.
func buildLogchefQLSchema(source *models.Source) *logchefql.Schema {
	if source == nil || len(source.Columns) == 0 {
		return nil
	}

	columns := make([]logchefql.ColumnInfo, len(source.Columns))
	for i, col := range source.Columns {
		columns[i] = logchefql.ColumnInfo{
			Name: col.Name,
			Type: col.Type,
		}
	}
	return &logchefql.Schema{Columns: columns}
}

// CompileAlertCondition compiles a LogchefQL alert condition into aggregated
// SQL whose time filter is {{__time_filter}}. EvaluateAlert renders it with
// the lookback that ends at At, as it renders native alert SQL, so the window
// is the same half-open range.
func (p *ClickHouseProvider) CompileAlertCondition(_ context.Context, source *models.Source, query string, _ int) (*CompiledLogchefQL, error) {
	result := logchefql.TranslateWithOptions(query, buildLogchefQLSchema(source), logchefql.TranslateOptions{AllowAggregation: true})
	if result.Error != nil {
		return nil, result.Error
	}
	compiled := &CompiledLogchefQL{
		Language:   models.QueryLanguageClickHouseSQL,
		Valid:      true,
		Conditions: result.Conditions,
		FieldsUsed: result.FieldsUsed,
		FilterOnly: result.SQL,
	}
	if result.Aggregation == nil {
		return compiled, nil
	}
	compiled.Aggregation = result.Aggregation.Info()
	sql, err := logchefql.BuildAggregationQuery(result, source.GetFullTableName(), source.MetaTSField, "{{__time_filter}}")
	if err != nil {
		return nil, err
	}
	compiled.Query = sql
	return compiled, nil
}

// CompileLogchefQL compiles a LogchefQL query into executable ClickHouse SQL.
// When a complete time window is supplied it returns the full SELECT ... WHERE
// ... query with the time range baked in; otherwise Query and FilterOnly both
// carry the WHERE-clause-only SQL.
func (p *ClickHouseProvider) CompileLogchefQL(_ context.Context, source *models.Source, req LogchefQLCompileRequest) (*CompiledLogchefQL, error) {
	if source == nil {
		return nil, fmt.Errorf("source is required")
	}

	// The service resolves cached column types before translation.
	schema := buildLogchefQLSchema(source)

	translateResult := logchefql.TranslateWithOptions(req.Query, schema, logchefql.TranslateOptions{AllowAggregation: req.AllowAggregation, Interval: req.Interval})
	compiled := &CompiledLogchefQL{
		Language:   models.QueryLanguageClickHouseSQL,
		Valid:      translateResult.Valid,
		Error:      translateResult.Error,
		Conditions: translateResult.Conditions,
		FieldsUsed: translateResult.FieldsUsed,
		FilterOnly: translateResult.SQL,
		Query:      translateResult.SQL,
		Warnings:   translateResult.Warnings,
	}
	if translateResult.Aggregation != nil {
		compiled.Aggregation = translateResult.Aggregation.Info()
	}

	if !translateResult.Valid {
		if translateResult.Error != nil {
			return compiled, translateResult.Error
		}
		return compiled, &logchefql.ParseError{Code: logchefql.ErrUnexpectedToken, Message: "invalid LogchefQL query"}
	}

	// Build the full executable SQL (with time range) only when the caller
	// supplied a complete time window.
	if req.StartTime != "" && req.EndTime != "" && req.Timezone != "" {
		fullSQL, err := logchefql.BuildFullQueryFromTranslation(logchefql.QueryBuildParams{
			LogchefQL:      req.Query,
			Schema:         schema,
			TableName:      source.GetFullTableName(),
			TimestampField: source.MetaTSField,
			StartTime:      req.StartTime,
			EndTime:        req.EndTime,
			Timezone:       req.Timezone,
			Limit:          req.Limit,
		}, translateResult)
		if err != nil {
			return compiled, err
		}
		compiled.Query = fullSQL
	}

	return compiled, nil
}
