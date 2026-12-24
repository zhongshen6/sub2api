package repository

import (
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

func TestAccountListEffectiveStatusSortBeforePagination(t *testing.T) {
	for _, direction := range []string{"asc", "desc"} {
		query := entsql.Dialect(dialect.Postgres).Select("id").From(entsql.Table("accounts"))
		for _, apply := range accountListOrder(pagination.PaginationParams{SortBy: "status", SortOrder: direction}) {
			apply(query)
		}
		query.Limit(20).Offset(20)
		statement, _ := query.Query()
		// Identical active rows must still be grouped by their visible scheduling state.
		for _, field := range []string{"CASE WHEN", "schedulable", "rate_limit_reset_at", "temp_unschedulable_until", "overload_until", "CURRENT_TIMESTAMP"} {
			require.Contains(t, statement, field)
		}
		require.Contains(t, statement, "LIMIT")
		require.Contains(t, statement, "ORDER BY")
	}
}
