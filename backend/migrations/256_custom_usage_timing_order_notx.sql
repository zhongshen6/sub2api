-- Match the usage list's display clock and retain created_at for historical rows.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_usage_logs_received_id
    ON usage_logs ((COALESCE(to_timestamp(timing_ms[1] / 1000::double precision), created_at)), id);
