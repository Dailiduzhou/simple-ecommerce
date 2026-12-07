//go:build integration

package data

import (
	"testing"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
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
