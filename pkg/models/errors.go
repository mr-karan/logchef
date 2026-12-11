package models

import (
	"errors"
	"fmt"
)

// ErrorType represents the type of error that occurred
type ErrorType string

// Common error types
const (
	// ValidationErrorType indicates a validation error
	ValidationErrorType ErrorType = "ValidationError"

	// NotFoundErrorType indicates a resource was not found
	NotFoundErrorType ErrorType = "NotFoundError"

	// AuthenticationErrorType indicates an authentication error
	AuthenticationErrorType ErrorType = "AuthenticationError"

	// SessionRequiredErrorType indicates a human-only route or action that
	// refuses bearer tokens and requires a browser session in the web UI.
	SessionRequiredErrorType ErrorType = "session_required"

	// AuthorizationErrorType indicates an authorization error
	AuthorizationErrorType ErrorType = "AuthorizationError"

	// OutboundApprovalRequiredErrorType indicates an OAuth grant attempted to
	// attach or mutate a rule with an outside notification destination.
	OutboundApprovalRequiredErrorType ErrorType = "outbound_approval_required"

	// WriteGrantExpiredErrorType indicates an OAuth sign-in's temporary write
	// grant has expired and the caller must re-authorize write access.
	WriteGrantExpiredErrorType ErrorType = "write_grant_expired"

	// ConflictErrorType indicates a resource conflict (e.g., already exists)
	ConflictErrorType ErrorType = "ConflictError"

	// DatabaseErrorType indicates a database error
	DatabaseErrorType ErrorType = "DatabaseError"

	// ExternalServiceErrorType indicates an error with an external service
	ExternalServiceErrorType ErrorType = "ExternalServiceError"

	// GeneralErrorType is a fallback for general errors
	GeneralErrorType ErrorType = "GeneralError"

	// DemoInstanceErrorType indicates an operation not permitted in demo mode
	DemoInstanceErrorType ErrorType = "DEMO_INSTANCE"

	// ManagedResourceErrorType indicates a mutation attempted on a config-managed resource
	ManagedResourceErrorType ErrorType = "ManagedResourceError"

	// ActivityUnsupportedErrorType indicates a source cannot report recent activity
	ActivityUnsupportedErrorType ErrorType = "ActivityUnsupported"

	// ActivityLimitExceededErrorType indicates recent activity exceeded scan limits
	// or an opted-in View activity time limit.
	ActivityLimitExceededErrorType ErrorType = "ActivityLimitExceeded"
)

// ErrorResponse represents a standardized error response
type ErrorResponse struct {
	Message string    `json:"message"`
	Type    ErrorType `json:"error_type"`
	Details any       `json:"details,omitempty"`
}

// Error definitions. These are the canonical, backend-neutral sentinels that
// every store implementation (SQLite, Postgres) translates its driver errors
// into, so callers branch with errors.Is without importing a backend package.
var (
	// ErrNotFound is returned when a resource is not found.
	ErrNotFound = errors.New("not found")
	// ErrConflict is returned when a write violates a uniqueness or other
	// constraint (e.g. a duplicate key, or the one-personal-collection-per-user
	// partial index), or when a compare-and-swap finds that another write
	// already moved the row.
	ErrConflict = errors.New("conflict")
	// ErrUserNotFound is a not-found specialized for users; it wraps ErrNotFound
	// so errors.Is(err, ErrNotFound) holds.
	ErrUserNotFound = fmt.Errorf("%w: user", ErrNotFound)
	// ErrTeamNotFound is a not-found specialized for teams; it wraps ErrNotFound.
	ErrTeamNotFound = fmt.Errorf("%w: team", ErrNotFound)
	// ErrDatabaseBusy is returned when the database could not serialize a
	// transaction: SQLite stayed busy past its timeout, or Postgres reported a
	// serialization failure or deadlock. Nothing was written. The caller
	// retries the whole transaction.
	ErrDatabaseBusy = errors.New("database busy")
)

// IsDatabaseBusy reports whether err is (or wraps) ErrDatabaseBusy.
func IsDatabaseBusy(err error) bool { return errors.Is(err, ErrDatabaseBusy) }

// IsNotFound reports whether err is (or wraps) ErrNotFound. Use this instead of
// importing a backend package: every store translates its driver's no-rows
// error into ErrNotFound, so this is the one backend-neutral not-found check.
func IsNotFound(err error) bool { return errors.Is(err, ErrNotFound) }

// IsConflict reports whether err is (or wraps) ErrConflict — a uniqueness or
// other constraint violation, translated identically by every store backend.
func IsConflict(err error) bool { return errors.Is(err, ErrConflict) }
