package job

import (
	"context"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/observability"
	"github.com/riverqueue/river"
)

const (
	cacheInvalidationBatch = 1000
	// cacheFlushBudget keeps one run below River's JobTimeout. The periodic job
	// is re-enqueued every ten seconds, so an unfinished backlog continues then.
	cacheFlushBudget = 50 * time.Second
)

type CacheInvalidationWorker struct {
	river.WorkerDefaults[biz.CacheInvalidationArgs]
	repo   biz.CacheInvalidationRepo
	budget time.Duration
}

func NewCacheInvalidationWorker(repo biz.CacheInvalidationRepo) *CacheInvalidationWorker {
	return &CacheInvalidationWorker{repo: repo, budget: cacheFlushBudget}
}

// Work drains the outbox until a batch comes back short. A single batch per
// run capped recovery at 100 rows per second cluster-wide; anything above that
// grew the table for as long as the writes kept coming.
func (w *CacheInvalidationWorker) Work(ctx context.Context, _ *river.Job[biz.CacheInvalidationArgs]) error {
	runCtx, cancel := context.WithTimeout(ctx, w.budget)
	defer cancel()
	total := 0
	for {
		count, err := w.repo.FlushCacheInvalidations(runCtx, cacheInvalidationBatch)
		if err != nil {
			// A batch cut short by our own budget stays in the outbox; a real
			// failure or the caller's shutdown still fails the job.
			if runCtx.Err() != nil && ctx.Err() == nil {
				break
			}
			observability.CacheRecovery(ctx, "failed", 1)
			return err
		}
		total += count
		if count < cacheInvalidationBatch {
			break
		}
	}
	observability.CacheRecovery(ctx, "recovered", int64(total))
	return nil
}
