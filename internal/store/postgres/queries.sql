-- Sources

-- name: CreateSource :one
-- Create a new source entry
INSERT INTO sources (
    name, _meta_is_auto_created, source_type, _meta_ts_field, _meta_severity_field, connection_config, identity_key, description, ttl_days, managed, secret_ref, header_secret_refs, created_at, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, now(), now())
RETURNING id;

-- name: GetSource :one
-- Get a single source by ID
SELECT * FROM sources WHERE id = $1;

-- name: GetSourceForUpdate :one
-- Get a source by ID and lock the row until the transaction ends
SELECT * FROM sources WHERE id = $1 FOR NO KEY UPDATE;

-- name: GetSourceByIdentityKey :one
-- Get a single source by provider-computed identity key
SELECT * FROM sources WHERE identity_key = $1;

-- name: ListSources :many
-- Get all sources ordered by creation date
SELECT * FROM sources ORDER BY created_at DESC;

-- name: UpdateSource :exec
-- Update an existing source
UPDATE sources
SET name = $1,
    _meta_is_auto_created = $2,
    source_type = $3,
    _meta_ts_field = $4,
    _meta_severity_field = $5,
    connection_config = $6,
    identity_key = $7,
    description = $8,
    ttl_days = $9,
    managed = $10,
    secret_ref = $11,
    header_secret_refs = $12,
    updated_at = now()
WHERE id = $13;

-- name: DeleteSource :exec
-- Delete a source by ID
DELETE FROM sources WHERE id = $1;

-- Users

-- name: CreateUser :one
-- Create a new user
INSERT INTO users (email, full_name, role, status, last_login_at, account_type)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id;

-- name: GetUser :one
-- Get a user by ID
SELECT * FROM users WHERE id = $1;

-- name: GetUserForUpdate :one
-- Get a user by ID and lock the row until the transaction ends
SELECT * FROM users WHERE id = $1 FOR NO KEY UPDATE;

-- name: GetUserByEmail :one
-- Get a user by email
SELECT * FROM users WHERE email = $1;

-- name: SetUserPasswordHash :exec
-- Set (or clear) a user's local-auth bcrypt hash
UPDATE users SET password_hash = $1, updated_at = now() WHERE id = $2;

-- name: UpdateUser :exec
-- Update a user
UPDATE users
SET email = $1,
    full_name = $2,
    role = $3,
    status = $4,
    last_login_at = $5,
    last_active_at = $6,
    updated_at = $7
WHERE id = $8;

-- name: UpdateUserLastLogin :exec
-- Record a login without rewriting the rest of the user row
UPDATE users SET last_login_at = $2, updated_at = now() WHERE id = $1;

-- name: ListUsers :many
-- List all users
SELECT * FROM users ORDER BY created_at ASC;

-- name: ListServiceAccounts :many
-- List service principals
SELECT * FROM users WHERE account_type = 'service' ORDER BY created_at ASC;

-- name: CountAdminUsers :one
-- Count active admin users
SELECT COUNT(*) FROM users WHERE role = $1 AND status = $2;

-- name: LockMembershipWrites :exec
-- Hold a transaction-scoped advisory lock
SELECT pg_advisory_xact_lock($1);

-- name: DeleteUser :exec
-- Delete a user by ID
DELETE FROM users WHERE id = $1;

-- User Preferences

-- name: GetUserPreferences :one
-- Get user preferences by user ID
SELECT * FROM user_preferences WHERE user_id = $1;

-- name: UpsertUserPreferences :exec
-- Insert or update user preferences
INSERT INTO user_preferences (user_id, preferences_json, created_at, updated_at)
VALUES ($1, $2, now(), now())
ON CONFLICT(user_id) DO UPDATE SET
    preferences_json = excluded.preferences_json,
    updated_at = now();

-- Sessions

-- name: CreateSession :exec
-- Create a new session
INSERT INTO sessions (id, user_id, expires_at, created_at)
VALUES ($1, $2, $3, $4);

-- name: GetSession :one
-- Get a session by ID
SELECT * FROM sessions WHERE id = $1;

-- name: DeleteSession :exec
-- Delete a session by ID
DELETE FROM sessions WHERE id = $1;

-- name: DeleteUserSessions :exec
-- Delete all sessions for a user
DELETE FROM sessions WHERE user_id = $1;

-- name: DeleteUserSessionsExcept :exec
-- Delete all sessions for a user except one (the caller's current session)
DELETE FROM sessions WHERE user_id = $1 AND id <> $2;

-- name: CountUserSessions :one
-- Count active sessions for a user
SELECT COUNT(*) FROM sessions WHERE user_id = $1 AND expires_at > $2;

-- name: DeleteExpiredSessions :exec
-- Delete all sessions whose expiry is at or before the given time
DELETE FROM sessions WHERE expires_at <= $1;

-- Teams

-- name: CreateTeam :one
-- Create a new team
INSERT INTO teams (name, description)
VALUES ($1, $2)
RETURNING id;

-- name: GetTeam :one
-- Get a team by ID
SELECT * FROM teams WHERE id = $1;

-- name: GetTeamForUpdate :one
-- Get a team by ID and lock the row until the transaction ends
SELECT * FROM teams WHERE id = $1 FOR NO KEY UPDATE;

-- name: UpdateTeam :exec
-- Update a team
UPDATE teams
SET name = $1,
    description = $2,
    updated_at = $3
WHERE id = $4;

-- name: DeleteTeam :exec
-- Delete a team by ID
DELETE FROM teams WHERE id = $1;

-- name: ListTeams :many
-- List all teams
SELECT t.*, COUNT(tm.user_id) as member_count
FROM teams t
LEFT JOIN team_members tm ON t.id = tm.team_id
GROUP BY t.id
ORDER BY t.created_at DESC;

-- Team Members

-- name: InsertTeamMember :execrows
-- Add a member to a team and report through the row count whether this call
-- inserted it; an existing member is left as it is.
INSERT INTO team_members (team_id, user_id, role)
VALUES ($1, $2, $3)
ON CONFLICT (team_id, user_id) DO NOTHING;

-- name: AddTeamMember :exec
-- Add a member to a team; adding an existing member is a no-op and keeps their role.
INSERT INTO team_members (team_id, user_id, role)
VALUES ($1, $2, $3)
ON CONFLICT (team_id, user_id) DO NOTHING;

-- name: GetTeamMember :one
-- Get a team member
SELECT * FROM team_members WHERE team_id = $1 AND user_id = $2;

-- name: GetTeamMemberForUpdate :one
-- Get a team member and lock the row until the transaction ends
SELECT * FROM team_members WHERE team_id = $1 AND user_id = $2 FOR UPDATE;

-- name: UpdateTeamMemberRole :exec
-- Update a team member's role
UPDATE team_members
SET role = $1
WHERE team_id = $2 AND user_id = $3;

-- name: RemoveTeamMember :exec
-- Remove a member from a team
DELETE FROM team_members
WHERE team_id = $1 AND user_id = $2;

-- name: ListTeamMembersWithDetails :many
-- List all members of a team with user details
SELECT tm.team_id, tm.user_id, tm.role, tm.created_at, u.email, u.full_name, u.account_type
FROM team_members tm
JOIN users u ON tm.user_id = u.id
WHERE tm.team_id = $1
ORDER BY tm.created_at ASC;

-- name: ListAllTeamMemberships :many
-- List every team membership with its team, for admin views of all users
SELECT tm.team_id, t.name AS team_name, t.managed AS team_managed, tm.user_id, tm.role, u.account_type, tm.created_at
FROM team_members tm
JOIN teams t ON t.id = tm.team_id
JOIN users u ON u.id = tm.user_id
ORDER BY LOWER(t.name), tm.team_id, tm.user_id;

-- name: ListUserTeams :many
-- List all teams a user is a member of
SELECT t.*
FROM teams t
JOIN team_members tm ON t.id = tm.team_id
WHERE tm.user_id = $1
ORDER BY t.name;

-- Team Sources

-- name: AddTeamSource :exec
-- Add a data source to a team; linking an already linked source is a no-op.
INSERT INTO team_sources (team_id, source_id)
VALUES ($1, $2)
ON CONFLICT (team_id, source_id) DO NOTHING;

-- name: RemoveTeamSource :exec
-- Remove a data source from a team
DELETE FROM team_sources WHERE team_id = $1 AND source_id = $2;

-- name: ListTeamSources :many
-- List all data sources in a team
SELECT s.*
FROM sources s
JOIN team_sources ts ON s.id = ts.source_id
WHERE ts.team_id = $1
ORDER BY s.created_at DESC;

-- name: ListSourceTeams :many
-- List all teams a data source is a member of
SELECT t.*
FROM teams t
JOIN team_sources ts ON t.id = ts.team_id
WHERE ts.source_id = $1
ORDER BY t.name;

-- Saved Queries (cross-team, source-scoped)

-- name: CreateSavedQuery :one
-- Insert a new saved query and return its id
INSERT INTO saved_queries (source_id, created_from_team_id, name, description, query_language, editor_mode, query_content, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id;

-- name: GetSavedQuery :one
-- Look up one saved query by id
SELECT * FROM saved_queries WHERE id = $1;

-- name: LockSavedQuery :one
-- Lock a saved query row until the transaction ends
SELECT id FROM saved_queries WHERE id = $1 FOR UPDATE;

-- name: UpdateSavedQuery :exec
-- Update a saved query's mutable fields
UPDATE saved_queries
SET name = $1,
    description = $2,
    query_language = $3,
    editor_mode = $4,
    query_content = $5,
    updated_at = now()
WHERE id = $6;

-- name: DeleteSavedQuery :exec
-- Delete a saved query
DELETE FROM saved_queries WHERE id = $1;

-- name: ListSavedQueriesForUser :many
-- List every saved query the user can see (any source attached to any of their teams)
SELECT
    sq.id,
    sq.source_id,
    sq.created_from_team_id,
    sq.name,
    sq.description,
    sq.query_language,
    sq.editor_mode,
    sq.query_content,
    sq.created_at,
    sq.updated_at,
    sq.created_by,
    s.name AS source_name
FROM saved_queries sq
JOIN sources s ON s.id = sq.source_id
WHERE sq.source_id IN (
    SELECT DISTINCT ts.source_id
    FROM team_sources ts
    JOIN team_members tm ON tm.team_id = ts.team_id
    WHERE tm.user_id = $1
)
ORDER BY sq.updated_at DESC;

-- name: ListSavedQueriesForUserBySource :many
-- List saved queries for a specific source, scoped to a user that has access to it
SELECT
    sq.id,
    sq.source_id,
    sq.created_from_team_id,
    sq.name,
    sq.description,
    sq.query_language,
    sq.editor_mode,
    sq.query_content,
    sq.created_at,
    sq.updated_at,
    sq.created_by,
    s.name AS source_name
FROM saved_queries sq
JOIN sources s ON s.id = sq.source_id
WHERE sq.source_id = $1
  AND EXISTS (
    SELECT 1 FROM team_sources ts
    JOIN team_members tm ON tm.team_id = ts.team_id
    WHERE ts.source_id = sq.source_id AND tm.user_id = $2
  )
ORDER BY sq.updated_at DESC;

-- name: ListAllSavedQueries :many
-- List every saved query without a source-access gate. This is only for the
-- global-admin browse surface; callers must authorize before invoking it.
SELECT
    sq.id,
    sq.source_id,
    sq.created_from_team_id,
    sq.name,
    sq.description,
    sq.query_language,
    sq.editor_mode,
    sq.query_content,
    sq.created_at,
    sq.updated_at,
    sq.created_by,
    s.name AS source_name
FROM saved_queries sq
JOIN sources s ON s.id = sq.source_id
ORDER BY sq.updated_at DESC;

-- Query Shares

-- name: CreateQueryShare :exec
-- Persist an ad hoc query share token
INSERT INTO query_shares (
    token,
    source_id,
    team_id,
    created_by,
    payload_json,
    expires_at
) VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetQueryShare :one
-- Retrieve an ad hoc query share by token with creator details
SELECT
    qs.token,
    qs.source_id,
    qs.team_id,
    qs.created_by,
    qs.payload_json,
    qs.expires_at,
    qs.last_accessed_at,
    qs.created_at,
    u.email,
    u.full_name
FROM query_shares qs
JOIN users u ON u.id = qs.created_by
WHERE qs.token = $1;

-- name: TouchQueryShare :exec
-- Update a query share's last access time
UPDATE query_shares
SET last_accessed_at = $1
WHERE token = $2;

-- name: DeleteQueryShare :one
-- Delete a query share and return its token
DELETE FROM query_shares
WHERE token = $1
RETURNING token;

-- name: PruneExpiredQueryShares :exec
-- Delete expired query shares
DELETE FROM query_shares
WHERE expires_at < $1;

-- Export Jobs

-- name: CreateExportJob :exec
-- Persist an async export job
INSERT INTO export_jobs (
    id,
    owner_instance_id,
    owner_process_id,
    source_id,
    created_by,
    status,
    format,
    request_json,
    expires_at,
    created_at,
    updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: GetExportJob :one
-- Retrieve an export job by ID
SELECT id, source_id, created_by, status, format, request_json, file_name, file_path, error_message, rows_exported, bytes_written, expires_at, completed_at, created_at, updated_at, owner_instance_id, owner_process_id
FROM export_jobs
WHERE id = $1;

-- name: UpdateExportJobRunning :one
-- Mark an export job as running and return its ID
UPDATE export_jobs
SET
    status = $1,
    error_message = NULL,
    updated_at = now()
WHERE id = $2
  AND status IN ('pending', 'running')
RETURNING id;

-- name: CompleteExportJob :one
-- Mark an export job as complete and return its ID
UPDATE export_jobs
SET
    status = $1,
    file_name = $2,
    file_path = $3,
    error_message = NULL,
    rows_exported = $4,
    bytes_written = $5,
    completed_at = $6,
    updated_at = $7
WHERE id = $8
  AND status IN ('pending', 'running')
RETURNING id;

-- name: FailExportJob :one
-- Mark an export job as failed and return its ID
UPDATE export_jobs
SET
    status = $1,
    file_name = NULL,
    file_path = NULL,
    error_message = $2,
    completed_at = NULL,
    updated_at = $3
WHERE id = $4
RETURNING id;

-- name: ListExpiredExportJobPaths :many
-- List artifact paths for expired export jobs
SELECT file_path
FROM export_jobs
WHERE expires_at < $1
  AND file_path IS NOT NULL;

-- name: DeleteExpiredExportJobs :exec
-- Delete expired export jobs
DELETE FROM export_jobs
WHERE expires_at < $1;

-- Additional queries for user-source and team-source access

-- name: TeamHasSource :one
-- Check if a team has access to a source
SELECT EXISTS(
    SELECT 1 FROM team_sources
    WHERE team_id = $1 AND source_id = $2
);

-- name: UserHasSourceAccess :one
-- Check if a user has access to a source through any team
SELECT EXISTS(
    SELECT 1 FROM team_members tm
    JOIN team_sources ts ON tm.team_id = ts.team_id
    WHERE tm.user_id = $1 AND ts.source_id = $2
);

-- name: GetUserTeamForSource :one
-- Get a team ID that the user belongs to and that has access to the source
SELECT tm.team_id FROM team_members tm
JOIN team_sources ts ON tm.team_id = ts.team_id
WHERE tm.user_id = $1 AND ts.source_id = $2
LIMIT 1;

-- name: ListTeamsForUser :many
-- List all teams a user is a member of
SELECT
    t.id,
    t.name,
    t.description,
    t.created_at,
    t.updated_at,
    tm.role,  -- The current user's role in this team
    (SELECT COUNT(*) FROM team_members sub_tm WHERE sub_tm.team_id = t.id) as member_count
FROM
    teams t
JOIN
    team_members tm ON t.id = tm.team_id
WHERE
    tm.user_id = $1  -- The current user ID
ORDER BY
    t.created_at DESC;

-- name: GetTeamByName :one
-- Get a team by its name
SELECT * FROM teams WHERE name = $1;

-- name: ListSourcesForUser :many
-- List all sources a user has access to
SELECT DISTINCT s.* FROM sources s
JOIN team_sources ts ON s.id = ts.source_id
JOIN team_members tm ON ts.team_id = tm.team_id
WHERE tm.user_id = $1
ORDER BY s.created_at DESC;

-- API Tokens

-- name: CreateAPIToken :one
-- Create a new API token
INSERT INTO api_tokens (user_id, name, token_hash, prefix, expires_at, scopes)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id;

-- name: GetAPIToken :one
-- Get an API token by ID
SELECT * FROM api_tokens WHERE id = $1;

-- name: GetAPITokenByHash :one
-- Get an API token by its hash (for authentication)
SELECT * FROM api_tokens WHERE token_hash = $1;

-- name: ListAPITokensForUser :many
-- List all API tokens for a user
SELECT * FROM api_tokens WHERE user_id = $1 ORDER BY created_at DESC;

-- name: UpdateAPITokenLastUsed :exec
-- Update the last used timestamp for an API token
UPDATE api_tokens
SET last_used_at = now(),
    updated_at = now()
WHERE id = $1
  AND (last_used_at IS NULL OR last_used_at < now() - interval '60 seconds');

-- name: DeleteAPIToken :execrows
-- Delete an API token by ID and user ID (ensure user owns the token)
DELETE FROM api_tokens WHERE id = $1 AND user_id = $2;

-- Alerts

-- name: CreateAlert :one
INSERT INTO alerts (
    source_id,
    name,
    description,
    query_language,
    editor_mode,
    query,
    condition_json,
    lookback_seconds,
    threshold_operator,
    threshold_value,
    frequency_seconds,
    severity,
    labels_json,
    annotations_json,
    generator_url,
    group_by_json,
    no_data_policy,
    notify_on_resolve,
    is_active,
    created_by
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
RETURNING *;

-- name: GetAlert :one
SELECT * FROM alerts WHERE id = $1;

-- name: LockAlert :one
-- Lock an alert row until the transaction ends
SELECT id FROM alerts WHERE id = $1 FOR NO KEY UPDATE;

-- name: ListAlertsBySource :many
-- List alerts for one source
SELECT * FROM alerts
WHERE source_id = $1
ORDER BY updated_at DESC, created_at DESC;

-- name: ListAlertsForUser :many
-- List every alert the user can see (any source attached to any of their teams)
SELECT a.* FROM alerts a
WHERE a.source_id IN (
    SELECT DISTINCT ts.source_id
    FROM team_sources ts
    JOIN team_members tm ON tm.team_id = ts.team_id
    WHERE tm.user_id = $1
)
ORDER BY a.updated_at DESC, a.created_at DESC;

-- name: UpdateAlert :one
UPDATE alerts
SET name = $1,
    description = $2,
    query_language = $3,
    editor_mode = $4,
    query = $5,
    condition_json = $6,
    lookback_seconds = $7,
    threshold_operator = $8,
    threshold_value = $9,
    frequency_seconds = $10,
    severity = $11,
    labels_json = $12,
    annotations_json = $13,
    generator_url = $14,
    group_by_json = $15,
    no_data_policy = $16,
    notify_on_resolve = $17,
    is_active = $18,
    eval_seq = eval_seq + 1,
    updated_at = now()
WHERE id = $19
RETURNING id;

-- name: DeleteAlert :one
DELETE FROM alerts WHERE id = $1
RETURNING id;

-- name: MarkAlertEvaluated :exec
-- Records an evaluation and the rule's summary state. last_triggered_at moves
-- when the rule starts firing.
UPDATE alerts
SET last_triggered_at = CASE WHEN sqlc.arg(last_state)::text = 'firing' AND last_state <> 'firing' THEN now() ELSE last_triggered_at END,
    last_state = sqlc.arg(last_state),
    last_evaluated_at = now(),
    updated_at = now()
WHERE id = sqlc.arg(id);

-- name: TouchAlertEvaluated :exec
UPDATE alerts
SET last_evaluated_at = now(),
    updated_at = now()
WHERE id = $1;

-- name: AdvanceAlertEvalSeq :one
UPDATE alerts
SET eval_seq = eval_seq + 1
WHERE id = sqlc.arg(id) AND eval_seq = sqlc.arg(eval_seq)
RETURNING id;

-- Alert instance queries

-- name: ListAlertInstances :many
SELECT * FROM alert_instances
WHERE alert_id = $1
ORDER BY group_key;

-- name: UpsertAlertInstance :exec
INSERT INTO alert_instances (alert_id, group_key, group_json, state, value, state_since, last_seen_at, history_id, notified)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (alert_id, group_key) DO UPDATE SET
    group_json = excluded.group_json,
    state = excluded.state,
    value = excluded.value,
    state_since = excluded.state_since,
    last_seen_at = excluded.last_seen_at,
    history_id = excluded.history_id,
    notified = excluded.notified;

-- name: MarkAlertInstanceNotified :one
UPDATE alert_instances
SET notified = TRUE
WHERE alert_id = $1 AND group_key = $2 AND history_id = $3
RETURNING alert_id;

-- name: DeleteAlertInstances :exec
DELETE FROM alert_instances WHERE alert_id = $1;

-- name: DeleteAlertInstance :exec
DELETE FROM alert_instances WHERE alert_id = sqlc.arg(alert_id) AND group_key = sqlc.arg(group_key);

-- name: CountAlertInstancesByState :many
-- Instance counts of the given alerts, one row per (alert, state).
SELECT alert_id, state, COUNT(*) AS instances
FROM alert_instances
WHERE alert_id = ANY(sqlc.arg(alert_ids)::bigint[])
GROUP BY alert_id, state;

-- name: RefreshAlertState :exec
-- After a manual resolve of one group: the rule is firing while any group
-- fires, else no_data while any group has no data.
UPDATE alerts
SET last_state = CASE WHEN EXISTS (
        SELECT 1 FROM alert_instances WHERE alert_instances.alert_id = alerts.id AND alert_instances.state = 'firing'
    ) THEN 'firing' WHEN EXISTS (
        SELECT 1 FROM alert_instances WHERE alert_instances.alert_id = alerts.id AND alert_instances.state = 'no_data'
    ) THEN 'no_data' ELSE 'resolved' END,
    eval_seq = eval_seq + 1,
    updated_at = now()
WHERE id = sqlc.arg(id);

-- Alert history queries

-- name: InsertAlertHistory :one
INSERT INTO alert_history (
    alert_id,
    group_key,
    group_json,
    status,
    value,
    message,
    payload_json
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetTriggeredAlertHistoryAlertID :one
SELECT alert_id FROM alert_history
WHERE id = $1 AND status IN ('triggered', 'no_data')
FOR UPDATE;

-- name: ResolveAlertHistoryForAlert :exec
UPDATE alert_history
SET status = 'resolved',
    resolved_at = now(),
    message = sqlc.arg(message)
WHERE alert_id = sqlc.arg(alert_id) AND status IN ('triggered', 'no_data');

-- name: UpdateAlertHistoryPayload :one
UPDATE alert_history
SET payload_json = $1
WHERE id = $2 AND status IN ('triggered', 'no_data')
RETURNING id;

-- name: SetOpenAlertHistoryStatus :one
-- An open episode that moves between firing and no_data.
UPDATE alert_history
SET status = $1, message = $2
WHERE id = $3 AND status IN ('triggered', 'no_data')
RETURNING id;

-- name: GetLatestUnresolvedAlertHistory :one
SELECT * FROM alert_history
WHERE alert_id = $1 AND status IN ('triggered', 'no_data')
ORDER BY triggered_at DESC, id DESC
LIMIT 1;

-- name: ListOpenAlertHistory :many
-- Every open episode of the alert, newest first.
SELECT * FROM alert_history
WHERE alert_id = sqlc.arg(alert_id) AND status IN ('triggered', 'no_data')
ORDER BY triggered_at DESC, id DESC;

-- name: ListOpenAlertGroupHistoryIDs :many
SELECT id FROM alert_history
WHERE alert_id = sqlc.arg(alert_id) AND group_key = sqlc.arg(group_key) AND status IN ('triggered', 'no_data')
FOR UPDATE;

-- name: ResolveAlertGroupHistory :exec
UPDATE alert_history
SET status = 'resolved',
    resolved_at = sqlc.arg(resolved_at),
    message = sqlc.arg(message)
WHERE alert_id = sqlc.arg(alert_id) AND group_key = sqlc.arg(group_key) AND status IN ('triggered', 'no_data');

-- name: GetAlertHistoryEntry :one
SELECT * FROM alert_history
WHERE id = $1 AND alert_id = $2;

-- name: ListAlertHistory :many
-- Newest first. A NULL since or an empty status disables its filter.
SELECT * FROM alert_history
WHERE alert_id = sqlc.arg(alert_id)
  AND (sqlc.narg(since)::timestamptz IS NULL OR triggered_at >= sqlc.narg(since))
  AND (sqlc.arg(status)::text = '' OR status = sqlc.arg(status)::text)
ORDER BY triggered_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: PruneAlertHistory :exec
-- Keeps every open episode and the newest N closed rows.
DELETE FROM alert_history AS target
WHERE target.alert_id = $1
  AND target.status NOT IN ('triggered', 'no_data')
  AND target.id NOT IN (
    SELECT keep.id
    FROM alert_history AS keep
    WHERE keep.alert_id = $2 AND keep.status NOT IN ('triggered', 'no_data')
    ORDER BY keep.triggered_at DESC, keep.id DESC
    LIMIT $3
 );

-- System Settings Queries

-- name: GetSystemSetting :one
SELECT * FROM system_settings
WHERE key = $1;

-- name: LockSettingWrites :exec
-- Hold a transaction-scoped advisory lock, which also covers a key with no row
SELECT pg_advisory_xact_lock($1);

-- name: ListSystemSettings :many
SELECT * FROM system_settings
ORDER BY category, key;

-- name: ListSystemSettingsByCategory :many
SELECT * FROM system_settings
WHERE category = $1
ORDER BY key;

-- name: UpsertSystemSetting :exec
INSERT INTO system_settings (key, value, value_type, category, description, is_sensitive, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, now())
ON CONFLICT(key) DO UPDATE SET
    value = excluded.value,
    value_type = excluded.value_type,
    description = excluded.description,
    is_sensitive = system_settings.is_sensitive OR excluded.is_sensitive,
    updated_at = now();

-- name: DeleteSystemSetting :exec
DELETE FROM system_settings
WHERE key = $1;

-- name: ListUsersForProvisioning :many
SELECT * FROM users WHERE email = ANY(sqlc.arg(emails)::text[]) ORDER BY id;

-- name: ListManagedSources :many
-- Get all sources managed by provisioning config
SELECT * FROM sources WHERE managed = true ORDER BY id;

-- name: ListManagedTeams :many
-- Get all teams managed by provisioning config
SELECT * FROM teams WHERE managed = true ORDER BY id;

-- name: SetSourceManaged :exec
-- Mark a source as managed/unmanaged and set secret_ref
UPDATE sources SET managed = $1, secret_ref = $2, updated_at = now() WHERE id = $3;

-- name: SetTeamManaged :exec
-- Mark a team as managed/unmanaged
UPDATE teams SET managed = $1, updated_at = now() WHERE id = $2;

-- name: SetUserManaged :exec
-- Mark a user as managed/unmanaged
UPDATE users SET managed = $1, updated_at = now() WHERE id = $2;

-- name: IsSourceManaged :one
-- Check if a source is managed
SELECT managed FROM sources WHERE id = $1;

-- name: IsTeamManaged :one
-- Check if a team is managed
SELECT managed FROM teams WHERE id = $1;

-- name: GetSourceByNameForProvisioning :one
-- Get source by name for provisioning lookup
SELECT * FROM sources WHERE name = $1;


-- Collections (cross-team curation lists for saved queries)

-- name: CreateCollection :one
-- Insert a new collection (personal or shared)
INSERT INTO collections (name, description, is_personal, created_by)
VALUES ($1, $2, $3, $4)
RETURNING id, created_at, updated_at;

-- name: GetCollection :one
-- Look up a collection by id with direct member, shared team, and item counts
SELECT
    c.id,
    c.name,
    c.description,
    c.is_personal,
    c.created_by,
    c.created_at,
    c.updated_at,
    (SELECT COUNT(*) FROM collection_members WHERE collection_id = c.id) AS member_count,
    (SELECT COUNT(*) FROM collection_teams WHERE collection_id = c.id) AS team_count,
    (SELECT COUNT(*) FROM collection_items WHERE collection_id = c.id) AS item_count
FROM collections c
WHERE c.id = $1;

-- name: GetPersonalCollection :one
-- Find the caller's personal collection if it exists
SELECT * FROM collections WHERE created_by = $1 AND is_personal = true;

-- name: UpdateCollection :exec
-- Update name/description (owner only - enforced in app code)
UPDATE collections
SET name = $1,
    description = $2,
    updated_at = now()
WHERE id = $3;

-- name: DeleteCollection :exec
-- Delete a collection. Personal collections cannot be deleted (enforced in app code).
DELETE FROM collections WHERE id = $1;

-- name: ListCollectionsForUser :many
-- List collections the user can see: direct membership (any role) or membership
-- in a team the collection is shared with. Each collection appears once. A
-- direct role wins; team-only access is always 'member'. member_count counts
-- direct membership rows only (owners included); team_count counts team shares.
SELECT
    c.id,
    c.name,
    c.description,
    c.is_personal,
    c.created_by,
    c.created_at,
    c.updated_at,
    CAST(COALESCE(cm.role, 'member') AS TEXT) AS caller_role,
    (SELECT COUNT(*) FROM collection_members WHERE collection_id = c.id) AS member_count,
    (SELECT COUNT(*) FROM collection_teams WHERE collection_id = c.id) AS team_count,
    (SELECT COUNT(*) FROM collection_items WHERE collection_id = c.id) AS item_count
FROM collections c
LEFT JOIN collection_members cm ON cm.collection_id = c.id AND cm.user_id = sqlc.arg(user_id)
WHERE cm.user_id IS NOT NULL
   OR EXISTS (
        SELECT 1
        FROM collection_teams ct
        JOIN team_members tm ON tm.team_id = ct.team_id
        WHERE ct.collection_id = c.id AND tm.user_id = sqlc.arg(user_id)
   )
ORDER BY c.is_personal DESC, c.updated_at DESC;

-- name: AddCollectionMember :exec
-- Add a member; idempotent on (collection_id, user_id).
INSERT INTO collection_members (collection_id, user_id, role, added_by)
VALUES ($1, $2, $3, $4)
ON CONFLICT(collection_id, user_id) DO NOTHING;

-- name: GetCollectionMember :one
-- Look up a single membership row
SELECT collection_id, user_id, role, added_by, created_at
FROM collection_members
WHERE collection_id = $1 AND user_id = $2;

-- name: ListCollectionMembers :many
-- List members of a collection with user details
SELECT cm.collection_id, cm.user_id, cm.role, cm.added_by, cm.created_at,
       u.email, u.full_name
FROM collection_members cm
JOIN users u ON u.id = cm.user_id
WHERE cm.collection_id = $1
ORDER BY cm.role DESC, u.email ASC;

-- name: ListCollectionEditors :many
SELECT cm.collection_id, cm.user_id, cm.role, cm.added_by, cm.created_at,
       u.email, u.full_name
FROM collection_members cm
JOIN users u ON u.id = cm.user_id
WHERE cm.collection_id = ANY(sqlc.arg(collection_ids)::bigint[]) AND cm.role IN ('owner', 'editor')
ORDER BY cm.role DESC, u.email ASC;

-- name: UpdateCollectionMemberRole :exec
UPDATE collection_members SET role = $1 WHERE collection_id = $2 AND user_id = $3;

-- name: RemoveCollectionMember :exec
-- Remove a member from a collection
DELETE FROM collection_members WHERE collection_id = $1 AND user_id = $2;

-- name: LockCollection :one
-- Lock the collection row until the transaction ends, so a link, member or
-- share write authorizes, mutates and selects its response against one state.
SELECT id FROM collections WHERE id = $1 FOR UPDATE;

-- name: AddCollectionItem :execrows
-- Link a saved query to a collection. An existing link of any kind is left as
-- it is; the row count tells the caller whether the insert happened.
INSERT INTO collection_items (collection_id, saved_query_id, sort_order, kind, added_by)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT(collection_id, saved_query_id) DO NOTHING;

-- name: GetCollectionItemLink :one
-- Read one link row
SELECT collection_id, saved_query_id, kind, added_by, sort_order, created_at
FROM collection_items
WHERE collection_id = $1 AND saved_query_id = $2;

-- name: SetCollectionItemKind :execrows
-- Convert a link to the given kind. One changed row means the link had the
-- other kind.
UPDATE collection_items
SET kind = $1
WHERE collection_id = $2 AND saved_query_id = $3 AND kind <> $1;

-- name: RemoveCollectionItem :execrows
-- Remove a link of either kind
DELETE FROM collection_items WHERE collection_id = $1 AND saved_query_id = $2;

-- name: ListCollectionItems :many
-- List items in a collection with saved-query details
SELECT
    ci.collection_id,
    ci.saved_query_id,
    ci.kind,
    ci.sort_order,
    ci.added_by,
    ci.created_at AS item_added_at,
    sq.id AS query_id,
    sq.source_id,
    sq.name AS query_name,
    sq.description AS query_description,
    sq.query_language,
    sq.editor_mode,
    sq.query_content,
    sq.created_by AS query_created_by,
    sq.created_at AS query_created_at,
    sq.updated_at AS query_updated_at,
    s.name AS source_name,
    cu.email AS query_created_by_email,
    cu.full_name AS query_created_by_name
FROM collection_items ci
JOIN saved_queries sq ON sq.id = ci.saved_query_id
JOIN sources s ON s.id = sq.source_id
LEFT JOIN users cu ON cu.id = sq.created_by
WHERE ci.collection_id = $1
ORDER BY ci.sort_order ASC, ci.created_at ASC;

-- name: AddCollectionTeam :exec
-- Share a collection with a team; idempotent on (collection_id, team_id).
INSERT INTO collection_teams (collection_id, team_id, added_by)
VALUES ($1, $2, $3)
ON CONFLICT(collection_id, team_id) DO NOTHING;

-- name: RemoveCollectionTeam :exec
-- Remove a team share. Direct memberships and other team shares are untouched.
DELETE FROM collection_teams WHERE collection_id = $1 AND team_id = $2;

-- name: ListCollectionTeams :many
-- List teams a collection is shared with, with team names
SELECT ct.collection_id, ct.team_id, ct.added_by, ct.created_at, t.name AS team_name
FROM collection_teams ct
JOIN teams t ON t.id = ct.team_id
WHERE ct.collection_id = $1
ORDER BY t.name ASC;

-- name: CountCollectionTeamAccess :one
-- Count the teams shared with a collection that the user currently belongs to.
-- A non-zero count grants the user the collection Member role.
SELECT COUNT(*)
FROM collection_teams ct
JOIN team_members tm ON tm.team_id = ct.team_id
WHERE ct.collection_id = $1 AND tm.user_id = $2;

-- name: CountSharedCollectionEditAccess :one
-- Count shared (non-personal) collections that manage the given saved query
-- and in which the user is an owner or editor. A non-zero count means the
-- user has delegated edit rights on that query. A pin grants nothing.
SELECT COUNT(*)
FROM collection_items ci
JOIN collections c ON c.id = ci.collection_id
JOIN collection_members cm ON cm.collection_id = ci.collection_id
WHERE ci.saved_query_id = $1
  AND ci.kind = 'managed'
  AND cm.user_id = $2
  AND c.is_personal = false
  AND cm.role IN ('owner', 'editor');

-- name: ListSharedCollectionPins :many
-- Every pin in a shared collection, oldest first, with the query's creator and
-- the user who added the link. Backs the admin report of demoted links.
SELECT
    ci.collection_id,
    c.name AS collection_name,
    ci.saved_query_id,
    sq.name AS saved_query_name,
    sq.created_by AS query_created_by,
    cu.email AS query_creator_email,
    ci.added_by,
    au.email AS added_by_email,
    ci.created_at
FROM collection_items ci
JOIN collections c ON c.id = ci.collection_id
JOIN saved_queries sq ON sq.id = ci.saved_query_id
LEFT JOIN users cu ON cu.id = sq.created_by
LEFT JOIN users au ON au.id = ci.added_by
WHERE ci.kind = 'pin' AND c.is_personal = false
ORDER BY ci.created_at ASC, ci.collection_id ASC, ci.saved_query_id ASC;

-- Dashboards -----------------------------------------------------------------

-- name: CreateDashboard :one
-- Insert a new dashboard with the derived list columns of its blob.
INSERT INTO dashboards (name, description, panels_json, created_by, panel_count, tab_count, panel_types, panel_team_ids, panels_corrupt, summary_revision, summary_version)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 1, $10)
RETURNING id;

-- name: LockDashboard :one
-- Lock a dashboard row until the transaction ends
SELECT id FROM dashboards WHERE id = $1 FOR UPDATE;

-- name: GetDashboard :one
-- Look up one dashboard by id, with creator identity like ListDashboardSummaries.
SELECT
    d.id,
    d.name,
    d.description,
    d.panels_json,
    d.created_by,
    d.created_at,
    d.updated_at,
    d.revision,
    u.email AS created_by_email,
    u.full_name AS created_by_name
FROM dashboards d
LEFT JOIN users u ON u.id = d.created_by
WHERE d.id = $1;

-- name: ListDashboardSummaries :many
-- List every dashboard's summary, newest-updated first, from the derived
-- columns and never from panels_json. A name or description from before the
-- bound is cut to it. report_count is the number of reports a delete removes.
SELECT
    d.id,
    left(d.name, 200)::text AS name,
    coalesce(left(d.description, 2000), '')::text AS description,
    d.created_by,
    d.created_at,
    d.updated_at,
    d.revision,
    d.panel_count,
    d.tab_count,
    d.panel_types,
    d.panel_team_ids,
    d.panels_corrupt,
    d.summary_revision,
    d.summary_version,
    u.email AS created_by_email,
    u.full_name AS created_by_name,
    (SELECT COUNT(*) FROM reports r WHERE r.dashboard_id = d.id) AS report_count
FROM dashboards d
LEFT JOIN users u ON u.id = d.created_by
ORDER BY d.updated_at DESC, d.id DESC;

-- name: ListStaleDashboardSummaryInputs :many
-- Rows whose derived columns do not match their blob, in id order.
SELECT id, revision, panels_json
FROM dashboards
WHERE id > $1 AND (summary_revision != revision OR summary_version < $2)
ORDER BY id ASC
LIMIT $3;

-- name: RepairDashboardSummary :execrows
-- Write derived columns for one revision, only while the row still holds that
-- revision and is still stale. Changes neither revision nor updated_at.
UPDATE dashboards
SET panel_count = $1,
    tab_count = $2,
    panel_types = $3,
    panel_team_ids = $4,
    panels_corrupt = $5,
    summary_revision = $6,
    summary_version = $7
WHERE id = $8 AND revision = $9 AND (summary_revision != revision OR summary_version < $10);

-- name: UpdateDashboard :one
-- Compare-and-swap on the client revision; no row means missing or stale. The
-- derived columns move with the blob in this one statement.
UPDATE dashboards
SET name = $1,
    description = $2,
    panels_json = $3,
    panel_count = $4,
    tab_count = $5,
    panel_types = $6,
    panel_team_ids = $7,
    panels_corrupt = $8,
    summary_revision = revision + 1,
    summary_version = $9,
    revision = revision + 1,
    updated_at = now()
WHERE id = $10 AND revision = $11
RETURNING revision;

-- name: DeleteDashboard :one
-- Delete a dashboard; RETURNING lets callers detect not-found.
DELETE FROM dashboards WHERE id = $1
RETURNING id;

-- Query history ---------------------------------------------------------------

-- name: InsertQueryHistory :one
-- Record one executed query and return its id.
INSERT INTO query_history (user_id, team_id, source_id, query_text, query_language, duration_ms, row_count)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING id;

-- name: PruneQueryHistoryForUser :exec
-- Delete a user's history rows beyond the newest `offset` (the per-user cap),
-- keeping history bounded on every insert.
DELETE FROM query_history
WHERE id IN (
    SELECT qh.id FROM query_history qh
    WHERE qh.user_id = $1
    ORDER BY qh.created_at DESC, qh.id DESC
    OFFSET $2
);

-- name: ListQueryHistory :many
-- List one user's recent history, newest first.
SELECT
    id,
    user_id,
    team_id,
    source_id,
    query_text,
    query_language,
    duration_ms,
    row_count,
    created_at
FROM query_history
WHERE user_id = $1
ORDER BY created_at DESC, id DESC
LIMIT $2;

-- Query stats daily rollup -----------------------------------------------------

-- name: IncrementQueryStats :exec
-- Upsert one successful query run into the non-pruned daily rollup: add 1 to
-- query_count, and its duration, scan and returned rows to their totals. The
-- latency_* arguments are the run's histogram: 1 in its bucket, 0 elsewhere.
INSERT INTO query_stats_daily (
    bucket_date, user_id, team_id, source_id, query_language, query_count, total_duration_ms,
    rows_read, bytes_read, rows_returned,
    latency_le_100ms, latency_le_250ms, latency_le_500ms, latency_le_1s, latency_le_2500ms,
    latency_le_5s, latency_le_10s, latency_le_30s, latency_le_60s, latency_gt_60s
) VALUES ($1, $2, $3, $4, $5, 1, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
ON CONFLICT (bucket_date, user_id, team_id, source_id, query_language)
DO UPDATE SET
    query_count = query_stats_daily.query_count + 1,
    total_duration_ms = query_stats_daily.total_duration_ms + EXCLUDED.total_duration_ms,
    rows_read = query_stats_daily.rows_read + EXCLUDED.rows_read,
    bytes_read = query_stats_daily.bytes_read + EXCLUDED.bytes_read,
    rows_returned = query_stats_daily.rows_returned + EXCLUDED.rows_returned,
    latency_le_100ms = query_stats_daily.latency_le_100ms + EXCLUDED.latency_le_100ms,
    latency_le_250ms = query_stats_daily.latency_le_250ms + EXCLUDED.latency_le_250ms,
    latency_le_500ms = query_stats_daily.latency_le_500ms + EXCLUDED.latency_le_500ms,
    latency_le_1s = query_stats_daily.latency_le_1s + EXCLUDED.latency_le_1s,
    latency_le_2500ms = query_stats_daily.latency_le_2500ms + EXCLUDED.latency_le_2500ms,
    latency_le_5s = query_stats_daily.latency_le_5s + EXCLUDED.latency_le_5s,
    latency_le_10s = query_stats_daily.latency_le_10s + EXCLUDED.latency_le_10s,
    latency_le_30s = query_stats_daily.latency_le_30s + EXCLUDED.latency_le_30s,
    latency_le_60s = query_stats_daily.latency_le_60s + EXCLUDED.latency_le_60s,
    latency_gt_60s = query_stats_daily.latency_gt_60s + EXCLUDED.latency_gt_60s;

-- The Query Activity reads below take one window from prior_since to until,
-- both inclusive, and count a row as current when bucket_date >= since. An
-- empty account_type and a zero source_id or user_id select everything. A
-- user row that is gone has no account type, so its queries count only when
-- account_type is empty.

-- name: QueryStatsSummary :one
SELECT
    (COALESCE(SUM(CASE WHEN qsd.bucket_date >= sqlc.arg(since)::date THEN qsd.query_count ELSE 0 END), 0))::bigint AS query_count,
    (COALESCE(SUM(CASE WHEN qsd.bucket_date >= sqlc.arg(since)::date THEN qsd.total_duration_ms ELSE 0 END), 0))::bigint AS total_duration_ms,
    (COUNT(DISTINCT CASE WHEN qsd.bucket_date >= sqlc.arg(since)::date THEN qsd.user_id END))::bigint AS active_users,
    (COUNT(DISTINCT CASE WHEN qsd.bucket_date >= sqlc.arg(since)::date THEN qsd.source_id END))::bigint AS active_sources,
    (COALESCE(SUM(CASE WHEN qsd.bucket_date < sqlc.arg(since)::date THEN qsd.query_count ELSE 0 END), 0))::bigint AS prior_query_count,
    (COALESCE(SUM(CASE WHEN qsd.bucket_date < sqlc.arg(since)::date THEN qsd.total_duration_ms ELSE 0 END), 0))::bigint AS prior_total_duration_ms,
    (COUNT(DISTINCT CASE WHEN qsd.bucket_date < sqlc.arg(since)::date THEN qsd.user_id END))::bigint AS prior_active_users,
    (COUNT(DISTINCT CASE WHEN qsd.bucket_date < sqlc.arg(since)::date THEN qsd.source_id END))::bigint AS prior_active_sources
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(prior_since)::date AND qsd.bucket_date <= sqlc.arg(until)::date
  AND (sqlc.arg(account_type)::text = '' OR u.account_type = sqlc.arg(account_type))
  AND (sqlc.arg(source_id)::bigint = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (sqlc.arg(user_id)::bigint = 0 OR qsd.user_id = sqlc.arg(user_id));

-- name: QueryCountsByAccountType :many
-- Current-window query counts per account type, honoring the source and user
-- filters. account_type is '' for queries of deleted users.
SELECT
    (COALESCE(u.account_type, ''))::text AS account_type,
    (SUM(qsd.query_count))::bigint AS query_count
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(since)::date AND qsd.bucket_date <= sqlc.arg(until)::date
  AND (sqlc.arg(source_id)::bigint = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (sqlc.arg(user_id)::bigint = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY COALESCE(u.account_type, '');

-- name: QueryStatsByDay :many
-- Per-day query count and distinct users over both windows, ascending.
SELECT
    qsd.bucket_date AS bucket_date,
    (SUM(qsd.query_count))::bigint AS query_count,
    (COUNT(DISTINCT qsd.user_id))::bigint AS active_users
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(prior_since)::date AND qsd.bucket_date <= sqlc.arg(until)::date
  AND (sqlc.arg(account_type)::text = '' OR u.account_type = sqlc.arg(account_type))
  AND (sqlc.arg(source_id)::bigint = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (sqlc.arg(user_id)::bigint = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY qsd.bucket_date
ORDER BY qsd.bucket_date ASC;

-- name: QueryStatsByUser :many
-- Users with a current-window query, by current query count desc.
SELECT
    qsd.user_id AS user_id,
    (COALESCE(u.email, ''))::text AS email,
    (COALESCE(u.full_name, ''))::text AS full_name,
    (COALESCE(u.account_type, ''))::text AS account_type,
    (COUNT(DISTINCT CASE WHEN qsd.bucket_date >= sqlc.arg(since)::date THEN qsd.bucket_date END))::bigint AS active_days,
    (SUM(CASE WHEN qsd.bucket_date >= sqlc.arg(since)::date THEN qsd.query_count ELSE 0 END))::bigint AS query_count,
    (SUM(CASE WHEN qsd.bucket_date >= sqlc.arg(since)::date THEN qsd.total_duration_ms ELSE 0 END))::bigint AS total_duration_ms,
    (SUM(CASE WHEN qsd.bucket_date < sqlc.arg(since)::date THEN qsd.query_count ELSE 0 END))::bigint AS prior_query_count,
    (SUM(CASE WHEN qsd.bucket_date < sqlc.arg(since)::date THEN qsd.total_duration_ms ELSE 0 END))::bigint AS prior_total_duration_ms
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(prior_since)::date AND qsd.bucket_date <= sqlc.arg(until)::date
  AND (sqlc.arg(account_type)::text = '' OR u.account_type = sqlc.arg(account_type))
  AND (sqlc.arg(source_id)::bigint = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (sqlc.arg(user_id)::bigint = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY qsd.user_id, u.email, u.full_name, u.account_type
HAVING SUM(CASE WHEN qsd.bucket_date >= sqlc.arg(since)::date THEN qsd.query_count ELSE 0 END) > 0
ORDER BY query_count DESC, qsd.user_id ASC
LIMIT sqlc.arg(row_limit)::bigint;

-- name: QueryStatsBySource :many
-- Sources with a current-window query of the selected account type, by
-- current total duration desc. service_query_count ignores the account type.
-- team_id is the lowest team that links the source now, 0 when none does:
-- the rollup's team_id records where a query ran, not who has the source.
SELECT
    r.source_id AS source_id,
    (COALESCE(s.name, ''))::text AS source_name,
    (COALESCE(s.source_type, ''))::text AS source_type,
    (COALESCE(ts.team_id, 0))::bigint AS team_id,
    (SUM(CASE WHEN r.is_current AND r.is_service THEN r.query_count ELSE 0 END))::bigint AS service_query_count,
    (SUM(CASE WHEN r.is_current AND r.is_selected THEN r.query_count ELSE 0 END))::bigint AS query_count,
    (SUM(CASE WHEN r.is_current AND r.is_selected THEN r.total_duration_ms ELSE 0 END))::bigint AS total_duration_ms,
    (SUM(CASE WHEN NOT r.is_current AND r.is_selected THEN r.query_count ELSE 0 END))::bigint AS prior_query_count,
    (SUM(CASE WHEN NOT r.is_current AND r.is_selected THEN r.total_duration_ms ELSE 0 END))::bigint AS prior_total_duration_ms
FROM (
    SELECT
        qsd.source_id,
        qsd.query_count,
        qsd.total_duration_ms,
        qsd.bucket_date >= sqlc.arg(since)::date AS is_current,
        COALESCE(u.account_type = 'service', FALSE) AS is_service,
        (sqlc.arg(account_type)::text = '' OR COALESCE(u.account_type = sqlc.arg(account_type), FALSE)) AS is_selected
    FROM query_stats_daily qsd
    LEFT JOIN users u ON u.id = qsd.user_id
    WHERE qsd.bucket_date >= sqlc.arg(prior_since)::date AND qsd.bucket_date <= sqlc.arg(until)::date
      AND (sqlc.arg(source_id)::bigint = 0 OR qsd.source_id = sqlc.arg(source_id))
      AND (sqlc.arg(user_id)::bigint = 0 OR qsd.user_id = sqlc.arg(user_id))
) r
LEFT JOIN sources s ON s.id = r.source_id
LEFT JOIN (SELECT source_id, MIN(team_id) AS team_id FROM team_sources GROUP BY source_id) ts ON ts.source_id = r.source_id
GROUP BY r.source_id, s.name, s.source_type, ts.team_id
HAVING SUM(CASE WHEN r.is_current AND r.is_selected THEN r.query_count ELSE 0 END) > 0
ORDER BY total_duration_ms DESC, query_count DESC, r.source_id ASC
LIMIT sqlc.arg(row_limit)::bigint;

-- name: QueryStatsByLanguage :many
-- Current-window query count per language, most used first.
SELECT
    qsd.query_language AS query_language,
    (SUM(qsd.query_count))::bigint AS query_count
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(since)::date AND qsd.bucket_date <= sqlc.arg(until)::date
  AND (sqlc.arg(account_type)::text = '' OR u.account_type = sqlc.arg(account_type))
  AND (sqlc.arg(source_id)::bigint = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (sqlc.arg(user_id)::bigint = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY qsd.query_language
ORDER BY query_count DESC, qsd.query_language ASC;

-- The cost reads below are as the Query Activity reads above. Days written
-- before cost collection began have zero cost and add nothing.

-- name: QueryCostSummary :many
-- Cost totals of the current window (is_current) and the prior one. A window
-- without rows has no row.
SELECT
    (qsd.bucket_date >= sqlc.arg(since)::date)::boolean AS is_current,
    (SUM(qsd.rows_read))::bigint AS rows_read,
    (SUM(qsd.bytes_read))::bigint AS bytes_read,
    (SUM(qsd.latency_le_100ms))::bigint AS latency_le_100ms,
    (SUM(qsd.latency_le_250ms))::bigint AS latency_le_250ms,
    (SUM(qsd.latency_le_500ms))::bigint AS latency_le_500ms,
    (SUM(qsd.latency_le_1s))::bigint AS latency_le_1s,
    (SUM(qsd.latency_le_2500ms))::bigint AS latency_le_2500ms,
    (SUM(qsd.latency_le_5s))::bigint AS latency_le_5s,
    (SUM(qsd.latency_le_10s))::bigint AS latency_le_10s,
    (SUM(qsd.latency_le_30s))::bigint AS latency_le_30s,
    (SUM(qsd.latency_le_60s))::bigint AS latency_le_60s,
    (SUM(qsd.latency_gt_60s))::bigint AS latency_gt_60s
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(prior_since)::date AND qsd.bucket_date <= sqlc.arg(until)::date
  AND (sqlc.arg(account_type)::text = '' OR u.account_type = sqlc.arg(account_type))
  AND (sqlc.arg(source_id)::bigint = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (sqlc.arg(user_id)::bigint = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY is_current;

-- name: QueryCostBySourceDay :many
-- Cost per source per current-window day, by source and day.
SELECT
    qsd.source_id AS source_id,
    qsd.bucket_date AS bucket_date,
    (SUM(qsd.rows_read))::bigint AS rows_read,
    (SUM(qsd.bytes_read))::bigint AS bytes_read,
    (SUM(qsd.latency_le_100ms))::bigint AS latency_le_100ms,
    (SUM(qsd.latency_le_250ms))::bigint AS latency_le_250ms,
    (SUM(qsd.latency_le_500ms))::bigint AS latency_le_500ms,
    (SUM(qsd.latency_le_1s))::bigint AS latency_le_1s,
    (SUM(qsd.latency_le_2500ms))::bigint AS latency_le_2500ms,
    (SUM(qsd.latency_le_5s))::bigint AS latency_le_5s,
    (SUM(qsd.latency_le_10s))::bigint AS latency_le_10s,
    (SUM(qsd.latency_le_30s))::bigint AS latency_le_30s,
    (SUM(qsd.latency_le_60s))::bigint AS latency_le_60s,
    (SUM(qsd.latency_gt_60s))::bigint AS latency_gt_60s
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(since)::date AND qsd.bucket_date <= sqlc.arg(until)::date
  AND (sqlc.arg(account_type)::text = '' OR u.account_type = sqlc.arg(account_type))
  AND (sqlc.arg(source_id)::bigint = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (sqlc.arg(user_id)::bigint = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY qsd.source_id, qsd.bucket_date
ORDER BY qsd.source_id ASC, qsd.bucket_date ASC;

-- name: QueryCostCollectedSince :one
-- The first day with a recorded cost or failure: when collection began.
-- NULL before any.
SELECT MIN(d)::date AS collected_since FROM (
    SELECT MIN(bucket_date) AS d FROM query_stats_daily WHERE latency_le_100ms + latency_le_250ms + latency_le_500ms + latency_le_1s + latency_le_2500ms + latency_le_5s + latency_le_10s + latency_le_30s + latency_le_60s + latency_gt_60s > 0
    UNION ALL
    SELECT MIN(bucket_date) AS d FROM query_failure_stats_daily
) firsts;

-- Query failure stats daily rollup ---------------------------------------------

-- name: IncrementQueryFailureStats :exec
-- Upsert one failed query run into the non-pruned daily failure rollup.
INSERT INTO query_failure_stats_daily (bucket_date, user_id, team_id, source_id, query_language, reason, query_count)
VALUES ($1, $2, $3, $4, $5, $6, 1)
ON CONFLICT (bucket_date, user_id, team_id, source_id, query_language, reason)
DO UPDATE SET query_count = query_failure_stats_daily.query_count + 1;

-- The failure reads take the filters of the Query Activity reads above.

-- name: QueryFailuresByReason :many
-- Failed runs per reason in both windows, most current failures first.
SELECT
    qfd.reason AS reason,
    (SUM(CASE WHEN qfd.bucket_date >= sqlc.arg(since)::date THEN qfd.query_count ELSE 0 END))::bigint AS query_count,
    (SUM(CASE WHEN qfd.bucket_date < sqlc.arg(since)::date THEN qfd.query_count ELSE 0 END))::bigint AS prior_query_count
FROM query_failure_stats_daily qfd
LEFT JOIN users u ON u.id = qfd.user_id
WHERE qfd.bucket_date >= sqlc.arg(prior_since)::date AND qfd.bucket_date <= sqlc.arg(until)::date
  AND (sqlc.arg(account_type)::text = '' OR u.account_type = sqlc.arg(account_type))
  AND (sqlc.arg(source_id)::bigint = 0 OR qfd.source_id = sqlc.arg(source_id))
  AND (sqlc.arg(user_id)::bigint = 0 OR qfd.user_id = sqlc.arg(user_id))
GROUP BY qfd.reason
ORDER BY query_count DESC, prior_query_count DESC, qfd.reason ASC;

-- name: QueryFailuresBySource :many
-- Current-window failed runs per source.
SELECT
    qfd.source_id AS source_id,
    (SUM(qfd.query_count))::bigint AS query_count
FROM query_failure_stats_daily qfd
LEFT JOIN users u ON u.id = qfd.user_id
WHERE qfd.bucket_date >= sqlc.arg(since)::date AND qfd.bucket_date <= sqlc.arg(until)::date
  AND (sqlc.arg(account_type)::text = '' OR u.account_type = sqlc.arg(account_type))
  AND (sqlc.arg(source_id)::bigint = 0 OR qfd.source_id = sqlc.arg(source_id))
  AND (sqlc.arg(user_id)::bigint = 0 OR qfd.user_id = sqlc.arg(user_id))
GROUP BY qfd.source_id
ORDER BY qfd.source_id ASC;

-- name: TopQueryFailures :many
-- The source and user pairs with the most current-window failed runs.
SELECT
    qfd.source_id AS source_id,
    (COALESCE(s.name, ''))::text AS source_name,
    (COALESCE(s.source_type, ''))::text AS source_type,
    qfd.user_id AS user_id,
    (COALESCE(u.email, ''))::text AS email,
    (COALESCE(u.full_name, ''))::text AS full_name,
    (COALESCE(u.account_type, ''))::text AS account_type,
    (SUM(qfd.query_count))::bigint AS query_count
FROM query_failure_stats_daily qfd
LEFT JOIN users u ON u.id = qfd.user_id
LEFT JOIN sources s ON s.id = qfd.source_id
WHERE qfd.bucket_date >= sqlc.arg(since)::date AND qfd.bucket_date <= sqlc.arg(until)::date
  AND (sqlc.arg(account_type)::text = '' OR u.account_type = sqlc.arg(account_type))
  AND (sqlc.arg(source_id)::bigint = 0 OR qfd.source_id = sqlc.arg(source_id))
  AND (sqlc.arg(user_id)::bigint = 0 OR qfd.user_id = sqlc.arg(user_id))
GROUP BY qfd.source_id, s.name, s.source_type, qfd.user_id, u.email, u.full_name, u.account_type
ORDER BY query_count DESC, qfd.source_id ASC, qfd.user_id ASC
LIMIT sqlc.arg(row_limit)::bigint;

-- name: CountActiveUsersByAccountType :many
SELECT account_type, (COUNT(*))::bigint AS user_count
FROM users
WHERE status = 'active'
GROUP BY account_type;

-- Query shape stats daily rollup (RFC 0010) ------------------------------------

-- name: IncrementQueryShapeStats :exec
-- Add one increment to a shape's daily row: sum the counters and keep
-- the larger max_lookback_s (GREATEST ignores NULL, so a NULL lookback never
-- replaces a known one).
INSERT INTO query_shape_stats_daily (
    bucket_date, source_id, query_language, shape_hash, shape,
    query_count, total_duration_ms, total_rows, max_lookback_s,
    total_rows_read, total_bytes_read, scanned_count
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
ON CONFLICT (bucket_date, source_id, query_language, shape_hash)
DO UPDATE SET
    query_count = query_shape_stats_daily.query_count + EXCLUDED.query_count,
    total_duration_ms = query_shape_stats_daily.total_duration_ms + EXCLUDED.total_duration_ms,
    total_rows = query_shape_stats_daily.total_rows + EXCLUDED.total_rows,
    total_rows_read = query_shape_stats_daily.total_rows_read + EXCLUDED.total_rows_read,
    total_bytes_read = query_shape_stats_daily.total_bytes_read + EXCLUDED.total_bytes_read,
    scanned_count = query_shape_stats_daily.scanned_count + EXCLUDED.scanned_count,
    max_lookback_s = GREATEST(query_shape_stats_daily.max_lookback_s, EXCLUDED.max_lookback_s);

-- name: ListQueryShapeStats :many
-- A source's analyzed shapes from `since` to `until`, both inclusive, summed
-- over days, most used
-- first. The 'unanalyzed' and 'overflow' rows are left out; QueryShapeCoverage
-- counts them. lookback_rows is 0 when no row has a lookback, and then
-- max_lookback_s means nothing.
SELECT
    query_language,
    shape_hash,
    shape,
    SUM(query_count)::bigint AS query_count,
    SUM(total_duration_ms)::bigint AS total_duration_ms,
    SUM(total_rows)::bigint AS total_rows,
    COUNT(max_lookback_s)::bigint AS lookback_rows,
    COALESCE(MAX(max_lookback_s), 0)::bigint AS max_lookback_s
FROM query_shape_stats_daily
WHERE source_id = sqlc.arg(source_id)
  AND bucket_date >= sqlc.arg(since)
  AND bucket_date <= sqlc.arg(until)
  AND shape_hash NOT IN ('unanalyzed', 'overflow')
GROUP BY query_language, shape_hash, shape
ORDER BY query_count DESC, query_language ASC, shape_hash ASC
LIMIT sqlc.arg(row_limit)::bigint;

-- name: QueryShapeCoverage :one
-- Totals over every rollup row of a source from `since` to `until`, both
-- inclusive, not only the rows
-- that ListQueryShapeStats returns. filtered_days counts the days with a
-- query that has a filter: the empty shape, also kept by the 'unanalyzed' and
-- 'overflow' rows, is '[]'. lookback_rows is 0 when no row has a lookback,
-- and then max_lookback_s means nothing.
SELECT
    COUNT(DISTINCT bucket_date)::bigint AS days,
    (COUNT(DISTINCT bucket_date) FILTER (WHERE shape <> '[]'))::bigint AS filtered_days,
    COALESCE(SUM(query_count), 0)::bigint AS query_count,
    COALESCE(SUM(query_count) FILTER (WHERE shape_hash = 'unanalyzed'), 0)::bigint AS unanalyzed_count,
    COALESCE(SUM(query_count) FILTER (WHERE shape_hash = 'overflow'), 0)::bigint AS overflow_count,
    COALESCE(SUM(query_count) FILTER (WHERE max_lookback_s IS NULL), 0)::bigint AS null_lookback_count,
    COUNT(max_lookback_s)::bigint AS lookback_rows,
    COALESCE(MAX(max_lookback_s), 0)::bigint AS max_lookback_s
FROM query_shape_stats_daily
WHERE source_id = sqlc.arg(source_id) AND bucket_date >= sqlc.arg(since) AND bucket_date <= sqlc.arg(until);

-- name: TopQueryShapes :many
-- Analyzed shapes with a current-window query, across sources unless
-- source_id is set, by current total duration desc. Dates are as in the
-- Query Activity reads above. lookback_rows is 0 when no current row has a
-- lookback, and then max_lookback_s means nothing. scanned_count counts the
-- current queries recorded since scan collection began, the ones rows_read
-- and bytes_read cover.
SELECT
    qss.source_id AS source_id,
    (COALESCE(s.name, ''))::text AS source_name,
    (COALESCE(s.source_type, ''))::text AS source_type,
    qss.query_language AS query_language,
    qss.shape_hash AS shape_hash,
    qss.shape AS shape,
    (SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.query_count ELSE 0 END))::bigint AS query_count,
    (SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.total_duration_ms ELSE 0 END))::bigint AS total_duration_ms,
    (SUM(CASE WHEN qss.bucket_date < sqlc.arg(since) THEN qss.query_count ELSE 0 END))::bigint AS prior_query_count,
    (SUM(CASE WHEN qss.bucket_date < sqlc.arg(since) THEN qss.total_duration_ms ELSE 0 END))::bigint AS prior_total_duration_ms,
    (SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.scanned_count ELSE 0 END))::bigint AS scanned_count,
    (SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.total_rows_read ELSE 0 END))::bigint AS rows_read,
    (SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.total_bytes_read ELSE 0 END))::bigint AS bytes_read,
    (COUNT(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.max_lookback_s END))::bigint AS lookback_rows,
    (COALESCE(MAX(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.max_lookback_s END), 0))::bigint AS max_lookback_s
FROM query_shape_stats_daily qss
LEFT JOIN sources s ON s.id = qss.source_id
WHERE qss.bucket_date >= sqlc.arg(prior_since) AND qss.bucket_date <= sqlc.arg(until)
  AND (sqlc.arg(source_id)::bigint = 0 OR qss.source_id = sqlc.arg(source_id))
  AND qss.shape_hash NOT IN ('unanalyzed', 'overflow')
GROUP BY qss.source_id, s.name, s.source_type, qss.query_language, qss.shape_hash, qss.shape
HAVING SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.query_count ELSE 0 END) > 0
ORDER BY total_duration_ms DESC, query_count DESC, qss.source_id ASC, qss.query_language ASC, qss.shape_hash ASC
LIMIT sqlc.arg(row_limit)::bigint;

-- name: CountUnanalyzedQueryShapes :one
-- Queries from since to until, both inclusive, that no single shape stands
-- for: the 'unanalyzed' and 'overflow' rows.
SELECT (COALESCE(SUM(query_count), 0))::bigint AS query_count
FROM query_shape_stats_daily
WHERE bucket_date >= sqlc.arg(since) AND bucket_date <= sqlc.arg(until)
  AND (sqlc.arg(source_id)::bigint = 0 OR source_id = sqlc.arg(source_id))
  AND shape_hash IN ('unanalyzed', 'overflow');

-- name: PruneQueryShapeStats :exec
DELETE FROM query_shape_stats_daily WHERE bucket_date < $1;

-- name: GetSchemaAdvisorReport :one
SELECT source_id, generated_at, generated_by, window_days, report
FROM schema_advisor_reports WHERE source_id = $1;

-- name: UpsertSchemaAdvisorReport :exec
-- A refresh replaces the source's report.
INSERT INTO schema_advisor_reports (source_id, generated_at, generated_by, window_days, report)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (source_id) DO UPDATE SET
    generated_at = excluded.generated_at,
    generated_by = excluded.generated_by,
    window_days = excluded.window_days,
    report = excluded.report;

-- name: ListSchemaAdvisorDismissals :many
SELECT source_id, finding_id, reason, dismissed_by, dismissed_at
FROM schema_advisor_dismissals WHERE source_id = $1
ORDER BY dismissed_at, finding_id;

-- name: ListSchemaAdvisorReportsBySources :many
SELECT source_id, generated_at, generated_by, window_days, report
FROM schema_advisor_reports WHERE source_id = ANY(sqlc.arg(source_ids)::bigint[])
ORDER BY source_id;

-- name: ListSchemaAdvisorDismissalsBySources :many
SELECT source_id, finding_id, reason, dismissed_by, dismissed_at
FROM schema_advisor_dismissals WHERE source_id = ANY(sqlc.arg(source_ids)::bigint[])
ORDER BY source_id, dismissed_at, finding_id;

-- name: GetSchemaAdvisorDismissal :one
SELECT source_id, finding_id, reason, dismissed_by, dismissed_at
FROM schema_advisor_dismissals WHERE source_id = $1 AND finding_id = $2;

-- name: UpsertSchemaAdvisorDismissal :exec
-- Dismissing a dismissed finding again replaces its reason and author.
INSERT INTO schema_advisor_dismissals (source_id, finding_id, reason, dismissed_by, dismissed_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (source_id, finding_id) DO UPDATE SET
    reason = excluded.reason,
    dismissed_by = excluded.dismissed_by,
    dismissed_at = excluded.dismissed_at;

-- name: DeleteSchemaAdvisorDismissal :execrows
DELETE FROM schema_advisor_dismissals WHERE source_id = $1 AND finding_id = $2;

-- OAuth authorization server ------------------------------------------------
-- Every *_hash argument is an HMAC hex digest, never a plaintext code or
-- token. Postgres runs at READ COMMITTED: a conditional UPDATE waits on the
-- row lock and re-checks its predicate, so exactly one writer wins.

-- name: CreateOAuthAuthRequest :exec
INSERT INTO oauth_auth_requests (
    id, client_id, redirect_uri, resource, scopes, offline_access,
    code_challenge, state, expires_at, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: GetOAuthAuthRequest :one
SELECT * FROM oauth_auth_requests WHERE id = $1;

-- name: ClaimOAuthAuthRequestDecision :one
-- Record the first decision on a pending, unexpired request. Zero rows means
-- the request is unknown, expired or already decided.
UPDATE oauth_auth_requests
SET decided_at = sqlc.arg(now)::timestamptz, user_id = sqlc.arg(user_id), denied = sqlc.arg(denied)
WHERE id = sqlc.arg(id) AND decided_at IS NULL AND expires_at > sqlc.arg(now)::timestamptz
RETURNING *;

-- name: SetOAuthAuthRequestGrant :exec
UPDATE oauth_auth_requests SET grant_id = $1, scopes = $2 WHERE id = $3;

-- name: SaveOAuthAuthCode :execrows
-- Attach the code to an approved request. A request carries at most one code.
UPDATE oauth_auth_requests
SET code_hash = sqlc.arg(code_hash), code_expires_at = sqlc.arg(code_expires_at)
WHERE id = sqlc.arg(id) AND grant_id IS NOT NULL AND NOT denied AND code_hash IS NULL;

-- name: ConsumeOAuthAuthCode :one
-- Single-use consumption. Exactly one concurrent caller gets the row.
UPDATE oauth_auth_requests
SET code_consumed_at = sqlc.arg(now)::timestamptz
WHERE code_hash = sqlc.arg(code_hash)
  AND code_consumed_at IS NULL
  AND code_expires_at > sqlc.arg(now)::timestamptz
  AND grant_id IN (SELECT g.id FROM oauth_grants g WHERE g.revoked_at IS NULL)
RETURNING *;

-- name: GetOAuthAuthCodeState :one
SELECT grant_id, code_consumed_at FROM oauth_auth_requests WHERE code_hash = $1;

-- name: CreateOAuthGrant :one
INSERT INTO oauth_grants (user_id, client_id, resource, scopes, write_scopes, write_expires_at, offline_access, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: GetOAuthGrant :one
SELECT * FROM oauth_grants WHERE id = $1;

-- name: GetActiveOAuthGrantForUserForUpdate :one
SELECT * FROM oauth_grants WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL FOR UPDATE;

-- name: ClearOAuthGrantWritesForUser :one
UPDATE oauth_grants
SET write_scopes = '[]', write_expires_at = NULL
WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL
RETURNING *;

-- name: RevokeOAuthGrant :one
-- Returns no row when the grant was already revoked, so only the call that
-- revokes it reports the revocation.
UPDATE oauth_grants
SET revoked_at = sqlc.arg(now), revoke_reason = sqlc.arg(reason)
WHERE id = sqlc.arg(id) AND revoked_at IS NULL
RETURNING *;

-- name: RevokeOAuthGrantForUser :one
UPDATE oauth_grants
SET revoked_at = sqlc.arg(now), revoke_reason = sqlc.arg(reason)
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND revoked_at IS NULL
RETURNING *;

-- name: RevokeOAuthGrantByToken :one
-- Revoke the grant that owns an access-token ID hash or refresh-token hash,
-- only when the grant belongs to the given client. Returns no row when no
-- active grant matched.
UPDATE oauth_grants
SET revoked_at = sqlc.arg(now), revoke_reason = sqlc.arg(reason)
WHERE oauth_grants.revoked_at IS NULL
  AND oauth_grants.client_id = sqlc.arg(client_id)
  AND oauth_grants.id IN (
      SELECT a.grant_id FROM oauth_access_tokens a WHERE a.id_hash = sqlc.arg(token_hash)
      UNION
      SELECT r.grant_id FROM oauth_refresh_tokens r WHERE r.token_hash = sqlc.arg(token_hash)
  )
RETURNING *;

-- name: TouchOAuthGrant :exec
UPDATE oauth_grants SET last_used_at = $1 WHERE id = $2;

-- name: ListOAuthGrantsForUser :many
SELECT * FROM oauth_grants
WHERE user_id = $1 AND revoked_at IS NULL
ORDER BY created_at DESC, id DESC;

-- name: InsertOAuthAccessToken :execrows
-- Insert only while the grant is active, so a token is never issued under a
-- grant revoked a moment earlier.
INSERT INTO oauth_access_tokens (id_hash, grant_id, expires_at, created_at)
SELECT sqlc.arg(id_hash), g.id, sqlc.arg(expires_at)::timestamptz, sqlc.arg(created_at)::timestamptz
FROM oauth_grants g
WHERE g.id = sqlc.arg(grant_id) AND g.revoked_at IS NULL;

-- name: InsertOAuthRefreshToken :execrows
INSERT INTO oauth_refresh_tokens (token_hash, grant_id, expires_at, created_at)
SELECT sqlc.arg(token_hash), g.id, sqlc.arg(expires_at)::timestamptz, sqlc.arg(created_at)::timestamptz
FROM oauth_grants g
WHERE g.id = sqlc.arg(grant_id) AND g.revoked_at IS NULL;

-- name: GetOAuthRefreshTokenState :one
SELECT r.consumed_at, r.expires_at, sqlc.embed(g)
FROM oauth_refresh_tokens r
JOIN oauth_grants g ON g.id = r.grant_id
WHERE r.token_hash = $1;

-- name: ConsumeOAuthRefreshToken :one
-- Rotation claim. Exactly one concurrent caller gets the row.
UPDATE oauth_refresh_tokens
SET consumed_at = sqlc.arg(now)::timestamptz, replaced_by_hash = sqlc.arg(replaced_by_hash)
WHERE token_hash = sqlc.arg(token_hash)
  AND consumed_at IS NULL
  AND expires_at > sqlc.arg(now)::timestamptz
  AND grant_id IN (SELECT g.id FROM oauth_grants g WHERE g.revoked_at IS NULL)
RETURNING grant_id;

-- name: AuthenticateOAuthAccessToken :one
SELECT sqlc.embed(g), sqlc.embed(u)
FROM oauth_access_tokens a
JOIN oauth_grants g ON g.id = a.grant_id
JOIN users u ON u.id = g.user_id
WHERE a.id_hash = sqlc.arg(id_hash)
  AND a.expires_at > sqlc.arg(now)::timestamptz
  AND g.revoked_at IS NULL
  AND g.resource = sqlc.arg(resource)
  AND u.status = 'active'
  AND u.account_type = 'human';

-- name: DeleteExpiredOAuthAuthRequests :exec
DELETE FROM oauth_auth_requests
WHERE expires_at <= sqlc.arg(now)::timestamptz
  AND (code_expires_at IS NULL OR code_expires_at <= sqlc.arg(now)::timestamptz);

-- name: DeleteExpiredOAuthAccessTokens :exec
DELETE FROM oauth_access_tokens WHERE expires_at <= $1;

-- name: DeleteExpiredOAuthRefreshFamilies :exec
-- Delete refresh rows only when no row of the same grant is still live. A
-- consumed row therefore stays while its family can still be refreshed, so a
-- replay of it is still detected.
DELETE FROM oauth_refresh_tokens
WHERE NOT EXISTS (
    SELECT 1 FROM oauth_refresh_tokens live
    WHERE live.grant_id = oauth_refresh_tokens.grant_id
      AND live.expires_at > sqlc.arg(now)::timestamptz
);

-- name: ReapInterruptedExportJobs :many
UPDATE export_jobs AS e
SET status = 'failed', error_message = 'interrupted by restart', updated_at = now()
FROM (
    SELECT j.id, j.updated_at FROM export_jobs j
    WHERE j.status IN ('pending', 'running')
      AND (j.updated_at < now() - sqlc.arg(max_age_seconds)::bigint * interval '1 second'
        OR (sqlc.arg(instance_id)::text <> '' AND j.owner_instance_id = sqlc.arg(instance_id) AND j.owner_process_id <> sqlc.arg(process_id)))
    ORDER BY j.id
    LIMIT 100
    FOR UPDATE
) AS interrupted
WHERE e.id = interrupted.id
RETURNING e.id, e.file_path, interrupted.updated_at AS previous_updated_at;

-- name: MarkAlertResolved :exec
UPDATE alerts SET last_state = 'resolved', eval_seq = eval_seq + 1, updated_at = CURRENT_TIMESTAMP WHERE id = $1;

-- Jobs (internal/jobs). Every time comparison uses the database clock.

-- name: UpsertJob :exec
-- A new job, or an existing job whose schedule changes, is due at first_run_at,
-- or now when that is null; any other update keeps its next run and lease.
INSERT INTO jobs (
    kind, key, schedule_kind, schedule_expr, timezone, misfire, grace_seconds, enabled,
    next_run_at, created_at, updated_at
) VALUES (
    sqlc.arg(kind), sqlc.arg(key), sqlc.arg(schedule_kind), sqlc.arg(schedule_expr),
    sqlc.arg(timezone), sqlc.arg(misfire), sqlc.arg(grace_seconds), sqlc.arg(enabled),
    COALESCE(sqlc.narg(first_run_at)::timestamptz, now()), now(), now()
)
ON CONFLICT (kind, key) DO UPDATE SET
    next_run_at = CASE
        WHEN jobs.schedule_kind = excluded.schedule_kind
         AND jobs.schedule_expr = excluded.schedule_expr
         AND jobs.timezone = excluded.timezone
        THEN jobs.next_run_at
        ELSE excluded.next_run_at
    END,
    schedule_kind = excluded.schedule_kind,
    schedule_expr = excluded.schedule_expr,
    timezone = excluded.timezone,
    misfire = excluded.misfire,
    grace_seconds = excluded.grace_seconds,
    enabled = excluded.enabled,
    updated_at = excluded.updated_at;

-- name: DeleteJob :exec
DELETE FROM jobs WHERE kind = sqlc.arg(kind) AND key = sqlc.arg(key);

-- name: GetJob :one
SELECT * FROM jobs WHERE kind = sqlc.arg(kind) AND key = sqlc.arg(key);

-- name: KickJob :execrows
UPDATE jobs SET next_run_at = now(), updated_at = now()
WHERE kind = sqlc.arg(kind) AND key = sqlc.arg(key);

-- name: ClaimJobs :many
-- Concurrent claims from several replicas receive disjoint rows. SKIP LOCKED
-- also passes over a job whose handler holds its row through jobs.Hold, so
-- the token cannot rise before that handler commits.
-- last_started_at is the database clock at the claim.
-- A job whose last run took at least slow_after is left to ClaimSlowJobs; a NULL
-- slow_after claims every job.
UPDATE jobs
SET lease_owner = sqlc.arg(owner),
    lease_token = lease_token + 1,
    lease_expires_at = now() + make_interval(secs => sqlc.arg(lease_seconds)::double precision),
    last_started_at = now(),
    updated_at = now()
WHERE id IN (
    SELECT j.id FROM jobs j
    WHERE j.enabled
      AND j.kind = sqlc.arg(kind)
      AND j.next_run_at <= now()
      AND (j.lease_expires_at IS NULL OR j.lease_expires_at < now())
      AND (j.last_finished_at >= j.last_started_at + make_interval(secs => sqlc.narg(slow_after)::double precision)) IS NOT TRUE
    ORDER BY j.next_run_at
    LIMIT sqlc.arg(max_jobs)
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: ClaimSlowJobs :many
-- ClaimJobs for the jobs whose last run took at least slow_after. Each second
-- of that run lets others go ahead that are due up to a minute later: a job
-- slowed once by a hiccup then does not queue behind jobs that hang, and those
-- still get their turn. A lost run was stopped early, so it counts for more.
UPDATE jobs
SET lease_owner = sqlc.arg(owner),
    lease_token = lease_token + 1,
    lease_expires_at = now() + make_interval(secs => sqlc.arg(lease_seconds)::double precision),
    last_started_at = now(),
    updated_at = now()
WHERE id IN (
    SELECT j.id FROM jobs j
    WHERE j.enabled
      AND j.kind = sqlc.arg(kind)
      AND j.next_run_at <= now()
      AND (j.lease_expires_at IS NULL OR j.lease_expires_at < now())
      AND j.last_finished_at >= j.last_started_at + make_interval(secs => sqlc.arg(slow_after)::double precision)
    ORDER BY j.next_run_at + 60 * (j.last_finished_at - j.last_started_at)
        + CASE j.last_status WHEN 'lost' THEN 1 ELSE 0 END * interval '1 hour'
    LIMIT sqlc.arg(max_jobs)
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: HoldJob :execrows
UPDATE jobs SET updated_at = now()
WHERE id = sqlc.arg(id) AND lease_token = sqlc.arg(lease_token);

-- name: FinishJob :execrows
-- The next run applies only while the job keeps the schedule the run used,
-- so a schedule change made during the run is not overwritten.
UPDATE jobs
SET next_run_at = CASE
        WHEN schedule_kind = sqlc.arg(schedule_kind)
         AND schedule_expr = sqlc.arg(schedule_expr)
         AND timezone = sqlc.arg(timezone)
        THEN sqlc.arg(next_run_at)
        ELSE next_run_at
    END,
    last_status = sqlc.arg(last_status),
    last_error = sqlc.narg(last_error),
    last_finished_at = now(),
    lease_owner = NULL,
    lease_expires_at = NULL,
    updated_at = now()
WHERE id = sqlc.arg(id) AND lease_token = sqlc.arg(lease_token);

-- name: ReleaseJob :execrows
UPDATE jobs SET lease_owner = NULL, lease_expires_at = NULL, updated_at = now()
WHERE id = sqlc.arg(id) AND lease_token = sqlc.arg(lease_token);

-- name: DeleteClaimedJob :execrows
DELETE FROM jobs WHERE id = sqlc.arg(id) AND lease_token = sqlc.arg(lease_token);

-- Saved views -----------------------------------------------------------------

-- name: CreateSavedView :one
-- Insert a view; a name or default taken in its scope fails a unique index.
INSERT INTO saved_views (source_id, scope, user_id, team_id, name, description, definition, is_default, managed, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: GetSavedView :one
SELECT * FROM saved_views WHERE id = $1;

-- name: ListSavedViews :many
-- The caller's personal views, the team's views and the source views of one
-- source, personal first, then team, then source, each by name. COLLATE "C"
-- orders names by bytes, as SQLite does.
SELECT * FROM saved_views
WHERE source_id = sqlc.arg(source_id)
  AND (
    (scope = 'personal' AND user_id = sqlc.arg(user_id))
    OR (scope = 'team' AND team_id = sqlc.arg(team_id))
    OR scope = 'source'
  )
ORDER BY CASE scope WHEN 'personal' THEN 0 WHEN 'team' THEN 1 ELSE 2 END, name COLLATE "C", id;

-- name: UpdateSavedView :one
-- Compare-and-swap on the caller's revision; no row means missing or stale.
UPDATE saved_views
SET name = $1,
    description = $2,
    definition = $3,
    revision = revision + 1,
    updated_at = now()
WHERE id = $4 AND revision = $5
RETURNING *;

-- name: DeleteSavedView :one
DELETE FROM saved_views WHERE id = $1
RETURNING id;

-- name: ClearSavedViewScopeDefault :many
-- Clear the default of one scope and source, except on keep_id. The partial
-- unique index leaves at most one row. A NULL owner column compares as 0.
UPDATE saved_views
SET is_default = FALSE
WHERE source_id = sqlc.arg(source_id)
  AND scope = sqlc.arg(scope)
  AND COALESCE(user_id, 0) = sqlc.arg(user_id)::BIGINT
  AND COALESCE(team_id, 0) = sqlc.arg(team_id)::BIGINT
  AND is_default
  AND id <> sqlc.arg(keep_id)
RETURNING id, managed;

-- name: SetSavedViewDefaultFlag :one
UPDATE saved_views SET is_default = $1 WHERE id = $2
RETURNING id;

-- name: CountSavedViewsInScope :one
-- A NULL owner column compares as 0.
SELECT COUNT(*) FROM saved_views
WHERE source_id = sqlc.arg(source_id)
  AND scope = sqlc.arg(scope)
  AND COALESCE(user_id, 0) = sqlc.arg(user_id)::BIGINT
  AND COALESCE(team_id, 0) = sqlc.arg(team_id)::BIGINT;

-- name: MarkSavedViewManaged :one
-- Provisioning adopts a view; the definition and revision stay as they are.
UPDATE saved_views SET managed = TRUE WHERE id = $1
RETURNING id;

-- name: ListManagedSavedViews :many
SELECT * FROM saved_views WHERE managed
ORDER BY source_id, name COLLATE "C", id;

-- Audit events

-- name: InsertAuditEvent :exec
INSERT INTO audit_events (
    id, occurred_at, action, outcome, reason, actor_type, actor_id, actor_label,
    auth_method, credential_id, client_id, target_type, target_id, target_label,
    team_id, source_id, ip, user_agent, http_method, route, status, changes, detail
) VALUES (
    sqlc.arg(id), sqlc.arg(occurred_at), sqlc.arg(action), sqlc.arg(outcome),
    sqlc.arg(reason), sqlc.arg(actor_type), sqlc.narg(actor_id), sqlc.arg(actor_label),
    sqlc.arg(auth_method), sqlc.arg(credential_id), sqlc.arg(client_id), sqlc.arg(target_type),
    sqlc.arg(target_id), sqlc.arg(target_label), sqlc.narg(team_id), sqlc.narg(source_id),
    sqlc.arg(ip), sqlc.arg(user_agent), sqlc.arg(http_method), sqlc.arg(route),
    sqlc.arg(status), sqlc.arg(changes), sqlc.arg(detail)
);

-- name: ListAuditEventsDesc :many
-- Newest first. An empty text argument or a NULL argument disables its
-- filter; a NULL cursor_at starts at the newest event.
SELECT * FROM audit_events
WHERE (sqlc.narg(from_at)::timestamptz IS NULL OR occurred_at >= sqlc.narg(from_at))
  AND (sqlc.narg(to_at)::timestamptz IS NULL OR occurred_at < sqlc.narg(to_at))
  AND (sqlc.arg(action)::text = '' OR action = sqlc.arg(action))
  AND (sqlc.arg(action_prefix)::text = '' OR left(action, length(sqlc.arg(action_prefix))) = sqlc.arg(action_prefix))
  AND (sqlc.narg(actor_id)::bigint IS NULL OR actor_id = sqlc.narg(actor_id))
  AND (sqlc.arg(auth_method)::text = '' OR auth_method = sqlc.arg(auth_method))
  AND (sqlc.arg(credential_id)::text = '' OR credential_id = sqlc.arg(credential_id))
  AND (sqlc.arg(target_type)::text = '' OR target_type = sqlc.arg(target_type))
  AND (sqlc.arg(target_id)::text = '' OR target_id = sqlc.arg(target_id))
  AND (sqlc.narg(team_id)::bigint IS NULL OR team_id = sqlc.narg(team_id))
  AND (sqlc.narg(source_id)::bigint IS NULL OR source_id = sqlc.narg(source_id))
  AND (sqlc.arg(outcome)::text = '' OR outcome = sqlc.arg(outcome))
  AND (sqlc.narg(cursor_at)::timestamptz IS NULL
    OR occurred_at < sqlc.narg(cursor_at)
    OR (occurred_at = sqlc.narg(cursor_at) AND id < sqlc.arg(cursor_id)::text))
ORDER BY occurred_at DESC, id DESC
LIMIT sqlc.arg(row_limit)::bigint;

-- name: ListAuditEventsAsc :many
-- Oldest first, with the same filters as ListAuditEventsDesc.
SELECT * FROM audit_events
WHERE (sqlc.narg(from_at)::timestamptz IS NULL OR occurred_at >= sqlc.narg(from_at))
  AND (sqlc.narg(to_at)::timestamptz IS NULL OR occurred_at < sqlc.narg(to_at))
  AND (sqlc.arg(action)::text = '' OR action = sqlc.arg(action))
  AND (sqlc.arg(action_prefix)::text = '' OR left(action, length(sqlc.arg(action_prefix))) = sqlc.arg(action_prefix))
  AND (sqlc.narg(actor_id)::bigint IS NULL OR actor_id = sqlc.narg(actor_id))
  AND (sqlc.arg(auth_method)::text = '' OR auth_method = sqlc.arg(auth_method))
  AND (sqlc.arg(credential_id)::text = '' OR credential_id = sqlc.arg(credential_id))
  AND (sqlc.arg(target_type)::text = '' OR target_type = sqlc.arg(target_type))
  AND (sqlc.arg(target_id)::text = '' OR target_id = sqlc.arg(target_id))
  AND (sqlc.narg(team_id)::bigint IS NULL OR team_id = sqlc.narg(team_id))
  AND (sqlc.narg(source_id)::bigint IS NULL OR source_id = sqlc.narg(source_id))
  AND (sqlc.arg(outcome)::text = '' OR outcome = sqlc.arg(outcome))
  AND (sqlc.narg(cursor_at)::timestamptz IS NULL
    OR occurred_at > sqlc.narg(cursor_at)
    OR (occurred_at = sqlc.narg(cursor_at) AND id > sqlc.arg(cursor_id)::text))
ORDER BY occurred_at ASC, id ASC
LIMIT sqlc.arg(row_limit)::bigint;

-- name: CountAuditEvents :one
-- Counts the events that match the filters, stopping at max_rows.
SELECT COUNT(*) FROM (
    SELECT 1 FROM audit_events
    WHERE (sqlc.narg(from_at)::timestamptz IS NULL OR occurred_at >= sqlc.narg(from_at))
      AND (sqlc.narg(to_at)::timestamptz IS NULL OR occurred_at < sqlc.narg(to_at))
      AND (sqlc.arg(action)::text = '' OR action = sqlc.arg(action))
      AND (sqlc.arg(action_prefix)::text = '' OR left(action, length(sqlc.arg(action_prefix))) = sqlc.arg(action_prefix))
      AND (sqlc.narg(actor_id)::bigint IS NULL OR actor_id = sqlc.narg(actor_id))
      AND (sqlc.arg(auth_method)::text = '' OR auth_method = sqlc.arg(auth_method))
      AND (sqlc.arg(credential_id)::text = '' OR credential_id = sqlc.arg(credential_id))
      AND (sqlc.arg(target_type)::text = '' OR target_type = sqlc.arg(target_type))
      AND (sqlc.arg(target_id)::text = '' OR target_id = sqlc.arg(target_id))
      AND (sqlc.narg(team_id)::bigint IS NULL OR team_id = sqlc.narg(team_id))
      AND (sqlc.narg(source_id)::bigint IS NULL OR source_id = sqlc.narg(source_id))
      AND (sqlc.arg(outcome)::text = '' OR outcome = sqlc.arg(outcome))
    LIMIT sqlc.arg(max_rows)::bigint
) AS matched;

-- name: GetAuditPruneBoundary :one
-- The newest event beyond the keep_rows newest ones.
SELECT occurred_at, id
FROM audit_events
ORDER BY occurred_at DESC, id DESC
LIMIT 1 OFFSET sqlc.arg(keep_rows)::bigint;

-- name: PruneAuditEvents :execrows
-- Deletes up to batch_size of the oldest events at or below the position
-- (cut_at, cut_id).
DELETE FROM audit_events
WHERE id IN (
    SELECT id FROM audit_events
    WHERE occurred_at <= sqlc.arg(cut_at)::timestamptz
      AND (occurred_at < sqlc.arg(cut_at)::timestamptz OR id <= sqlc.arg(cut_id)::text)
    ORDER BY occurred_at ASC, id ASC
    LIMIT sqlc.arg(batch_size)::bigint
);

-- Scheduled reports (RFC 0008).

-- name: CreateReport :one
INSERT INTO reports (
    name, owner_id, source_kind, dashboard_id, tab_id, saved_query_id,
    schedule_json, timezone, time_range, range_anchor, variables_json,
    max_rows, skip_if_empty, attach_csv
) VALUES (
    sqlc.arg(name), sqlc.narg(owner_id), sqlc.arg(source_kind), sqlc.narg(dashboard_id),
    sqlc.narg(tab_id), sqlc.narg(saved_query_id), sqlc.arg(schedule_json), sqlc.arg(timezone),
    sqlc.narg(time_range), sqlc.arg(range_anchor), sqlc.arg(variables_json),
    sqlc.arg(max_rows), sqlc.arg(skip_if_empty), sqlc.arg(attach_csv)
)
RETURNING id;

-- name: GetReport :one
SELECT * FROM reports WHERE id = sqlc.arg(id);

-- name: ListReports :many
SELECT * FROM reports ORDER BY name, id;

-- name: ShareDashboardKey :one
-- An unchanged foreign key skips the key share lock taken by an insert.
-- Take it explicitly before replacing a report and its recipients.
SELECT id FROM dashboards WHERE id = $1 FOR KEY SHARE;

-- name: ShareSavedQueryKey :one
SELECT id FROM saved_queries WHERE id = $1 FOR KEY SHARE;

-- name: DeleteDashboardReports :execrows
DELETE FROM reports WHERE dashboard_id = sqlc.arg(dashboard_id);

-- name: DeleteSavedQueryReports :execrows
DELETE FROM reports WHERE saved_query_id = sqlc.arg(saved_query_id);

-- name: ListReportsByOwner :many
SELECT * FROM reports WHERE owner_id = sqlc.arg(owner_id) ORDER BY name, id;

-- name: ListReportsForRecipient :many
-- A user receives a report through a user row, a team row of a team the
-- user belongs to, or an email row that matches the user's address.
SELECT r.* FROM reports r
WHERE EXISTS (
    SELECT 1 FROM report_recipients rr
    WHERE rr.report_id = r.id
      AND (
        (rr.kind = 'user' AND rr.user_id = sqlc.arg(user_id))
        OR (rr.kind = 'team' AND rr.team_id IN (
            SELECT tm.team_id FROM team_members tm WHERE tm.user_id = sqlc.arg(user_id)))
        OR (rr.kind = 'email' AND lower(rr.email) = (
            SELECT lower(u.email) FROM users u WHERE u.id = sqlc.arg(user_id)))
      )
)
ORDER BY r.name, r.id;

-- name: UpdateReport :execrows
UPDATE reports
SET name = sqlc.arg(name),
    source_kind = sqlc.arg(source_kind),
    dashboard_id = sqlc.narg(dashboard_id),
    tab_id = sqlc.narg(tab_id),
    saved_query_id = sqlc.narg(saved_query_id),
    schedule_json = sqlc.arg(schedule_json),
    timezone = sqlc.arg(timezone),
    time_range = sqlc.narg(time_range),
    range_anchor = sqlc.arg(range_anchor),
    variables_json = sqlc.arg(variables_json),
    max_rows = sqlc.arg(max_rows),
    skip_if_empty = sqlc.arg(skip_if_empty),
    attach_csv = sqlc.arg(attach_csv),
    updated_at = now()
WHERE id = sqlc.arg(id);

-- name: DeleteReport :execrows
DELETE FROM reports WHERE id = sqlc.arg(id);

-- name: PauseReport :execrows
UPDATE reports
SET state = 'paused',
    pause_reason = sqlc.arg(pause_reason),
    updated_at = now()
WHERE id = sqlc.arg(id);

-- name: ResumeReport :execrows
UPDATE reports
SET state = 'active',
    pause_reason = '',
    consecutive_failures = 0,
    updated_at = now()
WHERE id = sqlc.arg(id);

-- name: ClaimReport :execrows
-- A claim lends the new owner's access, so a pause for an inactive owner
-- no longer applies. Only a report with no owner, or one paused because its
-- owner is inactive, can be claimed; the condition sits in the update so
-- two claims at once cannot both win.
UPDATE reports
SET owner_id = sqlc.arg(owner_id),
    state = CASE WHEN pause_reason = 'owner_inactive' THEN 'active' ELSE state END,
    pause_reason = CASE WHEN pause_reason = 'owner_inactive' THEN '' ELSE pause_reason END,
    updated_at = now()
WHERE id = sqlc.arg(id)
  AND (owner_id IS NULL OR pause_reason = 'owner_inactive');

-- name: TakeReportManualRunCooldown :execrows
-- clock_timestamp(), not now(): inside a transaction now() is the start of
-- the transaction, and the cooldown must use the time of this statement.
UPDATE reports
SET last_manual_run_at = clock_timestamp()
WHERE id = sqlc.arg(id)
  AND (last_manual_run_at IS NULL
       OR last_manual_run_at <= clock_timestamp() - make_interval(secs => sqlc.arg(window_seconds)::double precision));

-- name: TakeReportPreviewCooldown :execrows
UPDATE reports
SET last_preview_at = clock_timestamp()
WHERE id = sqlc.arg(id)
  AND (last_preview_at IS NULL
       OR last_preview_at <= clock_timestamp() - make_interval(secs => sqlc.arg(window_seconds)::double precision));

-- name: ListDependentReportEmails :many
SELECT report_id, email FROM report_recipients
WHERE kind = 'email' AND report_id IN (
    SELECT id FROM reports
    WHERE saved_query_id = sqlc.narg(saved_query_id) OR dashboard_id = sqlc.narg(dashboard_id)
)
ORDER BY report_id, id;

-- name: ListReportRecipients :many
SELECT * FROM report_recipients WHERE report_id = sqlc.arg(report_id) ORDER BY id;

-- name: LockReport :one
-- Holds the report row until the transaction ends, so two replacements of
-- its recipients run one after the other instead of merging.
SELECT id FROM reports WHERE id = sqlc.arg(id) FOR UPDATE;

-- name: DeleteReportRecipients :exec
DELETE FROM report_recipients WHERE report_id = sqlc.arg(report_id);

-- name: InsertReportRecipient :exec
INSERT INTO report_recipients (report_id, kind, user_id, team_id, email, added_by)
VALUES (sqlc.arg(report_id), sqlc.arg(kind), sqlc.narg(user_id), sqlc.narg(team_id), sqlc.arg(email), sqlc.narg(added_by));

-- name: DeleteReportUserRecipient :execrows
-- A direct recipient is named by a user row, or by an email row that
-- matches the user's address, ignoring case.
DELETE FROM report_recipients
WHERE report_id = sqlc.arg(report_id)
  AND ((kind = 'user' AND user_id = sqlc.arg(user_id))
    OR (kind = 'email' AND lower(email) = (
        SELECT lower(u.email) FROM users u WHERE u.id = sqlc.arg(user_id))));

-- name: InsertRunningReportRun :one
-- A conflict on either partial unique index inserts nothing and returns no
-- row; the caller then tells the tick conflict from a run in flight.
INSERT INTO report_runs (report_id, trigger, scheduled_for, actor_id, status, started_at, deadline_at)
VALUES (
    sqlc.arg(report_id), sqlc.arg(trigger), sqlc.arg(scheduled_for), sqlc.narg(actor_id), 'running',
    clock_timestamp(),
    clock_timestamp() + make_interval(secs => sqlc.arg(deadline_seconds)::double precision)
)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: InsertSkippedReportTick :one
INSERT INTO report_runs (report_id, trigger, scheduled_for, status, reason, started_at, finished_at)
VALUES (
    sqlc.arg(report_id), 'schedule', sqlc.arg(scheduled_for), 'skipped', sqlc.arg(reason),
    clock_timestamp(), clock_timestamp()
)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: ReportTickExists :one
SELECT EXISTS(
    SELECT 1 FROM report_runs
    WHERE report_id = sqlc.arg(report_id) AND trigger = 'schedule'
      AND scheduled_for = sqlc.arg(scheduled_for)
);

-- name: FinishReportRun :one
UPDATE report_runs
SET status = sqlc.arg(status),
    reason = sqlc.arg(reason),
    window_start = sqlc.narg(window_start),
    window_end = sqlc.narg(window_end),
    panels_json = sqlc.arg(panels_json),
    deliveries_json = sqlc.arg(deliveries_json),
    deadline_at = NULL,
    finished_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND status = 'running'
RETURNING report_id;

-- name: CountReportFailure :one
-- A failed run adds one to the streak; a sent or partial run ends it.
UPDATE reports
SET consecutive_failures = CASE sqlc.arg(status)::text
        WHEN 'failed' THEN consecutive_failures + 1
        WHEN 'sent' THEN 0
        WHEN 'partial' THEN 0
        ELSE consecutive_failures
    END
WHERE id = sqlc.arg(id)
RETURNING consecutive_failures;

-- name: PruneReportRuns :exec
DELETE FROM report_runs
WHERE report_runs.report_id = sqlc.arg(report_id)
  AND report_runs.status <> 'running'
  AND report_runs.id NOT IN (
    SELECT keep.id FROM report_runs keep
    WHERE keep.report_id = sqlc.arg(report_id)
    ORDER BY keep.id DESC
    LIMIT sqlc.arg(keep)
  );

-- name: ListReportRuns :many
-- before = 0 starts at the newest run.
SELECT * FROM report_runs
WHERE report_id = sqlc.arg(report_id)
  AND (sqlc.arg(before)::bigint = 0 OR id < sqlc.arg(before)::bigint)
ORDER BY id DESC
LIMIT sqlc.arg(max_runs)::bigint;

-- name: ListLatestReportRuns :many
-- The newest run of every report, for the report list.
SELECT * FROM report_runs
WHERE id IN (SELECT MAX(latest.id) FROM report_runs latest GROUP BY latest.report_id)
ORDER BY report_id;

-- name: InterruptStaleReportRuns :execrows
UPDATE report_runs
SET status = 'interrupted',
    reason = 'process_stopped',
    deadline_at = NULL,
    finished_at = clock_timestamp()
WHERE status = 'running'
  AND deadline_at < clock_timestamp() - make_interval(secs => sqlc.arg(grace_seconds)::double precision);
-- Notification destinations --------------------------------------------------

-- name: CreateNotificationDestination :one
INSERT INTO notification_destinations (name, type, scope, team_id, config_json, secret, is_active, created_by)
VALUES (
    sqlc.arg(name), sqlc.arg(type), sqlc.arg(scope), sqlc.narg(team_id), sqlc.arg(config_json), sqlc.arg(secret),
    sqlc.arg(is_active), sqlc.narg(created_by)
)
RETURNING *;

-- name: UpdateNotificationDestination :one
UPDATE notification_destinations
SET name = sqlc.arg(name),
    scope = sqlc.arg(scope),
    team_id = sqlc.narg(team_id),
    config_json = sqlc.arg(config_json),
    secret = sqlc.arg(secret),
    is_active = sqlc.arg(is_active),
    updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: DeleteNotificationDestination :execrows
DELETE FROM notification_destinations WHERE id = $1;

-- name: LockNotificationDestinations :exec
SELECT id FROM notification_destinations
WHERE id = ANY(sqlc.arg(ids)::bigint[])
ORDER BY id FOR SHARE;

-- name: GetNotificationDestination :one
SELECT * FROM notification_destinations WHERE id = $1;

-- name: ListNotificationDestinations :many
SELECT * FROM notification_destinations ORDER BY name, id;

-- name: ListUsableNotificationDestinations :many
-- Private destinations of the user, team destinations of the user's teams,
-- and global ones.
SELECT d.* FROM notification_destinations d
WHERE d.scope = 'global'
   OR (d.scope = 'private' AND d.created_by = sqlc.arg(user_id))
   OR (d.scope = 'team' AND d.team_id IN (SELECT tm.team_id FROM team_members tm WHERE tm.user_id = sqlc.arg(user_id)))
ORDER BY d.name, d.id;

-- name: CountTeamNotificationDestinations :one
SELECT COUNT(*) FROM notification_destinations WHERE team_id = $1;

-- name: CountAlertsUsingDestination :one
SELECT COUNT(*) FROM alert_destinations WHERE destination_id = $1;

-- name: DeleteAlertDestinations :exec
DELETE FROM alert_destinations WHERE alert_id = $1;

-- name: AddAlertDestination :exec
INSERT INTO alert_destinations (alert_id, destination_id) VALUES ($1, $2);

-- name: ListAlertDestinationLinks :many
SELECT alert_id, destination_id FROM alert_destinations
WHERE alert_id = ANY(sqlc.arg(alert_ids)::bigint[])
ORDER BY alert_id, destination_id;

-- name: ListAlertDestinations :many
SELECT d.* FROM notification_destinations d
JOIN alert_destinations ad ON ad.destination_id = d.id
WHERE ad.alert_id = $1
ORDER BY d.id;

-- Alert silences (RFC 0006 unit S1)

-- name: CreateAlertSilence :one
INSERT INTO alert_silences (source_id, alert_id, matchers_json, comment, schedule_kind, starts_at, ends_at, weekly_json, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: GetAlertSilence :one
SELECT * FROM alert_silences WHERE id = $1;

-- name: ListAlertSilencesBySource :many
SELECT * FROM alert_silences
WHERE source_id = $1
ORDER BY id;

-- name: CountAlertSilencesBySource :one
SELECT COUNT(*) FROM alert_silences WHERE source_id = $1;

-- name: UpdateAlertSilence :one
UPDATE alert_silences
SET alert_id = $1,
    matchers_json = $2,
    comment = $3,
    schedule_kind = $4,
    starts_at = $5,
    ends_at = $6,
    weekly_json = $7,
    updated_at = now()
WHERE id = $8
RETURNING *;

-- name: DeleteAlertSilence :one
DELETE FROM alert_silences WHERE id = $1
RETURNING id;

-- Notification delivery queue (RFC 0006 unit D2). Every time comparison uses
-- the database clock.

-- name: EnqueueDelivery :execrows
-- A row whose dedup_key exists is left as it is. A row may start failed, such
-- as one whose message is over the size limit.
INSERT INTO notification_deliveries (
    destination_id, producer, producer_ref, recipient, sequence_key, event, dedup_key, message_json,
    status, last_error, next_attempt_at
) VALUES (
    sqlc.arg(destination_id), sqlc.arg(producer), sqlc.arg(producer_ref), sqlc.arg(recipient),
    sqlc.arg(sequence_key), sqlc.arg(event), sqlc.arg(dedup_key), sqlc.arg(message_json),
    sqlc.arg(status), sqlc.narg(last_error), now()
)
ON CONFLICT (dedup_key) DO NOTHING;

-- name: CountPendingDeliveries :one
SELECT COUNT(*) FROM notification_deliveries WHERE status = 'pending';

-- name: ExpireEmailAttempts :execrows
-- An email row still attempting after its reservation ended belongs to a
-- process that crashed or stalled during SMTP. The raised token keeps that
-- process from overwriting the outcome.
UPDATE notification_deliveries
SET status = 'unknown',
    reserved_token = reserved_token + 1,
    reserved_by = NULL,
    reserved_until = NULL,
    last_error = sqlc.arg(last_error)
WHERE status = 'attempting' AND reserved_until < now();

-- name: ReserveDeliveries :many
-- A row waits while an earlier row of its destination, recipient and
-- sequence key is pending or attempting, so a resolved never overtakes its
-- firing. Concurrent drains receive disjoint rows.
UPDATE notification_deliveries
SET reserved_by = sqlc.arg(owner),
    reserved_token = reserved_token + 1,
    reserved_until = now() + make_interval(secs => sqlc.arg(lease_seconds)::double precision),
    attempts = attempts + 1
WHERE id IN (
    SELECT c.id FROM notification_deliveries c
    WHERE c.status = 'pending'
      AND c.next_attempt_at <= now()
      AND (c.reserved_until IS NULL OR c.reserved_until < now())
      AND NOT EXISTS (
          SELECT 1 FROM notification_deliveries e
          WHERE e.destination_id = c.destination_id AND e.recipient = c.recipient
            AND e.sequence_key = c.sequence_key AND e.status IN ('pending', 'attempting')
            AND e.id < c.id)
    ORDER BY c.id
    LIMIT sqlc.arg(max_rows)
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: MarkDeliveryAttempting :execrows
UPDATE notification_deliveries
SET status = 'attempting'
WHERE id = sqlc.arg(id) AND reserved_token = sqlc.arg(reserved_token) AND status = 'pending';

-- name: ReleaseDelivery :execrows
-- Hands back a reserved row that was not sent, with the attempt that its
-- reservation counted, due again after delay_seconds.
UPDATE notification_deliveries
SET reserved_by = NULL,
    reserved_until = NULL,
    attempts = attempts - 1,
    next_attempt_at = now() + make_interval(secs => sqlc.arg(delay_seconds)::double precision)
WHERE id = sqlc.arg(id) AND reserved_token = sqlc.arg(reserved_token) AND status = 'pending';

-- name: CancelDeliveries :execrows
-- Ends the pending rows of one producer ref unsent. The raised token keeps a
-- drain that reserved one from sending an email or writing an outcome.
UPDATE notification_deliveries
SET status = 'failed',
    reserved_token = reserved_token + 1,
    reserved_by = NULL,
    reserved_until = NULL,
    last_error = sqlc.arg(last_error)
WHERE producer = sqlc.arg(producer) AND producer_ref = sqlc.arg(producer_ref) AND status = 'pending';

-- name: SupersedeDeliveries :execrows
-- Ends the pending rows of one producer ref that no drain holds, as a newer
-- row replaces them. A row a drain holds keeps its send and its outcome.
UPDATE notification_deliveries
SET status = 'failed',
    reserved_token = reserved_token + 1,
    last_error = sqlc.arg(last_error)
WHERE producer = sqlc.arg(producer) AND producer_ref = sqlc.arg(producer_ref) AND status = 'pending'
  AND (reserved_until IS NULL OR reserved_until < now());

-- name: FinishDelivery :execrows
-- Writes one attempt's outcome while the reservation is current. A pending
-- outcome is due again after retry_seconds.
UPDATE notification_deliveries
SET status = sqlc.arg(status),
    next_attempt_at = now() + make_interval(secs => sqlc.arg(retry_seconds)::double precision),
    last_error = sqlc.narg(last_error),
    sent_at = CASE WHEN sqlc.arg(status)::text = 'sent' THEN now() ELSE sent_at END,
    reserved_by = NULL,
    reserved_until = NULL
WHERE id = sqlc.arg(id) AND reserved_token = sqlc.arg(reserved_token) AND status IN ('pending', 'attempting');

-- name: PruneDeliveries :execrows
DELETE FROM notification_deliveries
WHERE status IN ('sent', 'failed', 'unknown')
  AND created_at < now() - make_interval(secs => sqlc.arg(age_seconds)::double precision);

-- name: PruneProducerDeliveries :execrows
DELETE FROM notification_deliveries
WHERE producer = sqlc.arg(producer)
  AND status IN ('sent', 'failed', 'unknown')
  AND created_at < now() - make_interval(secs => sqlc.arg(age_seconds)::double precision);

-- name: RecordDestinationDelivery :exec
UPDATE notification_destinations
SET last_delivery_at = now(),
    last_delivery_status = sqlc.arg(status),
    last_delivery_error = sqlc.narg(last_error)
WHERE id = sqlc.arg(id);

-- name: GetDelivery :one
SELECT * FROM notification_deliveries WHERE id = $1;

-- name: ListDeliverySummaries :many
SELECT n.producer_ref, n.destination_id, d.name AS destination_name, d.type AS destination_type,
       n.recipient, n.event, n.status, n.attempts, n.last_error, n.sent_at, n.created_at
FROM notification_deliveries n
JOIN notification_destinations d ON d.id = n.destination_id
WHERE n.producer = sqlc.arg(producer) AND n.producer_ref = ANY(sqlc.arg(refs)::text[])
ORDER BY n.id;

-- name: ReserveIdempotencyKey :execrows
INSERT INTO idempotency_keys
    (principal_key, action_id, idempotency_key, request_hash, reservation_id, state, reserved_at, expires_at)
VALUES (sqlc.arg(principal_key), sqlc.arg(action_id), sqlc.arg(idempotency_key),
        sqlc.arg(request_hash), sqlc.arg(reservation_id), 'in_progress', sqlc.arg(reserved_at), sqlc.arg(expires_at))
ON CONFLICT (principal_key, action_id, idempotency_key) DO UPDATE SET
    request_hash = excluded.request_hash, reservation_id = excluded.reservation_id,
    state = 'in_progress', sealed = FALSE, status_code = 0, response_body = '',
    reserved_at = excluded.reserved_at, expires_at = excluded.expires_at
WHERE idempotency_keys.expires_at <= excluded.reserved_at;

-- name: GetIdempotencyKey :one
SELECT * FROM idempotency_keys
WHERE principal_key = sqlc.arg(principal_key) AND action_id = sqlc.arg(action_id)
  AND idempotency_key = sqlc.arg(idempotency_key);

-- name: SealIdempotencyKey :execrows
UPDATE idempotency_keys SET sealed = TRUE, expires_at = sqlc.arg(expires_at)
WHERE reservation_id = sqlc.arg(reservation_id) AND state = 'in_progress' AND NOT sealed;

-- name: CompleteIdempotencyKey :execrows
UPDATE idempotency_keys SET state = 'completed', status_code = sqlc.arg(status_code),
    response_body = sqlc.arg(response_body), expires_at = sqlc.arg(expires_at)
WHERE reservation_id = sqlc.arg(reservation_id) AND state = 'in_progress';

-- name: ReleaseIdempotencyKey :execrows
DELETE FROM idempotency_keys WHERE reservation_id = sqlc.arg(reservation_id)
  AND state = 'in_progress' AND NOT sealed;

-- name: PruneIdempotencyKeys :exec
DELETE FROM idempotency_keys WHERE expires_at <= sqlc.arg(expires_at);
