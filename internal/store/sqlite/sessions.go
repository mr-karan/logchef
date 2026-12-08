package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/mr-karan/logchef/internal/store/sqlite/sqlc"
	"github.com/mr-karan/logchef/pkg/models"
)

// Session methods

// CreateSession inserts a new session record.
func (db *DB) CreateSession(ctx context.Context, session *models.Session) error {

	params := sqlc.CreateSessionParams{
		ID:        string(session.ID),
		UserID:    int64(session.UserID),
		ExpiresAt: session.ExpiresAt,
		CreatedAt: time.Now(),
	}

	err := db.writeQueries.CreateSession(ctx, params)
	if err != nil {
		db.log.Error("failed to create session record in db",
			"error", err,
			"session_id", session.ID,
			"user_id", session.UserID,
		)
		return fmt.Errorf("error creating session: %w", err)
	}
	return nil
}

// GetSession retrieves a session by its unique ID.
// Returns core.ErrSessionNotFound (via handleNotFoundError) if not found.
func (db *DB) GetSession(ctx context.Context, sessionID models.SessionID) (*models.Session, error) {

	sqlcSession, err := db.readQueries.GetSession(ctx, string(sessionID))
	if err != nil {
		// Use handleNotFoundError for consistent not-found error handling.
		return nil, handleNotFoundError(err, fmt.Sprintf("getting session id %s", sessionID))
	}

	// Map sqlc result to domain model.
	session := &models.Session{
		ID:        models.SessionID(sqlcSession.ID),
		UserID:    models.UserID(sqlcSession.UserID),
		ExpiresAt: sqlcSession.ExpiresAt,
		CreatedAt: sqlcSession.CreatedAt,
	}

	return session, nil
}

// DeleteSession removes a specific session record by ID.
// Returns nil if the session was deleted or did not exist.
func (db *DB) DeleteSession(ctx context.Context, sessionID models.SessionID) error {

	err := db.writeQueries.DeleteSession(ctx, string(sessionID))
	if err != nil {
		// sqlc Delete typically doesn't return ErrNoRows. Log other errors.
		db.log.Error("failed to delete session record from db",
			"error", err,
			"session_id", sessionID,
		)
		return fmt.Errorf("error deleting session: %w", err)
	}
	return nil
}

// DeleteUserSessions removes all session records associated with a specific user ID.
func (db *DB) DeleteUserSessions(ctx context.Context, userID models.UserID) error {

	err := db.writeQueries.DeleteUserSessions(ctx, int64(userID))
	if err != nil {
		db.log.Error("failed to delete user sessions from db",
			"error", err,
			"user_id", userID,
		)
		return fmt.Errorf("error deleting user sessions: %w", err)
	}
	return nil
}

// DeleteUserSessionsExcept removes all of a user's sessions except keep.
func (db *DB) DeleteUserSessionsExcept(ctx context.Context, userID models.UserID, keep models.SessionID) error {
	err := db.writeQueries.DeleteUserSessionsExcept(ctx, sqlc.DeleteUserSessionsExceptParams{
		UserID: int64(userID),
		ID:     string(keep),
	})
	if err != nil {
		db.log.Error("failed to delete other user sessions from db", "error", err, "user_id", userID)
		return fmt.Errorf("error deleting user sessions: %w", err)
	}
	return nil
}

// CountUserSessions returns the number of currently active (non-expired) sessions for a user.
func (db *DB) CountUserSessions(ctx context.Context, userID models.UserID) (int, error) {

	// Count sessions where the expiration time is in the future.
	count, err := db.readQueries.CountUserSessions(ctx, sqlc.CountUserSessionsParams{
		UserID:    int64(userID),
		ExpiresAt: time.Now(),
	})
	if err != nil {
		db.log.Error("failed to count user sessions in db",
			"error", err,
			"user_id", userID,
		)
		return 0, fmt.Errorf("error counting user sessions: %w", err)
	}

	return int(count), nil
}

// DeleteExpiredSessions removes all sessions whose expiry is at or before the
// given time. Used by the periodic session sweeper.
func (db *DB) DeleteExpiredSessions(ctx context.Context, before time.Time) error {

	if err := db.writeQueries.DeleteExpiredSessions(ctx, before); err != nil {
		db.log.Error("failed to delete expired sessions from db", "error", err)
		return fmt.Errorf("error deleting expired sessions: %w", err)
	}
	return nil
}
