//go:build integration

package data

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestCachelessWorkerLeavesInvalidationsForCachedPeersIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	_, err := f.pool.Exec(f.ctx, `DELETE FROM cache_invalidations`)
	require.NoError(t, err)
	products := NewProductRepo(f.data, f.tx, log.DefaultLogger)
	original, _, err := products.ListProductPage(f.ctx, 0, f.categoryID, false, 20, 0)
	require.NoError(t, err)
	require.Len(t, original, 1)

	_, err = f.pool.Exec(f.ctx, `UPDATE products SET stock=stock-1 WHERE id=$1`, f.productID)
	require.NoError(t, err)
	databaseOnly := *f.data
	databaseOnly.rdb = nil
	count, err := NewCacheInvalidationRepo(&databaseOnly, f.tx, log.DefaultLogger).FlushCacheInvalidations(f.ctx, 1000)
	require.NoError(t, err)
	require.Zero(t, count)
	stale, _, err := products.ListProductPage(f.ctx, 0, f.categoryID, false, 20, 0)
	require.NoError(t, err)
	require.Equal(t, original[0].Stock, stale[0].Stock)

	count, err = NewCacheInvalidationRepo(f.data, f.tx, log.DefaultLogger).FlushCacheInvalidations(f.ctx, 1000)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	fresh, _, err := products.ListProductPage(f.ctx, 0, f.categoryID, false, 20, 0)
	require.NoError(t, err)
	require.Equal(t, original[0].Stock-1, fresh[0].Stock)
}

func TestCachelessWorkerPrunesOnlyExpiredInvalidationsInBatchesIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	_, err := f.pool.Exec(f.ctx, `DELETE FROM cache_invalidations`)
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `INSERT INTO cache_invalidations (generation_keys, created_at)
		SELECT ARRAY['product:list:gen'], statement_timestamp() - make_interval(hours => age)
		FROM unnest(ARRAY[48, 47, 46, 23]) AS age`)
	require.NoError(t, err)
	var oldest int64
	tx, err := f.pool.Begin(f.ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(f.ctx) }()
	require.NoError(t, tx.QueryRow(f.ctx, `SELECT id FROM cache_invalidations ORDER BY created_at LIMIT 1 FOR UPDATE`).Scan(&oldest))
	staleIDs := func() []int64 {
		t.Helper()
		var ids []int64
		require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT COALESCE(array_agg(id ORDER BY created_at), '{}') FROM cache_invalidations WHERE created_at < statement_timestamp() - INTERVAL '24 hours'`).Scan(&ids))
		return ids
	}
	initial := staleIDs()
	require.Len(t, initial, 3)
	databaseOnly := *f.data
	databaseOnly.rdb = nil
	recovery := NewCacheInvalidationRepo(&databaseOnly, f.tx, log.DefaultLogger)
	count, err := recovery.FlushCacheInvalidations(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 1, count, "a pruned expired row counts as drain progress, so the worker keeps going")
	require.Equal(t, []int64{oldest, initial[2]}, staleIDs(), "skip the locked row and remove just one expired row")
	require.NoError(t, tx.Rollback(f.ctx))
	_, err = recovery.FlushCacheInvalidations(f.ctx, 2)
	require.NoError(t, err)
	require.Empty(t, staleIDs())
	var remaining int
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM cache_invalidations`).Scan(&remaining))
	require.Equal(t, 1, remaining, "a cached peer still gets the recent record")
}

func TestShippingAddressOutboxRecoversDefaultSwitchAndDeleteIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	addresses := NewShippingAddressRepo(f.data, f.tx, log.DefaultLogger)
	require.NoError(t, addresses.SetDefaultShippingAddress(f.ctx, f.addressID, f.userID))
	second, err := addresses.CreateShippingAddress(f.ctx, f.userID, "second receiver", "phone-hash", shippingCipher(t, "13800138000"), "p", "c", "d", "second detail", "", false)
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `DELETE FROM cache_invalidations`)
	require.NoError(t, err)

	readDefault := func(id int64) bool {
		t.Helper()
		address, err := addresses.GetShippingAddress(f.ctx, id, f.userID)
		require.NoError(t, err)
		return address.IsDefault
	}
	list := func() []biz.ShippingAddress {
		t.Helper()
		rows, err := addresses.ListShippingAddressesByUser(f.ctx, f.userID, 20, 0)
		require.NoError(t, err)
		return rows
	}
	require.True(t, readDefault(f.addressID))
	require.False(t, readDefault(second.ID))
	require.Len(t, list(), 2)
	failedRedis := redis.NewClient(&redis.Options{Addr: f.rdb.Options().Addr, DB: 15})
	require.NoError(t, failedRedis.Close())
	failedData := *f.data
	failedData.rdb = failedRedis
	failedAddresses := NewShippingAddressRepo(&failedData, f.tx, log.DefaultLogger)
	recovery := NewCacheInvalidationRepo(f.data, f.tx, log.DefaultLogger)

	require.NoError(t, failedAddresses.SetDefaultShippingAddress(f.ctx, second.ID, f.userID))
	require.True(t, readDefault(f.addressID), "failed fast path leaves the old cache entry")
	require.False(t, readDefault(second.ID))
	count, err := recovery.FlushCacheInvalidations(f.ctx, 1000)
	require.NoError(t, err)
	require.Equal(t, 2, count, "both changed address rows have durable invalidations")
	require.False(t, readDefault(f.addressID))
	require.True(t, readDefault(second.ID))
	rows := list()
	require.Len(t, rows, 2)
	require.Equal(t, second.ID, rows[0].ID, "the recovered list shows the new default first")

	require.NoError(t, failedAddresses.DeleteShippingAddress(f.ctx, second.ID, f.userID))
	require.True(t, readDefault(second.ID), "the cached copy still exists before recovery")
	count, err = recovery.FlushCacheInvalidations(f.ctx, 1000)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	_, err = addresses.GetShippingAddress(f.ctx, second.ID, f.userID)
	require.ErrorIs(t, err, biz.ErrShippingAddressNotFound)
	rows = list()
	require.Len(t, rows, 1)
	require.Equal(t, f.addressID, rows[0].ID)
}

func TestReviewCacheInvalidationRecoveryIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	orderID, paymentID := fulfillmentOrder(t, f)
	payments := NewPaymentRepo(f.data, f.tx, log.DefaultLogger)
	products := NewProductRepo(f.data, f.tx, log.DefaultLogger)
	orders := NewOrderRepo(f.data, f.tx, log.DefaultLogger)
	payment, err := payments.GetPayment(f.ctx, paymentID)
	require.NoError(t, err)
	_, refund, err := payments.PreparePaymentRefund(f.ctx, paymentID, payment.OutTradeNo+"-recovery")
	require.NoError(t, err)
	_, err = products.GetProduct(f.ctx, f.productID)
	require.NoError(t, err)
	_, _, err = products.ListProductPage(f.ctx, 0, f.categoryID, false, 20, 0)
	require.NoError(t, err)
	loaders := orderProjectionLoaders(orders, f.userID, f.merchantID)
	for _, load := range loaders {
		rows, err := load(f.ctx)
		require.NoError(t, err)
		require.Len(t, rows, 1)
	}
	_, err = payments.GetPayment(f.ctx, paymentID)
	require.NoError(t, err)
	// Isolate this mutation from seed events; the suite uses a dedicated DB.
	_, err = f.pool.Exec(f.ctx, `DELETE FROM cache_invalidations`)
	require.NoError(t, err)
	failedRedis := redis.NewClient(&redis.Options{Addr: f.rdb.Options().Addr, DB: 15})
	require.NoError(t, failedRedis.Close())
	failedData := *f.data
	failedData.rdb = failedRedis
	require.NoError(t, NewPaymentRepo(&failedData, f.tx, log.DefaultLogger).ApplyPaymentRefund(f.ctx, paymentID, refund.ID))
	stale, err := loaders["buyer ongoing"](f.ctx)
	require.NoError(t, err)
	require.Len(t, stale, 1, "the warmed projection demonstrates the failed Redis write")
	require.Equal(t, orderID, stale[0].ID)
	for _, load := range loaders {
		rows, err := load(f.ctx)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, biz.OrderStatusPaid, rows[0].Status, "all six cached projections remain stale until recovery")
	}
	var pending int
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM cache_invalidations`).Scan(&pending))
	require.GreaterOrEqual(t, pending, 3, "payment/order/stock changes have durable targets")
	count, err := NewCacheInvalidationRepo(&failedData, f.tx, log.DefaultLogger).FlushCacheInvalidations(f.ctx, 1000)
	require.Error(t, err)
	require.Zero(t, count)
	var retained int
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM cache_invalidations`).Scan(&retained))
	require.Equal(t, pending, retained)
	recovery := NewCacheInvalidationRepo(f.data, f.tx, log.DefaultLogger)
	count, err = recovery.FlushCacheInvalidations(f.ctx, 1000)
	require.NoError(t, err)
	require.Equal(t, pending, count)
	page, err := loaders["buyer ongoing"](f.ctx)
	require.NoError(t, err)
	require.Empty(t, page)
	for name, load := range loaders {
		rows, err := load(f.ctx)
		require.NoError(t, err)
		if name == "buyer ongoing" || name == "merchant ongoing" || name == "admin ongoing" {
			require.Empty(t, rows, name)
		} else {
			require.Len(t, rows, 1, name)
			require.Equal(t, biz.OrderStatusRefunded, rows[0].Status, name)
		}
	}
	product, err := products.GetProduct(f.ctx, f.productID)
	require.NoError(t, err)
	require.EqualValues(t, 100, product.Stock)
	category, _, err := products.ListProductPage(f.ctx, 0, f.categoryID, false, 20, 0)
	require.NoError(t, err)
	require.EqualValues(t, 100, category[0].Stock)
	payment, err = payments.GetPayment(f.ctx, paymentID)
	require.NoError(t, err)
	require.Equal(t, biz.PaymentStatusRefunded, payment.Status)
	count, err = recovery.FlushCacheInvalidations(f.ctx, 1000)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestReviewCacheOutboxRollbackAndConcurrentDrainIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	_, err := f.pool.Exec(f.ctx, `DELETE FROM cache_invalidations`)
	require.NoError(t, err)
	wantErr := errors.New("abort mutation")
	err = f.tx.InTx(f.ctx, func(ctx context.Context) error {
		_, err := pgTxFromContext(ctx).Exec(ctx, `UPDATE products SET stock=stock-1 WHERE id=$1`, f.productID)
		if err != nil {
			return err
		}
		return wantErr
	})
	require.ErrorIs(t, err, wantErr)
	var pending int
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM cache_invalidations`).Scan(&pending))
	require.Zero(t, pending, "rollback includes the database-triggered outbox fact")
	// Simulate a commit followed by immediate process death: no repository or
	// after-commit invalidation runs, yet its targets remain recoverable.
	_, err = f.pool.Exec(f.ctx, `UPDATE products SET stock=stock-1 WHERE id=$1`, f.productID)
	require.NoError(t, err)
	for range 19 {
		_, err = f.pool.Exec(f.ctx, `UPDATE products SET name=name WHERE id=$1`, f.productID)
		require.NoError(t, err)
	}
	type result struct {
		count int
		err   error
	}
	results := make(chan result, 4)
	start := make(chan struct{})
	for range 4 {
		go func() {
			<-start
			count, err := NewCacheInvalidationRepo(f.data, f.tx, log.DefaultLogger).FlushCacheInvalidations(f.ctx, 5)
			results <- result{count, err}
		}()
	}
	close(start)
	total := 0
	for range 4 {
		res := <-results
		require.NoError(t, res.err)
		total += res.count
	}
	require.Equal(t, 20, total, "SKIP LOCKED drainers each acknowledge their own rows")
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM cache_invalidations`).Scan(&pending))
	require.Zero(t, pending)
	gen, err := f.rdb.Get(f.ctx, "product:list:gen").Int64()
	require.NoError(t, err)
	require.EqualValues(t, 4, gen, "each five-row batch deduplicates its global list target")
	ctx, cancel := context.WithTimeout(f.ctx, time.Nanosecond)
	defer cancel()
	_, err = NewCacheInvalidationRepo(f.data, f.tx, log.DefaultLogger).FlushCacheInvalidations(ctx, 1000)
	require.Error(t, err)
}
