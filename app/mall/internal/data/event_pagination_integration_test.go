//go:build integration

package data

import (
	"testing"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	"github.com/stretchr/testify/require"
)

func TestEventPaginationBreaksStartTimeTiesIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	// An isolated, rolled-back transaction limits the results to this test's
	// rows, even if another fixture left an event in the disposable database.
	tx, err := f.pool.Begin(f.ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(f.ctx) }()
	_, err = tx.Exec(f.ctx, `DELETE FROM events`)
	require.NoError(t, err)
	expected := make([]int64, 8)
	for i := range expected {
		err := tx.QueryRow(f.ctx, `INSERT INTO events (name, start_at, end_at)
			VALUES ($1, CURRENT_TIMESTAMP + INTERVAL '1 day', CURRENT_TIMESTAMP + INTERVAL '2 days') RETURNING id`, f.prefix).Scan(&expected[i])
		require.NoError(t, err)
	}
	// Physically rewrite the first inserted event to expose reliance on heap
	// order when PostgreSQL sorts by the tied timestamp alone.
	_, err = tx.Exec(f.ctx, `UPDATE events SET name = 'rewritten' WHERE id=$1`, expected[0])
	require.NoError(t, err)
	q := db.New(tx)
	for name, list := range map[string]func(int32) ([]db.Event, error){
		"all": func(offset int32) ([]db.Event, error) {
			return q.ListEvents(f.ctx, db.ListEventsParams{Limit: 4, Offset: offset})
		},
		"status": func(offset int32) ([]db.Event, error) {
			return q.ListEventsByStatus(f.ctx, db.ListEventsByStatusParams{Status: 0, Limit: 4, Offset: offset})
		},
		"upcoming": func(offset int32) ([]db.Event, error) {
			return q.ListUpcomingEvents(f.ctx, db.ListUpcomingEventsParams{Limit: 4, Offset: offset})
		},
	} {
		t.Run(name, func(t *testing.T) {
			var ids []int64
			for _, offset := range []int32{0, 4} {
				rows, err := list(offset)
				require.NoError(t, err)
				require.Len(t, rows, 4)
				for _, row := range rows {
					ids = append(ids, row.ID)
				}
			}
			require.Equal(t, expected, ids)
		})
	}
}
