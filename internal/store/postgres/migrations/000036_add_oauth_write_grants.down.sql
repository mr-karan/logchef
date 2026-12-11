DELETE FROM system_settings WHERE key IN ('oauth.writes_enabled', 'oauth.allow_dcr_writes');
ALTER TABLE oauth_grants DROP COLUMN IF EXISTS write_expires_at;
ALTER TABLE oauth_grants DROP COLUMN IF EXISTS write_scopes;
