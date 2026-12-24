-- Existing error rules retain their response behavior unless retry is enabled.
ALTER TABLE error_passthrough_rules
    ADD COLUMN IF NOT EXISTS retry_next_account boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS max_channels integer NOT NULL DEFAULT 3;

-- Seed the requested policy once; subsequent administrator edits remain authoritative.
INSERT INTO error_passthrough_rules
    (name, enabled, priority, error_codes, keywords, match_mode, platforms,
     passthrough_code, passthrough_body, skip_monitoring, retry_next_account, max_channels, description, created_at, updated_at)
SELECT 'Upstream 400 502 503 channel retry', true, 1000, '[400,502,503]'::jsonb,
       '[]'::jsonb, 'any', '["openai"]'::jsonb, true, true, false, true, 3,
       'Try at most three distinct channels, including the first. No permanent account disable.', now(), now()
WHERE NOT EXISTS (SELECT 1 FROM error_passthrough_rules WHERE name = 'Upstream 400 502 503 channel retry');
