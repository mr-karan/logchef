package server

import (
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/updatecheck"
)

// newUpdateChecker returns the release checker, or nil when server.check_updates
// is off or the running build is not a stable release.
func newUpdateChecker(cfg *config.Config, version string, log *slog.Logger) *updatecheck.Checker {
	if !cfg.Server.CheckUpdates {
		return nil
	}
	checker, err := updatecheck.New(updatecheck.Options{Version: version, Logger: log.With("component", "update_check")})
	if err != nil {
		log.Debug("update checks skipped: not a stable release build", "version", version)
		return nil
	}
	return checker
}

// startUpdateChecker runs the checker on the server's background context, so
// Shutdown cancels its timer and any request in flight.
func (s *Server) startUpdateChecker() {
	if s.updates == nil {
		return
	}
	s.startBackgroundTask(func() { s.updates.Run(s.baseCtx) })
}

// updateStatusResponse is the cached result of the release check.
// AvailableVersion is null unless a newer stable release is known.
type updateStatusResponse struct {
	Enabled          bool       `json:"enabled"`
	CurrentVersion   string     `json:"current_version"`
	AvailableVersion *string    `json:"available_version"`
	ReleaseNotesURL  *string    `json:"release_notes_url"`
	CheckedAt        *time.Time `json:"checked_at"`
}

// handleGetUpdateStatus returns the cached release check. It never contacts
// the release feed.
// URL: GET /api/v1/admin/update-status
// Requires: global admin, browser session
func (s *Server) handleGetUpdateStatus(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "private, no-store")
	resp := updateStatusResponse{Enabled: s.updates != nil, CurrentVersion: s.version}
	if s.updates != nil {
		resp.CurrentVersion = s.updates.CurrentVersion()
		st := s.updates.Status()
		if st.AvailableVersion != "" {
			resp.AvailableVersion = &st.AvailableVersion
			resp.ReleaseNotesURL = &st.ReleaseNotesURL
		}
		if !st.CheckedAt.IsZero() {
			checkedAt := st.CheckedAt.UTC()
			resp.CheckedAt = &checkedAt
		}
	}
	return SendSuccess(c, fiber.StatusOK, resp)
}
