package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestUserUsageTrendReturnsAdminNotes(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	// Assert the actual SQL projection and scan order, including empty notes.
	mock.ExpectQuery(`COALESCE\(us.notes, ''\) as notes`).WithArgs(start, end, 12, start, end).
		WillReturnRows(sqlmock.NewRows([]string{"date", "user_id", "email", "username", "notes", "requests", "tokens", "cost", "actual_cost"}).
			AddRow("2026-12-21", int64(1), "a@test.com", "alice", "Team A", int64(2), int64(100), 1.0, 0.5).
			AddRow("2026-12-21", int64(2), "b@test.com", "bob", "", int64(1), int64(50), 0.5, 0.25))
	rows, err := repo.GetUserUsageTrend(context.Background(), start, end, "day", 12, "tokens")
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "Team A", rows[0].Notes)
	require.Empty(t, rows[1].Notes)
	require.Equal(t, int64(100), rows[0].Tokens)
	require.NoError(t, mock.ExpectationsWereMet())
}
