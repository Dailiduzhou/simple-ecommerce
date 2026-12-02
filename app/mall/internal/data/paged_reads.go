package data

import (
	"context"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
)

type pageResult[T any] struct {
	Items []T
	Total int64
}

// A cache entry has one generation for the entire response. On a miss, the
// page, count (including empty pages), and any item details share a snapshot.
func loadSnapshotPage[T any](ctx context.Context, d *Data, tx biz.TxManager, logger *log.Helper, key string, items func(context.Context) ([]T, error), count func(context.Context) (int64, error)) ([]T, int64, error) {
	result, err := cacheAside(ctx, d, logger, key, func(ctx context.Context, key string) (pageResult[T], error) {
		return readJSONCache[pageResult[T]](ctx, d, key)
	}, func(ctx context.Context, key string, result pageResult[T]) {
		writeJSONCache(ctx, d, logger, key, result, cacheTTL())
	}, func() (pageResult[T], error) {
		var result pageResult[T]
		err := tx.InTxSnapshot(ctx, func(ctx context.Context) error {
			var err error
			result.Items, err = items(ctx)
			if err != nil {
				return err
			}
			result.Total, err = count(ctx)
			return err
		})
		return result, err
	})
	if err != nil {
		return nil, 0, err
	}
	return result.Items, result.Total, nil
}

func (r *ProductRepo) ListProductPage(ctx context.Context, merchantID, categoryID int64, limit, offset int32) ([]biz.Product, int64, error) {
	genKey := "product:list:gen"
	items := func(ctx context.Context) ([]biz.Product, error) {
		return r.ListProducts(ctx, merchantID, limit, offset)
	}
	if categoryID > 0 {
		genKey = redisKey("product", "category", categoryID, "gen")
		items = func(ctx context.Context) ([]biz.Product, error) {
			return r.ListProductsByCategory(ctx, merchantID, categoryID, limit, offset)
		}
	}
	version := readCacheGeneration(ctx, r.data.rdb, r.log, genKey)
	key := generationCacheKey(version, redisKey("product", "page", merchantID, categoryID, version.generation, limit, offset))
	return loadSnapshotPage(ctx, r.data, r.tx, r.log, key, items, func(ctx context.Context) (int64, error) {
		return r.CountProducts(ctx, merchantID, categoryID)
	})
}

func (r *OrderRepo) ListOrderPage(ctx context.Context, req biz.ListOrdersReq) ([]biz.Order, int64, error) {
	page, err := biz.NewOffsetPage(req.Limit, req.Offset)
	if err != nil {
		return nil, 0, err
	}
	var genKey string
	var items func(context.Context) ([]biz.Order, error)
	var count func(context.Context) (int64, error)
	switch {
	case req.MerchantID > 0:
		genKey = redisKey("order", "merchant", req.MerchantID, "gen")
		items = func(ctx context.Context) ([]biz.Order, error) {
			return r.ListOrdersByMerchant(ctx, req.MerchantID, req.Ongoing, page.Limit, page.Offset)
		}
		count = func(ctx context.Context) (int64, error) {
			return r.CountOrdersByMerchant(ctx, req.MerchantID, req.Ongoing)
		}
	case req.UserID > 0 && req.Ongoing:
		genKey = redisKey("order", "user", "ongoing", req.UserID, "gen")
		items = func(ctx context.Context) ([]biz.Order, error) {
			return r.ListOngoingOrdersByUser(ctx, req.UserID, page.Limit, page.Offset)
		}
		count = func(ctx context.Context) (int64, error) { return r.CountOngoingOrdersByUser(ctx, req.UserID) }
	case req.UserID > 0:
		genKey = redisKey("order", "user", req.UserID, "gen")
		items = func(ctx context.Context) ([]biz.Order, error) {
			return r.ListOrdersByUser(ctx, req.UserID, page.Limit, page.Offset)
		}
		count = func(ctx context.Context) (int64, error) { return r.CountOrdersByUser(ctx, req.UserID) }
	default:
		genKey = "order:all:gen"
		items = func(ctx context.Context) ([]biz.Order, error) {
			return r.ListAllOrders(ctx, req.Ongoing, page.Limit, page.Offset)
		}
		count = func(ctx context.Context) (int64, error) { return r.CountAllOrders(ctx, req.Ongoing) }
	}
	version := readCacheGeneration(ctx, r.data.rdb, r.log, genKey)
	key := generationCacheKey(version, redisKey("order", "page", req.MerchantID, req.UserID, req.Ongoing, version.generation, page.Limit, page.Offset))
	return loadSnapshotPage(ctx, r.data, r.tx, r.log, key, items, count)
}
