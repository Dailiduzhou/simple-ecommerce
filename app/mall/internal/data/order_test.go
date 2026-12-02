package data

import (
	"context"
	stderrors "errors"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	mockdb "github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db/mock"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/golang/mock/gomock"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

type orderTestMQ struct {
	args biz.ExpireOrderArgs
	at   time.Time
	err  error
}

func (m *orderTestMQ) EnqueueExpireOrder(_ context.Context, args biz.ExpireOrderArgs, at time.Time) (*biz.MQJob, error) {
	m.args = args
	m.at = at
	if m.err != nil {
		return nil, m.err
	}
	return &biz.MQJob{ID: 1}, nil
}

func (m *orderTestMQ) EnqueueExpireOrderTx(_ context.Context, args biz.ExpireOrderArgs, at time.Time) (*biz.MQJob, error) {
	m.args = args
	m.at = at
	if m.err != nil {
		return nil, m.err
	}
	return &biz.MQJob{ID: 1}, nil
}

const orderTestMerchantID int64 = 55

func expectOrderAccountLocks(q *mockdb.MockQuerier) {
	gomock.InOrder(
		q.EXPECT().GetProductMerchant(gomock.Any(), int64(3)).Return(orderTestMerchantID, nil),
		q.EXPECT().LockUserForReference(gomock.Any(), int64(42)).Return(int64(42), nil),
		q.EXPECT().LockUserRoleForShare(gomock.Any(), orderTestMerchantID).Return("merchant", nil),
	)
}

func TestOrderRepo_CreateCalculatesDatabasePriceAndSnapshotsAtomically(t *testing.T) {
	expiresAt := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	ctrl := gomock.NewController(t)
	q := mockdb.NewMockQuerier(ctrl)
	redisServer := miniredis.RunT(t)
	q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
	q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{}, pgx.ErrNoRows)
	expectOrderAccountLocks(q)
	q.EXPECT().GetShippingAddressForSnapshot(gomock.Any(), db.GetShippingAddressForSnapshotParams{ID: 9, UserID: 42}).Return(orderTestAddress(t), nil)
	product := db.Product{ID: 3, MerchantID: orderTestMerchantID, Discount: decimal.NewFromInt(1), CategoryID: 7, Name: "server product", PriceMinor: 5000, Stock: 10, Status: 1, CoverImage: []byte(`[{"OssURL":"cover"}]`)}
	q.EXPECT().GetProductForOrder(gomock.Any(), int64(3)).Return(product, nil)
	q.EXPECT().CreateOrder(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, args db.CreateOrderParams) (db.Order, error) {
		require.Equal(t, int64(10000), args.TotalAmountMinor)
		require.Equal(t, "CNY", args.Currency)
		require.Equal(t, float64(60), args.PaymentTimeoutSeconds)
		return db.Order{ID: 1, UserID: args.UserID, AddressID: args.AddressID, TotalAmountMinor: args.TotalAmountMinor, Currency: args.Currency, Status: biz.OrderStatusPendingPayment, OutTradeNo: args.OutTradeNo, ExpiresAt: pgtype.Timestamptz{Time: expiresAt, Valid: true}}, nil
	})
	q.EXPECT().DecrProductStock(gomock.Any(), db.DecrProductStockParams{ID: 3, Stock: 2}).Return(int32(8), nil)
	q.EXPECT().CreateOrderItem(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, args db.CreateOrderItemParams) (db.OrderItem, error) {
		require.Equal(t, int64(5000), args.UnitPriceMinor)
		require.Equal(t, "server product", args.ProductNameSnapshot)
		require.JSONEq(t, string(product.CoverImage), string(args.CoverImageSnapshot))
		return db.OrderItem{OrderID: 1, ProductID: 3}, nil
	})
	d := newTestData(t, q, redisServer)
	mq := &orderTestMQ{}
	repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, mq, orderTestAuth(), log.DefaultLogger)
	order, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
		UserID: 42, AddressID: 9, OutTradeNo: "order_1", Currency: "CNY",
		IdempotencyKey: "checkout-42", RequestHash: "hash", PaymentTimeout: time.Minute,
		Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 2}},
	})
	require.NoError(t, err)
	require.Equal(t, int64(10000), order.TotalAmount)
	require.Equal(t, "server product", order.Items[0].ProductName)
	require.Equal(t, "1", d.rdb.Get(context.Background(), cacheGenerationStorageKey("order:user:42:gen")).Val())
	require.Equal(t, "1", d.rdb.Get(context.Background(), cacheGenerationStorageKey("order:user:ongoing:42:gen")).Val())
	require.Equal(t, "1", d.rdb.Get(context.Background(), cacheGenerationStorageKey("product:category:7:gen")).Val())
	require.Equal(t, biz.ExpireOrderArgs{OrderID: 1}, mq.args)
	require.Equal(t, expiresAt, mq.at)
}

func TestOrderRepo_CreateIdempotency(t *testing.T) {
	t.Run("same request returns existing order without inventory or cache-generation changes", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		existing := db.Order{ID: 7, UserID: 42, AddressID: 9, Status: biz.OrderStatusPendingPayment,
			OutTradeNo: "original-order-no", IdempotencyKey: "checkout-42", RequestHash: "same-hash"}
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), db.GetOrderByUserIdempotencyParams{
			UserID: 42, IdempotencyKey: "checkout-42",
		}).Return(existing, nil)
		q.EXPECT().ListOrderItems(gomock.Any(), int64(7)).Return([]db.OrderItem{{
			OrderID: 7, ProductID: 3, Quantity: 2, UnitPriceMinor: 5000, ProductNameSnapshot: "snapshot",
		}}, nil)
		d := newTestData(t, q, redisServer)
		mq := &orderTestMQ{}
		repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, mq, orderTestAuth(), log.DefaultLogger)

		order, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
			UserID: 42, AddressID: 9, OutTradeNo: "new-unused-order-no", Currency: "CNY",
			IdempotencyKey: "checkout-42", RequestHash: "same-hash", PaymentTimeout: time.Minute,
			Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 2}},
		})

		require.NoError(t, err)
		require.Equal(t, int64(7), order.ID)
		require.Equal(t, "original-order-no", order.OutTradeNo)
		require.Zero(t, mq.args.OrderID)
		require.Equal(t, "", d.rdb.Get(context.Background(), cacheGenerationStorageKey("order:user:42:gen")).Val())
		require.Equal(t, "", d.rdb.Get(context.Background(), "product:list:gen").Val())
	})

	t.Run("same key with a different request hash conflicts", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{RequestHash: "first-hash"}, nil)
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger)

		_, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
			UserID: 42, AddressID: 9, IdempotencyKey: "checkout-42", RequestHash: "second-hash",
		})

		require.ErrorIs(t, err, biz.ErrIdempotencyKeyConflict)
	})
}

func TestOrderRepo_CreateMapsConcurrentConstraintErrors(t *testing.T) {
	t.Run("concurrent idempotency winner is returned", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{}, pgx.ErrNoRows)
		expectOrderAccountLocks(q)
		q.EXPECT().GetShippingAddressForSnapshot(gomock.Any(), gomock.Any()).Return(orderTestAddress(t), nil)
		q.EXPECT().GetProductForOrder(gomock.Any(), int64(3)).Return(db.Product{ID: 3, MerchantID: orderTestMerchantID, Discount: decimal.NewFromInt(1), PriceMinor: 5000, Stock: 10, Status: 1}, nil)
		q.EXPECT().CreateOrder(gomock.Any(), gomock.Any()).Return(db.Order{}, &pgconn.PgError{
			Code: "23505", ConstraintName: "idx_orders_user_idempotency",
		})
		existing := db.Order{ID: 8, UserID: 42, AddressID: 9, OutTradeNo: "winner", RequestHash: "same-hash"}
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(existing, nil)
		q.EXPECT().ListOrderItems(gomock.Any(), int64(8)).Return(nil, nil)
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger)

		order, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
			UserID: 42, AddressID: 9, OutTradeNo: "loser", Currency: "CNY",
			IdempotencyKey: "checkout-42", RequestHash: "same-hash", PaymentTimeout: time.Minute,
			Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 2}},
		})

		require.NoError(t, err)
		require.Equal(t, int64(8), order.ID)
		require.Equal(t, "winner", order.OutTradeNo)
	})

	t.Run("out_trade_no collision is retryable instead of a 500", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{}, pgx.ErrNoRows)
		expectOrderAccountLocks(q)
		q.EXPECT().GetShippingAddressForSnapshot(gomock.Any(), gomock.Any()).Return(orderTestAddress(t), nil)
		q.EXPECT().GetProductForOrder(gomock.Any(), int64(3)).Return(db.Product{ID: 3, MerchantID: orderTestMerchantID, Discount: decimal.NewFromInt(1), PriceMinor: 5000, Stock: 10, Status: 1}, nil)
		q.EXPECT().CreateOrder(gomock.Any(), gomock.Any()).Return(db.Order{}, &pgconn.PgError{
			Code: "23505", ConstraintName: "idx_orders_out_trade_no",
		})
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger)

		_, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
			UserID: 42, AddressID: 9, OutTradeNo: "duplicate", Currency: "CNY",
			IdempotencyKey: "checkout-42", RequestHash: "hash", PaymentTimeout: time.Minute,
			Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 1}},
		})

		require.ErrorIs(t, err, biz.ErrOrderNoCollision)
	})

	t.Run("address deleted before snapshot lock remains a not-found error", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{}, pgx.ErrNoRows)
		expectOrderAccountLocks(q)
		q.EXPECT().GetShippingAddressForSnapshot(gomock.Any(), gomock.Any()).Return(db.ShippingAddress{}, pgx.ErrNoRows)
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger)

		_, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
			UserID: 42, AddressID: 9, Currency: "CNY", IdempotencyKey: "checkout-42", RequestHash: "hash",
			Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 1}},
		})

		require.ErrorIs(t, err, biz.ErrAddressNotFound)
	})
}

func TestOrderRepo_CreateRejectsInvalidAmountAndPropagatesAtomicFailures(t *testing.T) {
	t.Run("zero total is a domain conflict instead of a postgres check violation", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{}, pgx.ErrNoRows)
		expectOrderAccountLocks(q)
		q.EXPECT().GetShippingAddressForSnapshot(gomock.Any(), gomock.Any()).Return(orderTestAddress(t), nil)
		q.EXPECT().GetProductForOrder(gomock.Any(), int64(3)).Return(db.Product{ID: 3, MerchantID: orderTestMerchantID, Discount: decimal.NewFromInt(1), PriceMinor: 0, Stock: 10, Status: 1}, nil)
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger)

		_, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
			UserID: 42, AddressID: 9, Currency: "CNY", IdempotencyKey: "checkout-42", RequestHash: "hash",
			Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 1}},
		})

		require.ErrorIs(t, err, biz.ErrOrderAmountInvalid)
	})

	t.Run("inventory compare-and-set failure maps to insufficient stock", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{}, pgx.ErrNoRows)
		expectOrderAccountLocks(q)
		q.EXPECT().GetShippingAddressForSnapshot(gomock.Any(), gomock.Any()).Return(orderTestAddress(t), nil)
		q.EXPECT().GetProductForOrder(gomock.Any(), int64(3)).Return(db.Product{ID: 3, MerchantID: orderTestMerchantID, Discount: decimal.NewFromInt(1), PriceMinor: 5000, Stock: 10, Status: 1}, nil)
		q.EXPECT().CreateOrder(gomock.Any(), gomock.Any()).Return(db.Order{ID: 1}, nil)
		q.EXPECT().DecrProductStock(gomock.Any(), gomock.Any()).Return(int32(0), pgx.ErrNoRows)
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger)

		_, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
			UserID: 42, AddressID: 9, Currency: "CNY", IdempotencyKey: "checkout-42", RequestHash: "hash",
			Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 1}},
		})

		require.ErrorIs(t, err, biz.ErrInsufficientStock)
	})

	t.Run("river insertion failure aborts the operation and skips cache publication", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{}, pgx.ErrNoRows)
		expectOrderAccountLocks(q)
		q.EXPECT().GetShippingAddressForSnapshot(gomock.Any(), gomock.Any()).Return(orderTestAddress(t), nil)
		q.EXPECT().GetProductForOrder(gomock.Any(), int64(3)).Return(db.Product{ID: 3, MerchantID: orderTestMerchantID, Discount: decimal.NewFromInt(1), CategoryID: 7, PriceMinor: 5000, Stock: 10, Status: 1}, nil)
		q.EXPECT().CreateOrder(gomock.Any(), gomock.Any()).Return(db.Order{ID: 1, UserID: 42}, nil)
		q.EXPECT().DecrProductStock(gomock.Any(), gomock.Any()).Return(int32(9), nil)
		q.EXPECT().CreateOrderItem(gomock.Any(), gomock.Any()).Return(db.OrderItem{}, nil)
		d := newTestData(t, q, redisServer)
		insertErr := stderrors.New("river unavailable")
		repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{err: insertErr}, orderTestAuth(), log.DefaultLogger)

		_, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
			UserID: 42, AddressID: 9, Currency: "CNY", IdempotencyKey: "checkout-42", RequestHash: "hash",
			Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 1}}, PaymentTimeout: time.Minute,
		})

		require.ErrorIs(t, err, insertErr)
		require.Equal(t, int64(0), d.rdb.DBSize(context.Background()).Val())
	})
}

func TestOrderRepo_CancelRestoresStockOnlyAfterCASAndRejectsPaidOrder(t *testing.T) {
	t.Run("unpaid", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		order := db.Order{ID: 1, UserID: 42, Status: biz.OrderStatusPendingPayment, OutTradeNo: "order_1"}
		q.EXPECT().GetOrderByUserForUpdate(gomock.Any(), db.GetOrderByUserForUpdateParams{ID: 1, UserID: 42}).Return(order, nil)
		q.EXPECT().ListPaymentsByOrderForUpdate(gomock.Any(), int64(1)).Return(nil, nil)
		q.EXPECT().MarkOrderCancelling(gomock.Any(), int64(1)).Return(order, nil)
		q.EXPECT().RestoreOrderItemStock(gomock.Any(), int64(1)).Return(nil)
		q.EXPECT().MarkOrderCancelled(gomock.Any(), int64(1)).Return(order, nil)
		q.EXPECT().ListOrderProductCacheTargets(gomock.Any(), int64(1)).Return(nil, nil)
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepo(d, testTxManager{q: q}, log.DefaultLogger)
		require.NoError(t, repo.CancelOrderByUser(context.Background(), 1, 42))
	})
	t.Run("paid", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		order := db.Order{ID: 1, UserID: 42, Status: biz.OrderStatusPendingPayment}
		q.EXPECT().GetOrderByUserForUpdate(gomock.Any(), db.GetOrderByUserForUpdateParams{ID: 1, UserID: 42}).Return(order, nil)
		q.EXPECT().ListPaymentsByOrderForUpdate(gomock.Any(), int64(1)).Return([]db.Payment{{ID: 2, OrderID: 1, Status: biz.PaymentStatusSuccess}}, nil)
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepo(d, testTxManager{q: q}, log.DefaultLogger)
		require.ErrorIs(t, repo.CancelOrderByUser(context.Background(), 1, 42), biz.ErrOrderAlreadyPaid)
	})
	t.Run("active payment", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		order := db.Order{ID: 1, UserID: 42, Status: biz.OrderStatusPendingPayment}
		q.EXPECT().GetOrderByUserForUpdate(gomock.Any(), db.GetOrderByUserForUpdateParams{ID: 1, UserID: 42}).Return(order, nil)
		q.EXPECT().ListPaymentsByOrderForUpdate(gomock.Any(), int64(1)).Return([]db.Payment{{ID: 2, OrderID: 1, Status: biz.PaymentStatusPending}}, nil)
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepo(d, testTxManager{q: q}, log.DefaultLogger)
		require.ErrorIs(t, repo.CancelOrderByUser(context.Background(), 1, 42), biz.ErrOrderHasActivePayment)
	})
}

func TestOrderRepo_ReplayAgainstCancelledOrderRequiresNewKey(t *testing.T) {
	ctrl := gomock.NewController(t)
	q := mockdb.NewMockQuerier(ctrl)
	redisServer := miniredis.RunT(t)
	cancelled := db.Order{ID: 7, UserID: 42, Status: biz.OrderStatusCancelled,
		IdempotencyKey: "checkout-42", RequestHash: "same-hash"}
	q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
	q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), db.GetOrderByUserIdempotencyParams{
		UserID: 42, IdempotencyKey: "checkout-42",
	}).Return(cancelled, nil)
	d := newTestData(t, q, redisServer)
	repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger)
	_, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
		UserID: 42, AddressID: 9, IdempotencyKey: "checkout-42", RequestHash: "same-hash",
		Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 2}},
	})
	require.ErrorIs(t, err, biz.ErrIdempotencyKeyReused)
}

func TestOrderDetailsDoNotReadOrRefillStalePaymentState(t *testing.T) {
	ctx := context.Background()
	q := mockdb.NewMockQuerier(gomock.NewController(t))
	d := newTestData(t, q, miniredis.RunT(t))
	repo := NewOrderRepo(d, testTxManager{q: q}, log.DefaultLogger)
	// Even a pre-upgrade cache entry must no longer supply mutable state.
	require.NoError(t, d.rdb.Set(ctx, "order:7", `{"ID":7,"Status":"pending_payment"}`, time.Hour).Err())
	loaded := make(chan struct{})
	release := make(chan struct{})
	q.EXPECT().GetOrder(gomock.Any(), int64(7)).DoAndReturn(func(context.Context, int64) (db.Order, error) {
		close(loaded)
		<-release
		return db.Order{ID: 7, Status: biz.OrderStatusPendingPayment}, nil
	})
	q.EXPECT().GetOrder(gomock.Any(), int64(7)).Return(db.Order{ID: 7, Status: biz.OrderStatusPaid}, nil).Times(2)
	q.EXPECT().ListOrderItems(gomock.Any(), int64(7)).Return(nil, nil).Times(3)
	done := make(chan error, 1)
	go func() { _, err := repo.GetOrder(ctx, 7); done <- err }()
	select {
	case <-loaded:
	case <-time.After(3 * time.Second):
		t.Fatal("detail read incorrectly used old cache")
	}
	// Payment commits while the first reader still holds an old snapshot.
	repo.invalidateOrder(ctx, biz.Order{ID: 7})
	order, err := repo.GetOrder(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, biz.OrderStatusPaid, order.Status)
	close(release)
	require.NoError(t, <-done)
	order, err = repo.GetOrder(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, biz.OrderStatusPaid, order.Status)
	require.False(t, d.rdb.Exists(ctx, "order:7").Val() > 0, "old reader must not republish its snapshot")
}

func TestOrderIdempotencyLockPrecedesReplay(t *testing.T) {
	q := mockdb.NewMockQuerier(gomock.NewController(t))
	gomock.InOrder(
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "key"}).Return(nil),
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), db.GetOrderByUserIdempotencyParams{UserID: 42, IdempotencyKey: "key"}).Return(db.Order{ID: 7, RequestHash: "hash"}, nil),
		q.EXPECT().ListOrderItems(gomock.Any(), int64(7)).Return(nil, nil),
	)
	d := newTestData(t, q, miniredis.RunT(t))
	order, err := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger).CreateOrder(context.Background(), biz.CreateOrderArgs{UserID: 42, IdempotencyKey: "key", RequestHash: "hash"})
	require.NoError(t, err)
	require.Equal(t, int64(7), order.ID)
}

func TestOrderRepo_CreateChargesDiscountedPriceAndSnapshotsEffectiveUnitPrice(t *testing.T) {
	t.Run("discounted product charges the rounded effective price", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{}, pgx.ErrNoRows)
		expectOrderAccountLocks(q)
		q.EXPECT().GetShippingAddressForSnapshot(gomock.Any(), gomock.Any()).Return(orderTestAddress(t), nil)
		// 12.34 CNY at 85% must charge 10.49 per unit, not the list price.
		product := db.Product{ID: 3, MerchantID: orderTestMerchantID, CategoryID: 7, Name: "sale item", PriceMinor: 1234, Discount: decimal.RequireFromString("0.85"), Stock: 10, Status: 1}
		q.EXPECT().GetProductForOrder(gomock.Any(), int64(3)).Return(product, nil)
		q.EXPECT().CreateOrder(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, args db.CreateOrderParams) (db.Order, error) {
			require.Equal(t, int64(2098), args.TotalAmountMinor)
			return db.Order{ID: 1, UserID: args.UserID, TotalAmountMinor: args.TotalAmountMinor, Currency: args.Currency, Status: biz.OrderStatusPendingPayment, OutTradeNo: args.OutTradeNo}, nil
		})
		q.EXPECT().DecrProductStock(gomock.Any(), db.DecrProductStockParams{ID: 3, Stock: 2}).Return(int32(8), nil)
		q.EXPECT().CreateOrderItem(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, args db.CreateOrderItemParams) (db.OrderItem, error) {
			require.Equal(t, int64(1049), args.UnitPriceMinor)
			return db.OrderItem{OrderID: 1, ProductID: 3}, nil
		})
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger)
		order, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
			UserID: 42, AddressID: 9, OutTradeNo: "order_1", Currency: "CNY",
			IdempotencyKey: "checkout-42", RequestHash: "hash", PaymentTimeout: time.Minute,
			Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 2}},
		})
		require.NoError(t, err)
		require.Equal(t, int64(2098), order.TotalAmount)
		require.Equal(t, int64(1049), order.Items[0].UnitPrice)
	})

	t.Run("product with an out-of-range discount is never chargeable", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		q := mockdb.NewMockQuerier(ctrl)
		redisServer := miniredis.RunT(t)
		q.EXPECT().LockOrderIdempotency(gomock.Any(), db.LockOrderIdempotencyParams{UserID: 42, IdempotencyKey: "checkout-42"}).Return(nil)
		q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{}, pgx.ErrNoRows)
		expectOrderAccountLocks(q)
		q.EXPECT().GetShippingAddressForSnapshot(gomock.Any(), gomock.Any()).Return(orderTestAddress(t), nil)
		// The schema forbids this row, but pricing still fails closed if one
		// ever appears: no order may be created from a mispriced product.
		q.EXPECT().GetProductForOrder(gomock.Any(), int64(3)).Return(db.Product{ID: 3, MerchantID: orderTestMerchantID, PriceMinor: 1234, Discount: decimal.RequireFromString("1.20"), Stock: 10, Status: 1}, nil)
		d := newTestData(t, q, redisServer)
		repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger)
		_, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
			UserID: 42, AddressID: 9, OutTradeNo: "order_1", Currency: "CNY",
			IdempotencyKey: "checkout-42", RequestHash: "hash", PaymentTimeout: time.Minute,
			Items: []biz.OrderItemInput{{ProductID: 3, Quantity: 1}},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "PRODUCT_DISCOUNT_INVALID")
	})
}

// Lock ordering must not depend on the caller: even when asked for products in
// descending ID order the repository locks them in ascending order.
func TestOrderRepo_CreateSortsItemsBeforeLockingProducts(t *testing.T) {
	ctrl := gomock.NewController(t)
	q := mockdb.NewMockQuerier(ctrl)
	redisServer := miniredis.RunT(t)
	q.EXPECT().LockOrderIdempotency(gomock.Any(), gomock.Any()).Return(nil)
	q.EXPECT().GetOrderByUserIdempotency(gomock.Any(), gomock.Any()).Return(db.Order{}, pgx.ErrNoRows)
	expectOrderAccountLocks(q)
	q.EXPECT().GetShippingAddressForSnapshot(gomock.Any(), gomock.Any()).Return(orderTestAddress(t), nil)
	for _, id := range []int64{3, 5, 9} {
		q.EXPECT().GetProductForOrder(gomock.Any(), id).Return(db.Product{ID: id, MerchantID: orderTestMerchantID, Discount: decimal.NewFromInt(1), PriceMinor: 100, Stock: 10, Status: 1}, nil)
	}
	q.EXPECT().CreateOrder(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, args db.CreateOrderParams) (db.Order, error) {
		return db.Order{ID: 1, UserID: args.UserID, AddressID: args.AddressID, Currency: args.Currency, OutTradeNo: args.OutTradeNo}, nil
	})
	var locked []int64
	q.EXPECT().DecrProductStock(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, args db.DecrProductStockParams) (int32, error) {
		locked = append(locked, args.ID)
		return 9, nil
	}).Times(3)
	q.EXPECT().CreateOrderItem(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, args db.CreateOrderItemParams) (db.OrderItem, error) {
		return db.OrderItem{OrderID: 1, ProductID: args.ProductID}, nil
	}).Times(3)
	d := newTestData(t, q, redisServer)
	repo := NewOrderRepoWithJobs(d, testTxManager{q: q}, &orderTestMQ{}, orderTestAuth(), log.DefaultLogger)

	_, err := repo.CreateOrder(context.Background(), biz.CreateOrderArgs{
		UserID: 42, AddressID: 9, OutTradeNo: "order_sorted", Currency: "CNY",
		IdempotencyKey: "checkout-sorted", RequestHash: "hash", PaymentTimeout: time.Minute,
		Items: []biz.OrderItemInput{{ProductID: 9, Quantity: 1}, {ProductID: 3, Quantity: 1}, {ProductID: 5, Quantity: 1}},
	})
	require.NoError(t, err)
	require.Equal(t, []int64{3, 5, 9}, locked, "products must be locked in ascending ID order")
}
