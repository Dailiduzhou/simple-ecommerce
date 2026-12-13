package job

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"
)

type workerGateway struct {
	result     *biz.PaymentQueryResult
	err        error
	query      biz.PaymentQueryRequest
	queries    int
	closes     int
	closeErr   error
	afterClose *biz.PaymentQueryResult
}

func (g *workerGateway) Capabilities(biz.PaymentMethod) (biz.PaymentCapabilities, error) {
	return biz.PaymentCapabilities{SupportsClose: true}, nil
}

func (*workerGateway) ValidatePrepay(biz.PaymentMethod, map[string]string) error { return nil }

func (g *workerGateway) Prepay(context.Context, biz.PaymentPrepayRequest) (*biz.PaymentPrepayResult, error) {
	return nil, nil
}

func (g *workerGateway) Query(_ context.Context, req biz.PaymentQueryRequest) (*biz.PaymentQueryResult, error) {
	g.query = req
	g.queries++
	return g.result, g.err
}

func (g *workerGateway) Close(context.Context, biz.PaymentCloseRequest) (*biz.PaymentCloseResult, error) {
	g.closes++
	if g.afterClose != nil {
		g.result = g.afterClose
	}
	return &biz.PaymentCloseResult{Success: g.closeErr == nil}, g.closeErr
}

func (g *workerGateway) Refund(context.Context, biz.PaymentRefundRequest) (*biz.PaymentRefundResult, error) {
	return nil, nil
}

func (g *workerGateway) ParseAndVerifyNotification(string, *http.Request) (*biz.PaymentNotification, error) {
	return nil, nil
}

func (g *workerGateway) NotificationAck(string, bool) (biz.PaymentNotificationAck, error) {
	return biz.DefaultPaymentNotificationAck(), nil
}

type workerRepo struct {
	payment              *biz.PaymentDO
	applied              bool
	appliedArgs          biz.CheckPayArgs
	appliedResult        *biz.PaymentQueryResult
	notificationBegun    int64
	notificationBeginErr error
	skipNotification     bool
	notificationError    string
	notificationFailed   string
	reconciled           *biz.ReconciliationFailure
	closePendingCalls    int
	closePendingArgs     biz.CheckPayArgs
	databaseTime         time.Time
	closePendingErr      error
}

func (r *workerRepo) CreatePayment(context.Context, biz.CreatePaymentArgs) (*biz.PaymentDO, error) {
	return nil, nil
}

func (r *workerRepo) MarkPaymentPending(context.Context, int64, biz.PaymentAction) (*biz.PaymentDO, error) {
	return nil, nil
}

func (r *workerRepo) GetPayment(context.Context, int64) (*biz.PaymentDO, error) {
	return r.payment, nil
}

func (r *workerRepo) GetLatestPaymentByOrder(context.Context, int64) (*biz.PaymentDO, error) {
	return r.payment, nil
}

func (r *workerRepo) GetActivePaymentByOrderMethod(context.Context, int64, string) (*biz.PaymentDO, error) {
	return r.payment, nil
}

func (r *workerRepo) GetPaymentByOutTradeNo(context.Context, string) (*biz.PaymentDO, error) {
	return r.payment, nil
}
func (r *workerRepo) GetDatabaseTime(context.Context) (time.Time, error) {
	return r.databaseTime, nil
}

func (r *workerRepo) BeginPaymentNotificationProcessing(_ context.Context, id int64, _, _ string) (bool, error) {
	r.notificationBegun = id
	return !r.skipNotification, r.notificationBeginErr
}

func (r *workerRepo) RecordPaymentNotificationError(_ context.Context, _ int64, lastError string) error {
	r.notificationError = lastError
	return nil
}

func (r *workerRepo) MarkPaymentNotificationFailed(_ context.Context, _ int64, lastError string) error {
	r.notificationFailed = lastError
	return nil
}

func (r *workerRepo) ApplyPayQuery(_ context.Context, args biz.CheckPayArgs, result *biz.PaymentQueryResult) error {
	r.applied = true
	r.appliedArgs = args
	r.appliedResult = result
	return nil
}
func (r *workerRepo) MarkPayClosePending(context.Context, biz.CheckPayArgs) error {
	panic("polling must never use the explicit close path")
}
func (r *workerRepo) MarkExpiredPayClosePending(_ context.Context, args biz.CheckPayArgs) error {
	r.closePendingCalls++
	r.closePendingArgs = args
	return r.closePendingErr
}
func (r *workerRepo) PreparePendingRefund(context.Context, int64, int64) (*biz.PaymentDO, *biz.PaymentRefund, error) {
	panic("unexpected refund")
}
func (r *workerRepo) PreparePaymentRefund(context.Context, int64, string) (*biz.PaymentDO, *biz.PaymentRefund, error) {
	return nil, nil, nil
}

func (r *workerRepo) RecordPaymentRefundError(context.Context, int64, string, bool) error {
	return nil
}
func (r *workerRepo) ApplyPaymentRefund(context.Context, int64, int64) error { return nil }
func (r *workerRepo) ListStalePendingRefunds(context.Context, time.Duration, int) ([]biz.PaymentRefund, error) {
	return nil, nil
}

func (r *workerRepo) MarkReconciliationRequired(_ context.Context, failure biz.ReconciliationFailure) error {
	failureCopy := failure
	r.reconciled = &failureCopy
	return nil
}

func (r *workerRepo) RecordReconciliationFailure(context.Context, biz.ReconciliationFailure) error {
	return nil
}

func TestCheckPayWorker_AppliesTerminalProviderResult(t *testing.T) {
	method := biz.PaymentMethod{Provider: "wechat", Product: "native"}
	payment := &biz.PaymentDO{ID: 8, Method: method.String(), OutTradeNo: "pay_8", Amount: 10000, Currency: "CNY"}
	gateway := &workerGateway{result: &biz.PaymentQueryResult{Method: method, OutTradeNo: "pay_8", TransactionID: "tx_8", TradeState: biz.TradeStateSuccess, Amount: 10000, Currency: "CNY"}}
	repo := &workerRepo{payment: payment}
	worker := NewCheckPayWorker(gateway, repo, log.DefaultLogger)
	job := &river.Job[biz.CheckPayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", NotificationID: 17, Trigger: "callback"}}
	require.NoError(t, worker.Work(context.Background(), job))
	require.True(t, repo.applied)
	require.Equal(t, "pay_8", gateway.query.OutTradeNo)
	require.Equal(t, "callback", repo.appliedArgs.Trigger)
	require.Equal(t, int64(17), repo.notificationBegun)
}

func TestCheckPayWorker_TechnicalQueryErrorUsesRiverRetry(t *testing.T) {
	payment := &biz.PaymentDO{ID: 8, Method: "wechat:native", OutTradeNo: "pay_8"}
	repo := &workerRepo{payment: payment}
	worker := NewCheckPayWorker(&workerGateway{err: fmt.Errorf("timeout")}, repo, log.DefaultLogger)
	job := &river.Job[biz.CheckPayArgs]{JobRow: &rivertype.JobRow{Attempt: 2}, Args: biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", NotificationID: 17}}
	err := worker.Work(context.Background(), job)
	require.EqualError(t, err, "timeout")
	require.Equal(t, "timeout", repo.notificationError)
	require.True(t, worker.NextRetry(job).After(time.Now()))
}

func TestCheckPayWorker_EmptyProviderResultUsesRiverRetry(t *testing.T) {
	payment := &biz.PaymentDO{ID: 8, Method: "wechat:native", OutTradeNo: "pay_8"}
	repo := &workerRepo{payment: payment}
	worker := NewCheckPayWorker(&workerGateway{}, repo, log.DefaultLogger)
	job := &river.Job[biz.CheckPayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", NotificationID: 17}}
	err := worker.Work(context.Background(), job)
	require.ErrorContains(t, err, "empty query result")
	require.Contains(t, repo.notificationError, "empty query result")
}

func TestCheckPayWorker_AlreadyProcessedNotificationSkipsProviderQuery(t *testing.T) {
	payment := &biz.PaymentDO{ID: 8, Method: "wechat:native", OutTradeNo: "pay_8"}
	gateway := &workerGateway{}
	repo := &workerRepo{payment: payment, skipNotification: true}
	worker := NewCheckPayWorker(gateway, repo, log.DefaultLogger)
	job := &river.Job[biz.CheckPayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", NotificationID: 17}}
	require.NoError(t, worker.Work(context.Background(), job))
	require.Zero(t, gateway.queries)
	require.False(t, repo.applied)
}

func TestCheckPayWorker_PermanentMismatchFailsNotification(t *testing.T) {
	payment := &biz.PaymentDO{ID: 8, Method: "alipay:app", OutTradeNo: "pay_8"}
	repo := &workerRepo{payment: payment}
	worker := NewCheckPayWorker(&workerGateway{}, repo, log.DefaultLogger)
	job := &river.Job[biz.CheckPayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", NotificationID: 17}}
	err := worker.Work(context.Background(), job)
	require.Error(t, err)
	require.Equal(t, "job provider does not match payment method", repo.notificationFailed)
}

func TestCheckPayWorker_NotificationBindingMismatchIsCancelled(t *testing.T) {
	payment := &biz.PaymentDO{ID: 8, Method: "wechat:native", OutTradeNo: "pay_8"}
	repo := &workerRepo{payment: payment, notificationBeginErr: biz.ErrPaymentNotificationBinding}
	worker := NewCheckPayWorker(&workerGateway{}, repo, log.DefaultLogger)
	job := &river.Job[biz.CheckPayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", NotificationID: 17}}
	err := worker.Work(context.Background(), job)
	require.Error(t, err)
	require.Equal(t, biz.ErrPaymentNotificationBinding.Error(), repo.notificationFailed)
}

func TestCheckPayWorker_PendingPollsSnoozeByInterval(t *testing.T) {
	method := biz.PaymentMethod{Provider: "wechat", Product: "native"}
	payment := &biz.PaymentDO{ID: 8, Status: biz.PaymentStatusPending, Method: method.String(), OutTradeNo: "pay_8"}
	gateway := &workerGateway{result: &biz.PaymentQueryResult{Method: method, OutTradeNo: "pay_8", TradeState: biz.TradeStateNotPay}}
	repo := &workerRepo{payment: payment}
	worker := NewCheckPayWorker(gateway, repo, log.DefaultLogger)
	worker.recordOutput = func(context.Context, pollOutput) error { return nil }
	// Poll 2 of 3 with the order window still far away: the worker must
	// keep polling on the configured interval, not snooze to the deadline.
	expiry := time.Now().Add(25 * time.Minute)
	job := &river.Job[biz.CheckPayArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1, Metadata: []byte(`{"output":{"poll_count":1}}`)},
		Args:   biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", NotificationID: 17, Trigger: "prepay", MaxPolls: 3, PollIntervalSeconds: 10, OrderExpiresAt: expiry},
	}
	err := worker.Work(context.Background(), job)
	var snooze *river.JobSnoozeError
	require.True(t, errors.As(err, &snooze))
	require.Equal(t, 10*time.Second, snooze.Duration)
	require.Zero(t, repo.closePendingCalls)
}

func TestCheckPayWorker_ExhaustionSnoozesUntilOrderExpiry(t *testing.T) {
	method := biz.PaymentMethod{Provider: "wechat", Product: "native"}
	payment := &biz.PaymentDO{ID: 8, Status: biz.PaymentStatusPending, Method: method.String(), OutTradeNo: "pay_8"}
	// Even if the queued deadline looks expired, PostgreSQL may disagree.
	gateway := &workerGateway{result: &biz.PaymentQueryResult{Method: method, OutTradeNo: "pay_8", TradeState: biz.TradeStateNotPay}}
	repo := &workerRepo{payment: payment, closePendingErr: &biz.PayCloseTooEarly{RetryAfter: 26 * time.Minute}}
	worker := NewCheckPayWorker(gateway, repo, log.DefaultLogger)
	worker.recordOutput = func(context.Context, pollOutput) error { return nil }
	expiry := time.Now().Add(-25 * time.Minute)
	job := &river.Job[biz.CheckPayArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args:   biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", NotificationID: 17, Trigger: "prepay", MaxPolls: 1, PollIntervalSeconds: 10, OrderExpiresAt: expiry},
	}
	err := worker.Work(context.Background(), job)
	var snooze *river.JobSnoozeError
	require.True(t, errors.As(err, &snooze))
	require.Equal(t, 26*time.Minute, snooze.Duration)
	require.Equal(t, 1, repo.closePendingCalls)
	require.Empty(t, repo.notificationError)
}

func TestCheckPayWorker_ExhaustionClosesOnlyAfterOrderExpiry(t *testing.T) {
	method := biz.PaymentMethod{Provider: "wechat", Product: "native"}
	payment := &biz.PaymentDO{ID: 8, Status: biz.PaymentStatusPending, Method: method.String(), OutTradeNo: "pay_8"}
	gateway := &workerGateway{result: &biz.PaymentQueryResult{Method: method, OutTradeNo: "pay_8", TradeState: biz.TradeStateNotPay}}
	repo := &workerRepo{payment: payment}
	worker := NewCheckPayWorker(gateway, repo, log.DefaultLogger)
	worker.recordOutput = func(context.Context, pollOutput) error { return nil }
	// The order window (plus the safety margin) is already over.
	job := &river.Job[biz.CheckPayArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args: biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", NotificationID: 17, Trigger: "prepay", MaxPolls: 1, PollIntervalSeconds: 10,
			OrderExpiresAt: time.Now().Add(-2 * biz.PaymentExpirySafetyMargin)},
	}
	require.NoError(t, worker.Work(context.Background(), job))
	require.Equal(t, 1, repo.closePendingCalls)
}

func TestCheckPayWorker_ExhaustionWithoutDeadlineDelegatesToRepository(t *testing.T) {
	method := biz.PaymentMethod{Provider: "wechat", Product: "native"}
	payment := &biz.PaymentDO{ID: 8, Status: biz.PaymentStatusPending, Method: method.String(), OutTradeNo: "pay_8"}
	gateway := &workerGateway{result: &biz.PaymentQueryResult{Method: method, OutTradeNo: "pay_8", TradeState: biz.TradeStateNotPay}}
	repo := &workerRepo{payment: payment}
	worker := NewCheckPayWorker(gateway, repo, log.DefaultLogger)
	worker.recordOutput = func(context.Context, pollOutput) error { return nil }
	// Existing jobs without a deadline also delegate the decision to PostgreSQL.
	job := &river.Job[biz.CheckPayArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args:   biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", NotificationID: 17, Trigger: "prepay", MaxPolls: 1, PollIntervalSeconds: 10},
	}
	require.NoError(t, worker.Work(context.Background(), job))
	require.Equal(t, 1, repo.closePendingCalls)
}

func TestCheckPayWorker_ExhaustionResolvesMissingDeadlineFromOrder(t *testing.T) {
	method := biz.PaymentMethod{Provider: "alipay", Product: "wap"}
	payment := &biz.PaymentDO{ID: 8, Status: biz.PaymentStatusPending, Method: method.String(), OutTradeNo: "pay_8"}
	gateway := &workerGateway{result: &biz.PaymentQueryResult{Method: method, OutTradeNo: "pay_8", TradeState: biz.TradeStateNotPay}}
	repo := &workerRepo{payment: payment, closePendingErr: &biz.PayCloseTooEarly{RetryAfter: 26 * time.Minute}}
	worker := NewCheckPayWorker(gateway, repo, log.DefaultLogger)
	worker.recordOutput = func(context.Context, pollOutput) error { return nil }
	job := &river.Job[biz.CheckPayArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args:   biz.CheckPayArgs{PaymentID: 8, Provider: "alipay", NotificationID: 17, Trigger: "callback", MaxPolls: 1, PollIntervalSeconds: 10},
	}
	err := worker.Work(context.Background(), job)
	var snooze *river.JobSnoozeError
	require.True(t, errors.As(err, &snooze))
	require.Equal(t, 26*time.Minute, snooze.Duration)
	require.Equal(t, 1, repo.closePendingCalls)
}

func TestCheckPayWorker_ExhaustionWithResolvedExpiredOrderCloses(t *testing.T) {
	method := biz.PaymentMethod{Provider: "alipay", Product: "wap"}
	payment := &biz.PaymentDO{ID: 8, Status: biz.PaymentStatusPending, Method: method.String(), OutTradeNo: "pay_8"}
	gateway := &workerGateway{result: &biz.PaymentQueryResult{Method: method, OutTradeNo: "pay_8", TradeState: biz.TradeStateNotPay}}
	repo := &workerRepo{payment: payment}
	worker := NewCheckPayWorker(gateway, repo, log.DefaultLogger)
	worker.recordOutput = func(context.Context, pollOutput) error { return nil }
	job := &river.Job[biz.CheckPayArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args:   biz.CheckPayArgs{PaymentID: 8, Provider: "alipay", NotificationID: 17, Trigger: "callback", MaxPolls: 1, PollIntervalSeconds: 10},
	}
	require.NoError(t, worker.Work(context.Background(), job))
	require.Equal(t, 1, repo.closePendingCalls)
}

func TestCheckPayWorker_ExhaustionExpiryLookupErrorRetries(t *testing.T) {
	method := biz.PaymentMethod{Provider: "alipay", Product: "wap"}
	payment := &biz.PaymentDO{ID: 8, Status: biz.PaymentStatusPending, Method: method.String(), OutTradeNo: "pay_8"}
	gateway := &workerGateway{result: &biz.PaymentQueryResult{Method: method, OutTradeNo: "pay_8", TradeState: biz.TradeStateNotPay}}
	repo := &workerRepo{payment: payment, closePendingErr: fmt.Errorf("db unavailable")}
	worker := NewCheckPayWorker(gateway, repo, log.DefaultLogger)
	worker.recordOutput = func(context.Context, pollOutput) error { return nil }
	job := &river.Job[biz.CheckPayArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args:   biz.CheckPayArgs{PaymentID: 8, Provider: "alipay", NotificationID: 17, Trigger: "callback", MaxPolls: 1, PollIntervalSeconds: 10},
	}
	require.Error(t, worker.Work(context.Background(), job))
	require.Equal(t, 1, repo.closePendingCalls)
}

func TestClosePayWorker_AppliesAuthoritativeTerminalState(t *testing.T) {
	method := biz.PaymentMethod{Provider: "wechat", Product: "native"}
	payment := &biz.PaymentDO{ID: 8, Method: method.String(), OutTradeNo: "pay_8", Amount: 10000, Currency: "CNY"}
	gateway := &workerGateway{result: &biz.PaymentQueryResult{
		Method: method, OutTradeNo: "pay_8", TransactionID: "tx_8",
		TradeState: biz.TradeStateSuccess, Amount: 10000, Currency: "CNY",
	}}
	repo := &workerRepo{payment: payment}
	worker := NewClosePayWorker(gateway, repo)
	job := &river.Job[biz.ClosePayArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args:   biz.ClosePayArgs{PaymentID: 8, Provider: "wechat", Reason: "order_expired"},
	}
	require.NoError(t, worker.Work(context.Background(), job))
	require.True(t, repo.applied)
	require.Equal(t, "close_pay", repo.appliedArgs.Trigger)
}

func TestClosePayWorker_ProviderOrderNotExistSettlesAsClosed(t *testing.T) {
	method := biz.PaymentMethod{Provider: "wechat", Product: "native"}
	payment := &biz.PaymentDO{ID: 8, Status: biz.PaymentStatusClosePending, Method: method.String(), OutTradeNo: "pay_8", Amount: 10000, Currency: "CNY"}
	gateway := &workerGateway{err: biz.ErrProviderOrderNotExist}
	repo := &workerRepo{payment: payment}
	worker := NewClosePayWorker(gateway, repo)
	job := &river.Job[biz.ClosePayArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args:   biz.ClosePayArgs{PaymentID: 8, Provider: "wechat", Reason: "order_expired"},
	}
	require.NoError(t, worker.Work(context.Background(), job))
	require.True(t, repo.applied)
	require.Equal(t, "close_pay", repo.appliedArgs.Trigger)
	require.Equal(t, biz.TradeStateClosed, repo.appliedResult.TradeState)
	require.Equal(t, payment.Amount, repo.appliedResult.Amount)
	require.Equal(t, 1, gateway.queries)
}

func TestClosePayWorker_ProviderOrderNotExistAfterPrepayRequiresReconciliation(t *testing.T) {
	method := biz.PaymentMethod{Provider: "wechat", Product: "native"}
	payment := &biz.PaymentDO{
		ID: 8, Method: method.String(), OutTradeNo: "pay_8", Amount: 10000, Currency: "CNY",
		// Prepay finalized: the provider must know this trade, so "order not
		// exist" points at a configuration error and must never auto-close.
		Action: biz.PaymentAction{Type: biz.PaymentActionInvoke},
	}
	gateway := &workerGateway{err: biz.ErrProviderOrderNotExist}
	repo := &workerRepo{payment: payment}
	worker := NewClosePayWorker(gateway, repo)
	job := &river.Job[biz.ClosePayArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1},
		Args:   biz.ClosePayArgs{PaymentID: 8, Provider: "wechat", Reason: "order_expired"},
	}
	require.NoError(t, worker.Work(context.Background(), job))
	require.False(t, repo.applied)
	require.NotNil(t, repo.reconciled)
	require.Equal(t, "provider_order_not_exist", repo.reconciled.Reason)
	require.Equal(t, int64(8), repo.reconciled.PaymentID)
}

type reaperExpiryRepo struct {
	grace   time.Duration
	limit   int
	orders  []int64
	err     error
	calls   int
	missing bool
}

func (r *reaperExpiryRepo) ExpireOrder(context.Context, int64) error { return nil }
func (r *reaperExpiryRepo) ReapOverdueOrders(_ context.Context, grace time.Duration, limit int) ([]int64, error) {
	r.calls++
	r.grace = grace
	r.limit = limit
	if r.missing {
		return nil, nil
	}
	return r.orders, r.err
}

func TestReapExpiredOrdersWorker_ReenqueuesOverdueOrders(t *testing.T) {
	repo := &reaperExpiryRepo{orders: []int64{1, 2}}
	worker := NewReapExpiredOrdersWorker(repo, log.DefaultLogger)
	job := &river.Job[biz.ReapExpiredOrdersArgs]{JobRow: &rivertype.JobRow{}, Args: biz.ReapExpiredOrdersArgs{}}
	require.NoError(t, worker.Work(context.Background(), job))
	require.Equal(t, 1, repo.calls)
	require.Equal(t, reapOrderGrace, repo.grace)
	require.Equal(t, reapBatchLimit, repo.limit)
}

func TestReapExpiredOrdersWorker_RequiresRepo(t *testing.T) {
	worker := NewReapExpiredOrdersWorker(&reaperExpiryRepo{missing: true}, log.DefaultLogger)
	job := &river.Job[biz.ReapExpiredOrdersArgs]{JobRow: &rivertype.JobRow{}, Args: biz.ReapExpiredOrdersArgs{}}
	require.NoError(t, worker.Work(context.Background(), job))
	nilWorker := NewReapExpiredOrdersWorker(nil, log.DefaultLogger)
	err := nilWorker.Work(context.Background(), job)
	require.Error(t, err)
	require.Contains(t, err.Error(), "requires a repository")
}

type reaperPaymentUsecase struct {
	olderThan time.Duration
	limit     int
	settled   int
	err       error
}

func (u *reaperPaymentUsecase) PrepayForOrder(context.Context, biz.PrepayForOrderArgs) (*biz.PrepayForOrderResult, error) {
	return nil, nil
}

func (u *reaperPaymentUsecase) GetPayment(context.Context, biz.Actor, int64) (*biz.PaymentDO, error) {
	return nil, nil
}

func (u *reaperPaymentUsecase) GetPaymentByOrder(context.Context, biz.Actor, int64) (*biz.PaymentDO, error) {
	return nil, nil
}

func (u *reaperPaymentUsecase) QueryPayment(context.Context, biz.Actor, string) (*biz.PaymentQueryResult, error) {
	return nil, nil
}

func (u *reaperPaymentUsecase) ClosePayment(context.Context, biz.Actor, string) (*biz.PaymentCloseResult, error) {
	return nil, nil
}

func (u *reaperPaymentUsecase) RefundPayment(context.Context, biz.Actor, int64) (*biz.PaymentRefundResult, error) {
	return nil, nil
}

func (u *reaperPaymentUsecase) ReconcilePendingRefunds(_ context.Context, olderThan time.Duration, limit int) (int, error) {
	u.olderThan = olderThan
	u.limit = limit
	return u.settled, u.err
}

func (u *reaperPaymentUsecase) CreateCheckJob(context.Context, int64, int, time.Duration, time.Duration, string) (*biz.MQJob, error) {
	return nil, nil
}

func (u *reaperPaymentUsecase) HandleNotification(context.Context, string, *http.Request) error {
	return nil
}

func TestReconcileRefundsWorker_RetriesPendingRefunds(t *testing.T) {
	uc := &reaperPaymentUsecase{settled: 2}
	worker := NewReconcileRefundsWorker(uc, log.DefaultLogger)
	job := &river.Job[biz.ReconcileRefundsArgs]{JobRow: &rivertype.JobRow{}, Args: biz.ReconcileRefundsArgs{}}
	require.NoError(t, worker.Work(context.Background(), job))
	require.Equal(t, refundReconcileGrace, uc.olderThan)
	require.Equal(t, reapBatchLimit, uc.limit)
}

func TestPeriodicJobsCoverBothBackstops(t *testing.T) {
	// One periodic schedule per backstop sweep; the args kinds are asserted by
	// the workers themselves, here we only guard the schedule count so a new
	// sweep cannot be added without extending this test.
	require.Len(t, NewPeriodicJobs(), 5)
}

func TestClosePayWorker_RequeriesPaymentThatWinsCloseRace(t *testing.T) {
	for _, state := range []biz.TradeState{biz.TradeStateSuccess, biz.TradeStateClosed, biz.TradeStateNotPay} {
		t.Run(string(state), func(t *testing.T) {
			method := biz.PaymentMethod{Provider: "alipay", Product: "wap"}
			payment := &biz.PaymentDO{ID: 8, Method: method.String(), OutTradeNo: "pay_8", Amount: 100, Currency: "CNY"}
			gateway := &workerGateway{result: &biz.PaymentQueryResult{TradeState: biz.TradeStateNotPay}, closeErr: biz.ErrProviderTradeStateConflict,
				afterClose: &biz.PaymentQueryResult{Method: method, OutTradeNo: "pay_8", TransactionID: "paid_tx", Amount: 100, Currency: "CNY", TradeState: state}}
			repo := &workerRepo{payment: payment}
			err := NewClosePayWorker(gateway, repo).Work(context.Background(), &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.ClosePayArgs{PaymentID: 8, Provider: "alipay"}})
			require.Equal(t, 2, gateway.queries)
			if state.IsTerminal() {
				require.NoError(t, err)
				require.Equal(t, state, repo.appliedResult.TradeState)
			} else {
				require.ErrorIs(t, err, biz.ErrProviderTradeStateConflict)
				require.False(t, repo.applied)
			}
		})
	}
}

func TestClosePayWorker_UnopenedAlipayRequiresExpiredSignedParameters(t *testing.T) {
	dbNow := time.Now().Add(-time.Hour) // worker is an hour ahead of PostgreSQL
	for _, product := range []string{"app", "wap"} {
		for _, tc := range []struct {
			name           string
			deadline       time.Time
			closed, snooze bool
		}{
			{"still payable", dbNow.Add(10 * time.Minute), false, true},
			{"inside safety margin", dbNow.Add(-time.Second), false, true},
			{"expired safely", dbNow.Add(-2 * biz.PaymentExpirySafetyMargin), true, false},
			{"legacy unbounded", time.Time{}, false, false},
		} {
			t.Run(product+"/"+tc.name, func(t *testing.T) {
				payload, err := json.Marshal(biz.SignedPaymentPayload{Payload: "signed_parameters", ExpiresAt: tc.deadline, ProviderAccount: "account_1"})
				require.NoError(t, err)
				payment := &biz.PaymentDO{ID: 8, Method: "alipay:" + product, OutTradeNo: "pay_8", Amount: 100, Currency: "CNY", PrepayAttempts: 1,
					Action: biz.PaymentAction{Type: biz.PaymentActionInvoke, Payload: payload}}
				repo := &workerRepo{payment: payment, databaseTime: dbNow}
				gateway := &workerGateway{err: biz.ErrProviderOrderNotExist}
				err = NewClosePayWorker(gateway, repo).Work(context.Background(), &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.ClosePayArgs{PaymentID: 8, Provider: "alipay"}})
				require.Equal(t, 1, gateway.queries)
				if tc.snooze {
					var snooze *river.JobSnoozeError
					require.ErrorAs(t, err, &snooze)
					require.Equal(t, tc.deadline.Add(biz.PaymentExpirySafetyMargin).Sub(dbNow), snooze.Duration)
					require.Nil(t, repo.reconciled)
				} else {
					require.NoError(t, err)
					if !tc.closed {
						require.NotNil(t, repo.reconciled)
					}
				}
				require.Equal(t, tc.closed, repo.applied)
				if tc.closed {
					require.Equal(t, dbNow, repo.appliedArgs.ConfirmSignedAbsentAt)
					require.Equal(t, biz.TradeStateClosed, repo.appliedResult.TradeState)
				}
			})
		}
	}
}

func TestClosePayWorker_HandlesExistingTradeBeforeSignedDeadline(t *testing.T) {
	now := time.Now()
	method := biz.PaymentMethod{Provider: "alipay", Product: "wap"}
	payload, err := json.Marshal(biz.SignedPaymentPayload{Payload: "signed_parameters", ExpiresAt: now.Add(25 * time.Minute), ProviderAccount: "account_1"})
	require.NoError(t, err)
	for _, state := range []biz.TradeState{biz.TradeStateSuccess, biz.TradeStateNotPay} {
		t.Run(string(state), func(t *testing.T) {
			payment := &biz.PaymentDO{ID: 8, Status: biz.PaymentStatusClosePending, Method: method.String(), OutTradeNo: "pay_8",
				Action: biz.PaymentAction{Type: biz.PaymentActionRedirect, Payload: payload}}
			repo := &workerRepo{payment: payment, databaseTime: now}
			gateway := &workerGateway{result: &biz.PaymentQueryResult{Method: method, OutTradeNo: payment.OutTradeNo, TradeState: state}}
			job := &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.ClosePayArgs{
				PaymentID: payment.ID, Provider: method.Provider, Reason: biz.PaymentTriggerAPIClose}}
			require.NoError(t, NewClosePayWorker(gateway, repo).Work(context.Background(), job))
			require.Equal(t, 1, gateway.queries)
			require.Equal(t, "account_1", gateway.query.ExpectedProviderAccount)
			require.NotNil(t, repo.appliedResult)
			want := state
			if state == biz.TradeStateNotPay {
				require.Equal(t, 1, gateway.closes)
				want = biz.TradeStateClosed
			} else {
				require.Zero(t, gateway.closes)
			}
			require.Equal(t, want, repo.appliedResult.TradeState)
			require.True(t, repo.appliedArgs.ConfirmSignedAbsentAt.IsZero())
		})
	}
}

func TestClosePayWorker_MissingActionDoesNotProveNoDispatch(t *testing.T) {
	payment := &biz.PaymentDO{ID: 8, Method: "wechat:native", OutTradeNo: "pay_8", PrepayAttempts: 1}
	repo := &workerRepo{payment: payment}
	err := NewClosePayWorker(&workerGateway{err: biz.ErrProviderOrderNotExist}, repo).Work(context.Background(), &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.ClosePayArgs{PaymentID: 8, Provider: "wechat"}})
	require.NoError(t, err)
	require.False(t, repo.applied)
	require.NotNil(t, repo.reconciled)
}

// A prepay that failed before signing — for example an adapter rejection in
// the deadline second — leaves attempts > 0 with no action. Alipay APP/WAP
// prepay never transmits anything, so provider absence proves the trade was
// never dispatched and the payment must auto-close: manual reconciliation here
// would block order expiry and keep the reserved stock locked forever.
func TestClosePayWorker_FailedLocalSigningPrepayProvablyNeverDispatched(t *testing.T) {
	for _, product := range []string{"app", "wap"} {
		for _, status := range []string{biz.PaymentStatusClosePending, biz.PaymentStatusClosed} {
			t.Run(product+"/"+status, func(t *testing.T) {
				payment := &biz.PaymentDO{
					ID: 8, Status: status, Method: "alipay:" + product,
					OutTradeNo: "pay_8", Amount: 100, Currency: "CNY", PrepayAttempts: 1,
				}
				repo := &workerRepo{payment: payment}
				err := NewClosePayWorker(&workerGateway{err: biz.ErrProviderOrderNotExist}, repo).
					Work(context.Background(), &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.ClosePayArgs{PaymentID: 8, Provider: "alipay", Reason: "order_expired"}})
				require.NoError(t, err)
				require.True(t, repo.applied, "the unissued payment must settle as closed")
				require.Equal(t, biz.TradeStateClosed, repo.appliedResult.TradeState)
				require.Nil(t, repo.reconciled, "provably unsent prepay failures must not require manual reconciliation")
			})
		}
	}
}

// A lease held while the close job runs means a prepay could still be signing;
// wait for it to finish or expire instead of requiring manual reconciliation.
func TestClosePayWorker_HeldPrepaySnoozes(t *testing.T) {
	now := time.Now()
	lease := now.Add(30 * time.Second)
	payment := &biz.PaymentDO{
		ID: 8, Status: biz.PaymentStatusClosePending, Method: "alipay:app",
		OutTradeNo: "pay_8", PrepayAttempts: 1, PrepayLeaseUntil: &lease,
	}
	repo := &workerRepo{payment: payment, databaseTime: now}
	err := NewClosePayWorker(&workerGateway{err: biz.ErrProviderOrderNotExist}, repo).
		Work(context.Background(), &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.ClosePayArgs{PaymentID: 8, Provider: "alipay"}})
	var snooze *river.JobSnoozeError
	require.ErrorAs(t, err, &snooze)
	require.False(t, repo.applied)
	require.Nil(t, repo.reconciled)
}

func (r *workerRepo) GetPaymentForJob(ctx context.Context, id int64) (*biz.PaymentDO, error) {
	return r.GetPayment(ctx, id)
}

func TestManualRetryWorkersFenceVersionAndStatus(t *testing.T) {
	for _, kind := range []string{biz.CheckPayJobKind, biz.ClosePayJobKind} {
		for _, tc := range []struct {
			name    string
			version int64
			status  string
			queries int
		}{
			{"resolved", 3, biz.ReconciliationStatusResolved, 0},
			{"new retry", 4, biz.ReconciliationStatusProcessing, 0},
			{"not processing", 2, biz.ReconciliationStatusRequired, 0},
			{"current", 2, biz.ReconciliationStatusProcessing, 1},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				repo := &workerRepo{payment: &biz.PaymentDO{ID: 8, Method: "wechat:native", ReconciliationVersion: tc.version, ReconciliationStatus: tc.status}}
				gateway := &workerGateway{err: errors.New("timeout")}
				var err error
				if kind == biz.CheckPayJobKind {
					err = NewCheckPayWorker(gateway, repo, log.DefaultLogger).Work(context.Background(), &river.Job[biz.CheckPayArgs]{JobRow: &rivertype.JobRow{Attempt: 8}, Args: biz.CheckPayArgs{PaymentID: 8, Provider: "wechat", ReconciliationVersion: 2}})
				} else {
					err = NewClosePayWorker(gateway, repo).Work(context.Background(), &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 8}, Args: biz.ClosePayArgs{PaymentID: 8, Provider: "wechat", ReconciliationVersion: 2}})
				}
				if tc.queries == 0 {
					require.NoError(t, err)
				} else {
					require.EqualError(t, err, "timeout")
				}
				require.Equal(t, tc.queries, gateway.queries)
				require.False(t, repo.applied)
				require.Nil(t, repo.reconciled)
			})
		}
	}
}

func TestClosePayWorker_ExpiredLeaseIsSafeOnlyForLocalSigning(t *testing.T) {
	for _, method := range []string{"alipay:app", "alipay:wap", "wechat:native"} {
		t.Run(method, func(t *testing.T) {
			lease := time.Now().Add(-time.Minute)
			repo := &workerRepo{databaseTime: time.Now(), payment: &biz.PaymentDO{ID: 8, Status: biz.PaymentStatusClosePending, Method: method, OutTradeNo: "pay_8", PrepayAttempts: 1, PrepayLeaseToken: "late-signer", PrepayLeaseUntil: &lease}}
			parsed, err := biz.ParsePaymentMethod(method)
			require.NoError(t, err)
			err = NewClosePayWorker(&workerGateway{err: biz.ErrProviderOrderNotExist}, repo).Work(context.Background(), &river.Job[biz.ClosePayArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: biz.ClosePayArgs{PaymentID: 8, Provider: parsed.Provider}})
			require.NoError(t, err)
			if parsed.Provider == "alipay" {
				require.True(t, repo.applied)
				require.True(t, repo.appliedArgs.ConfirmUnissued, "settlement must recheck absence proof under lock")
				require.Nil(t, repo.reconciled)
			} else {
				require.False(t, repo.applied)
				require.NotNil(t, repo.reconciled)
			}
		})
	}
}
