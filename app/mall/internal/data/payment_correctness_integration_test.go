//go:build integration

package data

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	malljob "github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/job"
	kratoserrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"
)

func TestAlipayReturnURLValidationPrecedesPaymentCreationAndReuseIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	adapter, _ := configuredAlipayAdapterForTest(t)
	gateway := biz.NewPaymentGateway([]biz.PaymentAdapter{adapter})
	orders := NewOrderRepoWithJobs(f.data, f.tx, NewPaymentMQRepo(f.riverClient, log.DefaultLogger), integrationAuthConfig(), log.DefaultLogger)
	paymentRepo := NewPaymentRepo(f.data, f.tx, log.DefaultLogger)
	payments := biz.NewPaymentUsecase(gateway, paymentRepo, nil, orders, nil, f.tx, shippingIDGenerator{f.prefix}, log.DefaultLogger)
	newOrder := func(suffix string) biz.Order {
		t.Helper()
		key := f.prefix + suffix
		order, err := orders.CreateOrder(f.ctx, biz.CreateOrderArgs{
			UserID: f.userID, AddressID: f.addressID, Currency: "CNY", OutTradeNo: key,
			IdempotencyKey: key, RequestHash: key, Items: []biz.OrderItemInput{{ProductID: f.productID, Quantity: 1}},
		})
		require.NoError(t, err)
		return order
	}

	order := newOrder("_app")
	args := biz.PrepayForOrderArgs{UserID: f.userID, OrderNo: order.OutTradeNo,
		Method: biz.PaymentMethod{Provider: "alipay", Product: "wap"}, Extension: map[string]string{"return_url": "https://unlisted.example/orders"}}
	_, err := payments.PrepayForOrder(f.ctx, args)
	require.Equal(t, "ALIPAY_RETURN_URL_INVALID", kratoserrors.Reason(err))
	var count int
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM payments WHERE order_id=$1`, order.ID).Scan(&count))
	require.Zero(t, count)

	args.Method.Product = "app"
	args.Extension = nil
	app, err := payments.PrepayForOrder(f.ctx, args)
	require.NoError(t, err)
	require.Equal(t, biz.PaymentActionInvoke, app.Prepay.Action.Type)

	args.OrderNo = newOrder("_wap").OutTradeNo
	args.Method.Product = "wap"
	args.Extension = map[string]string{"return_url": "https://merchant.example/orders"}
	wap, err := payments.PrepayForOrder(f.ctx, args)
	require.NoError(t, err)
	args.Extension["return_url"] = "https://unlisted.example/orders"
	_, err = payments.PrepayForOrder(f.ctx, args)
	require.Equal(t, "ALIPAY_RETURN_URL_INVALID", kratoserrors.Reason(err))
	args.Extension["return_url"] = "https://merchant.example/orders"
	returned, err := payments.PrepayForOrder(f.ctx, args)
	require.NoError(t, err)
	require.Equal(t, wap.Payment.ID, returned.Payment.ID)
	require.Equal(t, wap.Prepay.Action, returned.Prepay.Action)
}

func TestLastStockIdempotencyIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	_, err := f.pool.Exec(f.ctx, `UPDATE products SET stock = 1 WHERE id = $1`, f.productID)
	require.NoError(t, err)
	repo := NewOrderRepoWithJobs(f.data, f.tx, NewPaymentMQRepo(f.riverClient, log.DefaultLogger), integrationAuthConfig(), log.DefaultLogger)
	start := make(chan struct{})
	type outcome struct {
		order biz.Order
		err   error
	}
	results := make(chan outcome, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			order, err := repo.CreateOrder(f.ctx, biz.CreateOrderArgs{UserID: f.userID, AddressID: f.addressID, Currency: "CNY",
				OutTradeNo: fmt.Sprintf("%s_order_%d", f.prefix, i), IdempotencyKey: f.prefix + "_key", RequestHash: f.prefix + "_hash",
				PaymentTimeout: 30 * time.Minute, Items: []biz.OrderItemInput{{ProductID: f.productID, Quantity: 1}}})
			results <- outcome{order, err}
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	var winner int64
	for result := range results {
		require.NoError(t, result.err)
		if winner == 0 {
			winner = result.order.ID
		}
		require.Equal(t, winner, result.order.ID)
	}
	var stock, count int64
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT stock FROM products WHERE id = $1`, f.productID).Scan(&stock))
	require.Zero(t, stock)
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM orders WHERE user_id=$1`, f.userID).Scan(&count))
	require.Equal(t, int64(1), count)
}

var simulatedRefundCrash = errors.New("crash before refund settlement commit")

type crashRefundRepo struct{ biz.PaymentRepo }

func (r crashRefundRepo) ApplyPaymentRefund(context.Context, int64, int64) error {
	return simulatedRefundCrash
}

type integrationRefundIDs struct{ biz.IDGenerator }

func (integrationRefundIDs) GenerateOrderNo64(string, int64) string { return "unused_retry_number" }

type integrationRefundGateway struct {
	biz.PaymentGateway
	f         *correctnessFixture
	t         *testing.T
	number    string
	calls     int
	transfers int
}

func (g *integrationRefundGateway) Capabilities(biz.PaymentMethod) (biz.PaymentCapabilities, error) {
	return biz.PaymentCapabilities{SupportsRefund: true}, nil
}
func (g *integrationRefundGateway) Refund(ctx context.Context, req biz.PaymentRefundRequest) (*biz.PaymentRefundResult, error) {
	// Read from another pool connection: pending MUST already be committed.
	var status string
	require.NoError(g.t, g.f.pool.QueryRow(ctx, `SELECT status FROM order_refunds WHERE out_refund_no=$1`, req.OutRefundNo).Scan(&status))
	require.Equal(g.t, biz.PaymentRefundStatusPending, status)
	if g.number == "" {
		g.number = req.OutRefundNo
		g.transfers++
	}
	require.Equal(g.t, g.number, req.OutRefundNo)
	g.calls++
	return &biz.PaymentRefundResult{OutRefundNo: req.OutRefundNo, Amount: req.Amount, Currency: req.Currency, Success: true}, nil
}

func TestFailedRefundRetryCrashCompensationIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	orderID, paymentID, _ := f.seedPayment(t, biz.PaymentStatusSuccess)
	// seedPayment defaults to a pending order. A successful payment being
	// refunded must instead belong to a paid order with reserved stock.
	_, err := f.pool.Exec(f.ctx, `UPDATE orders SET status='paid', paid_payment_id=$2 WHERE id=$1`, orderID, paymentID)
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `INSERT INTO order_items (order_id, product_id, quantity, unit_price_minor, product_name_snapshot) VALUES ($1,$2,1,12345,'snapshot')`, orderID, f.productID)
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `UPDATE products SET stock=99 WHERE id=$1`, f.productID)
	require.NoError(t, err)
	repo := NewPaymentRepo(f.data, f.tx, log.DefaultLogger)
	_, refund, err := repo.PreparePaymentRefund(f.ctx, paymentID, f.prefix+"_original_refund")
	require.NoError(t, err)
	require.NoError(t, repo.RecordPaymentRefundError(f.ctx, refund.ID, "definitive rejection", true))
	gateway := &integrationRefundGateway{f: f, t: t}
	uc := biz.NewPaymentUsecase(gateway, crashRefundRepo{repo}, nil, nil, nil, f.tx, integrationRefundIDs{}, log.DefaultLogger)
	_, err = uc.RefundPayment(f.ctx, biz.Actor{ID: f.userID, Role: biz.RoleAdmin}, paymentID)
	require.ErrorIs(t, err, simulatedRefundCrash)
	require.Equal(t, refund.OutRefundNo, gateway.number)
	_, err = f.pool.Exec(f.ctx, `UPDATE order_refunds SET updated_at=now()-interval '1 hour' WHERE id=$1`, refund.ID)
	require.NoError(t, err)
	uc = biz.NewPaymentUsecase(gateway, repo, nil, nil, nil, f.tx, integrationRefundIDs{}, log.DefaultLogger)
	settled, err := uc.ReconcilePendingRefunds(f.ctx, time.Minute, 100)
	require.NoError(t, err)
	require.GreaterOrEqual(t, settled, 1)
	require.Equal(t, 2, gateway.calls)
	require.Equal(t, 1, gateway.transfers, "same refund number must only move money once")
	var status string
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT status FROM payments WHERE id=$1`, paymentID).Scan(&status))
	require.Equal(t, biz.PaymentStatusRefunded, status)
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT status FROM order_refunds WHERE id=$1`, refund.ID).Scan(&status))
	require.Equal(t, biz.PaymentRefundStatusSuccess, status)
	var completed bool
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT status,is_completed FROM orders WHERE id=$1`, orderID).Scan(&status, &completed))
	require.Equal(t, biz.OrderStatusRefunded, status)
	require.True(t, completed)
	var stock int64
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT stock FROM products WHERE id=$1`, f.productID).Scan(&stock))
	require.EqualValues(t, 100, stock)
	// Replaying settlement must not restore the same stock twice.
	require.NoError(t, repo.ApplyPaymentRefund(f.ctx, paymentID, refund.ID))
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT stock FROM products WHERE id=$1`, f.productID).Scan(&stock))
	require.EqualValues(t, 100, stock)
}

type integrationCloseGateway struct {
	biz.PaymentGateway
	payment *biz.PaymentDO
	queries int
	absent  bool
}

func (g *integrationCloseGateway) Capabilities(biz.PaymentMethod) (biz.PaymentCapabilities, error) {
	return biz.PaymentCapabilities{SupportsClose: true}, nil
}
func (g *integrationCloseGateway) Query(context.Context, biz.PaymentQueryRequest) (*biz.PaymentQueryResult, error) {
	g.queries++
	if g.absent {
		return nil, biz.ErrProviderOrderNotExist
	}
	state := biz.TradeStateNotPay
	if g.queries > 1 {
		state = biz.TradeStateSuccess
	}
	return &biz.PaymentQueryResult{Method: biz.PaymentMethod{Provider: "alipay", Product: "app"}, OutTradeNo: g.payment.OutTradeNo,
		TransactionID: "tx_" + g.payment.OutTradeNo, Amount: g.payment.Amount, Currency: g.payment.Currency, TradeState: state}, nil
}
func (g *integrationCloseGateway) Close(context.Context, biz.PaymentCloseRequest) (*biz.PaymentCloseResult, error) {
	return nil, biz.ErrProviderTradeStateConflict
}

func TestCloseRaceAndUnopenedAlipayStockIntegration(t *testing.T) {
	for _, absent := range []bool{false, true} {
		t.Run(fmt.Sprintf("absent=%t", absent), func(t *testing.T) {
			f := newCorrectnessFixture(t)
			orderID, paymentID, _ := f.seedPayment(t, biz.PaymentStatusClosePending)
			_, err := f.pool.Exec(f.ctx, `INSERT INTO order_items (order_id, product_id, quantity, unit_price_minor, product_name_snapshot) VALUES ($1,$2,1,12345,'snapshot')`, orderID, f.productID)
			require.NoError(t, err)
			_, err = f.pool.Exec(f.ctx, `UPDATE products SET stock=99 WHERE id=$1`, f.productID)
			require.NoError(t, err)
			_, err = f.pool.Exec(f.ctx, `UPDATE payments SET pay_channel='alipay:app', prepay_attempts=1, action_type='invoke', action_payload=jsonb_build_object('payload','signed','provider_account','account_1','channel_expires_at',clock_timestamp()+interval '10 minutes') WHERE id=$1`, paymentID)
			require.NoError(t, err)
			repo := NewPaymentRepo(f.data, f.tx, log.DefaultLogger)
			payment, err := repo.GetPayment(f.ctx, paymentID)
			require.NoError(t, err)
			gateway := &integrationCloseGateway{payment: payment, absent: absent}
			worker := malljob.NewClosePayWorker(gateway, repo)
			job := &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.ClosePayArgs{PaymentID: paymentID, Provider: "alipay"}}
			if absent {
				// Early absence must not release stock; the next attempt must query again.
				var snooze *river.JobSnoozeError
				require.ErrorAs(t, worker.Work(f.ctx, job), &snooze)
				require.Equal(t, 1, gateway.queries)
				var status string
				var stock int32
				require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT status FROM orders WHERE id=$1`, orderID).Scan(&status))
				require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT stock FROM products WHERE id=$1`, f.productID).Scan(&stock))
				require.Equal(t, biz.OrderStatusPendingPayment, status)
				require.EqualValues(t, 99, stock)
				_, err = f.pool.Exec(f.ctx, `UPDATE payments SET action_payload=jsonb_set(action_payload,'{channel_expires_at}',to_jsonb(clock_timestamp()-interval '2 minutes')) WHERE id=$1`, paymentID)
				require.NoError(t, err)
			}
			require.NoError(t, worker.Work(f.ctx, job))
			require.Equal(t, 2, gateway.queries, "settlement must use a fresh query, even after snoozing")
			require.NoError(t, worker.Work(f.ctx, job)) // duplicate job must not restore twice
			var status string
			var stock int64
			require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT status FROM orders WHERE id=$1`, orderID).Scan(&status))
			require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT stock FROM products WHERE id=$1`, f.productID).Scan(&stock))
			if absent {
				require.Equal(t, biz.OrderStatusCancelled, status)
				require.Equal(t, int64(100), stock)
			} else {
				require.Equal(t, biz.OrderStatusPaid, status)
				require.Equal(t, int64(99), stock)
			}
		})
	}
}

// A failure before local APP/WAP signing leaves prepay attempts but no action.
// Provider absence then proves nothing was dispatched. Replaying the close job
// must restore stock only once and must not reopen manual reconciliation.
func TestFailedAlipayPrepayAbsenceStillReleasesStockIntegration(t *testing.T) {
	for _, product := range []string{"app", "wap"} {
		t.Run(product, func(t *testing.T) {
			f := newCorrectnessFixture(t)
			orderID, paymentID, _ := f.seedPayment(t, biz.PaymentStatusClosePending)
			_, err := f.pool.Exec(f.ctx, `INSERT INTO order_items (order_id, product_id, quantity, unit_price_minor, product_name_snapshot) VALUES ($1,$2,1,12345,'snapshot')`, orderID, f.productID)
			require.NoError(t, err)
			_, err = f.pool.Exec(f.ctx, `UPDATE products SET stock=99 WHERE id=$1`, f.productID)
			require.NoError(t, err)
			_, err = f.pool.Exec(f.ctx, `UPDATE payments SET pay_channel=$2, prepay_attempts=1, last_error='prepay failed before signing' WHERE id=$1`, paymentID, "alipay:"+product)
			require.NoError(t, err)

			repo := NewPaymentRepo(f.data, f.tx, log.DefaultLogger)
			payment, err := repo.GetPayment(f.ctx, paymentID)
			require.NoError(t, err)
			worker := malljob.NewClosePayWorker(&integrationCloseGateway{payment: payment, absent: true}, repo)
			job := &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.ClosePayArgs{PaymentID: paymentID, Provider: "alipay", Reason: "order_expired"}}
			require.NoError(t, worker.Work(f.ctx, job))
			require.NoError(t, worker.Work(f.ctx, job), "a duplicate close job must not restore the stock twice")

			var orderStatus, paymentStatus, reconciliation string
			var stock int64
			require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT status FROM orders WHERE id=$1`, orderID).Scan(&orderStatus))
			require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT status, coalesce(reconciliation_status,'') FROM payments WHERE id=$1`, paymentID).Scan(&paymentStatus, &reconciliation))
			require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT stock FROM products WHERE id=$1`, f.productID).Scan(&stock))
			require.Equal(t, biz.OrderStatusCancelled, orderStatus)
			require.Equal(t, biz.PaymentStatusClosed, paymentStatus)
			require.NotEqual(t, biz.ReconciliationStatusRequired, reconciliation, "provably unsent prepay failures must not require manual reconciliation")
			require.Equal(t, int64(100), stock)
			var failures int
			require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM payment_reconciliation_failures WHERE payment_id=$1`, paymentID).Scan(&failures))
			require.Zero(t, failures, "duplicate close jobs must not create reconciliation failures")
		})
	}
}

func TestOverdueRiverScanReachesLost101stJobIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	mq := NewPaymentMQRepo(f.riverClient, log.DefaultLogger)
	var lostID int64
	for i := 0; i < 101; i++ {
		orderID, paymentID, _ := f.seedPayment(t, biz.PaymentStatusPending)
		_, err := f.pool.Exec(f.ctx, `UPDATE orders SET expires_at=now()-interval '1 hour' WHERE id=$1`, orderID)
		require.NoError(t, err)
		if i < 100 {
			_, err = f.pool.Exec(f.ctx, `UPDATE payments SET reconciliation_status='required' WHERE id=$1`, paymentID)
			require.NoError(t, err)
			_, err = mq.EnqueueExpireOrder(f.ctx, biz.ExpireOrderArgs{OrderID: orderID}, time.Now().Add(time.Hour))
			require.NoError(t, err)
		} else {
			lostID = orderID
		}
	}
	ids, err := NewOrderExpiryRepo(f.data, f.tx, mq, log.DefaultLogger).ReapOverdueOrders(f.ctx, 5*time.Minute, 100)
	require.NoError(t, err)
	require.Contains(t, ids, lostID)
	var count int64
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM river_job WHERE kind='expire_order' AND args->>'order_id'=$1`, fmt.Sprint(lostID)).Scan(&count))
	require.Equal(t, int64(1), count)
}

func TestQueryPaymentMismatchRequiresReviewIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	orderID, paymentID, trade := f.seedPayment(t, biz.PaymentStatusPending)
	_, err := f.pool.Exec(f.ctx, "UPDATE payments SET pay_channel='alipay:app' WHERE id=$1", paymentID)
	require.NoError(t, err)
	repo := NewPaymentRepo(f.data, f.tx, log.DefaultLogger)
	gateway := &integrationCloseGateway{queries: 1, payment: &biz.PaymentDO{OutTradeNo: trade, Amount: 1, Currency: "CNY"}}
	uc := biz.NewPaymentUsecase(gateway, repo, nil, nil, nil, f.tx, nil, log.DefaultLogger)
	result, err := uc.QueryPayment(f.ctx, biz.Actor{ID: f.userID, Role: biz.RoleUser}, trade)
	require.ErrorIs(t, err, biz.ErrPaymentReconciliationRequired)
	require.Nil(t, result)
	payment, err := f.data.q.GetPayment(f.ctx, paymentID)
	require.NoError(t, err)
	require.Equal(t, biz.PaymentStatusPending, payment.Status)
	require.True(t, biz.ReconciliationNeedsReview(payment.ReconciliationStatus))
	require.Equal(t, "amount_mismatch", payment.ReconciliationReason.String)
	order, err := f.data.q.GetOrder(f.ctx, orderID)
	require.NoError(t, err)
	require.Equal(t, biz.OrderStatusPendingPayment, order.Status)
}

type staleRefundScan struct {
	*PaymentRepo
	scanned biz.PaymentRefund
}

func (r staleRefundScan) ListStalePendingRefunds(context.Context, time.Duration, int) ([]biz.PaymentRefund, error) {
	return []biz.PaymentRefund{r.scanned}, nil
}

func TestRefundScanCannotReopenRejectedRefundIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	_, paymentID := fulfillmentOrder(t, f)
	repo := NewPaymentRepo(f.data, f.tx, log.DefaultLogger)
	_, pending, err := repo.PreparePaymentRefund(f.ctx, paymentID, f.prefix+"_refund")
	require.NoError(t, err)
	scan := staleRefundScan{repo, *pending}
	require.NoError(t, repo.RecordPaymentRefundError(f.ctx, pending.ID, "definitive rejection", true))
	gateway := &integrationRefundGateway{f: f, t: t}
	uc := biz.NewPaymentUsecase(gateway, scan, nil, nil, nil, f.tx, nil, log.DefaultLogger)
	settled, err := uc.ReconcilePendingRefunds(f.ctx, time.Minute, 100)
	require.NoError(t, err)
	require.Zero(t, settled)
	require.Zero(t, gateway.calls)
	var status string
	require.NoError(t, f.pool.QueryRow(f.ctx, "SELECT status FROM order_refunds WHERE id=$1", pending.ID).Scan(&status))
	require.Equal(t, biz.PaymentRefundStatusFailed, status)
}

// Simulate an unrecognized query state or a close response for another trade.
type anomalousTradeGateway struct {
	biz.PaymentGateway
	state  biz.TradeState
	closes int
}

func (*anomalousTradeGateway) Capabilities(biz.PaymentMethod) (biz.PaymentCapabilities, error) {
	return biz.PaymentCapabilities{SupportsClose: true}, nil
}
func (g *anomalousTradeGateway) Query(_ context.Context, req biz.PaymentQueryRequest) (*biz.PaymentQueryResult, error) {
	return &biz.PaymentQueryResult{Method: req.Method, OutTradeNo: req.OutTradeNo, TradeState: g.state, RawTradeState: "UNRECOGNIZED"}, nil
}
func (g *anomalousTradeGateway) Close(_ context.Context, req biz.PaymentCloseRequest) (*biz.PaymentCloseResult, error) {
	g.closes++
	return &biz.PaymentCloseResult{Method: req.Method, OutTradeNo: "another-trade", Success: true}, nil
}

func TestPaymentAnomaliesPreserveReservationIntegration(t *testing.T) {
	for _, tc := range []struct {
		path, initial, reason string
		closes                int
	}{
		{"api_query", biz.PaymentStatusPending, "unknown_provider_state", 0},
		{"check_job", biz.PaymentStatusPending, "unknown_provider_state", 0},
		{"close_job_unknown", biz.PaymentStatusClosePending, "unknown_provider_state", 0},
		{"close_job_mismatch", biz.PaymentStatusClosePending, "provider_mismatch", 1},
		{"api_close", biz.PaymentStatusPending, "provider_mismatch", 1},
	} {
		t.Run(tc.path, func(t *testing.T) {
			f := newCorrectnessFixture(t)
			ctx := f.ctx
			orderID, id, trade := f.seedPayment(t, tc.initial)
			_, err := f.pool.Exec(ctx, "UPDATE payments SET pay_channel='alipay:app' WHERE id=$1", id)
			require.NoError(t, err)
			_, err = f.pool.Exec(ctx, "INSERT INTO order_items(order_id,product_id,quantity,unit_price_minor,product_name_snapshot) VALUES($1,$2,1,12345,'item')", orderID, f.productID)
			require.NoError(t, err)
			_, err = f.pool.Exec(ctx, "UPDATE products SET stock=99 WHERE id=$1", f.productID)
			require.NoError(t, err)
			mq := NewPaymentMQRepo(f.riverClient, log.DefaultLogger)
			repo := NewPaymentRepoWithJobs(f.data, f.tx, mq, log.DefaultLogger)
			gateway := &anomalousTradeGateway{state: biz.TradeStateUnspecified}
			if tc.closes > 0 {
				gateway.state = biz.TradeStateNotPay
			}
			uc := biz.NewPaymentUsecase(gateway, repo, nil, nil, biz.NewPaymentJobUsecase(mq, log.DefaultLogger), f.tx, nil, log.DefaultLogger)
			buyer := biz.Actor{ID: f.userID, Role: biz.RoleUser}
			closeWorker := malljob.NewClosePayWorker(gateway, repo)
			closeJob := &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.ClosePayArgs{PaymentID: id, Provider: "alipay"}}
			switch tc.path {
			case "api_query":
				result, err := uc.QueryPayment(ctx, buyer, trade)
				require.ErrorIs(t, err, biz.ErrPaymentReconciliationRequired)
				require.Nil(t, result)
			case "api_close":
				result, err := uc.ClosePayment(ctx, buyer, trade)
				require.ErrorIs(t, err, biz.ErrPaymentReconciliationRequired)
				require.Nil(t, result)
			case "check_job":
				check := malljob.NewCheckPayWorker(gateway, repo, log.DefaultLogger)
				require.NoError(t, check.Work(ctx, &river.Job[biz.CheckPayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.CheckPayArgs{PaymentID: id, Provider: "alipay"}}))
			default:
				require.NoError(t, closeWorker.Work(ctx, closeJob))
			}
			// An already queued automatic close cannot override the new review.
			gateway.state = biz.TradeStateNotPay
			require.NoError(t, closeWorker.Work(ctx, closeJob))
			require.Equal(t, tc.closes, gateway.closes)
			payment, err := f.data.q.GetPayment(ctx, id)
			require.NoError(t, err)
			require.Equal(t, biz.ReconciliationStatusRequired, payment.ReconciliationStatus)
			require.Equal(t, tc.reason, payment.ReconciliationReason.String)
			require.NotEqual(t, biz.PaymentStatusClosed, payment.Status)
			order, err := f.data.q.GetOrder(ctx, orderID)
			require.NoError(t, err)
			require.Equal(t, biz.OrderStatusPendingPayment, order.Status)
			var stock int
			require.NoError(t, f.pool.QueryRow(ctx, "SELECT stock FROM products WHERE id=$1", f.productID).Scan(&stock))
			require.Equal(t, 99, stock)
		})
	}
}
