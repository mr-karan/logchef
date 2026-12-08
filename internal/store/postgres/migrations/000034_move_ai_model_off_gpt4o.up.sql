-- OpenAI shuts gpt-4o down on its API on 14 January 2027. The first boot
-- stored ai.model, and the stored value overrides config, so an install that
-- kept the old default still asks for gpt-4o. Move it to gpt-6-luna, the new
-- default.
--
-- Only the exact value gpt-4o on OpenAI's API moves: an empty ai.base_url, or
-- https://api.openai.com/v1 or a data residency region such as
-- https://eu.api.openai.com/v1, with an optional trailing slash. This is the
-- rule of openAIAPIURL in internal/ai. A custom base URL may serve its own
-- deployment named gpt-4o (Azure, a proxy), so it stays, and so does a missing
-- ai.base_url row, which leaves the base URL to config. The provider lives in
-- config, not in this table; an ai.provider row is honoured in case one exists.
UPDATE system_settings
SET value = 'gpt-6-luna', updated_at = now()
WHERE key = 'ai.model'
  AND value = 'gpt-4o'
  AND NOT EXISTS (
      SELECT 1 FROM system_settings
      WHERE key = 'ai.provider' AND value NOT IN ('', 'openai'))
  AND EXISTS (
      SELECT 1 FROM system_settings
      WHERE key = 'ai.base_url'
        AND (value = '' OR value ~ '^https://([a-z0-9-]+\.)?api\.openai\.com/v1/?$'));
