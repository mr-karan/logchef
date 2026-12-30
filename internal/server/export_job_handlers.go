package server

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

func (s *Server) handleCreateExportJob(c fiber.Ctx) error {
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
	auditDetail(c, "mode", "job")

	exp, ok := s.prepareExport(c, sourceID, "csv", "failed to get source for export job")
	if !ok {
		return nil
	}
	req, format := exp.body, exp.format

	timeout, err := s.exportJobTimeout(req.QueryTimeout)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	req.QueryTimeout = &timeout

	payload, err := json.Marshal(req)
	if err != nil {
		s.log.Error("failed to marshal export job request", "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to create export job", models.GeneralErrorType)
	}

	now := time.Now().UTC()
	job := &models.ExportJob{
		ID:             uuid.New().String(),
		Owner:          s.exportOwner,
		SourceID:       sourceID,
		CreatedBy:      user.ID,
		Status:         models.ExportJobStatusPending,
		Format:         format,
		RequestPayload: payload,
		ExpiresAt:      now.Add(s.config.Export.ArtifactTTL),
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	// Admit synchronously so a saturated cap returns 429 to the client
	// instead of accepting the job and async-failing it.
	queryCtx, cancel := context.WithTimeout(s.baseCtx, time.Duration(*req.QueryTimeout)*time.Second+exportQueryGrace)
	if err := queryTracker.StartQueryWithID(
		job.ID,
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

	// No job exists without a stored event: the job and its event commit in
	// one transaction.
	ctx := c.Context()
	var (
		batch    *audit.Batch
		auditErr error
	)
	err = s.store.WithTx(ctx, func(tx store.StoreOps) error {
		if r := requestReservation(c); r != nil {
			if err := r.Seal(ctx, tx); err != nil {
				return err
			}
		}
		if err := tx.CreateExportJob(ctx, job); err != nil {
			return err
		}
		auditSet(c, audit.ExportJobTarget(job, teamID, exp.source.Name), nil,
			audit.LogExportFields(models.QueryLanguageClickHouseSQL, format, s.exportRowLimit(req.Limit), req.RawSQL, req.StartTime, req.EndTime))
		batch = s.audit.Batch(tx)
		auditErr = s.addRouteEvent(ctx, c, batch, fiber.StatusAccepted)
		return auditErr
	})
	if err != nil {
		queryTracker.RemoveQuery(job.ID)
		cancel()
		clearAuditFields(c)
		auditTarget(c, audit.ExportSourceTarget(teamID, sourceID))
		if auditErr != nil {
			s.log.Error("export job not created: audit event not stored", "error", auditErr, "job_id", job.ID)
			return SendError(c, fiber.StatusServiceUnavailable, "Audit log unavailable: no export job was created")
		}
		s.log.Error("failed to persist export job", "error", err, "job_id", job.ID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to create export job", models.GeneralErrorType)
	}
	batch.Publish(ctx)
	markAuditRecorded(c)
	done := s.newExportCompletion(c, audit.ExportJobTarget(job, teamID, exp.source.Name))

	runReq := req
	runReq.Format = format
	if !s.startBackgroundTask(func() {
		s.runExportJob(queryCtx, job.ID, cancel, teamID, sourceID, user.Email, runReq, done)
	}) {
		cancel()
		queryTracker.RemoveQuery(job.ID)
		s.failExportJob(queryCtx, job.ID, "", "export cancelled")
		s.recordExportComplete(done, context.Canceled, 0, 0)
		return SendErrorWithType(c, fiber.StatusServiceUnavailable, "Server is shutting down", models.GeneralErrorType)
	}

	return SendSuccess(c, fiber.StatusAccepted, exportJobResponse(teamID, job))
}

func (s *Server) handleGetExportJob(c fiber.Ctx) error {
	src, ok := s.authorizedSource(c)
	if !ok {
		return nil
	}
	job, ok := s.authorizeExportJob(c, src)
	if !ok {
		return nil
	}
	if time.Now().UTC().After(job.ExpiresAt) {
		return SendErrorWithType(c, fiber.StatusGone, "Export has expired", models.NotFoundErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, exportJobResponse(src.TeamID(), job))
}

func (s *Server) handleDownloadExportJob(c fiber.Ctx) error {
	src, ok := s.authorizedSource(c)
	if !ok {
		return nil
	}
	job, ok := s.authorizeExportJob(c, src)
	if !ok {
		return nil
	}
	// The source name only labels the event, so a failed lookup does not
	// block the download.
	sourceName := ""
	if source, err := s.store.GetSource(c.Context(), src.SourceID()); err != nil {
		s.log.Warn("failed to get source name for export download event", "error", err, "source_id", src.SourceID())
	} else {
		sourceName = source.Name
	}
	auditTarget(c, audit.ExportJobTarget(job, src.TeamID(), sourceName))
	if time.Now().UTC().After(job.ExpiresAt) {
		return SendErrorWithType(c, fiber.StatusGone, "Export has expired", models.NotFoundErrorType)
	}

	switch job.Status {
	case models.ExportJobStatusPending, models.ExportJobStatusRunning:
		return SendErrorWithType(c, fiber.StatusConflict, "Export is still being prepared", models.ValidationErrorType)
	case models.ExportJobStatusFailed:
		message := job.ErrorMessage
		if message == "" {
			message = "Export failed"
		}
		return SendErrorWithType(c, fiber.StatusConflict, message, models.GeneralErrorType)
	case models.ExportJobStatusComplete:
		// handled below
	default:
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Export job is in an unknown state", models.GeneralErrorType)
	}

	if strings.TrimSpace(job.FilePath) == "" {
		_ = s.store.FailExportJob(c.Context(), job.ID, "export artifact is unavailable", time.Now().UTC())
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Export artifact is unavailable", models.GeneralErrorType)
	}
	info, err := os.Stat(job.FilePath)
	if err != nil {
		s.log.Error("failed to stat export artifact", "error", err, "job_id", job.ID, "path", job.FilePath)
		if errors.Is(err, os.ErrNotExist) {
			_ = s.store.FailExportJob(c.Context(), job.ID, "export artifact is unavailable", time.Now().UTC())
		}
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Export artifact is unavailable", models.GeneralErrorType)
	}

	// One download is one event: a Range request that resumes it records
	// none.
	if !servesFirstByte(c.Get(fiber.HeaderRange), info.Size()) {
		auditNoChange(c)
	}
	auditDetail(c, "format", job.Format)
	auditDetail(c, "file_name", job.FileName)
	auditDetail(c, "rows_exported", job.RowsExported)
	auditDetail(c, "bytes_written", job.BytesWritten)
	auditDetail(c, "created_by", job.CreatedBy)

	// Download would disable byte ranges, and Attachment appends a second charset
	// to text/csv. Set the header directly and let SendFile pick the type.
	c.Set(fiber.HeaderContentDisposition, mime.FormatMediaType("attachment", map[string]string{"filename": job.FileName}))
	// Accept byte ranges so interrupted downloads of large exports can resume.
	return c.SendFile(job.FilePath, fiber.SendFile{ByteRange: true})
}

// servesFirstByte says whether the response to a request with this Range
// header holds the first byte of a file of size bytes. A missing or
// unparseable header serves the whole file, and a request for several ranges
// counts by its smallest start.
func servesFirstByte(rangeHeader string, size int64) bool {
	specs, ok := strings.CutPrefix(strings.TrimSpace(rangeHeader), "bytes=")
	if !ok {
		return true
	}
	for spec := range strings.SplitSeq(specs, ",") {
		first, last, ok := strings.Cut(strings.TrimSpace(spec), "-")
		if !ok {
			return true
		}
		var start int64
		var err error
		if first == "" {
			var suffix int64
			suffix, err = strconv.ParseInt(last, 10, 64)
			start = max(size-suffix, 0)
		} else {
			start, err = strconv.ParseInt(first, 10, 64)
		}
		if err != nil || start == 0 {
			return true
		}
	}
	return false
}

// authorizeExportJob writes the error response and returns false on failure; the caller must then return nil.
func (s *Server) authorizeExportJob(c fiber.Ctx, src access.AuthorizedSource) (*models.ExportJob, bool) {
	exportID := strings.TrimSpace(c.Params("exportID"))
	if exportID == "" {
		s.sendLoadFailure(c, fiber.StatusBadRequest, "Export ID is required", models.ValidationErrorType)
		return nil, false
	}
	user := currentUser(c)
	if user == nil {
		s.sendLoadFailure(c, fiber.StatusUnauthorized, "User context not found", models.AuthenticationErrorType)
		return nil, false
	}

	job, err := s.store.GetExportJob(c.Context(), exportID)
	if err != nil {
		if models.IsNotFound(err) {
			s.sendLoadFailure(c, fiber.StatusNotFound, "Export job not found", models.NotFoundErrorType)
			return nil, false
		}
		s.log.Error("failed to get export job", "error", err, "job_id", exportID)
		s.sendLoadFailure(c, fiber.StatusInternalServerError, "Failed to get export job", models.GeneralErrorType)
		return nil, false
	}
	if job.SourceID != src.SourceID() {
		s.sendLoadFailure(c, fiber.StatusNotFound, "Export job not found", models.NotFoundErrorType)
		return nil, false
	}
	if !hasGlobalAdminBypass(c) && job.CreatedBy != user.ID {
		s.sendLoadFailure(c, fiber.StatusForbidden, "You do not have access to this export", models.AuthorizationErrorType)
		return nil, false
	}
	return job, true
}

// runExportJob releases its pre-admitted query slot when the pipeline exits.
// It records log_export.complete when it exits.
func (s *Server) runExportJob(queryCtx context.Context, jobID string, cancel context.CancelFunc, teamID models.TeamID, sourceID models.SourceID, userEmail string, req models.CreateExportJobRequest, done exportCompletion) {
	defer cancel()
	defer queryTracker.RemoveQuery(jobID)
	var filePath string
	var tmpFile *os.File
	complete := false
	var (
		runErr error // the query error, when the query failed
		rows   int
		size   int64
	)
	defer func() {
		s.finishExportJob(queryCtx, jobID, tmpFile, filePath, complete, recover())
		var err error
		if !complete {
			err = cmp.Or(runErr, queryCtx.Err(), errExportIncomplete)
		}
		s.recordExportComplete(done, err, rows, size)
	}()
	runningCtx, runningCancel := context.WithTimeout(queryCtx, time.Second)
	err := s.store.UpdateExportJobRunning(runningCtx, jobID)
	runningCancel()
	if err != nil {
		s.failExportJob(queryCtx, jobID, "", "failed to mark export running")
		return
	}

	source, err := s.datasources.LoadSource(queryCtx, sourceID)
	if err != nil {
		s.failExportJob(queryCtx, jobID, "", "Source not found")
		return
	}
	source, err = s.datasources.SourceForConnection(queryCtx, source)
	if err != nil {
		s.log.Error("failed to resolve source connection for export job", "source_id", sourceID, "error", err, "job_id", jobID)
		s.failExportJob(queryCtx, jobID, "", "Failed to get source connection")
		return
	}
	processedSQL, err := core.RenderSourceSQL(source, req)
	if err != nil {
		runErr = &core.QueryRequestError{Message: err.Error()}
		s.failExportJob(queryCtx, jobID, "", err.Error())
		return
	}
	client, release, err := s.clickhouse.AcquireConnection(sourceID)
	if err != nil {
		s.log.Error("failed to get clickhouse client for export job", "source_id", sourceID, "error", err, "job_id", jobID)
		s.failExportJob(queryCtx, jobID, "", "Failed to get source connection")
		return
	}

	defer release()

	exportLimit := s.exportRowLimit(req.Limit)

	qb := client.QueryBuilder(source.GetFullTableName(), s.config.Export.MaxRows)
	buildResult, err := qb.BuildRawQueryWithLimitPolicy(processedSQL, req.Limit, exportLimit, s.config.Export.MaxRows)
	if err != nil {
		runErr = &core.QueryRequestError{Message: err.Error()}
		s.failExportJob(queryCtx, jobID, "", fmt.Sprintf("Invalid request: %v", err))
		return
	}

	opts := buildResult.QueryOptions(*req.QueryTimeout)

	_, extension := exportContentType(req.Format)
	fileName := fmt.Sprintf("logchef-%s.%s", time.Now().UTC().Format("20060102-150405"), extension)
	tmpFile, err = os.CreateTemp("", fmt.Sprintf("logchef-export-%s-*."+extension, jobID))
	if err != nil {
		s.log.Error("failed to create export artifact", "error", err, "job_id", jobID)
		s.failExportJob(queryCtx, jobID, "", "Failed to create export artifact")
		return
	}
	filePath = tmpFile.Name()
	writer := newExportRowWriter(req.Format, bufio.NewWriter(tmpFile), jobID, buildResult.AppliedLimit)

	stats, err := client.QueryStream(queryCtx, buildResult.SQL, opts, writer)
	if err != nil {
		level := slog.LevelError
		if errors.Is(queryCtx.Err(), context.Canceled) && errors.Is(err, context.Canceled) {
			level = slog.LevelDebug
		}
		s.log.Log(queryCtx, level, "failed to execute export job", "error", err, "source_id", sourceID, "job_id", jobID)
		runErr = err
		_ = tmpFile.Close()
		s.failExportJob(queryCtx, jobID, filePath, exportFailureMessage(err))
		return
	}
	if err := tmpFile.Close(); err != nil {
		s.log.Error("failed to close export artifact", "error", err, "job_id", jobID)
		s.failExportJob(queryCtx, jobID, filePath, "Failed to finalize export artifact")
		return
	}

	info, err := os.Stat(filePath)
	if err != nil {
		s.log.Error("failed to stat export artifact", "error", err, "job_id", jobID, "path", filePath)
		s.failExportJob(queryCtx, jobID, filePath, "Failed to finalize export artifact")
		return
	}

	if queryCtx.Err() != nil {
		return
	}
	completedAt := time.Now().UTC()
	metadataCtx, metadataCancel := context.WithTimeout(queryCtx, time.Second)
	defer metadataCancel()
	if err := s.store.CompleteExportJob(metadataCtx, jobID, fileName, filePath, stats.RowsReturned, info.Size(), completedAt); err != nil {
		level := slog.LevelError
		if errors.Is(queryCtx.Err(), context.Canceled) && errors.Is(err, context.Canceled) {
			level = slog.LevelDebug
		}
		s.log.Log(queryCtx, level, "failed to complete export job", "error", err, "job_id", jobID)
		s.failExportJob(queryCtx, jobID, filePath, "Failed to persist export metadata")
		return
	}

	complete, rows, size = true, stats.RowsReturned, info.Size()
	s.log.Info("query.export.job.complete",
		"user", userEmail,
		"team_id", teamID,
		"source_id", sourceID,
		"job_id", jobID,
		"format", req.Format,
		"rows", stats.RowsReturned,
		"duration_ms", stats.ExecutionTimeMs,
		"limit_applied", stats.LimitApplied,
		"bytes_written", info.Size(),
	)
}

func (s *Server) failExportJob(ctx context.Context, jobID, filePath, message string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if filePath != "" {
		if err := os.Remove(filePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("failed to remove partial export artifact", "error", err, "job_id", jobID, "path", filePath)
		}
	}
	if err := s.store.FailExportJob(ctx, jobID, message, time.Now().UTC()); err != nil {
		s.log.Error("failed to mark export job failed", "error", err, "job_id", jobID)
	}
}

func exportFailureMessage(err error) string {
	if admissionErr, ok := errors.AsType[*QueryAdmissionError](err); ok {
		return admissionErr.Message
	}
	return err.Error()
}

func exportJobResponse(teamID models.TeamID, job *models.ExportJob) models.ExportJobResponse {
	return models.ExportJobResponse{
		ID:           job.ID,
		Status:       job.Status,
		Format:       job.Format,
		FileName:     job.FileName,
		ErrorMessage: job.ErrorMessage,
		RowsExported: job.RowsExported,
		BytesWritten: job.BytesWritten,
		ExpiresAt:    job.ExpiresAt,
		CompletedAt:  job.CompletedAt,
		CreatedAt:    job.CreatedAt,
		UpdatedAt:    job.UpdatedAt,
		StatusURL:    buildExportJobStatusURL(teamID, job),
		DownloadURL:  buildExportJobDownloadURL(teamID, job),
	}
}

func buildExportJobStatusURL(teamID models.TeamID, job *models.ExportJob) string {
	return fmt.Sprintf("/api/v1/teams/%d/sources/%d/exports/%s", teamID, job.SourceID, job.ID)
}

func buildExportJobDownloadURL(teamID models.TeamID, job *models.ExportJob) string {
	return fmt.Sprintf("/api/v1/teams/%d/sources/%d/exports/%s/download", teamID, job.SourceID, job.ID)
}

func (s *Server) startBackgroundCleanup() {
	s.startBackgroundTask(func() {
		s.cleanupExpiredBackgroundState()
		lastAuditPrune := s.pruneAuditEvents(time.Time{})

		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				queryTracker.Cleanup()
				s.cleanupExpiredBackgroundState()
				lastAuditPrune = s.pruneAuditEvents(lastAuditPrune)
			case <-s.stop:
				return
			}
		}
	})
}

func (s *Server) cleanupExpiredBackgroundState() {
	s.reapInterruptedExportJobs(models.ExportJobOwner{})
	s.logBackgroundDrops()
	ctx, cancel := context.WithTimeout(s.baseCtx, 30*time.Second)
	defer cancel()

	s.interruptStaleReportRuns(ctx)

	now := time.Now().UTC()
	if err := s.store.PruneIdempotencyKeys(ctx, now); err != nil {
		s.log.Warn("failed to prune expired idempotency keys", "error", err)
	}
	if err := s.store.PruneExpiredQueryShares(ctx, now); err != nil {
		s.log.Warn("failed to prune expired query shares", "error", err)
	}

	// Unlink files first, then delete rows. If the process dies between
	// the two steps, the next cycle re-lists the same rows and ignores
	// already-removed files (ErrNotExist), so no artifact is orphaned.
	paths, err := s.store.ListExpiredExportJobPaths(ctx, now)
	if err != nil {
		s.log.Warn("failed to list expired export jobs", "error", err)
	} else {
		for _, path := range paths {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				s.log.Warn("failed to remove expired export artifact", "error", err, "path", path)
			}
		}
		if err := s.store.DeleteExpiredExportJobs(ctx, now); err != nil {
			s.log.Warn("failed to delete expired export job rows", "error", err)
		}
	}

	if err := s.store.DeleteExpiredSessions(ctx, now); err != nil {
		s.log.Warn("failed to delete expired sessions", "error", err)
	}

	if err := s.store.DeleteExpiredOAuthRows(ctx, now); err != nil {
		s.log.Warn("failed to delete expired OAuth rows", "error", err)
	}
}

const (
	// auditPruneBatch bounds the audit rows one DELETE removes.
	auditPruneBatch = 5000
	// auditPruneInterval is the shortest time between two audit sweeps that
	// left no backlog.
	auditPruneInterval = time.Hour
)

// pruneAuditEvents applies audit.retention_days and audit.max_rows, batch by
// batch until one comes back short, unless the last complete sweep began less
// than auditPruneInterval ago. It returns the start of the last complete
// sweep, so one that fails or runs out of time goes on at the next cleanup. It
// is idempotent, so every replica may run it, and it records no audit event.
func (s *Server) pruneAuditEvents(last time.Time) time.Time {
	now := time.Now()
	if now.Sub(last) < auditPruneInterval {
		return last
	}
	ctx, cancel := context.WithTimeout(s.baseCtx, 30*time.Second)
	defer cancel()
	var before time.Time
	if days := s.config.Audit.RetentionDays; days > 0 {
		before = now.UTC().AddDate(0, 0, -days)
	}
	total := 0
	for {
		deleted, err := s.store.PruneAuditEvents(ctx, before, s.config.Audit.MaxRows, auditPruneBatch)
		total += deleted
		if err != nil {
			s.log.Warn("failed to prune audit events", "error", err)
			break
		}
		if deleted < auditPruneBatch {
			last = now
			break
		}
	}
	if total > 0 {
		s.log.Info("pruned audit events", "deleted", total)
	}
	return last
}

const (
	exportQueryGrace = 5 * time.Second
	exportReapSlack  = 30 * time.Second
)

func (s *Server) reapInterruptedExportJobs(owner models.ExportJobOwner) {
	ctx, cancel := context.WithTimeout(s.baseCtx, 30*time.Second)
	defer cancel()
	maxTimeout := models.MaxQueryTimeoutSeconds
	if s.config.Export.MaxTimeoutSeconds > 0 && s.config.Export.MaxTimeoutSeconds < maxTimeout {
		maxTimeout = s.config.Export.MaxTimeoutSeconds
	}
	maxAge := time.Duration(maxTimeout)*time.Second + exportQueryGrace + exportReapSlack
	reaped, recentlyUpdated := 0, 0
	defer func() {
		if owner.InstanceID != "" {
			s.log.Info("reaped interrupted exports", "instance_id", owner.InstanceID, "reaped", reaped)
			if recentlyUpdated > 0 {
				s.log.Warn("reaped exports updated in the last 5s; check for a duplicate export instance_id or a crash restart", "instance_id", owner.InstanceID, "reaped", recentlyUpdated)
			}
		}
	}()
	recentCutoff := time.Now().UTC().Add(-5 * time.Second)
	for ctx.Err() == nil {
		jobs, err := s.store.ReapInterruptedExportJobs(ctx, maxAge, owner)
		if err != nil {
			s.log.Error("failed to reap interrupted exports", "error", err)
			return
		}
		if len(jobs) == 0 {
			return
		}
		reaped += len(jobs)
		for _, job := range jobs {
			if !job.PreviousUpdatedAt.Before(recentCutoff) {
				recentlyUpdated++
			}
			// Legacy workers created partial files before recording a file path.
			if _, err := uuid.Parse(job.ID); err == nil {
				paths, err := filepath.Glob(filepath.Join(os.TempDir(), "logchef-export-"+job.ID+"-*"))
				if err != nil {
					s.log.Error("failed to find interrupted export artifacts", "error", err, "job_id", job.ID)
				}
				if job.FilePath != "" {
					paths = append(paths, job.FilePath)
				}
				for _, path := range paths {
					if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
						s.log.Error("failed to remove interrupted export artifact", "error", err, "job_id", job.ID)
					}
				}
			}
		}
	}
}

func (s *Server) finishExportJob(ctx context.Context, jobID string, file *os.File, path string, complete bool, panicValue any) {
	if file != nil {
		_ = file.Close()
	}
	if !complete && path != "" {
		_ = os.Remove(path)
	}
	if panicValue != nil {
		s.log.Error("export job panicked", "job_id", jobID, "panic", panicValue)
		s.failExportJob(ctx, jobID, path, "internal error while running export")
	}
	if ctx.Err() != nil && !complete {
		reason := "export cancelled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "export timed out"
		}
		s.failExportJob(ctx, jobID, path, reason)
	}
}

func (s *Server) exportJobTimeout(requested *int) (int, error) {
	timeout := s.config.Export.DefaultTimeoutSeconds
	if requested != nil {
		timeout = *requested
	}
	if err := models.ValidateQueryTimeout(&timeout); err != nil {
		return 0, err
	}
	if s.config.Export.MaxTimeoutSeconds > 0 && timeout > s.config.Export.MaxTimeoutSeconds {
		return 0, fmt.Errorf("query timeout cannot exceed %d seconds for Download", s.config.Export.MaxTimeoutSeconds)
	}
	return timeout, nil
}
