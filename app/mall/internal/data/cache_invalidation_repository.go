package data

import (
	"context"
	"fmt"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
)

type CacheInvalidationRepo struct {
	data *Data
	tx   biz.TxManager
	log  *log.Helper
}

func NewCacheInvalidationRepo(data *Data, tx biz.TxManager, logger log.Logger) *CacheInvalidationRepo {
	return &CacheInvalidationRepo{data: data, tx: tx, log: log.NewHelper(logger)}
}

var _ biz.CacheInvalidationRepo = (*CacheInvalidationRepo)(nil)

// FlushCacheInvalidations removes up to limit pending rows in one batch and
// then up to limit expired rows. It returns how many rows it removed: a full
// count tells the caller that more rows are waiting. Expired rows are pruned
// in both modes so a backlog older than a day cannot grow without bound.
func (r *CacheInvalidationRepo) FlushCacheInvalidations(ctx context.Context, limit int32) (int, error) {
	if limit < 1 || limit > 1000 {
		return 0, fmt.Errorf("cache invalidation batch must be between 1 and 1000")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	removed := 0
	if r.data.rdb != nil {
		count, err := r.flush(ctx, limit)
		if err != nil {
			return 0, err
		}
		removed += count
	}
	// Keep recent records for peers still serving cached projections.
	pruned, err := r.data.DB(ctx).PruneExpiredCacheInvalidations(ctx, limit)
	if err != nil {
		return 0, err
	}
	return removed + int(pruned), nil
}

// The row locks are held until Redis acknowledges the batch. A failed update or
// database commit leaves the batch retryable.
func (r *CacheInvalidationRepo) flush(ctx context.Context, limit int32) (int, error) {
	count := 0
	err := r.tx.InTx(ctx, func(ctx context.Context) error {
		q := r.data.DB(ctx)
		rows, err := q.LockCacheInvalidations(ctx, limit)
		if err != nil || len(rows) == 0 {
			return err
		}
		batch := newCacheInvalidation(ctx, r.data.rdb, r.log)
		ids := make([]int64, len(rows))
		for i, row := range rows {
			ids[i] = row.ID
			batch.add(row.GenerationKeys, nil)
		}
		if err := batch.flush(); err != nil {
			return err
		}
		if err := q.DeleteCacheInvalidations(ctx, ids); err != nil {
			return err
		}
		count = len(rows)
		return nil
	})
	return count, err
}
