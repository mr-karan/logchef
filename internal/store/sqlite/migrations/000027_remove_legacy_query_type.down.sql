-- Rebuild saved_queries and alerts as 000026 left them: query_type back in
-- its place, recreated from query_language and editor_mode, which stay until
-- 000026's down file drops them, and the indexes under their 000026 names.
PRAGMA foreign_keys=off;

CREATE TABLE saved_queries_old (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_id INTEGER NOT NULL,
    name TEXT NOT NULL,
    description TEXT,
    query_type TEXT NOT NULL,
    query_content TEXT NOT NULL,
    created_by INTEGER,
    created_at DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
    created_from_team_id INTEGER REFERENCES teams(id) ON DELETE SET NULL,
    query_language TEXT NOT NULL DEFAULT 'clickhouse-sql',
    editor_mode TEXT NOT NULL DEFAULT 'native',
    FOREIGN KEY (source_id) REFERENCES sources(id) ON DELETE CASCADE,
    FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL
);

INSERT INTO saved_queries_old (
    id, source_id, name, description, query_type, query_content, created_by,
    created_at, updated_at, created_from_team_id, query_language, editor_mode
)
SELECT
    id, source_id, name, description,
    CASE WHEN query_language = 'logchefql' THEN 'logchefql' ELSE 'sql' END,
    query_content, created_by, created_at, updated_at, created_from_team_id,
    query_language, editor_mode
FROM saved_queries;

-- Keep the AUTOINCREMENT high-water mark, so a deleted row's ID is never
-- handed out again. Dropping the table deletes its sequence row, and the
-- rename carries this one over.
DELETE FROM sqlite_sequence WHERE name = 'saved_queries_old';
INSERT INTO sqlite_sequence (name, seq) SELECT 'saved_queries_old', seq FROM sqlite_sequence WHERE name = 'saved_queries';

DROP TABLE saved_queries;
ALTER TABLE saved_queries_old RENAME TO saved_queries;

CREATE INDEX idx_saved_queries_source ON saved_queries(source_id);
CREATE INDEX idx_saved_queries_created_by ON saved_queries(created_by);
CREATE INDEX idx_saved_queries_created_from_team ON saved_queries(created_from_team_id);
CREATE INDEX idx_saved_queries_query_language ON saved_queries(query_language);

CREATE TABLE alerts_old (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_id INTEGER NOT NULL REFERENCES sources(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    description TEXT,
    query_type TEXT NOT NULL DEFAULT 'sql' CHECK (query_type IN ('sql', 'condition')),
    query TEXT,
    condition_json TEXT,
    lookback_seconds INTEGER NOT NULL DEFAULT 300,
    threshold_operator TEXT NOT NULL CHECK (threshold_operator IN ('gt', 'gte', 'lt', 'lte', 'eq', 'neq')),
    threshold_value REAL NOT NULL,
    frequency_seconds INTEGER NOT NULL DEFAULT 300,
    severity TEXT NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
    labels_json TEXT,
    annotations_json TEXT,
    generator_url TEXT,
    is_active INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    last_state TEXT NOT NULL DEFAULT 'resolved' CHECK (last_state IN ('firing', 'resolved')),
    last_evaluated_at DATETIME,
    last_triggered_at DATETIME,
    recipient_user_ids_json TEXT,
    webhook_urls_json TEXT,
    created_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_at DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
    query_language TEXT NOT NULL DEFAULT 'clickhouse-sql',
    editor_mode TEXT NOT NULL DEFAULT 'native'
);

INSERT INTO alerts_old (
    id, source_id, name, description, query_type, query, condition_json,
    lookback_seconds, threshold_operator, threshold_value, frequency_seconds,
    severity, labels_json, annotations_json, generator_url, is_active,
    last_state, last_evaluated_at, last_triggered_at,
    recipient_user_ids_json, webhook_urls_json, created_by, created_at, updated_at,
    query_language, editor_mode
)
SELECT
    id, source_id, name, description,
    CASE WHEN editor_mode = 'condition' THEN 'condition' ELSE 'sql' END,
    query, condition_json,
    lookback_seconds, threshold_operator, threshold_value, frequency_seconds,
    severity, labels_json, annotations_json, generator_url, is_active,
    last_state, last_evaluated_at, last_triggered_at,
    recipient_user_ids_json, webhook_urls_json, created_by, created_at, updated_at,
    query_language, editor_mode
FROM alerts;

-- Keep the AUTOINCREMENT high-water mark, so a deleted row's ID is never
-- handed out again. Dropping the table deletes its sequence row, and the
-- rename carries this one over.
DELETE FROM sqlite_sequence WHERE name = 'alerts_old';
INSERT INTO sqlite_sequence (name, seq) SELECT 'alerts_old', seq FROM sqlite_sequence WHERE name = 'alerts';

DROP TABLE alerts;
ALTER TABLE alerts_old RENAME TO alerts;

CREATE INDEX idx_alerts_source ON alerts(source_id);
CREATE INDEX idx_alerts_active ON alerts(is_active);
CREATE INDEX idx_alerts_last_evaluated ON alerts(last_evaluated_at);
CREATE INDEX idx_alerts_last_state ON alerts(last_state);
CREATE INDEX idx_alerts_created_by ON alerts(created_by);
CREATE INDEX idx_alerts_query_language ON alerts(query_language);

PRAGMA foreign_keys=on;
PRAGMA foreign_key_check;
