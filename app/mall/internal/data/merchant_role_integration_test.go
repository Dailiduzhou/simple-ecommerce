//go:build integration

package data

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/require"
)

func merchantTestCheckout(f *correctnessFixture) biz.CreateOrderArgs {
	return biz.CreateOrderArgs{
		UserID: f.userID, AddressID: f.addressID, Currency: "CNY",
		OutTradeNo: f.prefix + "_checkout", IdempotencyKey: f.prefix + "_checkout", RequestHash: "checkout",
		Items: []biz.OrderItemInput{{ProductID: f.productID, Quantity: 1}},
	}
}

func TestMerchantRoleRemovalRequiresNoActiveSalesIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	users := NewUserRepo(f.data, log.DefaultLogger)
	products := NewProductRepo(f.data, f.tx, log.DefaultLogger)
	orders := NewOrderRepoWithJobs(f.data, f.tx, NewPaymentMQRepo(f.riverClient, log.DefaultLogger), integrationAuthConfig(), log.DefaultLogger)
	args := merchantTestCheckout(f)

	require.ErrorIs(t, users.UpdateUserRole(f.ctx, f.merchantID, biz.RoleUser), biz.ErrMerchantHasActiveSales, "an on-sale product is enough to block removal")
	order, err := orders.CreateOrder(f.ctx, args)
	require.NoError(t, err)
	require.NoError(t, products.UpdateProductStatus(f.ctx, f.productID, int32(biz.ProductOffShelf)))
	require.ErrorIs(t, users.UpdateUserRole(f.ctx, f.merchantID, biz.RoleUser), biz.ErrMerchantHasActiveSales, "an open order is enough even after unlisting")
	_, err = f.pool.Exec(f.ctx, `UPDATE orders SET status='completed', is_completed=true WHERE id=$1`, order.ID)
	require.NoError(t, err)
	require.NoError(t, users.UpdateUserRole(f.ctx, f.merchantID, biz.RoleUser))
	require.ErrorContains(t, products.UpdateProductStatus(f.ctx, f.productID, int32(biz.ProductOnShelf)), "PRODUCT_MERCHANT_ROLE_INVALID")

	// Model an inconsistent legacy listing. Checkout still consults the live role.
	_, err = f.pool.Exec(f.ctx, `UPDATE products SET status=1 WHERE id=$1`, f.productID)
	require.NoError(t, err)
	args.IdempotencyKey += "_new"
	_, err = orders.CreateOrder(f.ctx, args)
	require.ErrorContains(t, err, "PRODUCT_MERCHANT_ROLE_INVALID")
}

type merchantCommitBarrier struct {
	biz.TxManager
	ready   chan uint32
	release chan struct{}
}

func (b merchantCommitBarrier) InTx(ctx context.Context, fn func(context.Context) error) error {
	return b.TxManager.InTx(ctx, func(ctx context.Context) error {
		if err := fn(ctx); err != nil {
			return err
		}
		b.ready <- pgTxFromContext(ctx).Conn().PgConn().PID()
		select {
		case <-b.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}

func TestMerchantRoleRemovalSerializesWithSalesIntegration(t *testing.T) {
	for _, action := range []string{"listing", "checkout"} {
		t.Run(action, func(t *testing.T) {
			f := newCorrectnessFixture(t)
			ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
			var workers sync.WaitGroup
			defer func() { cancel(); workers.Wait() }()
			barrier := merchantCommitBarrier{f.tx, make(chan uint32, 1), make(chan struct{})}
			firstDone := make(chan error, 1)
			if action == "listing" {
				_, err := f.pool.Exec(ctx, `UPDATE products SET status=0 WHERE id=$1`, f.productID)
				require.NoError(t, err)
				products := NewProductRepo(f.data, barrier, log.DefaultLogger)
				workers.Go(func() { firstDone <- products.UpdateProductStatus(ctx, f.productID, int32(biz.ProductOnShelf)) })
			} else {
				orders := NewOrderRepoWithJobs(f.data, barrier, NewPaymentMQRepo(f.riverClient, log.DefaultLogger), integrationAuthConfig(), log.DefaultLogger)
				workers.Go(func() { _, err := orders.CreateOrder(ctx, merchantTestCheckout(f)); firstDone <- err })
			}
			var pid uint32
			select {
			case pid = <-barrier.ready:
			case err := <-firstDone:
				t.Fatalf("%s did not reach commit: %v", action, err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			users := NewUserRepo(f.data, log.DefaultLogger)
			demotion := make(chan error, 1)
			workers.Go(func() { demotion <- users.UpdateUserRole(ctx, f.merchantID, biz.RoleUser) })
			require.Eventually(t, func() bool {
				var blocked bool
				err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, int32(pid)).Scan(&blocked)
				return err == nil && blocked
			}, 3*time.Second, 10*time.Millisecond, "role change must wait for the merchant lock until the sale commits")
			close(barrier.release)
			require.NoError(t, <-firstDone)
			require.ErrorIs(t, <-demotion, biz.ErrMerchantHasActiveSales)
		})
	}
}
