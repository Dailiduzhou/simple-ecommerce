//go:build integration

package data

import (
	"context"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/require"
)

func TestPollingCloseUsesLockedDatabaseDeadlineIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	orderID, paymentID, _ := f.seedPayment(t, biz.PaymentStatusPending)
	_, err := f.pool.Exec(f.ctx, `UPDATE orders SET expires_at=clock_timestamp()+interval '10 minutes' WHERE id=$1`, orderID)
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `INSERT INTO order_items (order_id, product_id, quantity, unit_price_minor, product_name_snapshot) VALUES ($1,$2,1,12345,'snapshot')`, orderID, f.productID)
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `UPDATE products SET stock=99 WHERE id=$1`, f.productID)
	require.NoError(t, err)
	repo := NewPaymentRepoWithJobs(f.data, f.tx, NewPaymentMQRepo(f.riverClient, log.DefaultLogger), log.DefaultLogger)
	// The queued deadline looks long expired and trigger is just caller metadata.
	args := biz.CheckPayArgs{PaymentID: paymentID, Trigger: biz.PaymentTriggerAPIClose, OrderExpiresAt: time.Now().Add(-time.Hour)}
	require.ErrorIs(t, repo.MarkExpiredPayClosePending(f.ctx, args), biz.ErrOrderNotExpired)
	var paymentStatus, orderStatus string
	var queued, stock int32
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT p.status, o.status FROM payments p JOIN orders o ON p.order_id=o.id WHERE p.id=$1`, paymentID).Scan(&paymentStatus, &orderStatus))
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT stock FROM products WHERE id=$1`, f.productID).Scan(&stock))
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM river_job WHERE kind='close_pay' AND (args->>'payment_id')::bigint=$1`, paymentID).Scan(&queued))
	require.Equal(t, biz.PaymentStatusPending, paymentStatus)
	require.Equal(t, biz.OrderStatusPendingPayment, orderStatus)
	require.EqualValues(t, 99, stock)
	require.Zero(t, queued)

	_, err = f.pool.Exec(f.ctx, `UPDATE orders SET expires_at=clock_timestamp()-interval '2 minutes' WHERE id=$1`, orderID)
	require.NoError(t, err)
	require.NoError(t, repo.MarkExpiredPayClosePending(f.ctx, args))
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT status FROM payments WHERE id=$1`, paymentID).Scan(&paymentStatus))
	require.Equal(t, biz.PaymentStatusClosePending, paymentStatus)

	// Explicit close is permitted inside the window; it never relies on job metadata.
	_, explicitID, _ := f.seedPayment(t, biz.PaymentStatusPending)
	require.NoError(t, repo.MarkPayClosePending(f.ctx, biz.CheckPayArgs{PaymentID: explicitID}))
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT status FROM payments WHERE id=$1`, explicitID).Scan(&paymentStatus))
	require.Equal(t, biz.PaymentStatusClosePending, paymentStatus)
}

func TestReviewPaymentWindowUsesDatabaseClockIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	orders := NewOrderRepoWithJobs(f.data, f.tx, NewPaymentMQRepo(f.riverClient, log.DefaultLogger), integrationAuthConfig(), log.DefaultLogger)
	var before, after time.Time
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT clock_timestamp()`).Scan(&before))
	order, err := orders.CreateOrder(f.ctx, biz.CreateOrderArgs{
		UserID: f.userID, AddressID: f.addressID, Currency: "CNY", OutTradeNo: f.prefix + "_clock",
		IdempotencyKey: f.prefix + "_clock", RequestHash: f.prefix, PaymentTimeout: 3 * time.Minute,
		Items: []biz.OrderItemInput{{ProductID: f.productID, Quantity: 1}},
	})
	require.NoError(t, err)
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT clock_timestamp()`).Scan(&after))
	require.False(t, order.ExpiresAt.Before(before.Add(3*time.Minute)))
	require.False(t, order.ExpiresAt.After(after.Add(3*time.Minute)))
	var scheduled time.Time
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT scheduled_at FROM river_job WHERE kind='expire_order' AND (args->>'order_id')::bigint=$1`, order.ID).Scan(&scheduled))
	require.True(t, scheduled.Equal(order.ExpiresAt))

	payments := NewPaymentRepo(f.data, f.tx, log.DefaultLogger)
	args := biz.CreatePaymentArgs{OrderID: order.ID, UserID: order.UserID, MerchantID: order.MerchantID, Amount: order.TotalAmount, Currency: order.Currency, Method: "alipay:wap", OutTradeNo: f.prefix + "_payment"}
	_, err = payments.CreatePayment(f.ctx, args)
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `UPDATE orders SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, order.ID)
	require.NoError(t, err)
	_, err = payments.CreatePayment(f.ctx, args)
	require.ErrorIs(t, err, biz.ErrOrderExpired, "even replayed active payments obey the database deadline")

	// A long-running transaction must see wall time advancing, rather than
	// treating transaction start (CURRENT_TIMESTAMP) as the expiry clock.
	require.NoError(t, f.tx.InTx(f.ctx, func(ctx context.Context) error {
		raw := pgTxFromContext(ctx)
		_, err := raw.Exec(ctx, `UPDATE orders SET expires_at=clock_timestamp()+interval '50 milliseconds' WHERE id=$1`, order.ID)
		if err != nil {
			return err
		}
		_, err = raw.Exec(ctx, `SELECT pg_sleep(0.1)`)
		if err != nil {
			return err
		}
		expired, err := f.data.DB(ctx).OrderIsExpired(ctx, order.ID)
		require.NoError(t, err)
		require.True(t, expired)
		return err
	}))
}
