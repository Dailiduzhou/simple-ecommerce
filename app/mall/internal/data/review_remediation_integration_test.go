//go:build integration

package data

import (
	"testing"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/job"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/require"
)

// One scheduled run every ten seconds must drain a backlog of any size, and
// expired rows disappear in the cached mode as well. A single batch per run
// capped recovery at 100 rows per second cluster-wide.
func TestCacheInvalidationRunDrainsABigBacklogIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	_, err := f.pool.Exec(f.ctx, `DELETE FROM cache_invalidations`)
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `INSERT INTO cache_invalidations (generation_keys, created_at)
		SELECT ARRAY['product:list:gen'], statement_timestamp() - INTERVAL '2 hours'
		FROM generate_series(1, 2500)`)
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `INSERT INTO cache_invalidations (generation_keys, created_at)
		VALUES (ARRAY['product:list:gen'], statement_timestamp() - INTERVAL '30 hours'),
		       (ARRAY['product:list:gen'], statement_timestamp() - INTERVAL '40 hours')`)
	require.NoError(t, err)
	require.NoError(t, f.rdb.Del(f.ctx, "product:list:gen").Err())

	worker := job.NewCacheInvalidationWorker(NewCacheInvalidationRepo(f.data, f.tx, log.DefaultLogger))
	require.NoError(t, worker.Work(f.ctx, &river.Job[biz.CacheInvalidationArgs]{}))

	var remaining int
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM cache_invalidations`).Scan(&remaining))
	require.Zero(t, remaining, "2500 pending and 2 expired rows must all be gone after one run")
	generation, err := f.rdb.Get(f.ctx, "product:list:gen").Int64()
	require.NoError(t, err)
	require.EqualValues(t, 3, generation, "three flush batches each bump the deduplicated target once")
}

// Provider retries of a callback whose amount or currency does not match carry
// no River job, so the job-id index cannot deduplicate them: one open row per
// payment and reason absorbs every retry until it is resolved.
func TestReconciliationFailuresWithoutJobDeduplicateIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	_, paymentID, _ := f.seedPayment(t, biz.PaymentStatusPending)
	q := db.New(f.pool)
	open := func(reason string) (int, int32) {
		t.Helper()
		var count int
		var attempt int32
		require.NoError(t, f.pool.QueryRow(f.ctx,
			`SELECT count(*), COALESCE(max(attempt), 0) FROM payment_reconciliation_failures WHERE payment_id=$1 AND reason=$2 AND resolved_at IS NULL`,
			paymentID, reason).Scan(&count, &attempt))
		return count, attempt
	}
	for attempt := 1; attempt <= 8; attempt++ {
		require.NoError(t, createReconciliationFailure(f.ctx, q, biz.ReconciliationFailure{
			PaymentID: paymentID, Provider: f.provider, Attempt: attempt, Reason: "amount_mismatch", LastError: "amount differs",
		}))
	}
	count, attempt := open("amount_mismatch")
	require.Equal(t, 1, count, "eight retries must leave one open row")
	require.Equal(t, int32(8), attempt, "the row keeps the latest attempt")

	require.NoError(t, createReconciliationFailure(f.ctx, q, biz.ReconciliationFailure{
		PaymentID: paymentID, Provider: f.provider, Reason: "currency_mismatch",
	}))
	count, _ = open("currency_mismatch")
	require.Equal(t, 1, count, "a different reason is a different review case")

	_, err := f.pool.Exec(f.ctx, `UPDATE payment_reconciliation_failures SET resolved_at=clock_timestamp() WHERE payment_id=$1`, paymentID)
	require.NoError(t, err)
	require.NoError(t, createReconciliationFailure(f.ctx, q, biz.ReconciliationFailure{
		PaymentID: paymentID, Provider: f.provider, Reason: "amount_mismatch",
	}))
	count, _ = open("amount_mismatch")
	require.Equal(t, 1, count, "a failure after resolution opens a new case instead of reopening the old row")

	// Failures that do carry a job keep the per-job row they always had.
	first, second := int64(901), int64(902)
	for _, jobID := range []int64{first, first, second} {
		require.NoError(t, createReconciliationFailure(f.ctx, q, biz.ReconciliationFailure{
			PaymentID: paymentID, Provider: f.provider, Reason: "job_exhausted", Attempt: 25, RiverJobID: &jobID,
		}))
	}
	var jobRows int
	require.NoError(t, f.pool.QueryRow(f.ctx,
		`SELECT count(*) FROM payment_reconciliation_failures WHERE payment_id=$1 AND river_job_id IS NOT NULL`, paymentID).Scan(&jobRows))
	require.Equal(t, 2, jobRows, "one row per discarded job, retries of a job update it")
}
