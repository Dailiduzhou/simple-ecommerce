package data

import (
	"context"

	"github.com/go-kratos/kratos/v2/log"
	"github.com/redis/go-redis/v9"
)

func invalidateProductLists(ctx context.Context, data *Data, logger *log.Helper, categoryIDs ...int64) {
	keys := []string{"product:list:gen"}
	for _, id := range categoryIDs {
		if id > 0 {
			keys = append(keys, redisKey("product", "category", id, "gen"))
		}
	}
	scheduleCacheInvalidation(ctx, data.rdb, logger, keys, nil)
}

// Reload categories after a stock restoration commits.
func invalidateProductCachesForOrder(ctx context.Context, data *Data, logger *log.Helper, orderID int64) {
	if data.rdb == nil {
		return
	}
	if _, batched := ctx.Value(cacheInvalidationBatchKey{}).(map[*redis.Client]*redisCacheInvalidation); !batched {
		batchCacheInvalidations(ctx, func(ctx context.Context) { invalidateProductCachesForOrder(ctx, data, logger, orderID) })
		return
	}
	categories, err := data.q.ListOrderProductCacheTargets(ctx, orderID)
	if err != nil {
		logger.WithContext(ctx).Errorw("msg", "load product cache targets failed", "order_id", orderID, "error", err)
		return
	}
	invalidateProductLists(ctx, data, logger, categories...)
}
