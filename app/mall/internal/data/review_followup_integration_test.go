//go:build integration

package data

import (
	"context"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	"github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/require"
)

func TestProductCreationRequiresMerchantRoleIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	products := biz.NewProductUsecase(NewProductRepo(f.data, f.tx, log.DefaultLogger), log.DefaultLogger)
	admin := biz.Actor{ID: f.userID, Role: biz.RoleAdmin}
	create := func(merchantID int64) (*biz.Product, error) {
		return products.CreateProduct(f.ctx, admin, merchantID, f.categoryID, "test product", "10.00", "1", 1, 1, biz.MediaInfo{}, nil, "")
	}
	_, err := create(f.userID)
	require.Equal(t, "PRODUCT_MERCHANT_ROLE_INVALID", errors.Reason(err))
	_, err = create(1 << 62)
	require.Equal(t, "PRODUCT_MERCHANT_NOT_FOUND", errors.Reason(err))
	var total int64
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM products WHERE category_id=$1`, f.categoryID).Scan(&total))
	require.EqualValues(t, 1, total, "rejected attempts must not insert a product")
	p, err := create(f.merchantID)
	require.NoError(t, err)
	require.Equal(t, f.merchantID, p.MerchantID)
}

type catalogueSnapshotHook struct {
	db.Querier
	afterList func()
}

func (q catalogueSnapshotHook) ListProductsByCategory(ctx context.Context, args db.ListProductsByCategoryParams) ([]db.Product, error) {
	rows, err := q.Querier.ListProductsByCategory(ctx, args)
	q.afterList()
	return rows, err
}

func (q catalogueSnapshotHook) ListOrdersByUser(ctx context.Context, args db.ListOrdersByUserParams) ([]db.Order, error) {
	rows, err := q.Querier.ListOrdersByUser(ctx, args)
	q.afterList()
	return rows, err
}

type pageHookTx struct {
	biz.TxManager
	afterList func()
}

func (tx pageHookTx) InTxSnapshot(ctx context.Context, fn func(context.Context) error) error {
	return tx.TxManager.InTxSnapshot(ctx, func(ctx context.Context) error {
		return fn(WithQuerier(ctx, catalogueSnapshotHook{querierFromContext(ctx, nil), tx.afterList}, pgTxFromContext(ctx)))
	})
}

func TestPaginationCountAndItemsShareSnapshotAndCacheIntegration(t *testing.T) {
	t.Run("products including an empty page", func(t *testing.T) {
		f := newCorrectnessFixture(t)
		// Disable Redis on this first read to prove an intervening commit cannot
		// affect the count. The requested offset excludes the only existing row.
		uncached := *f.data
		uncached.rdb = nil
		products := NewProductRepo(&uncached, pageHookTx{f.tx, func() {
			_, err := f.pool.Exec(f.ctx, `INSERT INTO products(merchant_id,category_id,name,stock,status) VALUES($1,$2,'concurrent',1,1)`, f.merchantID, f.categoryID)
			require.NoError(t, err)
		}}, log.DefaultLogger)
		page, total, err := products.ListProductPage(f.ctx, f.merchantID, f.categoryID, false, 1, 1)
		require.NoError(t, err)
		require.Empty(t, page)
		require.EqualValues(t, 1, total)
		products = NewProductRepo(f.data, f.tx, log.DefaultLogger)
		page, total, err = products.ListProductPage(f.ctx, f.merchantID, f.categoryID, false, 1, 1)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.EqualValues(t, 2, total)
	})
	t.Run("orders across an insertion and cache invalidation", func(t *testing.T) {
		f := newCorrectnessFixture(t)
		uncached := *f.data
		uncached.rdb = nil
		orders := NewOrderRepo(&uncached, pageHookTx{f.tx, func() {
			f.seedPayment(t, biz.PaymentStatusPending)
		}}, log.DefaultLogger)
		req := biz.ListOrdersReq{UserID: f.userID, Limit: 20}
		page, total, err := orders.ListOrderPage(f.ctx, req)
		require.NoError(t, err)
		require.Empty(t, page)
		require.Zero(t, total)

		orders = NewOrderRepo(f.data, f.tx, log.DefaultLogger)
		page, total, err = orders.ListOrderPage(f.ctx, req)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.EqualValues(t, 1, total)
		f.seedPayment(t, biz.PaymentStatusPending)
		page, total, err = orders.ListOrderPage(f.ctx, req)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.EqualValues(t, 1, total, "a cached page must also use its cached total")
		bumpCacheGeneration(f.ctx, f.rdb, log.NewHelper(log.DefaultLogger), redisKey("order", "user", f.userID, "gen"))
		page, total, err = orders.ListOrderPage(f.ctx, req)
		require.NoError(t, err)
		require.Len(t, page, 2)
		require.EqualValues(t, 2, total)
	})
}

type productLockHook struct {
	db.Querier
	id     int64
	locked chan<- struct{}
	resume <-chan struct{}
}

func (q productLockHook) GetProductForOrder(ctx context.Context, id int64) (db.Product, error) {
	p, err := q.Querier.GetProductForOrder(ctx, id)
	if err == nil && id == q.id {
		close(q.locked)
		select {
		case <-q.resume:
		case <-ctx.Done():
			return db.Product{}, ctx.Err()
		}
	}
	return p, err
}

type stockLockHookTx struct {
	biz.TxManager
	checkout *productLockHook
	pid      chan<- int32
}

func (tx stockLockHookTx) InTx(ctx context.Context, fn func(context.Context) error) error {
	return tx.TxManager.InTx(ctx, func(ctx context.Context) error {
		if tx.pid != nil {
			var pid int32
			if err := pgTxFromContext(ctx).QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				return err
			}
			tx.pid <- pid
		}
		if tx.checkout != nil {
			q := *tx.checkout
			q.Querier = querierFromContext(ctx, nil)
			ctx = WithQuerier(ctx, q, pgTxFromContext(ctx))
		}
		return fn(ctx)
	})
}

func TestMultiProductCheckoutAndCancellationUseSameLockOrderIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	var upper int64
	require.NoError(t, f.pool.QueryRow(f.ctx, `INSERT INTO products(merchant_id,category_id,name,price_minor,stock,status) VALUES($1,$2,'second',12345,100,1) RETURNING id`, f.merchantID, f.categoryID).Scan(&upper))
	require.Greater(t, upper, f.productID)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	mq := NewPaymentMQRepo(f.riverClient, log.DefaultLogger)
	newOrders := func(tx biz.TxManager) *OrderRepo {
		return NewOrderRepoWithJobs(f.data, tx, mq, integrationAuthConfig(), log.DefaultLogger)
	}
	makeOrder := func(repo *OrderRepo, suffix string, quantity int32) (biz.Order, error) {
		return repo.CreateOrder(ctx, biz.CreateOrderArgs{UserID: f.userID, AddressID: f.addressID,
			OutTradeNo: f.prefix + suffix, IdempotencyKey: f.prefix + suffix, RequestHash: f.prefix,
			Currency: "CNY", Items: []biz.OrderItemInput{{ProductID: upper, Quantity: quantity}, {ProductID: f.productID, Quantity: quantity}}})
	}
	original, err := makeOrder(newOrders(f.tx), "_first", 3)
	require.NoError(t, err)
	locked, resume := make(chan struct{}), make(chan struct{})
	pid := make(chan int32, 1)
	checkedOut, cancelled := make(chan error, 1), make(chan error, 1)
	checkout := newOrders(stockLockHookTx{TxManager: f.tx, checkout: &productLockHook{id: f.productID, locked: locked, resume: resume}})
	go func() { _, err := makeOrder(checkout, "_second", 2); checkedOut <- err }()
	select {
	case <-locked:
	case err := <-checkedOut:
		t.Fatalf("checkout did not lock first product: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	rollback := newOrders(stockLockHookTx{TxManager: f.tx, pid: pid})
	go func() { cancelled <- rollback.CancelOrderByUser(ctx, original.ID, f.userID) }()
	var restorePID int32
	select {
	case restorePID = <-pid:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.Eventually(t, func() bool {
		var blocked bool
		err := f.pool.QueryRow(ctx, `SELECT cardinality(pg_blocking_pids($1)) > 0`, restorePID).Scan(&blocked)
		return err == nil && blocked
	}, 3*time.Second, 10*time.Millisecond, "restoration must overlap checkout's product locks")
	close(resume)
	require.NoError(t, <-checkedOut)
	require.NoError(t, <-cancelled)
	require.NoError(t, newOrders(f.tx).CancelOrderByUser(ctx, original.ID, f.userID), "retry cannot restore twice")
	for _, id := range []int64{f.productID, upper} {
		var stock int32
		require.NoError(t, f.pool.QueryRow(ctx, `SELECT stock FROM products WHERE id=$1`, id).Scan(&stock))
		require.EqualValues(t, 98, stock)
	}
}
