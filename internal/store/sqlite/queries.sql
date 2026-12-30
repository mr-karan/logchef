-- Sources

-- name: CreateSource :one
-- Create a new source entry
INSERT INTO sources (
    name, _meta_is_auto_created, source_type, _meta_ts_field, _meta_severity_field, connection_config, identity_key, description, ttl_days, created_at, updated_at, managed, secret_ref, header_secret_refs
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'), strftime('%Y-%m-%dT%H:%M:%SZ', 'now'), ?, ?, ?)
RETURNING id;

-- name: GetSource :one
-- Get a single source by ID
SELECT * FROM sources WHERE id = ?;

-- name: GetSourceByIdentityKey :one
-- Get a single source by provider-computed identity key
SELECT * FROM sources WHERE identity_key = ?;

-- name: ListSources :many
-- Get all sources ordered by creation date
SELECT * FROM sources ORDER BY created_at DESC;

-- name: UpdateSource :exec
-- Update an existing source
UPDATE sources
SET name = ?,
    _meta_is_auto_created = ?,
    source_type = ?,
    _meta_ts_field = ?,
    _meta_severity_field = ?,
    connection_config = ?,
    identity_key = ?,
    description = ?,
    ttl_days = ?,
    managed = ?,
    secret_ref = ?,
    header_secret_refs = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ?;

-- name: DeleteSource :exec
-- Delete a source by ID
DELETE FROM sources WHERE id = ?;

-- Users

-- name: CreateUser :one
-- Create a new user
INSERT INTO users (email, full_name, role, status, last_login_at, account_type)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING id;

-- name: GetUser :one
-- Get a user by ID
SELECT * FROM users WHERE id = ?;

-- name: GetUserByEmail :one
-- Get a user by email
SELECT * FROM users WHERE email = ?;

-- name: SetUserPasswordHash :exec
-- Set (or clear) a user's local-auth bcrypt hash
UPDATE users SET password_hash = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?;

-- name: UpdateUser :exec
-- Update a user
UPDATE users
SET email = ?,
    full_name = ?,
    role = ?,
    status = ?,
    last_login_at = ?,
    last_active_at = ?,
    updated_at = ?
WHERE id = ?;

-- name: UpdateUserLastLogin :exec
-- Record a login without rewriting the rest of the user row
UPDATE users SET last_login_at = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?;

-- name: ListUsers :many
-- List all users
SELECT * FROM users ORDER BY created_at ASC;

-- name: ListServiceAccounts :many
-- List service principals
SELECT * FROM users WHERE account_type = 'service' ORDER BY created_at ASC;

-- name: CountAdminUsers :one
-- Count active admin users
SELECT COUNT(*) FROM users WHERE role = ? AND status = ?;

-- name: DeleteUser :exec
-- Delete a user by ID
DELETE FROM users WHERE id = ?;

-- User Preferences

-- name: GetUserPreferences :one
-- Get user preferences by user ID
SELECT * FROM user_preferences WHERE user_id = ?;

-- name: UpsertUserPreferences :exec
-- Insert or update user preferences
INSERT INTO user_preferences (user_id, preferences_json, created_at, updated_at)
VALUES (?, ?, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'), strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
ON CONFLICT(user_id) DO UPDATE SET
    preferences_json = excluded.preferences_json,
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now');

-- Sessions

-- name: CreateSession :exec
-- Create a new session
INSERT INTO sessions (id, user_id, expires_at, created_at)
VALUES (?, ?, ?, ?);

-- name: GetSession :one
-- Get a session by ID
SELECT * FROM sessions WHERE id = ?;

-- name: DeleteSession :exec
-- Delete a session by ID
DELETE FROM sessions WHERE id = ?;

-- name: DeleteUserSessions :exec
-- Delete all sessions for a user
DELETE FROM sessions WHERE user_id = ?;

-- name: DeleteUserSessionsExcept :exec
-- Delete all sessions for a user except one (the caller's current session)
DELETE FROM sessions WHERE user_id = ? AND id <> ?;

-- name: CountUserSessions :one
-- Count active sessions for a user
SELECT COUNT(*) FROM sessions WHERE user_id = ? AND expires_at > ?;

-- name: DeleteExpiredSessions :exec
-- Delete all sessions whose expiry is at or before the given time
DELETE FROM sessions WHERE expires_at <= ?;

-- Teams

-- name: CreateTeam :one
-- Create a new team
INSERT INTO teams (name, description)
VALUES (?, ?)
RETURNING id;

-- name: GetTeam :one
-- Get a team by ID
SELECT * FROM teams WHERE id = ?;

-- name: UpdateTeam :exec
-- Update a team
UPDATE teams
SET name = ?,
    description = ?,
    updated_at = ?
WHERE id = ?;

-- name: DeleteTeam :exec
-- Delete a team by ID
DELETE FROM teams WHERE id = ?;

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
VALUES (?, ?, ?)
ON CONFLICT (team_id, user_id) DO NOTHING;

-- name: AddTeamMember :exec
-- Add a member to a team; adding an existing member is a no-op and keeps their role.
INSERT INTO team_members (team_id, user_id, role)
VALUES (?, ?, ?)
ON CONFLICT (team_id, user_id) DO NOTHING;

-- name: GetTeamMember :one
-- Get a team member
SELECT * FROM team_members WHERE team_id = ? AND user_id = ?;

-- name: UpdateTeamMemberRole :exec
-- Update a team member's role
UPDATE team_members
SET role = ?
WHERE team_id = ? AND user_id = ?;

-- name: RemoveTeamMember :exec
-- Remove a member from a team
DELETE FROM team_members
WHERE team_id = ? AND user_id = ?;

-- name: ListTeamMembersWithDetails :many
-- List all members of a team with user details
SELECT tm.team_id, tm.user_id, tm.role, tm.created_at, u.email, u.full_name, u.account_type
FROM team_members tm
JOIN users u ON tm.user_id = u.id
WHERE tm.team_id = ?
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
WHERE tm.user_id = ?
ORDER BY t.name;

-- Team Sources

-- name: AddTeamSource :exec
-- Add a data source to a team; linking an already linked source is a no-op.
INSERT INTO team_sources (team_id, source_id)
VALUES (?, ?)
ON CONFLICT (team_id, source_id) DO NOTHING;

-- name: RemoveTeamSource :exec
-- Remove a data source from a team
DELETE FROM team_sources WHERE team_id = ? AND source_id = ?;

-- name: ListTeamSources :many
-- List all data sources in a team
SELECT s.*
FROM sources s
JOIN team_sources ts ON s.id = ts.source_id
WHERE ts.team_id = ?
ORDER BY s.created_at DESC;

-- name: ListSourceTeams :many
-- List all teams a data source is a member of
SELECT t.*
FROM teams t
JOIN team_sources ts ON t.id = ts.team_id
WHERE ts.source_id = ?
ORDER BY t.name;

-- Saved Queries (cross-team, source-scoped)

-- name: CreateSavedQuery :one
-- Insert a new saved query and return its id
INSERT INTO saved_queries (source_id, created_from_team_id, name, description, query_language, editor_mode, query_content, created_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING id;

-- name: GetSavedQuery :one
-- Look up one saved query by id
SELECT * FROM saved_queries WHERE id = ?;

-- name: UpdateSavedQuery :exec
-- Update a saved query's mutable fields
UPDATE saved_queries
SET name = ?,
    description = ?,
    query_language = ?,
    editor_mode = ?,
    query_content = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ?;

-- name: DeleteSavedQuery :exec
-- Delete a saved query
DELETE FROM saved_queries WHERE id = ?;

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
    WHERE tm.user_id = ?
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
WHERE sq.source_id = ?
  AND EXISTS (
    SELECT 1 FROM team_sources ts
    JOIN team_members tm ON tm.team_id = ts.team_id
    WHERE ts.source_id = sq.source_id AND tm.user_id = ?
  )
ORDER BY sq.updated_at DESC;

-- name: ListAllSavedQueries :many
-- List every saved query with no source-access gate: the global-admin browse
-- surface only. The handler MUST authorize the caller as a global admin before
-- calling this. Rows the caller cannot run are marked non-runnable in Go.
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
) VALUES (?, ?, ?, ?, ?, ?);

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
WHERE qs.token = ?;

-- name: TouchQueryShare :exec
-- Update a query share's last access time
UPDATE query_shares
SET last_accessed_at = ?
WHERE token = ?;

-- name: DeleteQueryShare :one
-- Delete a query share and return its token
DELETE FROM query_shares
WHERE token = ?
RETURNING token;

-- name: PruneExpiredQueryShares :exec
-- Delete expired query shares
DELETE FROM query_shares
WHERE expires_at < ?;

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
) VALUES (
    sqlc.arg(id),
    sqlc.arg(owner_instance_id),
    sqlc.arg(owner_process_id),
    sqlc.arg(source_id),
    sqlc.arg(created_by),
    sqlc.arg(status),
    sqlc.arg(format),
    sqlc.arg(request_json),
    CAST(sqlc.arg(expires_at) AS TEXT),
    CAST(sqlc.arg(created_at) AS TEXT),
    CAST(sqlc.arg(updated_at) AS TEXT)
);

-- name: GetExportJob :one
-- Retrieve an export job by ID
SELECT id, source_id, created_by, status, format, request_json, file_name, file_path, error_message, rows_exported, bytes_written, expires_at, completed_at, created_at, updated_at, owner_instance_id, owner_process_id
FROM export_jobs
WHERE id = ?;

-- name: UpdateExportJobRunning :one
-- Mark an export job as running and return its ID
UPDATE export_jobs
SET
    status = ?,
    error_message = NULL,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = ?
  AND status IN ('pending', 'running')
RETURNING id;

-- name: CompleteExportJob :one
-- Mark an export job as complete and return its ID
UPDATE export_jobs
SET
    status = sqlc.arg(status),
    file_name = sqlc.arg(file_name),
    file_path = sqlc.arg(file_path),
    error_message = NULL,
    rows_exported = sqlc.arg(rows_exported),
    bytes_written = sqlc.arg(bytes_written),
    completed_at = CAST(sqlc.arg(completed_at) AS TEXT),
    updated_at = CAST(sqlc.arg(updated_at) AS TEXT)
WHERE id = sqlc.arg(id)
  AND status IN ('pending', 'running')
RETURNING id;

-- name: FailExportJob :one
-- Mark an export job as failed and return its ID
UPDATE export_jobs
SET
    status = sqlc.arg(status),
    file_name = NULL,
    file_path = NULL,
    error_message = sqlc.arg(error_message),
    completed_at = NULL,
    updated_at = CAST(sqlc.arg(updated_at) AS TEXT)
WHERE id = sqlc.arg(id)
RETURNING id;

-- name: ListExpiredExportJobPaths :many
-- List artifact paths for expired export jobs
SELECT file_path
FROM export_jobs
WHERE expires_at < CAST(sqlc.arg(before) AS TEXT)
  AND file_path IS NOT NULL;

-- name: DeleteExpiredExportJobs :exec
-- Delete expired export jobs
DELETE FROM export_jobs
WHERE expires_at < CAST(sqlc.arg(before) AS TEXT);

-- Additional queries for user-source and team-source access

-- name: TeamHasSource :one
-- Check if a team has access to a source
SELECT EXISTS(
    SELECT 1 FROM team_sources
    WHERE team_id = ? AND source_id = ?
);

-- name: UserHasSourceAccess :one
-- Check if a user has access to a source through any team
SELECT EXISTS(
    SELECT 1 FROM team_members tm
    JOIN team_sources ts ON tm.team_id = ts.team_id
    WHERE tm.user_id = ? AND ts.source_id = ?
);

-- name: GetUserTeamForSource :one
-- Get a team ID that the user belongs to and that has access to the source
SELECT tm.team_id FROM team_members tm
JOIN team_sources ts ON tm.team_id = ts.team_id
WHERE tm.user_id = ? AND ts.source_id = ?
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
    tm.user_id = ?  -- The current user ID
ORDER BY
    t.created_at DESC;

-- name: GetTeamByName :one
-- Get a team by its name
SELECT * FROM teams WHERE name = ?;

-- name: ListSourcesForUser :many
-- List all sources a user has access to
SELECT DISTINCT s.* FROM sources s
JOIN team_sources ts ON s.id = ts.source_id
JOIN team_members tm ON ts.team_id = tm.team_id
WHERE tm.user_id = ?
ORDER BY s.created_at DESC;

-- API Tokens

-- name: CreateAPIToken :one
-- Create a new API token
INSERT INTO api_tokens (user_id, name, token_hash, prefix, expires_at, scopes)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING id;

-- name: GetAPIToken :one
-- Get an API token by ID
SELECT * FROM api_tokens WHERE id = ?;

-- name: GetAPITokenByHash :one
-- Get an API token by its hash (for authentication)
SELECT * FROM api_tokens WHERE token_hash = ?;

-- name: ListAPITokensForUser :many
-- List all API tokens for a user
SELECT * FROM api_tokens WHERE user_id = ? ORDER BY created_at DESC;

-- name: UpdateAPITokenLastUsed :exec
-- Update the last used timestamp for an API token
UPDATE api_tokens
SET last_used_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now'),
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = ?
  AND (last_used_at IS NULL OR julianday(last_used_at) < julianday('now', '-60 seconds'));

-- name: DeleteAPIToken :execrows
-- Delete an API token by ID and user ID (ensure user owns the token)
DELETE FROM api_tokens WHERE id = ? AND user_id = ?;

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
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetAlert :one
SELECT * FROM alerts WHERE id = ?;

-- name: ListAlertsBySource :many
-- List alerts for one source
SELECT * FROM alerts
WHERE source_id = ?
ORDER BY updated_at DESC, created_at DESC;

-- name: ListAlertsForUser :many
-- List every alert the user can see (any source attached to any of their teams)
SELECT a.* FROM alerts a
WHERE a.source_id IN (
    SELECT DISTINCT ts.source_id
    FROM team_sources ts
    JOIN team_members tm ON tm.team_id = ts.team_id
    WHERE tm.user_id = ?
)
ORDER BY a.updated_at DESC, a.created_at DESC;

-- name: UpdateAlert :one
UPDATE alerts
SET name = ?,
    description = ?,
    query_language = ?,
    editor_mode = ?,
    query = ?,
    condition_json = ?,
    lookback_seconds = ?,
    threshold_operator = ?,
    threshold_value = ?,
    frequency_seconds = ?,
    severity = ?,
    labels_json = ?,
    annotations_json = ?,
    generator_url = ?,
    group_by_json = ?,
    no_data_policy = ?,
    notify_on_resolve = ?,
    is_active = ?,
    eval_seq = eval_seq + 1,
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ?
RETURNING id;

-- name: DeleteAlert :one
DELETE FROM alerts WHERE id = ?
RETURNING id;

-- name: MarkAlertEvaluated :exec
-- Records an evaluation and the rule's summary state. last_triggered_at moves
-- when the rule starts firing.
UPDATE alerts
SET last_triggered_at = CASE WHEN sqlc.arg(last_state) = 'firing' AND last_state <> 'firing' THEN strftime('%Y-%m-%dT%H:%M:%SZ', 'now') ELSE last_triggered_at END,
    last_state = sqlc.arg(last_state),
    last_evaluated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now'),
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = sqlc.arg(id);

-- name: TouchAlertEvaluated :exec
UPDATE alerts
SET last_evaluated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now'),
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ?;

-- name: AdvanceAlertEvalSeq :one
UPDATE alerts
SET eval_seq = eval_seq + 1
WHERE id = sqlc.arg(id) AND eval_seq = sqlc.arg(eval_seq)
RETURNING id;

-- Alert instance queries

-- name: ListAlertInstances :many
SELECT * FROM alert_instances
WHERE alert_id = ?
ORDER BY group_key;

-- name: UpsertAlertInstance :exec
INSERT INTO alert_instances (alert_id, group_key, group_json, state, value, state_since, last_seen_at, history_id, notified)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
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
SET notified = 1
WHERE alert_id = ? AND group_key = ? AND history_id = ?
RETURNING alert_id;

-- name: DeleteAlertInstances :exec
DELETE FROM alert_instances WHERE alert_id = ?;

-- name: DeleteAlertInstance :exec
DELETE FROM alert_instances WHERE alert_id = sqlc.arg(alert_id) AND group_key = sqlc.arg(group_key);

-- name: CountAlertInstancesByState :many
-- Instance counts of the given alerts, one row per (alert, state).
SELECT alert_id, state, COUNT(*) AS instances
FROM alert_instances
WHERE alert_id IN (sqlc.slice(alert_ids))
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
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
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
VALUES (?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetTriggeredAlertHistoryAlertID :one
SELECT alert_id FROM alert_history
WHERE id = ? AND status IN ('triggered', 'no_data');

-- name: ResolveAlertHistoryForAlert :exec
UPDATE alert_history
SET status = 'resolved',
    resolved_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now'),
    message = sqlc.arg(message)
WHERE alert_id = sqlc.arg(alert_id) AND status IN ('triggered', 'no_data');

-- name: UpdateAlertHistoryPayload :one
UPDATE alert_history
SET payload_json = ?
WHERE id = ? AND status IN ('triggered', 'no_data')
RETURNING id;

-- name: SetOpenAlertHistoryStatus :one
-- An open episode that moves between firing and no_data.
UPDATE alert_history
SET status = ?, message = ?
WHERE id = ? AND status IN ('triggered', 'no_data')
RETURNING id;

-- name: GetLatestUnresolvedAlertHistory :one
SELECT * FROM alert_history
WHERE alert_id = ? AND status IN ('triggered', 'no_data')
ORDER BY triggered_at DESC, id DESC
LIMIT 1;

-- name: ListOpenAlertHistory :many
-- Every open episode of the alert, newest first.
SELECT * FROM alert_history
WHERE alert_id = sqlc.arg(alert_id) AND status IN ('triggered', 'no_data')
ORDER BY triggered_at DESC, id DESC;

-- name: ListOpenAlertGroupHistoryIDs :many
SELECT id FROM alert_history
WHERE alert_id = sqlc.arg(alert_id) AND group_key = sqlc.arg(group_key) AND status IN ('triggered', 'no_data');

-- name: ResolveAlertGroupHistory :exec
UPDATE alert_history
SET status = 'resolved',
    resolved_at = sqlc.arg(resolved_at),
    message = sqlc.arg(message)
WHERE alert_id = sqlc.arg(alert_id) AND group_key = sqlc.arg(group_key) AND status IN ('triggered', 'no_data');

-- name: GetAlertHistoryEntry :one
SELECT * FROM alert_history
WHERE id = ? AND alert_id = ?;

-- name: ListAlertHistory :many
-- Newest first. An empty since or status disables its filter.
SELECT * FROM alert_history
WHERE alert_id = sqlc.arg(alert_id)
  AND (CAST(sqlc.arg(since) AS TEXT) = '' OR datetime(triggered_at) >= CAST(sqlc.arg(since) AS TEXT))
  AND (CAST(sqlc.arg(status) AS TEXT) = '' OR status = CAST(sqlc.arg(status) AS TEXT))
ORDER BY triggered_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: PruneAlertHistory :exec
-- Keeps every open episode and the newest N closed rows.
DELETE FROM alert_history AS target
WHERE target.alert_id = ?
  AND target.status NOT IN ('triggered', 'no_data')
  AND target.id NOT IN (
    SELECT keep.id
    FROM alert_history AS keep
    WHERE keep.alert_id = ? AND keep.status NOT IN ('triggered', 'no_data')
    ORDER BY keep.triggered_at DESC, keep.id DESC
    LIMIT ?
 );

-- System Settings Queries

-- name: GetSystemSetting :one
SELECT * FROM system_settings
WHERE key = ?;

-- name: ListSystemSettings :many
SELECT * FROM system_settings
ORDER BY category, key;

-- name: ListSystemSettingsByCategory :many
SELECT * FROM system_settings
WHERE category = ?
ORDER BY key;

-- name: UpsertSystemSetting :exec
INSERT INTO system_settings (key, value, value_type, category, description, is_sensitive, updated_at)
VALUES (?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
ON CONFLICT(key) DO UPDATE SET
    value = excluded.value,
    value_type = excluded.value_type,
    description = excluded.description,
    is_sensitive = system_settings.is_sensitive OR excluded.is_sensitive,
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now');

-- name: DeleteSystemSetting :exec
DELETE FROM system_settings
WHERE key = ?;

-- name: ListUsersForProvisioning :many
SELECT * FROM users WHERE email IN (sqlc.slice(emails)) ORDER BY id;

-- name: ListManagedSources :many
-- Get all sources managed by provisioning config
SELECT * FROM sources WHERE managed = 1 ORDER BY id;

-- name: ListManagedTeams :many
-- Get all teams managed by provisioning config
SELECT * FROM teams WHERE managed = 1 ORDER BY id;

-- name: SetSourceManaged :exec
-- Mark a source as managed/unmanaged and set secret_ref
UPDATE sources SET managed = ?, secret_ref = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?;

-- name: SetTeamManaged :exec
-- Mark a team as managed/unmanaged
UPDATE teams SET managed = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?;

-- name: SetUserManaged :exec
-- Mark a user as managed/unmanaged
UPDATE users SET managed = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?;

-- name: IsSourceManaged :one
-- Check if a source is managed
SELECT managed FROM sources WHERE id = ?;

-- name: IsTeamManaged :one
-- Check if a team is managed
SELECT managed FROM teams WHERE id = ?;

-- name: GetSourceByNameForProvisioning :one
-- Get source by name for provisioning lookup
SELECT * FROM sources WHERE name = ?;


-- Collections (cross-team curation lists for saved queries)

-- name: CreateCollection :one
-- Insert a new collection (personal or shared)
INSERT INTO collections (name, description, is_personal, created_by)
VALUES (?, ?, ?, ?)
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
WHERE c.id = ?;

-- name: GetPersonalCollection :one
-- Find the caller's personal collection if it exists
SELECT * FROM collections WHERE created_by = ? AND is_personal = 1;

-- name: UpdateCollection :exec
-- Update name/description (owner only - enforced in app code)
UPDATE collections
SET name = ?,
    description = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ?;

-- name: DeleteCollection :exec
-- Delete a collection. Personal collections cannot be deleted (enforced in app code).
DELETE FROM collections WHERE id = ?;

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
VALUES (?, ?, ?, ?)
ON CONFLICT(collection_id, user_id) DO NOTHING;

-- name: GetCollectionMember :one
-- Look up a single membership row
SELECT collection_id, user_id, role, added_by, created_at
FROM collection_members
WHERE collection_id = ? AND user_id = ?;

-- name: ListCollectionMembers :many
-- List members of a collection with user details
SELECT cm.collection_id, cm.user_id, cm.role, cm.added_by, cm.created_at,
       u.email, u.full_name
FROM collection_members cm
JOIN users u ON u.id = cm.user_id
WHERE cm.collection_id = ?
ORDER BY cm.role DESC, u.email ASC;

-- name: ListCollectionEditors :many
SELECT cm.collection_id, cm.user_id, cm.role, cm.added_by, cm.created_at,
       u.email, u.full_name
FROM collection_members cm
JOIN users u ON u.id = cm.user_id
WHERE cm.collection_id IN (sqlc.slice(collection_ids)) AND cm.role IN ('owner', 'editor')
ORDER BY cm.role DESC, u.email ASC;

-- name: UpdateCollectionMemberRole :exec
UPDATE collection_members SET role = ? WHERE collection_id = ? AND user_id = ?;

-- name: RemoveCollectionMember :exec
-- Remove a member from a collection
DELETE FROM collection_members WHERE collection_id = ? AND user_id = ?;

-- name: LockCollection :one
-- Check that a collection exists. The write transaction that WithTx begins
-- with BEGIN IMMEDIATE already excludes every other writer.
SELECT id FROM collections WHERE id = ?;

-- name: AddCollectionItem :execrows
-- Link a saved query to a collection. An existing link of any kind is left as
-- it is; the row count tells the caller whether the insert happened.
INSERT INTO collection_items (collection_id, saved_query_id, sort_order, kind, added_by)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(collection_id, saved_query_id) DO NOTHING;

-- name: GetCollectionItemLink :one
-- Read one link row
SELECT collection_id, saved_query_id, kind, added_by, sort_order, created_at
FROM collection_items
WHERE collection_id = ? AND saved_query_id = ?;

-- name: SetCollectionItemKind :execrows
-- Convert a link to the given kind. One changed row means the link had the
-- other kind.
UPDATE collection_items
SET kind = sqlc.arg(kind)
WHERE collection_id = sqlc.arg(collection_id)
  AND saved_query_id = sqlc.arg(saved_query_id)
  AND kind <> sqlc.arg(kind);

-- name: RemoveCollectionItem :execrows
-- Remove a link of either kind
DELETE FROM collection_items WHERE collection_id = ? AND saved_query_id = ?;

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
WHERE ci.collection_id = ?
ORDER BY ci.sort_order ASC, ci.created_at ASC;

-- name: AddCollectionTeam :exec
-- Share a collection with a team; idempotent on (collection_id, team_id).
INSERT INTO collection_teams (collection_id, team_id, added_by)
VALUES (?, ?, ?)
ON CONFLICT(collection_id, team_id) DO NOTHING;

-- name: RemoveCollectionTeam :exec
-- Remove a team share. Direct memberships and other team shares are untouched.
DELETE FROM collection_teams WHERE collection_id = ? AND team_id = ?;

-- name: ListCollectionTeams :many
-- List teams a collection is shared with, with team names
SELECT ct.collection_id, ct.team_id, ct.added_by, ct.created_at, t.name AS team_name
FROM collection_teams ct
JOIN teams t ON t.id = ct.team_id
WHERE ct.collection_id = ?
ORDER BY t.name ASC;

-- name: CountCollectionTeamAccess :one
-- Count the teams shared with a collection that the user currently belongs to.
-- A non-zero count grants the user the collection Member role.
SELECT COUNT(*)
FROM collection_teams ct
JOIN team_members tm ON tm.team_id = ct.team_id
WHERE ct.collection_id = ? AND tm.user_id = ?;

-- name: CountSharedCollectionEditAccess :one
-- Count shared (non-personal) collections that manage the given saved query
-- and in which the user is an owner or editor. A non-zero count means the
-- user has delegated edit rights on that query. A pin grants nothing.
SELECT COUNT(*)
FROM collection_items ci
JOIN collections c ON c.id = ci.collection_id
JOIN collection_members cm ON cm.collection_id = ci.collection_id
WHERE ci.saved_query_id = ?
  AND ci.kind = 'managed'
  AND cm.user_id = ?
  AND c.is_personal = 0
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
WHERE ci.kind = 'pin' AND c.is_personal = 0
ORDER BY ci.created_at ASC, ci.collection_id ASC, ci.saved_query_id ASC;

-- Dashboards -----------------------------------------------------------------

-- name: CreateDashboard :one
-- Insert a new dashboard with the derived list columns of its blob.
INSERT INTO dashboards (name, description, panels_json, created_by, panel_count, tab_count, panel_types, panel_team_ids, panels_corrupt, summary_revision, summary_version)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
RETURNING id;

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
WHERE d.id = ?;

-- name: ListDashboardSummaries :many
-- List every dashboard's summary, newest-updated first, from the derived
-- columns and never from panels_json. A name or description from before the
-- bound is cut to it. report_count is the number of reports a delete removes.
SELECT
    d.id,
    CAST(substr(d.name, 1, 200) AS TEXT) AS name,
    CAST(COALESCE(substr(d.description, 1, 2000), '') AS TEXT) AS description,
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
WHERE id > ? AND (summary_revision != revision OR summary_version < ?)
ORDER BY id ASC
LIMIT ?;

-- name: RepairDashboardSummary :execrows
-- Write derived columns for one revision, only while the row still holds that
-- revision and is still stale. Changes neither revision nor updated_at.
UPDATE dashboards
SET panel_count = ?,
    tab_count = ?,
    panel_types = ?,
    panel_team_ids = ?,
    panels_corrupt = ?,
    summary_revision = ?,
    summary_version = ?
WHERE id = ? AND revision = ? AND (summary_revision != revision OR summary_version < ?);

-- name: UpdateDashboard :one
-- Compare-and-swap on the client revision; no row means missing or stale. The
-- derived columns move with the blob in this one statement.
UPDATE dashboards
SET name = ?,
    description = ?,
    panels_json = ?,
    panel_count = ?,
    tab_count = ?,
    panel_types = ?,
    panel_team_ids = ?,
    panels_corrupt = ?,
    summary_revision = revision + 1,
    summary_version = ?,
    revision = revision + 1,
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? AND revision = ?
RETURNING revision;

-- name: DeleteDashboard :one
-- Delete a dashboard; RETURNING lets callers detect not-found.
DELETE FROM dashboards WHERE id = ?
RETURNING id;

-- Query history ---------------------------------------------------------------

-- name: InsertQueryHistory :one
-- Record one executed query and return its id.
INSERT INTO query_history (user_id, team_id, source_id, query_text, query_language, duration_ms, row_count)
VALUES (?, ?, ?, ?, ?, ?, ?)
RETURNING id;

-- name: PruneQueryHistoryForUser :exec
-- Delete a user's history rows beyond the newest `offset` (the per-user cap),
-- keeping history bounded on every insert.
DELETE FROM query_history
WHERE id IN (
    SELECT qh.id FROM query_history qh
    WHERE qh.user_id = ?
    ORDER BY qh.created_at DESC, qh.id DESC
    LIMIT -1 OFFSET ?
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
WHERE user_id = ?
ORDER BY created_at DESC, id DESC
LIMIT ?;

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
) VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (bucket_date, user_id, team_id, source_id, query_language)
DO UPDATE SET
    query_count = query_count + 1,
    total_duration_ms = total_duration_ms + excluded.total_duration_ms,
    rows_read = rows_read + excluded.rows_read,
    bytes_read = bytes_read + excluded.bytes_read,
    rows_returned = rows_returned + excluded.rows_returned,
    latency_le_100ms = latency_le_100ms + excluded.latency_le_100ms,
    latency_le_250ms = latency_le_250ms + excluded.latency_le_250ms,
    latency_le_500ms = latency_le_500ms + excluded.latency_le_500ms,
    latency_le_1s = latency_le_1s + excluded.latency_le_1s,
    latency_le_2500ms = latency_le_2500ms + excluded.latency_le_2500ms,
    latency_le_5s = latency_le_5s + excluded.latency_le_5s,
    latency_le_10s = latency_le_10s + excluded.latency_le_10s,
    latency_le_30s = latency_le_30s + excluded.latency_le_30s,
    latency_le_60s = latency_le_60s + excluded.latency_le_60s,
    latency_gt_60s = latency_gt_60s + excluded.latency_gt_60s;

-- The Query Activity reads below take one window from prior_since to until,
-- both inclusive, and count a row as current when bucket_date >= since. An
-- empty account_type and a zero source_id or user_id select everything. A
-- user row that is gone has no account type, so its queries count only when
-- account_type is empty.

-- name: QueryStatsSummary :one
SELECT
    CAST(COALESCE(SUM(CASE WHEN qsd.bucket_date >= sqlc.arg(since) THEN qsd.query_count ELSE 0 END), 0) AS INTEGER) AS query_count,
    CAST(COALESCE(SUM(CASE WHEN qsd.bucket_date >= sqlc.arg(since) THEN qsd.total_duration_ms ELSE 0 END), 0) AS INTEGER) AS total_duration_ms,
    CAST(COUNT(DISTINCT CASE WHEN qsd.bucket_date >= sqlc.arg(since) THEN qsd.user_id END) AS INTEGER) AS active_users,
    CAST(COUNT(DISTINCT CASE WHEN qsd.bucket_date >= sqlc.arg(since) THEN qsd.source_id END) AS INTEGER) AS active_sources,
    CAST(COALESCE(SUM(CASE WHEN qsd.bucket_date < sqlc.arg(since) THEN qsd.query_count ELSE 0 END), 0) AS INTEGER) AS prior_query_count,
    CAST(COALESCE(SUM(CASE WHEN qsd.bucket_date < sqlc.arg(since) THEN qsd.total_duration_ms ELSE 0 END), 0) AS INTEGER) AS prior_total_duration_ms,
    CAST(COUNT(DISTINCT CASE WHEN qsd.bucket_date < sqlc.arg(since) THEN qsd.user_id END) AS INTEGER) AS prior_active_users,
    CAST(COUNT(DISTINCT CASE WHEN qsd.bucket_date < sqlc.arg(since) THEN qsd.source_id END) AS INTEGER) AS prior_active_sources
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(prior_since) AND qsd.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(account_type) AS TEXT) = '' OR u.account_type = sqlc.arg(account_type))
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qsd.user_id = sqlc.arg(user_id));

-- name: QueryCountsByAccountType :many
-- Current-window query counts per account type, honoring the source and user
-- filters. account_type is '' for queries of deleted users.
SELECT
    CAST(COALESCE(u.account_type, '') AS TEXT) AS account_type,
    CAST(SUM(qsd.query_count) AS INTEGER) AS query_count
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(since) AND qsd.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY COALESCE(u.account_type, '');

-- name: QueryStatsByDay :many
-- Per-day query count and distinct users over both windows, ascending.
SELECT
    qsd.bucket_date AS bucket_date,
    CAST(SUM(qsd.query_count) AS INTEGER) AS query_count,
    CAST(COUNT(DISTINCT qsd.user_id) AS INTEGER) AS active_users
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(prior_since) AND qsd.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(account_type) AS TEXT) = '' OR u.account_type = sqlc.arg(account_type))
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY qsd.bucket_date
ORDER BY qsd.bucket_date ASC;

-- name: QueryStatsByUser :many
-- Users with a current-window query, by current query count desc.
SELECT
    qsd.user_id AS user_id,
    CAST(COALESCE(u.email, '') AS TEXT) AS email,
    CAST(COALESCE(u.full_name, '') AS TEXT) AS full_name,
    CAST(COALESCE(u.account_type, '') AS TEXT) AS account_type,
    CAST(COUNT(DISTINCT CASE WHEN qsd.bucket_date >= sqlc.arg(since) THEN qsd.bucket_date END) AS INTEGER) AS active_days,
    CAST(SUM(CASE WHEN qsd.bucket_date >= sqlc.arg(since) THEN qsd.query_count ELSE 0 END) AS INTEGER) AS query_count,
    CAST(SUM(CASE WHEN qsd.bucket_date >= sqlc.arg(since) THEN qsd.total_duration_ms ELSE 0 END) AS INTEGER) AS total_duration_ms,
    CAST(SUM(CASE WHEN qsd.bucket_date < sqlc.arg(since) THEN qsd.query_count ELSE 0 END) AS INTEGER) AS prior_query_count,
    CAST(SUM(CASE WHEN qsd.bucket_date < sqlc.arg(since) THEN qsd.total_duration_ms ELSE 0 END) AS INTEGER) AS prior_total_duration_ms
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(prior_since) AND qsd.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(account_type) AS TEXT) = '' OR u.account_type = sqlc.arg(account_type))
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY qsd.user_id, u.email, u.full_name, u.account_type
HAVING SUM(CASE WHEN qsd.bucket_date >= sqlc.arg(since) THEN qsd.query_count ELSE 0 END) > 0
ORDER BY query_count DESC, qsd.user_id ASC
LIMIT sqlc.arg(limit);

-- name: QueryStatsBySource :many
-- Sources with a current-window query of the selected account type, by
-- current total duration desc. service_query_count ignores the account type.
-- team_id is the lowest team that links the source now, 0 when none does:
-- the rollup's team_id records where a query ran, not who has the source.
SELECT
    r.source_id AS source_id,
    CAST(COALESCE(s.name, '') AS TEXT) AS source_name,
    CAST(COALESCE(s.source_type, '') AS TEXT) AS source_type,
    CAST(COALESCE(ts.team_id, 0) AS INTEGER) AS team_id,
    CAST(SUM(CASE WHEN r.is_current AND r.is_service THEN r.query_count ELSE 0 END) AS INTEGER) AS service_query_count,
    CAST(SUM(CASE WHEN r.is_current AND r.is_selected THEN r.query_count ELSE 0 END) AS INTEGER) AS query_count,
    CAST(SUM(CASE WHEN r.is_current AND r.is_selected THEN r.total_duration_ms ELSE 0 END) AS INTEGER) AS total_duration_ms,
    CAST(SUM(CASE WHEN NOT r.is_current AND r.is_selected THEN r.query_count ELSE 0 END) AS INTEGER) AS prior_query_count,
    CAST(SUM(CASE WHEN NOT r.is_current AND r.is_selected THEN r.total_duration_ms ELSE 0 END) AS INTEGER) AS prior_total_duration_ms
FROM (
    SELECT
        qsd.source_id,
        qsd.query_count,
        qsd.total_duration_ms,
        qsd.bucket_date >= sqlc.arg(since) AS is_current,
        COALESCE(u.account_type = 'service', 0) AS is_service,
        (CAST(sqlc.arg(account_type) AS TEXT) = '' OR COALESCE(u.account_type = sqlc.arg(account_type), 0)) AS is_selected
    FROM query_stats_daily qsd
    LEFT JOIN users u ON u.id = qsd.user_id
    WHERE qsd.bucket_date >= sqlc.arg(prior_since) AND qsd.bucket_date <= sqlc.arg(until)
      AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qsd.source_id = sqlc.arg(source_id))
      AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qsd.user_id = sqlc.arg(user_id))
) r
LEFT JOIN sources s ON s.id = r.source_id
LEFT JOIN (SELECT source_id, MIN(team_id) AS team_id FROM team_sources GROUP BY source_id) ts ON ts.source_id = r.source_id
GROUP BY r.source_id, s.name, s.source_type, ts.team_id
HAVING SUM(CASE WHEN r.is_current AND r.is_selected THEN r.query_count ELSE 0 END) > 0
ORDER BY total_duration_ms DESC, query_count DESC, r.source_id ASC
LIMIT sqlc.arg(limit);

-- name: QueryStatsByLanguage :many
-- Current-window query count per language, most used first.
SELECT
    qsd.query_language AS query_language,
    CAST(SUM(qsd.query_count) AS INTEGER) AS query_count
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(since) AND qsd.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(account_type) AS TEXT) = '' OR u.account_type = sqlc.arg(account_type))
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY qsd.query_language
ORDER BY query_count DESC, qsd.query_language ASC;

-- The cost reads below are as the Query Activity reads above. Days written
-- before cost collection began have zero cost and add nothing.

-- name: QueryCostSummary :many
-- Cost totals of the current window (is_current) and the prior one. A window
-- without rows has no row.
SELECT
    CAST(qsd.bucket_date >= sqlc.arg(since) AS INTEGER) AS is_current,
    CAST(SUM(qsd.rows_read) AS INTEGER) AS rows_read,
    CAST(SUM(qsd.bytes_read) AS INTEGER) AS bytes_read,
    CAST(SUM(qsd.latency_le_100ms) AS INTEGER) AS latency_le_100ms,
    CAST(SUM(qsd.latency_le_250ms) AS INTEGER) AS latency_le_250ms,
    CAST(SUM(qsd.latency_le_500ms) AS INTEGER) AS latency_le_500ms,
    CAST(SUM(qsd.latency_le_1s) AS INTEGER) AS latency_le_1s,
    CAST(SUM(qsd.latency_le_2500ms) AS INTEGER) AS latency_le_2500ms,
    CAST(SUM(qsd.latency_le_5s) AS INTEGER) AS latency_le_5s,
    CAST(SUM(qsd.latency_le_10s) AS INTEGER) AS latency_le_10s,
    CAST(SUM(qsd.latency_le_30s) AS INTEGER) AS latency_le_30s,
    CAST(SUM(qsd.latency_le_60s) AS INTEGER) AS latency_le_60s,
    CAST(SUM(qsd.latency_gt_60s) AS INTEGER) AS latency_gt_60s
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(prior_since) AND qsd.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(account_type) AS TEXT) = '' OR u.account_type = sqlc.arg(account_type))
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY is_current;

-- name: QueryCostBySourceDay :many
-- Cost per source per current-window day, by source and day.
SELECT
    qsd.source_id AS source_id,
    qsd.bucket_date AS bucket_date,
    CAST(SUM(qsd.rows_read) AS INTEGER) AS rows_read,
    CAST(SUM(qsd.bytes_read) AS INTEGER) AS bytes_read,
    CAST(SUM(qsd.latency_le_100ms) AS INTEGER) AS latency_le_100ms,
    CAST(SUM(qsd.latency_le_250ms) AS INTEGER) AS latency_le_250ms,
    CAST(SUM(qsd.latency_le_500ms) AS INTEGER) AS latency_le_500ms,
    CAST(SUM(qsd.latency_le_1s) AS INTEGER) AS latency_le_1s,
    CAST(SUM(qsd.latency_le_2500ms) AS INTEGER) AS latency_le_2500ms,
    CAST(SUM(qsd.latency_le_5s) AS INTEGER) AS latency_le_5s,
    CAST(SUM(qsd.latency_le_10s) AS INTEGER) AS latency_le_10s,
    CAST(SUM(qsd.latency_le_30s) AS INTEGER) AS latency_le_30s,
    CAST(SUM(qsd.latency_le_60s) AS INTEGER) AS latency_le_60s,
    CAST(SUM(qsd.latency_gt_60s) AS INTEGER) AS latency_gt_60s
FROM query_stats_daily qsd
LEFT JOIN users u ON u.id = qsd.user_id
WHERE qsd.bucket_date >= sqlc.arg(since) AND qsd.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(account_type) AS TEXT) = '' OR u.account_type = sqlc.arg(account_type))
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qsd.source_id = sqlc.arg(source_id))
  AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qsd.user_id = sqlc.arg(user_id))
GROUP BY qsd.source_id, qsd.bucket_date
ORDER BY qsd.source_id ASC, qsd.bucket_date ASC;

-- name: QueryCostCollectedSince :one
-- The first day with a recorded cost or failure: when collection began. ''
-- before any.
SELECT CAST(COALESCE(MIN(d), '') AS TEXT) AS collected_since FROM (
    SELECT MIN(bucket_date) AS d FROM query_stats_daily WHERE latency_le_100ms + latency_le_250ms + latency_le_500ms + latency_le_1s + latency_le_2500ms + latency_le_5s + latency_le_10s + latency_le_30s + latency_le_60s + latency_gt_60s > 0
    UNION ALL
    SELECT MIN(bucket_date) AS d FROM query_failure_stats_daily
) firsts;

-- Query failure stats daily rollup ---------------------------------------------

-- name: IncrementQueryFailureStats :exec
-- Upsert one failed query run into the non-pruned daily failure rollup.
INSERT INTO query_failure_stats_daily (bucket_date, user_id, team_id, source_id, query_language, reason, query_count)
VALUES (?, ?, ?, ?, ?, ?, 1)
ON CONFLICT (bucket_date, user_id, team_id, source_id, query_language, reason)
DO UPDATE SET query_count = query_count + 1;

-- The failure reads take the filters of the Query Activity reads above.

-- name: QueryFailuresByReason :many
-- Failed runs per reason in both windows, most current failures first.
SELECT
    qfd.reason AS reason,
    CAST(SUM(CASE WHEN qfd.bucket_date >= sqlc.arg(since) THEN qfd.query_count ELSE 0 END) AS INTEGER) AS query_count,
    CAST(SUM(CASE WHEN qfd.bucket_date < sqlc.arg(since) THEN qfd.query_count ELSE 0 END) AS INTEGER) AS prior_query_count
FROM query_failure_stats_daily qfd
LEFT JOIN users u ON u.id = qfd.user_id
WHERE qfd.bucket_date >= sqlc.arg(prior_since) AND qfd.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(account_type) AS TEXT) = '' OR u.account_type = sqlc.arg(account_type))
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qfd.source_id = sqlc.arg(source_id))
  AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qfd.user_id = sqlc.arg(user_id))
GROUP BY qfd.reason
ORDER BY query_count DESC, prior_query_count DESC, qfd.reason ASC;

-- name: QueryFailuresBySource :many
-- Current-window failed runs per source.
SELECT
    qfd.source_id AS source_id,
    CAST(SUM(qfd.query_count) AS INTEGER) AS query_count
FROM query_failure_stats_daily qfd
LEFT JOIN users u ON u.id = qfd.user_id
WHERE qfd.bucket_date >= sqlc.arg(since) AND qfd.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(account_type) AS TEXT) = '' OR u.account_type = sqlc.arg(account_type))
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qfd.source_id = sqlc.arg(source_id))
  AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qfd.user_id = sqlc.arg(user_id))
GROUP BY qfd.source_id
ORDER BY qfd.source_id ASC;

-- name: TopQueryFailures :many
-- The source and user pairs with the most current-window failed runs.
SELECT
    qfd.source_id AS source_id,
    CAST(COALESCE(s.name, '') AS TEXT) AS source_name,
    CAST(COALESCE(s.source_type, '') AS TEXT) AS source_type,
    qfd.user_id AS user_id,
    CAST(COALESCE(u.email, '') AS TEXT) AS email,
    CAST(COALESCE(u.full_name, '') AS TEXT) AS full_name,
    CAST(COALESCE(u.account_type, '') AS TEXT) AS account_type,
    CAST(SUM(qfd.query_count) AS INTEGER) AS query_count
FROM query_failure_stats_daily qfd
LEFT JOIN users u ON u.id = qfd.user_id
LEFT JOIN sources s ON s.id = qfd.source_id
WHERE qfd.bucket_date >= sqlc.arg(since) AND qfd.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(account_type) AS TEXT) = '' OR u.account_type = sqlc.arg(account_type))
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qfd.source_id = sqlc.arg(source_id))
  AND (CAST(sqlc.arg(user_id) AS INTEGER) = 0 OR qfd.user_id = sqlc.arg(user_id))
GROUP BY qfd.source_id, s.name, s.source_type, qfd.user_id, u.email, u.full_name, u.account_type
ORDER BY query_count DESC, qfd.source_id ASC, qfd.user_id ASC
LIMIT sqlc.arg(limit);

-- name: CountActiveUsersByAccountType :many
SELECT account_type, CAST(COUNT(*) AS INTEGER) AS user_count
FROM users
WHERE status = 'active'
GROUP BY account_type;

-- Query shape stats daily rollup (RFC 0010) ------------------------------------

-- name: IncrementQueryShapeStats :exec
-- Add one increment to a shape's daily row: sum the counters and keep
-- the larger max_lookback_s (a NULL lookback never replaces a known one).
INSERT INTO query_shape_stats_daily (
    bucket_date, source_id, query_language, shape_hash, shape,
    query_count, total_duration_ms, total_rows, max_lookback_s,
    total_rows_read, total_bytes_read, scanned_count
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (bucket_date, source_id, query_language, shape_hash)
DO UPDATE SET
    query_count = query_count + excluded.query_count,
    total_duration_ms = total_duration_ms + excluded.total_duration_ms,
    total_rows = total_rows + excluded.total_rows,
    total_rows_read = total_rows_read + excluded.total_rows_read,
    total_bytes_read = total_bytes_read + excluded.total_bytes_read,
    scanned_count = scanned_count + excluded.scanned_count,
    max_lookback_s = COALESCE(MAX(max_lookback_s, excluded.max_lookback_s), max_lookback_s, excluded.max_lookback_s);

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
    CAST(SUM(query_count) AS INTEGER) AS query_count,
    CAST(SUM(total_duration_ms) AS INTEGER) AS total_duration_ms,
    CAST(SUM(total_rows) AS INTEGER) AS total_rows,
    CAST(COUNT(max_lookback_s) AS INTEGER) AS lookback_rows,
    CAST(COALESCE(MAX(max_lookback_s), 0) AS INTEGER) AS max_lookback_s
FROM query_shape_stats_daily
WHERE source_id = sqlc.arg(source_id)
  AND bucket_date >= sqlc.arg(since)
  AND bucket_date <= sqlc.arg(until)
  AND shape_hash NOT IN ('unanalyzed', 'overflow')
GROUP BY query_language, shape_hash, shape
ORDER BY query_count DESC, query_language ASC, shape_hash ASC
LIMIT sqlc.arg(limit);

-- name: QueryShapeCoverage :one
-- Totals over every rollup row of a source from `since` to `until`, both
-- inclusive, not only the rows
-- that ListQueryShapeStats returns. filtered_days counts the days with a
-- query that has a filter: the empty shape, also kept by the 'unanalyzed' and
-- 'overflow' rows, is '[]'. lookback_rows is 0 when no row has a lookback,
-- and then max_lookback_s means nothing.
SELECT
    CAST(COUNT(DISTINCT bucket_date) AS INTEGER) AS days,
    CAST(COUNT(DISTINCT CASE WHEN shape <> '[]' THEN bucket_date END) AS INTEGER) AS filtered_days,
    CAST(COALESCE(SUM(query_count), 0) AS INTEGER) AS query_count,
    CAST(COALESCE(SUM(CASE WHEN shape_hash = 'unanalyzed' THEN query_count ELSE 0 END), 0) AS INTEGER) AS unanalyzed_count,
    CAST(COALESCE(SUM(CASE WHEN shape_hash = 'overflow' THEN query_count ELSE 0 END), 0) AS INTEGER) AS overflow_count,
    CAST(COALESCE(SUM(CASE WHEN max_lookback_s IS NULL THEN query_count ELSE 0 END), 0) AS INTEGER) AS null_lookback_count,
    CAST(COUNT(max_lookback_s) AS INTEGER) AS lookback_rows,
    CAST(COALESCE(MAX(max_lookback_s), 0) AS INTEGER) AS max_lookback_s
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
    CAST(COALESCE(s.name, '') AS TEXT) AS source_name,
    CAST(COALESCE(s.source_type, '') AS TEXT) AS source_type,
    qss.query_language AS query_language,
    qss.shape_hash AS shape_hash,
    qss.shape AS shape,
    CAST(SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.query_count ELSE 0 END) AS INTEGER) AS query_count,
    CAST(SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.total_duration_ms ELSE 0 END) AS INTEGER) AS total_duration_ms,
    CAST(SUM(CASE WHEN qss.bucket_date < sqlc.arg(since) THEN qss.query_count ELSE 0 END) AS INTEGER) AS prior_query_count,
    CAST(SUM(CASE WHEN qss.bucket_date < sqlc.arg(since) THEN qss.total_duration_ms ELSE 0 END) AS INTEGER) AS prior_total_duration_ms,
    CAST(SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.scanned_count ELSE 0 END) AS INTEGER) AS scanned_count,
    CAST(SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.total_rows_read ELSE 0 END) AS INTEGER) AS rows_read,
    CAST(SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.total_bytes_read ELSE 0 END) AS INTEGER) AS bytes_read,
    CAST(COUNT(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.max_lookback_s END) AS INTEGER) AS lookback_rows,
    CAST(COALESCE(MAX(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.max_lookback_s END), 0) AS INTEGER) AS max_lookback_s
FROM query_shape_stats_daily qss
LEFT JOIN sources s ON s.id = qss.source_id
WHERE qss.bucket_date >= sqlc.arg(prior_since) AND qss.bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR qss.source_id = sqlc.arg(source_id))
  AND qss.shape_hash NOT IN ('unanalyzed', 'overflow')
GROUP BY qss.source_id, s.name, s.source_type, qss.query_language, qss.shape_hash, qss.shape
HAVING SUM(CASE WHEN qss.bucket_date >= sqlc.arg(since) THEN qss.query_count ELSE 0 END) > 0
ORDER BY total_duration_ms DESC, query_count DESC, qss.source_id ASC, qss.query_language ASC, qss.shape_hash ASC
LIMIT sqlc.arg(limit);

-- name: CountUnanalyzedQueryShapes :one
-- Queries from since to until, both inclusive, that no single shape stands
-- for: the 'unanalyzed' and 'overflow' rows.
SELECT CAST(COALESCE(SUM(query_count), 0) AS INTEGER) AS query_count
FROM query_shape_stats_daily
WHERE bucket_date >= sqlc.arg(since) AND bucket_date <= sqlc.arg(until)
  AND (CAST(sqlc.arg(source_id) AS INTEGER) = 0 OR source_id = sqlc.arg(source_id))
  AND shape_hash IN ('unanalyzed', 'overflow');

-- name: PruneQueryShapeStats :exec
DELETE FROM query_shape_stats_daily WHERE bucket_date < ?;

-- name: GetSchemaAdvisorReport :one
SELECT source_id, generated_at, generated_by, window_days, report
FROM schema_advisor_reports WHERE source_id = ?;

-- name: UpsertSchemaAdvisorReport :exec
-- A refresh replaces the source's report.
INSERT INTO schema_advisor_reports (source_id, generated_at, generated_by, window_days, report)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (source_id) DO UPDATE SET
    generated_at = excluded.generated_at,
    generated_by = excluded.generated_by,
    window_days = excluded.window_days,
    report = excluded.report;

-- name: ListSchemaAdvisorDismissals :many
SELECT source_id, finding_id, reason, dismissed_by, dismissed_at
FROM schema_advisor_dismissals WHERE source_id = ?
ORDER BY dismissed_at, finding_id;

-- name: ListSchemaAdvisorReportsBySources :many
SELECT source_id, generated_at, generated_by, window_days, report
FROM schema_advisor_reports WHERE source_id IN (sqlc.slice(source_ids))
ORDER BY source_id;

-- name: ListSchemaAdvisorDismissalsBySources :many
SELECT source_id, finding_id, reason, dismissed_by, dismissed_at
FROM schema_advisor_dismissals WHERE source_id IN (sqlc.slice(source_ids))
ORDER BY source_id, dismissed_at, finding_id;

-- name: GetSchemaAdvisorDismissal :one
SELECT source_id, finding_id, reason, dismissed_by, dismissed_at
FROM schema_advisor_dismissals WHERE source_id = ? AND finding_id = ?;

-- name: UpsertSchemaAdvisorDismissal :exec
-- Dismissing a dismissed finding again replaces its reason and author.
INSERT INTO schema_advisor_dismissals (source_id, finding_id, reason, dismissed_by, dismissed_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (source_id, finding_id) DO UPDATE SET
    reason = excluded.reason,
    dismissed_by = excluded.dismissed_by,
    dismissed_at = excluded.dismissed_at;

-- name: DeleteSchemaAdvisorDismissal :execrows
DELETE FROM schema_advisor_dismissals WHERE source_id = ? AND finding_id = ?;

-- OAuth authorization server ------------------------------------------------
-- Times are Unix milliseconds (see 000033_oauth.up.sql). Every *_hash
-- argument is an HMAC hex digest, never a plaintext code or token.

-- name: CreateOAuthAuthRequest :exec
INSERT INTO oauth_auth_requests (
    id, client_id, redirect_uri, resource, scopes, offline_access,
    code_challenge, state, expires_at, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetOAuthAuthRequest :one
SELECT * FROM oauth_auth_requests WHERE id = ?;

-- name: ClaimOAuthAuthRequestDecision :one
-- Record the first decision on a pending, unexpired request. Zero rows means
-- the request is unknown, expired or already decided.
UPDATE oauth_auth_requests
SET decided_at = sqlc.arg(now), user_id = sqlc.arg(user_id), denied = sqlc.arg(denied)
WHERE id = sqlc.arg(id) AND decided_at IS NULL AND expires_at > sqlc.arg(now)
RETURNING *;

-- name: SetOAuthAuthRequestGrant :exec
UPDATE oauth_auth_requests SET grant_id = ?, scopes = ? WHERE id = ?;

-- name: SaveOAuthAuthCode :execrows
-- Attach the code to an approved request. A request carries at most one code.
UPDATE oauth_auth_requests
SET code_hash = sqlc.arg(code_hash), code_expires_at = sqlc.arg(code_expires_at)
WHERE id = sqlc.arg(id) AND grant_id IS NOT NULL AND denied = 0 AND code_hash IS NULL;

-- name: ConsumeOAuthAuthCode :one
-- Single-use consumption. Exactly one concurrent caller gets the row.
UPDATE oauth_auth_requests
SET code_consumed_at = sqlc.arg(now)
WHERE code_hash = sqlc.arg(code_hash)
  AND code_consumed_at IS NULL
  AND code_expires_at > sqlc.arg(now)
  AND grant_id IN (SELECT g.id FROM oauth_grants g WHERE g.revoked_at IS NULL)
RETURNING *;

-- name: GetOAuthAuthCodeState :one
SELECT grant_id, code_consumed_at FROM oauth_auth_requests WHERE code_hash = ?;

-- name: CreateOAuthGrant :one
INSERT INTO oauth_grants (user_id, client_id, resource, scopes, write_scopes, write_expires_at, offline_access, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetOAuthGrant :one
SELECT * FROM oauth_grants WHERE id = ?;

-- name: GetActiveOAuthGrantForUser :one
SELECT * FROM oauth_grants WHERE id = ? AND user_id = ? AND revoked_at IS NULL;

-- name: ClearOAuthGrantWritesForUser :one
UPDATE oauth_grants
SET write_scopes = '[]', write_expires_at = NULL
WHERE id = ? AND user_id = ? AND revoked_at IS NULL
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
UPDATE oauth_grants SET last_used_at = ? WHERE id = ?;

-- name: ListOAuthGrantsForUser :many
SELECT * FROM oauth_grants
WHERE user_id = ? AND revoked_at IS NULL
ORDER BY created_at DESC, id DESC;

-- name: InsertOAuthAccessToken :execrows
-- Insert only while the grant is active, so a token is never issued under a
-- grant revoked a moment earlier.
INSERT INTO oauth_access_tokens (id_hash, grant_id, expires_at, created_at)
SELECT sqlc.arg(id_hash), g.id, sqlc.arg(expires_at), sqlc.arg(created_at)
FROM oauth_grants g
WHERE g.id = sqlc.arg(grant_id) AND g.revoked_at IS NULL;

-- name: InsertOAuthRefreshToken :execrows
INSERT INTO oauth_refresh_tokens (token_hash, grant_id, expires_at, created_at)
SELECT sqlc.arg(token_hash), g.id, sqlc.arg(expires_at), sqlc.arg(created_at)
FROM oauth_grants g
WHERE g.id = sqlc.arg(grant_id) AND g.revoked_at IS NULL;

-- name: GetOAuthRefreshTokenState :one
SELECT r.consumed_at, r.expires_at, sqlc.embed(g)
FROM oauth_refresh_tokens r
JOIN oauth_grants g ON g.id = r.grant_id
WHERE r.token_hash = ?;

-- name: ConsumeOAuthRefreshToken :one
-- Rotation claim. Exactly one concurrent caller gets the row.
UPDATE oauth_refresh_tokens
SET consumed_at = sqlc.arg(now), replaced_by_hash = sqlc.arg(replaced_by_hash)
WHERE token_hash = sqlc.arg(token_hash)
  AND consumed_at IS NULL
  AND expires_at > sqlc.arg(now)
  AND grant_id IN (SELECT g.id FROM oauth_grants g WHERE g.revoked_at IS NULL)
RETURNING grant_id;

-- name: AuthenticateOAuthAccessToken :one
SELECT sqlc.embed(g), sqlc.embed(u)
FROM oauth_access_tokens a
JOIN oauth_grants g ON g.id = a.grant_id
JOIN users u ON u.id = g.user_id
WHERE a.id_hash = sqlc.arg(id_hash)
  AND a.expires_at > sqlc.arg(now)
  AND g.revoked_at IS NULL
  AND g.resource = sqlc.arg(resource)
  AND u.status = 'active'
  AND u.account_type = 'human';

-- name: DeleteExpiredOAuthAuthRequests :exec
DELETE FROM oauth_auth_requests
WHERE expires_at <= sqlc.arg(now)
  AND (code_expires_at IS NULL OR code_expires_at <= sqlc.arg(now));

-- name: DeleteExpiredOAuthAccessTokens :exec
DELETE FROM oauth_access_tokens WHERE expires_at <= ?;

-- name: DeleteExpiredOAuthRefreshFamilies :exec
-- Delete refresh rows only when no row of the same grant is still live. A
-- consumed row therefore stays while its family can still be refreshed, so a
-- replay of it is still detected.
DELETE FROM oauth_refresh_tokens
WHERE NOT EXISTS (
    SELECT 1 FROM oauth_refresh_tokens live
    WHERE live.grant_id = oauth_refresh_tokens.grant_id
      AND live.expires_at > sqlc.arg(now)
);

-- name: ListInterruptedExportJobs :many
SELECT id, file_path, updated_at
FROM export_jobs
WHERE status IN ('pending', 'running')
  AND (updated_at < strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-' || CAST(sqlc.arg(max_age_seconds) AS INTEGER) || ' seconds')
    OR (CAST(sqlc.arg(instance_id) AS TEXT) <> '' AND owner_instance_id = sqlc.arg(instance_id) AND owner_process_id <> sqlc.arg(process_id)))
ORDER BY id
LIMIT 100;

-- name: ReapInterruptedExportJobs :many
UPDATE export_jobs
SET status = 'failed', error_message = 'interrupted by restart', updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id IN (SELECT value FROM json_each(CAST(sqlc.arg(ids_json) AS TEXT)))
  AND status IN ('pending', 'running')
RETURNING id;

-- name: MarkAlertResolved :exec
UPDATE alerts SET last_state = 'resolved', eval_seq = eval_seq + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?;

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
    COALESCE(CAST(sqlc.narg(first_run_at) AS TEXT), strftime('%Y-%m-%dT%H:%M:%fZ', 'now')), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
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
UPDATE jobs
SET next_run_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now'),
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE kind = sqlc.arg(kind) AND key = sqlc.arg(key);

-- name: ClaimJobs :many
-- SQLite has one writer, so this statement needs no row locks.
-- last_started_at is the database clock at the claim.
-- A job whose last run took at least slow_after is left to ClaimSlowJobs; a NULL
-- slow_after claims every job.
UPDATE jobs
SET lease_owner = sqlc.arg(owner),
    lease_token = lease_token + 1,
    lease_expires_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(lease_modifier) AS TEXT)),
    last_started_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now'),
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id IN (
    SELECT j.id FROM jobs j
    WHERE j.enabled = 1
      AND j.kind = sqlc.arg(kind)
      AND j.next_run_at <= strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
      AND (j.lease_expires_at IS NULL OR j.lease_expires_at < strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
      AND (j.last_finished_at >= strftime('%Y-%m-%dT%H:%M:%fZ', j.last_started_at, CAST(sqlc.narg(slow_after) AS TEXT))) IS NOT TRUE
    ORDER BY j.next_run_at
    LIMIT sqlc.arg(max_jobs)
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
    lease_expires_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(lease_modifier) AS TEXT)),
    last_started_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now'),
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id IN (
    SELECT j.id FROM jobs j
    WHERE j.enabled = 1
      AND j.kind = sqlc.arg(kind)
      AND j.next_run_at <= strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
      AND (j.lease_expires_at IS NULL OR j.lease_expires_at < strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
      AND j.last_finished_at >= strftime('%Y-%m-%dT%H:%M:%fZ', j.last_started_at, CAST(sqlc.arg(slow_after) AS TEXT))
    ORDER BY julianday(j.next_run_at) + 60 * (julianday(j.last_finished_at) - julianday(j.last_started_at))
        + CASE j.last_status WHEN 'lost' THEN 1 ELSE 0 END / 24.0
    LIMIT sqlc.arg(max_jobs)
)
RETURNING *;

-- name: HoldJob :execrows
UPDATE jobs
SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = sqlc.arg(id) AND lease_token = sqlc.arg(lease_token);

-- name: FinishJob :execrows
-- The next run applies only while the job keeps the schedule the run used,
-- so a schedule change made during the run is not overwritten.
UPDATE jobs
SET next_run_at = CASE
        WHEN schedule_kind = sqlc.arg(schedule_kind)
         AND schedule_expr = sqlc.arg(schedule_expr)
         AND timezone = sqlc.arg(timezone)
        THEN CAST(sqlc.arg(next_run_at) AS TEXT)
        ELSE next_run_at
    END,
    last_status = sqlc.arg(last_status),
    last_error = sqlc.narg(last_error),
    last_finished_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now'),
    lease_owner = NULL,
    lease_expires_at = NULL,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = sqlc.arg(id) AND lease_token = sqlc.arg(lease_token);

-- name: ReleaseJob :execrows
UPDATE jobs
SET lease_owner = NULL,
    lease_expires_at = NULL,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = sqlc.arg(id) AND lease_token = sqlc.arg(lease_token);

-- name: DeleteClaimedJob :execrows
DELETE FROM jobs WHERE id = sqlc.arg(id) AND lease_token = sqlc.arg(lease_token);

-- Saved views -----------------------------------------------------------------

-- name: CreateSavedView :one
-- Insert a view; a name or default taken in its scope fails a unique index.
INSERT INTO saved_views (source_id, scope, user_id, team_id, name, description, definition, is_default, managed, created_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetSavedView :one
SELECT * FROM saved_views WHERE id = ?;

-- name: ListSavedViews :many
-- The caller's personal views, the team's views and the source views of one
-- source, personal first, then team, then source, each by name.
SELECT * FROM saved_views
WHERE source_id = sqlc.arg(source_id)
  AND (
    (scope = 'personal' AND user_id = sqlc.arg(user_id))
    OR (scope = 'team' AND team_id = sqlc.arg(team_id))
    OR scope = 'source'
  )
ORDER BY CASE scope WHEN 'personal' THEN 0 WHEN 'team' THEN 1 ELSE 2 END, name, id;

-- name: UpdateSavedView :one
-- Compare-and-swap on the caller's revision; no row means missing or stale.
UPDATE saved_views
SET name = ?,
    description = ?,
    definition = ?,
    revision = revision + 1,
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ? AND revision = ?
RETURNING *;

-- name: DeleteSavedView :one
DELETE FROM saved_views WHERE id = ?
RETURNING id;

-- name: ClearSavedViewScopeDefault :many
-- Clear the default of one scope and source, except on keep_id. The partial
-- unique index leaves at most one row. A NULL owner column compares as 0.
UPDATE saved_views
SET is_default = 0
WHERE source_id = sqlc.arg(source_id)
  AND scope = sqlc.arg(scope)
  AND COALESCE(user_id, 0) = sqlc.arg(user_id)
  AND COALESCE(team_id, 0) = sqlc.arg(team_id)
  AND is_default = 1
  AND id != sqlc.arg(keep_id)
RETURNING id, managed;

-- name: SetSavedViewDefaultFlag :one
UPDATE saved_views SET is_default = ? WHERE id = ?
RETURNING id;

-- name: CountSavedViewsInScope :one
-- A NULL owner column compares as 0.
SELECT COUNT(*) FROM saved_views
WHERE source_id = sqlc.arg(source_id)
  AND scope = sqlc.arg(scope)
  AND COALESCE(user_id, 0) = sqlc.arg(user_id)
  AND COALESCE(team_id, 0) = sqlc.arg(team_id);

-- name: MarkSavedViewManaged :one
-- Provisioning adopts a view; the definition and revision stay as they are.
UPDATE saved_views SET managed = 1 WHERE id = ?
RETURNING id;

-- name: ListManagedSavedViews :many
SELECT * FROM saved_views WHERE managed = 1
ORDER BY source_id, name, id;

-- Audit events

-- name: InsertAuditEvent :exec
INSERT INTO audit_events (
    id, occurred_at, action, outcome, reason, actor_type, actor_id, actor_label,
    auth_method, credential_id, client_id, target_type, target_id, target_label,
    team_id, source_id, ip, user_agent, http_method, route, status, changes, detail
) VALUES (
    sqlc.arg(id), CAST(sqlc.arg(occurred_at) AS TEXT), sqlc.arg(action), sqlc.arg(outcome),
    sqlc.arg(reason), sqlc.arg(actor_type), sqlc.narg(actor_id), sqlc.arg(actor_label),
    sqlc.arg(auth_method), sqlc.arg(credential_id), sqlc.arg(client_id), sqlc.arg(target_type),
    sqlc.arg(target_id), sqlc.arg(target_label), sqlc.narg(team_id), sqlc.narg(source_id),
    sqlc.arg(ip), sqlc.arg(user_agent), sqlc.arg(http_method), sqlc.arg(route),
    sqlc.arg(status), sqlc.arg(changes), sqlc.arg(detail)
);

-- name: ListAuditEventsDesc :many
-- Newest first. An empty text argument or a NULL ID argument disables its
-- filter; cursor_id = '' starts at the newest event.
SELECT * FROM audit_events
WHERE (CAST(sqlc.arg(from_at) AS TEXT) = '' OR occurred_at >= CAST(sqlc.arg(from_at) AS TEXT))
  AND (CAST(sqlc.arg(to_at) AS TEXT) = '' OR occurred_at < CAST(sqlc.arg(to_at) AS TEXT))
  AND (CAST(sqlc.arg(action) AS TEXT) = '' OR action = sqlc.arg(action))
  AND (CAST(sqlc.arg(action_prefix) AS TEXT) = '' OR substr(action, 1, length(sqlc.arg(action_prefix))) = sqlc.arg(action_prefix))
  AND (CAST(sqlc.narg(actor_id) AS INTEGER) IS NULL OR actor_id = CAST(sqlc.narg(actor_id) AS INTEGER))
  AND (CAST(sqlc.arg(auth_method) AS TEXT) = '' OR auth_method = sqlc.arg(auth_method))
  AND (CAST(sqlc.arg(credential_id) AS TEXT) = '' OR credential_id = sqlc.arg(credential_id))
  AND (CAST(sqlc.arg(target_type) AS TEXT) = '' OR target_type = sqlc.arg(target_type))
  AND (CAST(sqlc.arg(target_id) AS TEXT) = '' OR target_id = sqlc.arg(target_id))
  AND (CAST(sqlc.narg(team_id) AS INTEGER) IS NULL OR team_id = CAST(sqlc.narg(team_id) AS INTEGER))
  AND (CAST(sqlc.narg(source_id) AS INTEGER) IS NULL OR source_id = CAST(sqlc.narg(source_id) AS INTEGER))
  AND (CAST(sqlc.arg(outcome) AS TEXT) = '' OR outcome = sqlc.arg(outcome))
  AND (CAST(sqlc.arg(cursor_id) AS TEXT) = ''
    OR occurred_at < CAST(sqlc.arg(cursor_at) AS TEXT)
    OR (occurred_at = CAST(sqlc.arg(cursor_at) AS TEXT) AND id < sqlc.arg(cursor_id)))
ORDER BY occurred_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: ListAuditEventsAsc :many
-- Oldest first, with the same filters as ListAuditEventsDesc.
SELECT * FROM audit_events
WHERE (CAST(sqlc.arg(from_at) AS TEXT) = '' OR occurred_at >= CAST(sqlc.arg(from_at) AS TEXT))
  AND (CAST(sqlc.arg(to_at) AS TEXT) = '' OR occurred_at < CAST(sqlc.arg(to_at) AS TEXT))
  AND (CAST(sqlc.arg(action) AS TEXT) = '' OR action = sqlc.arg(action))
  AND (CAST(sqlc.arg(action_prefix) AS TEXT) = '' OR substr(action, 1, length(sqlc.arg(action_prefix))) = sqlc.arg(action_prefix))
  AND (CAST(sqlc.narg(actor_id) AS INTEGER) IS NULL OR actor_id = CAST(sqlc.narg(actor_id) AS INTEGER))
  AND (CAST(sqlc.arg(auth_method) AS TEXT) = '' OR auth_method = sqlc.arg(auth_method))
  AND (CAST(sqlc.arg(credential_id) AS TEXT) = '' OR credential_id = sqlc.arg(credential_id))
  AND (CAST(sqlc.arg(target_type) AS TEXT) = '' OR target_type = sqlc.arg(target_type))
  AND (CAST(sqlc.arg(target_id) AS TEXT) = '' OR target_id = sqlc.arg(target_id))
  AND (CAST(sqlc.narg(team_id) AS INTEGER) IS NULL OR team_id = CAST(sqlc.narg(team_id) AS INTEGER))
  AND (CAST(sqlc.narg(source_id) AS INTEGER) IS NULL OR source_id = CAST(sqlc.narg(source_id) AS INTEGER))
  AND (CAST(sqlc.arg(outcome) AS TEXT) = '' OR outcome = sqlc.arg(outcome))
  AND (CAST(sqlc.arg(cursor_id) AS TEXT) = ''
    OR occurred_at > CAST(sqlc.arg(cursor_at) AS TEXT)
    OR (occurred_at = CAST(sqlc.arg(cursor_at) AS TEXT) AND id > sqlc.arg(cursor_id)))
ORDER BY occurred_at ASC, id ASC
LIMIT sqlc.arg(row_limit);

-- name: CountAuditEvents :one
-- Counts the events that match the filters, stopping at max_rows.
SELECT COUNT(*) FROM (
    SELECT 1 FROM audit_events
    WHERE (CAST(sqlc.arg(from_at) AS TEXT) = '' OR occurred_at >= CAST(sqlc.arg(from_at) AS TEXT))
      AND (CAST(sqlc.arg(to_at) AS TEXT) = '' OR occurred_at < CAST(sqlc.arg(to_at) AS TEXT))
      AND (CAST(sqlc.arg(action) AS TEXT) = '' OR action = sqlc.arg(action))
      AND (CAST(sqlc.arg(action_prefix) AS TEXT) = '' OR substr(action, 1, length(sqlc.arg(action_prefix))) = sqlc.arg(action_prefix))
      AND (CAST(sqlc.narg(actor_id) AS INTEGER) IS NULL OR actor_id = CAST(sqlc.narg(actor_id) AS INTEGER))
      AND (CAST(sqlc.arg(auth_method) AS TEXT) = '' OR auth_method = sqlc.arg(auth_method))
      AND (CAST(sqlc.arg(credential_id) AS TEXT) = '' OR credential_id = sqlc.arg(credential_id))
      AND (CAST(sqlc.arg(target_type) AS TEXT) = '' OR target_type = sqlc.arg(target_type))
      AND (CAST(sqlc.arg(target_id) AS TEXT) = '' OR target_id = sqlc.arg(target_id))
      AND (CAST(sqlc.narg(team_id) AS INTEGER) IS NULL OR team_id = CAST(sqlc.narg(team_id) AS INTEGER))
      AND (CAST(sqlc.narg(source_id) AS INTEGER) IS NULL OR source_id = CAST(sqlc.narg(source_id) AS INTEGER))
      AND (CAST(sqlc.arg(outcome) AS TEXT) = '' OR outcome = sqlc.arg(outcome))
    LIMIT sqlc.arg(max_rows)
);

-- name: GetAuditPruneBoundary :one
-- The newest event beyond the keep_rows newest ones.
SELECT CAST(occurred_at AS TEXT) AS occurred_at_text, id
FROM audit_events
ORDER BY occurred_at DESC, id DESC
LIMIT 1 OFFSET sqlc.arg(keep_rows);

-- name: PruneAuditEvents :execrows
-- Deletes up to batch_size of the oldest events at or below the position
-- (cut_at, cut_id).
DELETE FROM audit_events
WHERE id IN (
    SELECT id FROM audit_events
    WHERE occurred_at <= CAST(sqlc.arg(cut_at) AS TEXT)
      AND (occurred_at < CAST(sqlc.arg(cut_at) AS TEXT) OR id <= CAST(sqlc.arg(cut_id) AS TEXT))
    ORDER BY occurred_at ASC, id ASC
    LIMIT sqlc.arg(batch_size)
);

-- Scheduled reports (RFC 0008). Every timestamp this section writes is UTC
-- text in the '%Y-%m-%dT%H:%M:%fZ' form, so comparisons run as text.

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
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = sqlc.arg(id);

-- name: DeleteReport :execrows
DELETE FROM reports WHERE id = sqlc.arg(id);

-- name: PauseReport :execrows
UPDATE reports
SET state = 'paused',
    pause_reason = sqlc.arg(pause_reason),
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = sqlc.arg(id);

-- name: ResumeReport :execrows
UPDATE reports
SET state = 'active',
    pause_reason = '',
    consecutive_failures = 0,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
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
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = sqlc.arg(id)
  AND (owner_id IS NULL OR pause_reason = 'owner_inactive');

-- name: TakeReportManualRunCooldown :execrows
UPDATE reports
SET last_manual_run_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = sqlc.arg(id)
  AND (last_manual_run_at IS NULL
       OR last_manual_run_at <= strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(window_modifier) AS TEXT)));

-- name: TakeReportPreviewCooldown :execrows
UPDATE reports
SET last_preview_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = sqlc.arg(id)
  AND (last_preview_at IS NULL
       OR last_preview_at <= strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(window_modifier) AS TEXT)));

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
-- SQLite has one writer, so inside a write transaction this read already
-- excludes other writers; it checks that the report exists.
SELECT id FROM reports WHERE id = sqlc.arg(id);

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
    sqlc.arg(report_id), sqlc.arg(trigger), CAST(sqlc.arg(scheduled_for) AS TEXT), sqlc.narg(actor_id), 'running',
    strftime('%Y-%m-%dT%H:%M:%fZ', 'now'),
    strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(deadline_modifier) AS TEXT))
)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: InsertSkippedReportTick :one
INSERT INTO report_runs (report_id, trigger, scheduled_for, status, reason, started_at, finished_at)
VALUES (
    sqlc.arg(report_id), 'schedule', CAST(sqlc.arg(scheduled_for) AS TEXT), 'skipped', sqlc.arg(reason),
    strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: ReportTickExists :one
SELECT EXISTS(
    SELECT 1 FROM report_runs
    WHERE report_id = sqlc.arg(report_id) AND trigger = 'schedule'
      AND scheduled_for = CAST(sqlc.arg(scheduled_for) AS TEXT)
);

-- name: FinishReportRun :one
UPDATE report_runs
SET status = sqlc.arg(status),
    reason = sqlc.arg(reason),
    window_start = CAST(sqlc.narg(window_start) AS TEXT),
    window_end = CAST(sqlc.narg(window_end) AS TEXT),
    panels_json = sqlc.arg(panels_json),
    deliveries_json = sqlc.arg(deliveries_json),
    deadline_at = NULL,
    finished_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE id = sqlc.arg(id) AND status = 'running'
RETURNING report_id;

-- name: CountReportFailure :one
-- A failed run adds one to the streak; a sent or partial run ends it.
UPDATE reports
SET consecutive_failures = CASE CAST(sqlc.arg(status) AS TEXT)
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
  AND (CAST(sqlc.arg(before) AS INTEGER) = 0 OR id < CAST(sqlc.arg(before) AS INTEGER))
ORDER BY id DESC
LIMIT sqlc.arg(max_runs);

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
    finished_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE status = 'running'
  AND deadline_at < strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(grace_modifier) AS TEXT));
-- Notification destinations --------------------------------------------------

-- name: CreateNotificationDestination :one
INSERT INTO notification_destinations (name, type, scope, team_id, config_json, secret, is_active, created_by, created_at, updated_at)
VALUES (
    sqlc.arg(name), sqlc.arg(type), sqlc.arg(scope), sqlc.narg(team_id), sqlc.arg(config_json), sqlc.arg(secret),
    sqlc.arg(is_active), sqlc.narg(created_by),
    strftime('%Y-%m-%dT%H:%M:%SZ', 'now'), strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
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
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: DeleteNotificationDestination :execrows
DELETE FROM notification_destinations WHERE id = ?;

-- name: GetNotificationDestination :one
SELECT * FROM notification_destinations WHERE id = ?;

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
SELECT COUNT(*) FROM notification_destinations WHERE team_id = ?;

-- name: CountAlertsUsingDestination :one
SELECT COUNT(*) FROM alert_destinations WHERE destination_id = ?;

-- name: DeleteAlertDestinations :exec
DELETE FROM alert_destinations WHERE alert_id = ?;

-- name: AddAlertDestination :exec
INSERT INTO alert_destinations (alert_id, destination_id) VALUES (?, ?);

-- name: ListAlertDestinationLinks :many
SELECT alert_id, destination_id FROM alert_destinations
WHERE alert_id IN (sqlc.slice(alert_ids))
ORDER BY alert_id, destination_id;

-- name: ListAlertDestinations :many
SELECT d.* FROM notification_destinations d
JOIN alert_destinations ad ON ad.destination_id = d.id
WHERE ad.alert_id = ?
ORDER BY d.id;

-- Alert silences (RFC 0006 unit S1)

-- name: CreateAlertSilence :one
INSERT INTO alert_silences (source_id, alert_id, matchers_json, comment, schedule_kind, starts_at, ends_at, weekly_json, created_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetAlertSilence :one
SELECT * FROM alert_silences WHERE id = ?;

-- name: ListAlertSilencesBySource :many
SELECT * FROM alert_silences
WHERE source_id = ?
ORDER BY id;

-- name: CountAlertSilencesBySource :one
SELECT COUNT(*) FROM alert_silences WHERE source_id = ?;

-- name: UpdateAlertSilence :one
UPDATE alert_silences
SET alert_id = ?,
    matchers_json = ?,
    comment = ?,
    schedule_kind = ?,
    starts_at = ?,
    ends_at = ?,
    weekly_json = ?,
    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
WHERE id = ?
RETURNING *;

-- name: DeleteAlertSilence :one
DELETE FROM alert_silences WHERE id = ?
RETURNING id;

-- Notification delivery queue (RFC 0006 unit D2). Every time comparison uses
-- the database clock, in the jobs table's text form.

-- name: EnqueueDelivery :execrows
-- A row whose dedup_key exists is left as it is. A row may start failed, such
-- as one whose message is over the size limit.
INSERT INTO notification_deliveries (
    destination_id, producer, producer_ref, recipient, sequence_key, event, dedup_key, message_json,
    status, last_error, next_attempt_at, created_at
) VALUES (
    sqlc.arg(destination_id), sqlc.arg(producer), sqlc.arg(producer_ref), sqlc.arg(recipient),
    sqlc.arg(sequence_key), sqlc.arg(event), sqlc.arg(dedup_key), sqlc.arg(message_json),
    sqlc.arg(status), sqlc.narg(last_error),
    strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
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
WHERE status = 'attempting' AND reserved_until < strftime('%Y-%m-%dT%H:%M:%fZ', 'now');

-- name: ReserveDeliveries :many
-- A row waits while an earlier row of its destination, recipient and
-- sequence key is pending or attempting, so a resolved never overtakes its
-- firing. SQLite has one writer, so this statement needs no row locks.
UPDATE notification_deliveries
SET reserved_by = sqlc.arg(owner),
    reserved_token = reserved_token + 1,
    reserved_until = strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(lease_modifier) AS TEXT)),
    attempts = attempts + 1
WHERE id IN (
    SELECT c.id FROM notification_deliveries c
    WHERE c.status = 'pending'
      AND c.next_attempt_at <= strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
      AND (c.reserved_until IS NULL OR c.reserved_until < strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
      AND NOT EXISTS (
          SELECT 1 FROM notification_deliveries e
          WHERE e.destination_id = c.destination_id AND e.recipient = c.recipient
            AND e.sequence_key = c.sequence_key AND e.status IN ('pending', 'attempting')
            AND e.id < c.id)
    ORDER BY c.id
    LIMIT sqlc.arg(max_rows)
)
RETURNING *;

-- name: MarkDeliveryAttempting :execrows
UPDATE notification_deliveries
SET status = 'attempting'
WHERE id = sqlc.arg(id) AND reserved_token = sqlc.arg(reserved_token) AND status = 'pending';

-- name: ReleaseDelivery :execrows
-- Hands back a reserved row that was not sent, with the attempt that its
-- reservation counted, due again after delay_modifier.
UPDATE notification_deliveries
SET reserved_by = NULL,
    reserved_until = NULL,
    attempts = attempts - 1,
    next_attempt_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(delay_modifier) AS TEXT))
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
  AND (reserved_until IS NULL OR reserved_until < strftime('%Y-%m-%dT%H:%M:%fZ', 'now'));

-- name: FinishDelivery :execrows
-- Writes one attempt's outcome while the reservation is current. A pending
-- outcome is due again after retry_modifier.
UPDATE notification_deliveries
SET status = sqlc.arg(status),
    next_attempt_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(retry_modifier) AS TEXT)),
    last_error = sqlc.narg(last_error),
    sent_at = CASE WHEN sqlc.arg(status) = 'sent' THEN strftime('%Y-%m-%dT%H:%M:%fZ', 'now') ELSE sent_at END,
    reserved_by = NULL,
    reserved_until = NULL
WHERE id = sqlc.arg(id) AND reserved_token = sqlc.arg(reserved_token) AND status IN ('pending', 'attempting');

-- name: PruneDeliveries :execrows
DELETE FROM notification_deliveries
WHERE status IN ('sent', 'failed', 'unknown')
  AND created_at < strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(age_modifier) AS TEXT));

-- name: PruneProducerDeliveries :execrows
DELETE FROM notification_deliveries
WHERE producer = sqlc.arg(producer)
  AND status IN ('sent', 'failed', 'unknown')
  AND created_at < strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(sqlc.arg(age_modifier) AS TEXT));

-- name: RecordDestinationDelivery :exec
UPDATE notification_destinations
SET last_delivery_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now'),
    last_delivery_status = sqlc.arg(status),
    last_delivery_error = sqlc.narg(last_error)
WHERE id = sqlc.arg(id);

-- name: GetDelivery :one
SELECT * FROM notification_deliveries WHERE id = ?;

-- name: ListDeliverySummaries :many
SELECT n.producer_ref, n.destination_id, d.name AS destination_name, d.type AS destination_type,
       n.recipient, n.event, n.status, n.attempts, n.last_error, n.sent_at, n.created_at
FROM notification_deliveries n
JOIN notification_destinations d ON d.id = n.destination_id
WHERE n.producer = sqlc.arg(producer) AND n.producer_ref IN (sqlc.slice(refs))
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
