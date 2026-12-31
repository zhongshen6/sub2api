-- [arrival unix ms, receive, prepare, send, first (-1 if unknown), total].
-- No rewrite or backfill: older usage records keep their existing timestamps.
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS timing_ms bigint[];
