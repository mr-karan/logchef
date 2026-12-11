-- RFC 0012 P3: temporary step-up write scopes on OAuth grants and the two
-- system settings that gate OAuth writes and DCR writes.
ALTER TABLE oauth_grants ADD COLUMN write_scopes TEXT NOT NULL DEFAULT '[]';
ALTER TABLE oauth_grants ADD COLUMN write_expires_at TIMESTAMPTZ;

-- An empty system_settings table is seeded at first boot (seedSystemSettings
-- in internal/app), which skips a table that already has rows, so defaults go
-- in here only beside rows that exist.
INSERT INTO system_settings (key, value, value_type, category, description, is_sensitive)
SELECT v.key, v.value, v.value_type, v.category, v.description, v.is_sensitive
FROM (VALUES
    ('oauth.writes_enabled', 'true', 'boolean', 'auth',
     'Allow OAuth CLI and MCP sign-ins to request and exercise temporary write scopes', FALSE),
    ('oauth.allow_dcr_writes', 'false', 'boolean', 'auth',
     'Allow dynamically registered OAuth clients to request and exercise temporary write scopes', FALSE)
) AS v(key, value, value_type, category, description, is_sensitive)
WHERE EXISTS (SELECT 1 FROM system_settings)
ON CONFLICT (key) DO NOTHING;
