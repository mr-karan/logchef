package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mr-karan/logchef/internal/store/sqlite/sqlc"
	"github.com/mr-karan/logchef/pkg/models"
)

// OAuth authorization server persistence. Times are stored as Unix
// milliseconds so SQL can compare them; see 000033_oauth.up.sql.

var errOAuthRootOnly = errors.New("oauth replay handling must not run inside WithTx")

func (db *DB) CreateOAuthAuthRequest(ctx context.Context, req *models.OAuthAuthRequest) error {
	scopes, err := marshalTokenScopes(req.Scopes)
	if err != nil {
		return err
	}
	err = db.writeQueries.CreateOAuthAuthRequest(ctx, sqlc.CreateOAuthAuthRequestParams{
		ID:            string(req.ID),
		ClientID:      string(req.ClientID),
		RedirectUri:   req.RedirectURI,
		Resource:      req.Resource,
		Scopes:        scopes,
		OfflineAccess: boolToInt(req.OfflineAccess),
		CodeChallenge: req.CodeChallenge,
		State:         req.State,
		ExpiresAt:     req.ExpiresAt.UnixMilli(),
		CreatedAt:     req.CreatedAt.UnixMilli(),
	})
	if isUniqueConstraintSQLiteError(err, "", "") {
		return models.ErrConflict
	}
	if err != nil {
		return fmt.Errorf("creating oauth auth request: %w", err)
	}
	return nil
}

func (db *DB) GetOAuthAuthRequest(ctx context.Context, id models.OAuthAuthRequestID) (*models.OAuthAuthRequest, error) {
	row, err := db.readQueries.GetOAuthAuthRequest(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("getting oauth auth request: %w", err)
	}
	return authRequestFromRow(row), nil
}

func (db *DB) ApproveOAuthAuthRequest(ctx context.Context, id models.OAuthAuthRequestID, userID models.UserID, approval models.OAuthGrantApproval, now time.Time) (*models.OAuthGrant, error) {
	var grant *models.OAuthGrant
	err := db.inWriteTx(ctx, func(q *sqlc.Queries) error {
		req, err := q.ClaimOAuthAuthRequestDecision(ctx, sqlc.ClaimOAuthAuthRequestDecisionParams{
			Now:    nullMillis(now),
			UserID: sql.NullInt64{Int64: int64(userID), Valid: true},
			ID:     string(id),
		})
		if errors.Is(err, sql.ErrNoRows) {
			return models.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("claiming oauth auth request: %w", err)
		}
		readScopes := approval.ReadScopes
		if readScopes == nil {
			readScopes = unmarshalTokenScopes(req.Scopes)
		}
		readJSON, err := marshalTokenScopes(readScopes)
		if err != nil {
			return err
		}
		writeJSON, err := marshalTokenScopes(approval.WriteScopes)
		if err != nil {
			return err
		}
		var writeExpiresAt sql.NullInt64
		if len(approval.WriteScopes) > 0 && approval.WriteExpiresAt != nil {
			writeExpiresAt = nullMillis(*approval.WriteExpiresAt)
		}
		row, err := q.CreateOAuthGrant(ctx, sqlc.CreateOAuthGrantParams{
			UserID:         int64(userID),
			ClientID:       req.ClientID,
			Resource:       req.Resource,
			Scopes:         readJSON,
			WriteScopes:    writeJSON,
			WriteExpiresAt: writeExpiresAt,
			OfflineAccess:  req.OfflineAccess,
			CreatedAt:      now.UnixMilli(),
		})
		if err != nil {
			return fmt.Errorf("creating oauth grant: %w", err)
		}
		combined := make([]models.TokenScope, 0, len(readScopes)+len(approval.WriteScopes))
		combined = append(combined, readScopes...)
		combined = append(combined, approval.WriteScopes...)
		combinedJSON, err := marshalTokenScopes(combined)
		if err != nil {
			return err
		}
		if err := q.SetOAuthAuthRequestGrant(ctx, sqlc.SetOAuthAuthRequestGrantParams{
			GrantID: sql.NullInt64{Int64: row.ID, Valid: true},
			Scopes:  combinedJSON,
			ID:      req.ID,
		}); err != nil {
			return fmt.Errorf("linking oauth grant: %w", err)
		}
		grant = grantFromRow(row)
		return nil
	})
	return grant, err
}

func (db *DB) DenyOAuthAuthRequest(ctx context.Context, id models.OAuthAuthRequestID, userID models.UserID, now time.Time) error {
	_, err := db.writeQueries.ClaimOAuthAuthRequestDecision(ctx, sqlc.ClaimOAuthAuthRequestDecisionParams{
		Now:    nullMillis(now),
		UserID: sql.NullInt64{Int64: int64(userID), Valid: true},
		Denied: 1,
		ID:     string(id),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return models.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("denying oauth auth request: %w", err)
	}
	return nil
}

func (db *DB) SaveOAuthAuthCode(ctx context.Context, id models.OAuthAuthRequestID, codeHash models.OAuthSecretHash, expiresAt time.Time) error {
	n, err := db.writeQueries.SaveOAuthAuthCode(ctx, sqlc.SaveOAuthAuthCodeParams{
		CodeHash:      sql.NullString{String: codeHash.Hex(), Valid: true},
		CodeExpiresAt: nullMillis(expiresAt),
		ID:            string(id),
	})
	if err != nil {
		return fmt.Errorf("saving oauth auth code: %w", err)
	}
	if n == 0 {
		return models.ErrNotFound
	}
	return nil
}

func (db *DB) ConsumeAuthCode(ctx context.Context, codeHash models.OAuthSecretHash, now time.Time) (*models.OAuthAuthRequest, *models.OAuthGrant, error) {
	if db.inTx {
		return nil, nil, errOAuthRootOnly
	}
	hash := sql.NullString{String: codeHash.Hex(), Valid: true}
	row, err := db.writeQueries.ConsumeOAuthAuthCode(ctx, sqlc.ConsumeOAuthAuthCodeParams{Now: nullMillis(now), CodeHash: hash})
	if err == nil {
		return authRequestFromRow(row), nil, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, fmt.Errorf("consuming oauth auth code: %w", err)
	}

	state, err := db.writeQueries.GetOAuthAuthCodeState(ctx, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, models.ErrOAuthInvalidGrant
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reading oauth auth code state: %w", err)
	}
	if !state.CodeConsumedAt.Valid || !state.GrantID.Valid {
		return nil, nil, models.ErrOAuthInvalidGrant
	}
	// The consumption above already committed; this revocation commits on
	// its own, so the caller's failure path cannot roll it back.
	revoked, err := revokeOAuthGrant(ctx, db.writeQueries, state.GrantID.Int64, models.OAuthRevokeCodeReplay, now)
	if err != nil {
		return nil, nil, fmt.Errorf("revoking oauth grant after code replay: %w", err)
	}
	return nil, revoked, models.ErrOAuthCodeReplay
}

func (db *DB) IssueOAuthTokens(ctx context.Context, grantID models.OAuthGrantID, issue models.OAuthTokenIssue, now time.Time) error {
	return db.inWriteTx(ctx, func(q *sqlc.Queries) error {
		return issueOAuthTokens(ctx, q, int64(grantID), issue, now)
	})
}

func (db *DB) CheckRefreshToken(ctx context.Context, tokenHash models.OAuthSecretHash, now time.Time) (models.RefreshOutcome, error) {
	if db.inTx {
		return models.RefreshOutcome{}, errOAuthRootOnly
	}
	return classifyRefreshToken(ctx, db.writeQueries, tokenHash, now)
}

func (db *DB) RotateRefreshToken(ctx context.Context, oldHash models.OAuthSecretHash, issue models.OAuthTokenIssue, now time.Time) (models.RefreshOutcome, error) {
	if db.inTx {
		return models.RefreshOutcome{}, errOAuthRootOnly
	}
	if issue.RefreshHash == nil {
		return models.RefreshOutcome{}, errors.New("refresh rotation needs a new refresh token")
	}
	var out models.RefreshOutcome
	// A replay returns nil from the callback so the grant revocation commits.
	err := db.inWriteTx(ctx, func(q *sqlc.Queries) error {
		grantID, err := q.ConsumeOAuthRefreshToken(ctx, sqlc.ConsumeOAuthRefreshTokenParams{
			Now:            nullMillis(now),
			ReplacedByHash: sql.NullString{String: issue.RefreshHash.Hex(), Valid: true},
			TokenHash:      oldHash.Hex(),
		})
		if errors.Is(err, sql.ErrNoRows) {
			out, err = classifyRefreshToken(ctx, q, oldHash, now)
			if out.Kind != models.RefreshReplay {
				out = models.RefreshOutcome{Kind: models.RefreshInvalid}
			}
			return err
		}
		if err != nil {
			return fmt.Errorf("consuming oauth refresh token: %w", err)
		}
		if err := issueOAuthTokens(ctx, q, grantID, issue, now); err != nil {
			return err
		}
		row, err := q.GetOAuthGrant(ctx, grantID)
		if err != nil {
			return fmt.Errorf("getting oauth grant: %w", err)
		}
		out = models.RefreshOutcome{Kind: models.RefreshOK, Grant: *grantFromRow(row)}
		return nil
	})
	if err != nil {
		return models.RefreshOutcome{}, err
	}
	return out, nil
}

func (db *DB) AuthenticateOAuthAccessToken(ctx context.Context, idHash models.OAuthSecretHash, resource string, now time.Time) (*models.OAuthGrant, *models.User, error) {
	row, err := db.readQueries.AuthenticateOAuthAccessToken(ctx, sqlc.AuthenticateOAuthAccessTokenParams{
		IDHash:   idHash.Hex(),
		Now:      now.UnixMilli(),
		Resource: resource,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, models.ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("authenticating oauth access token: %w", err)
	}
	return grantFromRow(row.OauthGrant), mapUserRowToModel(row.User), nil
}

func (db *DB) TouchOAuthGrant(ctx context.Context, id models.OAuthGrantID, now time.Time) error {
	if err := db.writeQueries.TouchOAuthGrant(ctx, sqlc.TouchOAuthGrantParams{
		LastUsedAt: nullMillis(now),
		ID:         int64(id),
	}); err != nil {
		return fmt.Errorf("touching oauth grant: %w", err)
	}
	return nil
}

func (db *DB) RevokeGrant(ctx context.Context, id models.OAuthGrantID, userID models.UserID, now time.Time) (*models.OAuthGrant, error) {
	row, err := db.writeQueries.RevokeOAuthGrantForUser(ctx, sqlc.RevokeOAuthGrantForUserParams{
		Now:    nullMillis(now),
		Reason: sql.NullString{String: string(models.OAuthRevokeUser), Valid: true},
		ID:     int64(id),
		UserID: int64(userID),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("revoking oauth grant: %w", err)
	}
	return grantFromRow(row), nil
}

func (db *DB) RevokeGrantWrites(ctx context.Context, id models.OAuthGrantID, userID models.UserID) (before, after *models.OAuthGrant, err error) {
	err = db.inWriteTx(ctx, func(q *sqlc.Queries) error {
		cur, err := q.GetActiveOAuthGrantForUser(ctx, sqlc.GetActiveOAuthGrantForUserParams{
			ID:     int64(id),
			UserID: int64(userID),
		})
		if errors.Is(err, sql.ErrNoRows) {
			return models.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("loading oauth grant for write revoke: %w", err)
		}
		updated, err := q.ClearOAuthGrantWritesForUser(ctx, sqlc.ClearOAuthGrantWritesForUserParams{
			ID:     int64(id),
			UserID: int64(userID),
		})
		if errors.Is(err, sql.ErrNoRows) {
			return models.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("clearing oauth grant write scopes: %w", err)
		}
		before = grantFromRow(cur)
		after = grantFromRow(updated)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

func (db *DB) RevokeGrantByToken(ctx context.Context, tokenHash models.OAuthSecretHash, clientID models.OAuthClientID, now time.Time) (*models.OAuthGrant, error) {
	row, err := db.writeQueries.RevokeOAuthGrantByToken(ctx, sqlc.RevokeOAuthGrantByTokenParams{
		Now:       nullMillis(now),
		Reason:    sql.NullString{String: string(models.OAuthRevokeTokenEndpoint), Valid: true},
		ClientID:  string(clientID),
		TokenHash: tokenHash.Hex(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("revoking oauth grant by token: %w", err)
	}
	return grantFromRow(row), nil
}

func (db *DB) ListGrantsForUser(ctx context.Context, userID models.UserID) ([]*models.OAuthGrant, error) {
	rows, err := db.readQueries.ListOAuthGrantsForUser(ctx, int64(userID))
	if err != nil {
		return nil, fmt.Errorf("listing oauth grants: %w", err)
	}
	grants := make([]*models.OAuthGrant, len(rows))
	for i := range rows {
		grants[i] = grantFromRow(rows[i])
	}
	return grants, nil
}

func (db *DB) DeleteExpiredOAuthRows(ctx context.Context, now time.Time) error {
	ms := now.UnixMilli()
	return db.inWriteTx(ctx, func(q *sqlc.Queries) error {
		if err := q.DeleteExpiredOAuthAuthRequests(ctx, ms); err != nil {
			return fmt.Errorf("deleting expired oauth auth requests: %w", err)
		}
		if err := q.DeleteExpiredOAuthAccessTokens(ctx, ms); err != nil {
			return fmt.Errorf("deleting expired oauth access tokens: %w", err)
		}
		if err := q.DeleteExpiredOAuthRefreshFamilies(ctx, ms); err != nil {
			return fmt.Errorf("deleting expired oauth refresh tokens: %w", err)
		}
		return nil
	})
}

// inWriteTx runs fn in one write transaction. On a tx-scoped handle it joins
// the caller's transaction instead.
func (db *DB) inWriteTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	if db.inTx {
		return fn(db.writeQueries)
	}
	tx, err := db.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	if err := fn(db.writeQueries.WithTx(tx)); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			db.log.Error("failed to roll back transaction", "error", rbErr, "cause", err)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

func issueOAuthTokens(ctx context.Context, q *sqlc.Queries, grantID int64, issue models.OAuthTokenIssue, now time.Time) error {
	n, err := q.InsertOAuthAccessToken(ctx, sqlc.InsertOAuthAccessTokenParams{
		IDHash:    issue.AccessIDHash.Hex(),
		ExpiresAt: issue.AccessExpiresAt.UnixMilli(),
		CreatedAt: now.UnixMilli(),
		GrantID:   grantID,
	})
	if err != nil {
		return fmt.Errorf("inserting oauth access token: %w", err)
	}
	if n == 0 {
		return models.ErrOAuthInvalidGrant
	}
	if issue.RefreshHash == nil {
		return nil
	}
	if _, err := q.InsertOAuthRefreshToken(ctx, sqlc.InsertOAuthRefreshTokenParams{
		TokenHash: issue.RefreshHash.Hex(),
		ExpiresAt: issue.RefreshExpiresAt.UnixMilli(),
		CreatedAt: now.UnixMilli(),
		GrantID:   grantID,
	}); err != nil {
		return fmt.Errorf("inserting oauth refresh token: %w", err)
	}
	return nil
}

// classifyRefreshToken reads a refresh token's state. A consumed token is a
// replay: the grant is revoked through q, which commits with q's transaction.
func classifyRefreshToken(ctx context.Context, q *sqlc.Queries, tokenHash models.OAuthSecretHash, now time.Time) (models.RefreshOutcome, error) {
	invalid := models.RefreshOutcome{Kind: models.RefreshInvalid}
	row, err := q.GetOAuthRefreshTokenState(ctx, tokenHash.Hex())
	if errors.Is(err, sql.ErrNoRows) {
		return invalid, nil
	}
	if err != nil {
		return models.RefreshOutcome{}, fmt.Errorf("reading oauth refresh token: %w", err)
	}
	if row.ConsumedAt.Valid {
		revoked, err := revokeOAuthGrant(ctx, q, row.OauthGrant.ID, models.OAuthRevokeRefreshReplay, now)
		if err != nil {
			return models.RefreshOutcome{}, fmt.Errorf("revoking oauth grant after refresh replay: %w", err)
		}
		return models.RefreshOutcome{Kind: models.RefreshReplay, Revoked: revoked}, nil
	}
	if row.ExpiresAt <= now.UnixMilli() || row.OauthGrant.RevokedAt.Valid {
		return invalid, nil
	}
	return models.RefreshOutcome{Kind: models.RefreshOK, Grant: *grantFromRow(row.OauthGrant)}, nil
}

// revokeOAuthGrant revokes an active grant and returns it. It returns nil
// when the grant was already revoked, so only one caller reports it.
func revokeOAuthGrant(ctx context.Context, q *sqlc.Queries, id int64, reason models.OAuthRevokeReason, now time.Time) (*models.OAuthGrant, error) {
	row, err := q.RevokeOAuthGrant(ctx, sqlc.RevokeOAuthGrantParams{
		Now:    nullMillis(now),
		Reason: sql.NullString{String: string(reason), Valid: true},
		ID:     id,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return grantFromRow(row), nil
}

func grantFromRow(row sqlc.OauthGrant) *models.OAuthGrant {
	return &models.OAuthGrant{
		ID:             models.OAuthGrantID(row.ID),
		UserID:         models.UserID(row.UserID),
		ClientID:       models.OAuthClientID(row.ClientID),
		Resource:       row.Resource,
		Scopes:         unmarshalTokenScopes(row.Scopes),
		WriteScopes:    unmarshalTokenScopes(row.WriteScopes),
		WriteExpiresAt: fromNullMillis(row.WriteExpiresAt),
		OfflineAccess:  row.OfflineAccess == 1,
		CreatedAt:      fromMillis(row.CreatedAt),
		LastUsedAt:     fromNullMillis(row.LastUsedAt),
		RevokedAt:      fromNullMillis(row.RevokedAt),
		RevokeReason:   models.OAuthRevokeReason(row.RevokeReason.String),
	}
}

func authRequestFromRow(row sqlc.OauthAuthRequest) *models.OAuthAuthRequest {
	req := &models.OAuthAuthRequest{
		ID:            models.OAuthAuthRequestID(row.ID),
		ClientID:      models.OAuthClientID(row.ClientID),
		RedirectURI:   row.RedirectUri,
		Resource:      row.Resource,
		Scopes:        unmarshalTokenScopes(row.Scopes),
		OfflineAccess: row.OfflineAccess == 1,
		CodeChallenge: row.CodeChallenge,
		State:         row.State,
		DecidedAt:     fromNullMillis(row.DecidedAt),
		Denied:        row.Denied == 1,
		ExpiresAt:     fromMillis(row.ExpiresAt),
		CreatedAt:     fromMillis(row.CreatedAt),
	}
	if row.UserID.Valid {
		id := models.UserID(row.UserID.Int64)
		req.UserID = &id
	}
	if row.GrantID.Valid {
		id := models.OAuthGrantID(row.GrantID.Int64)
		req.GrantID = &id
	}
	return req
}

func nullMillis(t time.Time) sql.NullInt64 {
	return sql.NullInt64{Int64: t.UnixMilli(), Valid: true}
}

func fromMillis(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

func fromNullMillis(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMillis(v.Int64)
	return &t
}
