package repository

import (
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestUsageTimingIndexMigrationStatements(t *testing.T) {
	const name = "256_custom_usage_timing_order_notx.sql"
	file, err := migrations.FS.ReadFile(name)
	require.NoError(t, err)
	content := strings.TrimSpace(string(file))
	nonTx, err := validateMigrationExecutionMode(name, content)
	require.NoError(t, err)
	require.True(t, nonTx)

	// Check what the runner actually executes, not just its CONCURRENTLY
	// validation: even a semicolon in a comment can split a non-tx script.
	var statements []string
	for _, stmt := range splitSQLStatements(content) {
		if sql := stripSQLLineComment(strings.TrimSpace(stmt)); sql != "" {
			statements = append(statements, strings.Join(strings.Fields(sql), " "))
		}
	}
	require.Equal(t, []string{
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_usage_logs_received_id " +
			"ON usage_logs ((COALESCE(to_timestamp(timing_ms[1] / 1000::double precision), created_at)), id)",
	}, statements)
}
