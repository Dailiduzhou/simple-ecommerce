//go:build integration

package data

import (
	"testing"
	"time"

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
	for name, list := range map[string]func(int32) ([]db.ScheduledEvent, error){
		"all": func(offset int32) ([]db.ScheduledEvent, error) {
			return q.ListEvents(f.ctx, db.ListEventsParams{Limit: 4, Offset: offset})
		},
		"status": func(offset int32) ([]db.ScheduledEvent, error) {
			return q.ListEventsByStatus(f.ctx, db.ListEventsByStatusParams{Status: 0, Limit: 4, Offset: offset})
		},
		"upcoming": func(offset int32) ([]db.ScheduledEvent, error) {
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

func TestEventScheduleAndManualStatusIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	tx, err := f.pool.Begin(f.ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(f.ctx) }()
	ctx := WithQuerier(f.ctx, db.New(tx), tx)
	_, err = tx.Exec(ctx, "DELETE FROM events")
	require.NoError(t, err)
	var now time.Time
	require.NoError(t, tx.QueryRow(ctx, "SELECT statement_timestamp()").Scan(&now))
	repo := NewEventRepo(f.data)
	var ids []int64
	for status := int32(0); status < 3; status++ {
		start := now.Add(time.Duration(1-2*status) * time.Hour)
		event, err := repo.CreateEvent(ctx, f.prefix, 0, nil, nil, "", start, start.Add(2*time.Hour))
		require.NoError(t, err)
		require.EqualValues(t, status, event.Status)
		ids = append(ids, event.ID)
	}
	for phase, id := range ids {
		event, err := repo.GetEvent(ctx, id)
		require.NoError(t, err)
		require.EqualValues(t, phase, event.Status)
		status := int32(phase)
		page, err := repo.ListEvents(ctx, &status, 10, 0)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.Equal(t, id, page[0].ID)
	}
	require.Error(t, repo.UpdateEventStatus(ctx, ids[2], 1))
	require.NoError(t, repo.UpdateEventStatus(ctx, ids[0], 1))
	require.NoError(t, repo.UpdateEventStatus(ctx, ids[0], 2))
	ended, err := repo.GetEvent(ctx, ids[0])
	require.NoError(t, err)
	require.EqualValues(t, 2, ended.Status)
	rescheduled, err := repo.UpdateEvent(ctx, ids[0], f.prefix, nil, nil, "", now.Add(2*time.Hour), now.Add(3*time.Hour))
	require.NoError(t, err)
	require.Zero(t, rescheduled.Status)
}
