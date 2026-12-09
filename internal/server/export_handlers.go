package server

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/util"
	"github.com/mr-karan/logchef/pkg/models"
)

// exportQueryText resolves an export's query text: prefer raw_sql, fall back to
// query_text. The web UI posts query_text (matching the query/histogram
// endpoints); the CLI posts raw_sql. Whichever is non-empty is used.
func exportQueryText(rawSQL, queryText string) string {
	if strings.TrimSpace(rawSQL) != "" {
		return rawSQL
	}
	return queryText
}

func (s *Server) handleExportLogs(c fiber.Ctx) error {
	src, ok := s.authorizedSource(c)
	if !ok {
		return nil
	}
	sourceID, teamID := src.SourceID(), src.TeamID()
	user := currentUser(c)
	if user == nil {
		return sendMissingUser(c)
	}
	auditTarget(c, audit.ExportSourceTarget(teamID, sourceID))
	auditDetail(c, "mode", "stream")

	exp, ok := s.prepareExport(c, sourceID, inferExportFormatFromAccept(c.Get("Accept")), "failed to get source for export")
	if !ok {
		return nil
	}
	source, req, format := exp.source, exp.body, exp.format
	if format == "csv" {
		return SendErrorWithType(c, fiber.StatusBadRequest,
			"Streaming CSV exports are not supported. Create an export job instead.",
			models.ValidationErrorType)
	}

	if req.QueryTimeout == nil {
		defaultTimeout := s.config.Export.DefaultTimeoutSeconds
		req.QueryTimeout = &defaultTimeout
	}
	if err := models.ValidateQueryTimeout(req.QueryTimeout); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	if s.config.Export.MaxTimeoutSeconds > 0 && *req.QueryTimeout > s.config.Export.MaxTimeoutSeconds {
		return SendErrorWithType(c, fiber.StatusBadRequest,
			fmt.Sprintf("Query timeout cannot exceed %d seconds for Download", s.config.Export.MaxTimeoutSeconds),
			models.ValidationErrorType)
	}

	source, err := s.datasources.SourceForConnection(c.Context(), source)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return SendErrorWithType(c, fiber.StatusNotFound, "Source not found", models.NotFoundErrorType)
		}
		s.log.Error("failed to resolve source connection for export", "source_id", sourceID, "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to get source connection", models.DatabaseErrorType)
	}
	processedSQL, err := core.RenderSourceSQL(source, req)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}

	client, release, err := s.clickhouse.AcquireConnection(sourceID)
	if err != nil {
		s.log.Error("failed to get clickhouse client for export", "source_id", sourceID, "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to get source connection", models.DatabaseErrorType)
	}

	// The response writer takes ownership of the lease once registered.
	streaming := false
	defer func() {
		if !streaming {
			release()
		}
	}()

	exportLimit := s.exportRowLimit(req.Limit)
	qb := client.QueryBuilder(source.GetFullTableName(), s.config.Export.MaxRows)
	buildResult, err := qb.BuildRawQueryWithLimitPolicy(processedSQL, req.Limit, exportLimit, s.config.Export.MaxRows)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, fmt.Sprintf("Invalid request: %v", err), models.ValidationErrorType)
	}

	queryID := uuid.New().String()
	streamCtx, cancel := context.WithCancel(c.Context())
	if err := queryTracker.StartQueryWithID(
		queryID,
		QueryClassExport,
		user.ID,
		sourceID,
		teamID,
		req.RawSQL,
		cancel,
		s.config.Export.MaxConcurrentPerUser,
		s.config.Export.MaxConcurrentGlobal,
	); err != nil {
		cancel()
		if admissionErr, ok := errors.AsType[*QueryAdmissionError](err); ok {
			return SendErrorWithType(c, fiber.StatusTooManyRequests, admissionErr.Message, models.ValidationErrorType)
		}
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to track export query", models.GeneralErrorType)
	}

	// No log data leaves the server without a stored event, so the event is
	// stored before the query runs and a failed insert stops the export.
	target := audit.StreamedExportTarget(queryID, teamID, sourceID, source.Name)
	auditSet(c, target, nil, audit.LogExportFields(models.QueryLanguageClickHouseSQL, format, exportLimit, req.RawSQL, req.StartTime, req.EndTime))
	if err := s.recordRouteEventOrFail(c, fiber.StatusOK); err != nil {
		cancel()
		queryTracker.RemoveQuery(queryID)
		clearAuditFields(c)
		auditTarget(c, target)
		s.log.Error("export not started: audit event not stored", "error", err, "source_id", sourceID, "user_id", user.ID)
		return SendError(c, fiber.StatusServiceUnavailable, "Audit log unavailable: the export did not start")
	}
	done := s.newExportCompletion(c, target)

	opts := buildResult.QueryOptions(*req.QueryTimeout)

	contentType, extension := exportContentType(format)
	filename := fmt.Sprintf("logchef-%s.%s", time.Now().UTC().Format("20060102-150405"), extension)
	c.Status(fiber.StatusOK)
	c.Set("Content-Type", contentType)
	c.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	c.Set("X-LogChef-Query-ID", queryID)
	c.Set("X-LogChef-Limit-Applied", strconv.Itoa(buildResult.AppliedLimit))

	streaming = true
	c.RequestCtx().SetBodyStreamWriter(func(w *bufio.Writer) {
		defer release()
		defer cancel()
		defer queryTracker.RemoveQuery(queryID)

		counter := &countingWriter{w: w}
		out := bufio.NewWriter(counter)
		writer := newExportRowWriter(format, out, queryID, buildResult.AppliedLimit)
		stats, err := client.QueryStream(streamCtx, buildResult.SQL, opts, writer)
		if err != nil {
			s.log.Error("failed to stream export", "error", err, "source_id", sourceID, "query_id", queryID)
			_ = writer.WriteError(err)
			_ = out.Flush()
			s.recordExportComplete(done, err, writer.rowsWritten, counter.n)
			return
		}
		s.log.Info("query.export",
			"user", user.Email,
			"team_id", teamID,
			"source_id", sourceID,
			"query_id", queryID,
			"format", format,
			"rows", stats.RowsReturned,
			"duration_ms", stats.ExecutionTimeMs,
			"limit_applied", stats.LimitApplied,
			"truncated", stats.Truncated,
		)
		_ = out.Flush()
		s.recordExportComplete(done, nil, writer.rowsWritten, counter.n)
	})

	return nil
}

// countingWriter counts the bytes of a streamed export and flushes each
// write to the client, as the row writer's flushes did before.
type countingWriter struct {
	w *bufio.Writer
	n int64
}

func (cw *countingWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	cw.n += int64(n)
	if err != nil {
		return n, err
	}
	return n, cw.w.Flush()
}

// exportCompletion records log_export.complete for an export whose create
// event is stored. The export ends after its request returned, so it holds
// the creator as the actor and the create event's target.
type exportCompletion struct {
	actor   audit.Actor
	target  audit.Target
	started time.Time
}

func (s *Server) newExportCompletion(c fiber.Ctx, target audit.Target) exportCompletion {
	// The create event needed an actor, so the request has one.
	actor, _ := requestActor(c)
	return exportCompletion{actor: actor, target: target, started: time.Now()}
}

// errExportIncomplete ends an export that stopped without a query error,
// such as a failed write of its artifact.
var errExportIncomplete = errors.New("export did not complete")

// recordExportComplete records how an export ended: err is nil when every
// row was written.
func (s *Server) recordExportComplete(done exportCompletion, err error, rows int, bytes int64) {
	ev := audit.Event{
		Action:  audit.LogExportComplete,
		Outcome: models.AuditOutcomeSuccess,
		Actor:   done.actor,
		Target:  done.target,
		Detail: audit.NewFields().
			Set("rows_exported", rows).
			Set("bytes_written", bytes).
			Set("duration_ms", time.Since(done.started).Milliseconds()),
	}
	if err != nil {
		ev.Outcome, ev.Reason = models.AuditOutcomeFailure, queryFailureReason(err, 0)
	}
	s.audit.Record(s.baseCtx, ev)
}

// exportRequest is an export request whose source supports exports, whose
// query text is set and whose format is normalized and allowed.
type exportRequest struct {
	source *models.Source
	// body.RawSQL holds the resolved query text; body.Format is as sent.
	body   models.CreateExportJobRequest
	format string
}

// prepareExport loads the source and validates the export request body.
// defaultFormat applies when the body names no format. On failure it writes
// the error response and returns ok=false; the caller must then return nil.
func (s *Server) prepareExport(c fiber.Ctx, sourceID models.SourceID, defaultFormat, sourceLoadLogMessage string) (exportRequest, bool) {
	// Gate exports behind the source capability before doing any work or
	// touching the ClickHouse connection. Non-supporting sources (e.g.
	// VictoriaLogs) get a clean 400 instead of an opaque connection error.
	source, err := core.LoadSource(c.Context(), s.datasources, sourceID)
	if err != nil {
		if errors.Is(err, core.ErrSourceNotFound) {
			s.sendLoadFailure(c, fiber.StatusNotFound, "Source not found", models.NotFoundErrorType)
			return exportRequest{}, false
		}
		s.log.Error(sourceLoadLogMessage, "source_id", sourceID, "error", err)
		s.sendLoadFailure(c, fiber.StatusInternalServerError, "Failed to get source", models.DatabaseErrorType)
		return exportRequest{}, false
	}
	if !source.HasCapability(string(datasource.CapabilityExports)) {
		s.sendLoadFailure(c, fiber.StatusBadRequest, "Exports are not supported for this source type yet", models.ValidationErrorType)
		return exportRequest{}, false
	}

	var req models.CreateExportJobRequest
	if err := c.Bind().Body(&req); err != nil {
		s.sendLoadFailure(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
		return exportRequest{}, false
	}
	req.RawSQL = exportQueryText(req.RawSQL, req.QueryText)
	if strings.TrimSpace(req.RawSQL) == "" {
		s.sendLoadFailure(c, fiber.StatusBadRequest, "raw_sql (or query_text) is required", models.ValidationErrorType)
		return exportRequest{}, false
	}

	format := defaultFormat
	if strings.TrimSpace(req.Format) != "" {
		normalized, ok := normalizeExplicitExportFormat(req.Format)
		if !ok {
			s.sendLoadFailure(c, fiber.StatusBadRequest, "Unsupported export format. Use csv or ndjson.", models.ValidationErrorType)
			return exportRequest{}, false
		}
		format = normalized
	}
	if !isExportFormatAllowed(format, s.config.Export.Formats) {
		s.sendLoadFailure(c, fiber.StatusBadRequest, "Unsupported export format. Use csv or ndjson.", models.ValidationErrorType)
		return exportRequest{}, false
	}
	return exportRequest{source: source, body: req, format: format}, true
}

func normalizeExplicitExportFormat(format string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "csv":
		return "csv", true
	case "ndjson", "jsonl":
		return "ndjson", true
	default:
		return "", false
	}
}

func inferExportFormatFromAccept(accept string) string {
	accept = strings.ToLower(accept)
	switch {
	case strings.Contains(accept, "text/csv"):
		return "csv"
	case strings.Contains(accept, "application/x-ndjson"), strings.Contains(accept, "application/jsonl"):
		return "ndjson"
	default:
		return "ndjson"
	}
}

func isExportFormatAllowed(format string, allowed []string) bool {
	for _, candidate := range allowed {
		if strings.EqualFold(strings.TrimSpace(candidate), format) {
			return true
		}
	}
	return false
}

// exportRowLimit is the row limit an export runs with: the requested limit,
// capped at export.max_rows, which also applies when none is requested.
func (s *Server) exportRowLimit(requested int) int {
	if requested <= 0 || requested > s.config.Export.MaxRows {
		return s.config.Export.MaxRows
	}
	return requested
}

func exportContentType(format string) (contentType, extension string) {
	if format == "csv" {
		return "text/csv; charset=utf-8", "csv"
	}
	return "application/x-ndjson; charset=utf-8", "ndjson"
}

type exportRowWriter struct {
	format       string
	out          *bufio.Writer
	csv          *csv.Writer
	columns      []models.ColumnInfo
	queryID      string
	limitApplied int
	rowsWritten  int
}

func newExportRowWriter(format string, out *bufio.Writer, queryID string, limitApplied int) *exportRowWriter {
	w := &exportRowWriter{
		format:       format,
		out:          out,
		queryID:      queryID,
		limitApplied: limitApplied,
	}
	if format == "csv" {
		w.csv = csv.NewWriter(out)
	}
	return w
}

func (w *exportRowWriter) Begin(columns []models.ColumnInfo) error {
	w.columns = append([]models.ColumnInfo(nil), columns...)
	if w.format == "csv" {
		header := make([]string, len(columns))
		for i, col := range columns {
			header[i] = col.Name
		}
		if err := w.csv.Write(header); err != nil {
			return err
		}
		w.csv.Flush()
		return w.csv.Error()
	}
	return w.writeNDJSON(map[string]any{
		"type":          "meta",
		"query_id":      w.queryID,
		"columns":       columns,
		"limit_applied": w.limitApplied,
	})
}

func (w *exportRowWriter) WriteRow(row map[string]any) error {
	w.rowsWritten++
	if w.format == "csv" {
		record := make([]string, len(w.columns))
		for i, col := range w.columns {
			record[i] = util.CSVValue(row[col.Name])
		}
		if err := w.csv.Write(record); err != nil {
			return err
		}
		if w.rowsWritten%100 == 0 {
			w.csv.Flush()
			if err := w.csv.Error(); err != nil {
				return err
			}
			return w.out.Flush()
		}
		return nil
	}
	err := w.writeNDJSON(map[string]any{
		"type": "row",
		"row":  row,
	})
	if err == nil && w.rowsWritten%100 == 0 {
		return w.out.Flush()
	}
	return err
}

func (w *exportRowWriter) Finish(stats models.QueryStats) error {
	if w.format == "csv" {
		w.csv.Flush()
		if err := w.csv.Error(); err != nil {
			return err
		}
		return w.out.Flush()
	}
	if err := w.writeNDJSON(map[string]any{
		"type":  "stats",
		"stats": stats,
	}); err != nil {
		return err
	}
	return w.out.Flush()
}

func (w *exportRowWriter) WriteError(err error) error {
	if w.format == "csv" {
		return fmt.Errorf("streaming csv export failed: %w", err)
	}
	return w.writeNDJSON(map[string]any{
		"type":  "error",
		"error": err.Error(),
	})
}

func (w *exportRowWriter) writeNDJSON(v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := w.out.Write(payload); err != nil {
		return err
	}
	return w.out.WriteByte('\n')
}
