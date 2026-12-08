-- Restore the four destination types. While an Alertmanager destination
-- exists, the copy violates the CHECK and the migration fails: delete
-- Alertmanager destinations first.
--
-- SQLite cannot alter a CHECK, so this rebuilds notification_destinations.
-- Logchef runs migrations on a connection opened with the bare file path, so
-- foreign_keys is off for the whole migration and dropping the table does not
-- cascade into alert_destinations or notification_deliveries.
PRAGMA foreign_keys=off;

CREATE TABLE notification_destinations_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    type TEXT NOT NULL CHECK (type IN ('email', 'webhook', 'slack', 'pagerduty')),
    scope TEXT NOT NULL CHECK (scope IN ('private', 'team', 'global')),
    team_id INTEGER REFERENCES teams(id) ON DELETE CASCADE,
    config_json TEXT NOT NULL DEFAULT '{}',
    secret TEXT NOT NULL DEFAULT '',
    is_active INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    created_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
    last_delivery_at DATETIME,
    last_delivery_status TEXT,
    last_delivery_error TEXT,
    created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    CHECK ((scope = 'team') = (team_id IS NOT NULL))
);

INSERT INTO notification_destinations_new (
    id, name, type, scope, team_id, config_json, secret, is_active, created_by,
    last_delivery_at, last_delivery_status, last_delivery_error, created_at, updated_at
)
SELECT
    id, name, type, scope, team_id, config_json, secret, is_active, created_by,
    last_delivery_at, last_delivery_status, last_delivery_error, created_at, updated_at
FROM notification_destinations;

-- Keep the AUTOINCREMENT high-water mark, so the ID of a deleted destination
-- is never handed to a new one. Dropping the table deletes its sequence row,
-- and the rename carries this one over.
DELETE FROM sqlite_sequence WHERE name = 'notification_destinations_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'notification_destinations_new', seq FROM sqlite_sequence WHERE name = 'notification_destinations';

DROP TABLE notification_destinations;
ALTER TABLE notification_destinations_new RENAME TO notification_destinations;

CREATE INDEX idx_notification_destinations_team ON notification_destinations(team_id);
CREATE INDEX idx_notification_destinations_created_by ON notification_destinations(created_by);

PRAGMA foreign_keys=on;
PRAGMA foreign_key_check;
