package biz

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/require"
)

type paymentTestGateway struct {
	prepayReq       PaymentPrepayRequest
	prepayCalled    bool
	prepayResult    *PaymentPrepayResult
	closeResult     *PaymentCloseResult
	closeErr        error
	queryResult     *PaymentQueryResult
	queryErr        error
	refundReq       PaymentRefundRequest
	refundResult    *PaymentRefundResult
	refundErr       error
	refundCalled    bool
	capabilities    PaymentCapabilities
	capabilitiesErr error
	txActive        *bool
	notification    *PaymentNotification
}

func (g *paymentTestGateway) Capabilities(PaymentMethod) (PaymentCapabilities, error) {
	return g.capabilities, g.capabilitiesErr
}
func (*paymentTestGateway) ValidatePrepay(PaymentMethod, map[string]string) error { return nil }
func (g *paymentTestGateway) Prepay(_ context.Context, req PaymentPrepayRequest) (*PaymentPrepayResult, error) {
	if g.txActive != nil && *g.txActive {
		panic("provider call executed in database transaction")
	}
	g.prepayReq = req
	g.prepayCalled = true
	return g.prepayResult, nil
}
func (g *paymentTestGateway) Query(context.Context, PaymentQueryRequest) (*PaymentQueryResult, error) {
	return g.queryResult, g.queryErr
}
func (g *paymentTestGateway) Close(context.Context, PaymentCloseRequest) (*PaymentCloseResult, error) {
	if g.txActive != nil && *g.txActive {
		panic("provider close executed in database transaction")
	}
	return g.closeResult, g.closeErr
}
func (g *paymentTestGateway) Refund(_ context.Context, req PaymentRefundRequest) (*PaymentRefundResult, error) {
	if g.txActive != nil && *g.txActive {
		panic("provider refund executed in database transaction")
	}
	g.refundReq = req
	g.refundCalled = true
	return g.refundResult, g.refundErr
}
func (g *paymentTestGateway) ParseAndVerifyNotification(string, *http.Request) (*PaymentNotification, error) {
	return g.notification, nil
}
func (g *paymentTestGateway) NotificationAck(string, bool) (PaymentNotificationAck, error) {
	return DefaultPaymentNotificationAck(), nil
}

type paymentTestRepo struct {
	payment               *PaymentDO
	created               CreatePaymentArgs
	pendingAction         PaymentAction
	closePending          bool
	applied               bool
	appliedResult         *PaymentQueryResult
	refund                *PaymentRefund
	refundApplied         bool
	refundError           string
	refundDefinitive      *bool
	refundErrorCalls      int
	staleRefunds          []PaymentRefund
	reconciliationFailure *ReconciliationFailure
}

func (r *paymentTestRepo) CreatePayment(_ context.Context, args CreatePaymentArgs) (*PaymentDO, error) {
	r.created = args
	r.payment = &PaymentDO{ID: 7, OrderID: args.OrderID, UserID: args.UserID, Amount: args.Amount, Currency: args.Currency, Method: args.Method, OutTradeNo: args.OutTradeNo, Status: PaymentStatusCreating}
	return r.payment, nil
}
func (r *paymentTestRepo) ClaimPaymentPrepay(_ context.Context, _ int64, token string, _ time.Duration) (*PaymentDO, error) {
	r.payment.PrepayLeaseToken = token
	return r.payment, nil
}
func (r *paymentTestRepo) FinalizePaymentPrepay(_ context.Context, _ int64, _ string, action PaymentAction) (*PaymentDO, error) {
	r.pendingAction = action
	r.payment.Status = PaymentStatusPending
	r.payment.Action = action
	return r.payment, nil
}
func (r *paymentTestRepo) RecordPaymentPrepayError(context.Context, int64, string, string) error {
	return nil
}
func (r *paymentTestRepo) GetPayment(context.Context, int64) (*PaymentDO, error) {
	return r.payment, nil
}
func (r *paymentTestRepo) GetLatestPaymentByOrder(context.Context, int64) (*PaymentDO, error) {
	return r.payment, nil
}
func (r *paymentTestRepo) GetActivePaymentByOrderMethod(context.Context, int64, string) (*PaymentDO, error) {
	return nil, ErrPaymentNotFound
}
func (r *paymentTestRepo) GetPaymentByOutTradeNo(context.Context, string) (*PaymentDO, error) {
	return r.payment, nil
}
func (r *paymentTestRepo) GetDatabaseTime(context.Context) (time.Time, error) {
	return time.Time{}, nil
}
func (r *paymentTestRepo) BeginPaymentNotificationProcessing(context.Context, int64, string, string) (bool, error) {
	return true, nil
}
func (r *paymentTestRepo) RecordPaymentNotificationError(context.Context, int64, string) error {
	return nil
}
func (r *paymentTestRepo) MarkPaymentNotificationFailed(context.Context, int64, string) error {
	return nil
}
func (r *paymentTestRepo) ApplyPayQuery(_ context.Context, _ CheckPayArgs, result *PaymentQueryResult) error {
	r.applied = true
	r.appliedResult = result
	return nil
}
func (r *paymentTestRepo) MarkPayClosePending(context.Context, CheckPayArgs) error {
	r.closePending = true
	return nil
}
func (r *paymentTestRepo) MarkExpiredPayClosePending(context.Context, CheckPayArgs) error {
	panic("API must never use the timeout close path")
}
func (r *paymentTestRepo) PreparePaymentRefund(_ context.Context, paymentID int64, outRefundNo string) (*PaymentDO, *PaymentRefund, error) {
	if r.refund == nil {
		r.refund = &PaymentRefund{
			ID: 11, PaymentID: paymentID, OrderID: r.payment.OrderID, UserID: r.payment.UserID,
			OutRefundNo: outRefundNo, TotalAmount: r.payment.Amount, RefundAmount: r.payment.Amount,
			Currency: r.payment.Currency, Status: PaymentRefundStatusPending,
		}
	}
	return r.payment, r.refund, nil
}
func (r *paymentTestRepo) PreparePendingRefund(ctx context.Context, id, refundID int64) (*PaymentDO, *PaymentRefund, error) {
	if r.refund != nil && r.refund.Status != PaymentRefundStatusPending {
		return nil, nil, nil
	}
	return r.payment, r.refund, nil
}
func (r *paymentTestRepo) RecordPaymentRefundError(_ context.Context, _ int64, lastError string, definitive bool) error {
	r.refundError = lastError
	r.refundDefinitive = &definitive
	r.refundErrorCalls++
	return nil
}
func (r *paymentTestRepo) ApplyPaymentRefund(context.Context, int64, int64) error {
	r.refundApplied = true
	r.payment.Status = PaymentStatusRefunded
	r.refund.Status = PaymentRefundStatusSuccess
	return nil
}
func (r *paymentTestRepo) ListStalePendingRefunds(context.Context, time.Duration, int) ([]PaymentRefund, error) {
	return r.staleRefunds, nil
}

func (r *paymentTestRepo) MarkReconciliationRequired(_ context.Context, failure ReconciliationFailure) error {
	r.reconciliationFailure = &failure
	return nil
}
func (r *paymentTestRepo) RecordReconciliationFailure(context.Context, ReconciliationFailure) error {
	return nil
}

type orderTestRepo struct{ order Order }

func (r *orderTestRepo) CreateOrder(context.Context, CreateOrderArgs) (Order, error) {
	return Order{}, nil
}
func (r *orderTestRepo) GetOrder(context.Context, int64) (Order, error) { return r.order, nil }
func (r *orderTestRepo) GetOrderByOrderNo(context.Context, string) (Order, error) {
	return r.order, nil
}
func (r *orderTestRepo) GetOrderByUser(context.Context, int64, int64) (Order, error) {
	return r.order, nil
}
func (r *orderTestRepo) OrderCoverObjects(context.Context, []int64) (map[int64]ObjectRef, error) {
	panic("unexpected order covers")
}
func (r *orderTestRepo) HasOngoingOrders(context.Context, int64) (bool, error) { return false, nil }
func (r *orderTestRepo) ListOrderPage(context.Context, ListOrdersReq) ([]Order, int64, error) {
	return nil, 0, nil
}
func (r *orderTestRepo) CancelOrderByUser(context.Context, int64, int64) error { return nil }

type paymentTestTx struct{ active bool }

func (t *paymentTestTx) InTxSnapshot(ctx context.Context, fn func(context.Context) error) error {
	return t.InTx(ctx, fn)
}

func (t *paymentTestTx) InTx(ctx context.Context, fn func(context.Context) error) error {
	t.active = true
	defer func() { t.active = false }()
	return fn(ctx)
}

type paymentTestJobs struct {
	tx       *paymentTestTx
	enqueued bool
	args     CheckPayArgs
}

type paymentTestNotifications struct{ enqueued bool }

func (r *paymentTestNotifications) PersistAndEnqueueNotification(context.Context, *PaymentNotification, CheckPayArgs) (bool, error) {
	r.enqueued = true
	return false, nil
}

func (j *paymentTestJobs) EnqueueCheckPay(context.Context, CheckPayArgs, time.Duration) (*MQJob, error) {
	return nil, stderrors.New("non-transactional enqueue is forbidden in this test")
}
func (j *paymentTestJobs) EnqueueCheckPayTx(_ context.Context, args CheckPayArgs, _ time.Duration) (*MQJob, error) {
	if j.tx == nil || !j.tx.active {
		return nil, stderrors.New("enqueue did not run in transaction")
	}
	j.enqueued, j.args = true, args
	return &MQJob{ID: 1}, nil
}
func (j *paymentTestJobs) EnqueueClosePay(context.Context, ClosePayArgs, time.Duration) (*MQJob, error) {
	return &MQJob{ID: 2}, nil
}
func (j *paymentTestJobs) EnqueueClosePayTx(context.Context, ClosePayArgs, time.Duration) (*MQJob, error) {
	return &MQJob{ID: 2}, nil
}
func (j *paymentTestJobs) GetMQJob(context.Context, int64) (*MQJob, error) { return nil, nil }

type paymentTestID struct{}

func (paymentTestID) GenerateString() string                 { return "payment_99" }
func (paymentTestID) GenerateOrderNo32(string) string        { return "payment_99" }
func (paymentTestID) GenerateOrderNo64(string, int64) string { return "payment_99" }

func TestPrepayForOrder_UsesDatabaseAmountAndCallsProviderOutsideTransaction(t *testing.T) {
	tx := &paymentTestTx{}
	actionPayload := json.RawMessage(`{"url":"https://pay.example"}`)
	gateway := &paymentTestGateway{txActive: &tx.active, prepayResult: &PaymentPrepayResult{Action: PaymentAction{Type: PaymentActionRedirect, Payload: actionPayload}}}
	repo := &paymentTestRepo{}
	orders := &orderTestRepo{order: Order{ID: 5, UserID: 42, TotalAmount: 10000, Currency: "CNY", Status: OrderStatusPendingPayment, OutTradeNo: "order_5", ExpiresAt: time.Now().Add(time.Minute)}}
	uc := NewPaymentUsecase(gateway, repo, nil, orders, nil, tx, paymentTestID{}, log.DefaultLogger)

	result, err := uc.PrepayForOrder(context.Background(), PrepayForOrderArgs{OrderNo: "order_5", UserID: 42, Method: PaymentMethod{Provider: "alipay", Product: "wap"}})
	require.NoError(t, err)
	require.Equal(t, int64(10000), gateway.prepayReq.Amount)
	require.Equal(t, int64(10000), repo.created.Amount)
	require.Equal(t, "CNY", gateway.prepayReq.Currency)
	require.Equal(t, orders.order.ExpiresAt, gateway.prepayReq.ExpiresAt)
	require.Equal(t, "Order order_5", gateway.prepayReq.Description)
	require.Equal(t, PaymentActionRedirect, result.Prepay.Action.Type)
}

func TestPrepayForOrder_EnqueuesCheckPayWithOrderExpiry(t *testing.T) {
	tx := &paymentTestTx{}
	actionPayload := json.RawMessage(`{"url":"https://pay.example"}`)
	gateway := &paymentTestGateway{txActive: &tx.active, capabilities: PaymentCapabilities{RequiresPoll: true}, prepayResult: &PaymentPrepayResult{Action: PaymentAction{Type: PaymentActionRedirect, Payload: actionPayload}}}
	repo := &paymentTestRepo{}
	expiry := time.Now().Add(25 * time.Minute)
	orders := &orderTestRepo{order: Order{ID: 5, UserID: 42, TotalAmount: 10000, Currency: "CNY", Status: OrderStatusPendingPayment, OutTradeNo: "order_5", ExpiresAt: expiry}}
	jobs := &paymentTestJobs{tx: tx}
	uc := NewPaymentUsecase(gateway, repo, nil, orders, jobs, tx, paymentTestID{}, log.DefaultLogger)

	_, err := uc.PrepayForOrder(context.Background(), PrepayForOrderArgs{OrderNo: "order_5", UserID: 42, Method: PaymentMethod{Provider: "wechat", Product: "native"}})
	require.NoError(t, err)
	require.True(t, jobs.enqueued)
	require.Equal(t, "prepay", jobs.args.Trigger)
	// The poll worker must not close a payment before the order window ends.
	require.Equal(t, expiry, jobs.args.OrderExpiresAt)
}

func TestClosePayment_PersistsIntentAndJobBeforeProviderCall(t *testing.T) {
	tx := &paymentTestTx{}
	payment := &PaymentDO{ID: 7, OrderID: 5, UserID: 42, Amount: 10000, Currency: "CNY", Method: "newpay:app", OutTradeNo: "payment_7", Status: PaymentStatusPending}
	repo := &paymentTestRepo{payment: payment}
	jobs := &paymentTestJobs{tx: tx}
	gateway := &paymentTestGateway{
		txActive: &tx.active, capabilities: PaymentCapabilities{SupportsClose: true},
		closeResult: &PaymentCloseResult{Method: PaymentMethod{Provider: "newpay", Product: "app"}, OutTradeNo: payment.OutTradeNo, Success: true},
	}
	uc := NewPaymentUsecase(gateway, repo, nil, &orderTestRepo{}, jobs, tx, paymentTestID{}, log.DefaultLogger)
	result, err := uc.ClosePayment(context.Background(), Actor{ID: payment.UserID, Role: RoleUser}, payment.OutTradeNo)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.True(t, repo.closePending)
	require.True(t, repo.applied)
}

func TestRefundPayment_UsesPersistedRefundNumberOutsideTransaction(t *testing.T) {
	tx := &paymentTestTx{}
	payment := &PaymentDO{
		ID: 7, OrderID: 5, UserID: 42, Amount: 10000, Currency: "CNY",
		Method: "alipay:wap", OutTradeNo: "payment_7", ThirdPartyTxID: "trade_7",
		Status: PaymentStatusSuccess, Action: refundSignedAction,
	}
	repo := &paymentTestRepo{payment: payment}
	gateway := &paymentTestGateway{
		txActive: &tx.active, capabilities: PaymentCapabilities{SupportsRefund: true},
		refundResult: &PaymentRefundResult{
			OutTradeNo: payment.OutTradeNo, TransactionID: payment.ThirdPartyTxID,
			OutRefundNo: "payment_99", Amount: payment.Amount, Currency: payment.Currency, Success: true,
		},
	}
	uc := NewPaymentUsecase(gateway, repo, nil, &orderTestRepo{}, nil, tx, paymentTestID{}, log.DefaultLogger)
	result, err := uc.RefundPayment(context.Background(), Actor{ID: 1, Role: RoleAdmin}, payment.ID)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.True(t, repo.refundApplied)
	require.Equal(t, "payment_99", gateway.refundReq.OutRefundNo)
	require.Equal(t, "original-account", gateway.refundReq.ExpectedProviderAccount)
	require.Equal(t, payment.Amount, gateway.refundReq.Amount)
	require.Equal(t, PaymentStatusRefunded, payment.Status)
}

func TestRefundPayment_AlreadySucceededIsIdempotent(t *testing.T) {
	payment := &PaymentDO{
		ID: 7, OrderID: 5, UserID: 42, Amount: 10000, Currency: "CNY",
		Method: "alipay:wap", OutTradeNo: "payment_7", Status: PaymentStatusRefunded,
	}
	repo := &paymentTestRepo{
		payment: payment,
		refund: &PaymentRefund{
			ID: 11, PaymentID: payment.ID, OrderID: payment.OrderID, UserID: payment.UserID,
			OutRefundNo: "refund_existing", TotalAmount: payment.Amount, RefundAmount: payment.Amount,
			Currency: payment.Currency, Status: PaymentRefundStatusSuccess,
		},
	}
	gateway := &paymentTestGateway{capabilities: PaymentCapabilities{SupportsRefund: true}}
	uc := NewPaymentUsecase(gateway, repo, nil, &orderTestRepo{}, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	result, err := uc.RefundPayment(context.Background(), Actor{ID: 1, Role: RoleAdmin}, payment.ID)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, "refund_existing", result.OutRefundNo)
	require.False(t, gateway.refundCalled)
}

func TestRefundPayment_RecordsProviderRejection(t *testing.T) {
	payment := &PaymentDO{
		ID: 7, OrderID: 5, UserID: 42, Amount: 10000, Currency: "CNY",
		Method: "alipay:wap", OutTradeNo: "payment_7", Status: PaymentStatusSuccess, Action: refundSignedAction,
	}
	repo := &paymentTestRepo{payment: payment}
	gateway := &paymentTestGateway{
		capabilities: PaymentCapabilities{SupportsRefund: true},
		refundResult: &PaymentRefundResult{RawCode: "ACQ.TRADE_NOT_EXIST"},
		refundErr:    stderrors.New("refund rejected"),
	}
	uc := NewPaymentUsecase(gateway, repo, nil, &orderTestRepo{}, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	_, err := uc.RefundPayment(context.Background(), Actor{ID: 1, Role: RoleAdmin}, payment.ID)
	require.Error(t, err)
	require.Equal(t, "refund rejected", repo.refundError)
	require.False(t, repo.refundApplied)
}

func TestRefundPayment_RejectsUnsupportedProviderBeforeCreatingRefund(t *testing.T) {
	payment := &PaymentDO{ID: 7, UserID: 42, Method: "wechat:app", Status: PaymentStatusSuccess}
	repo := &paymentTestRepo{payment: payment}
	gateway := &paymentTestGateway{}
	uc := NewPaymentUsecase(gateway, repo, nil, &orderTestRepo{}, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	_, err := uc.RefundPayment(context.Background(), Actor{ID: 1, Role: RoleAdmin}, payment.ID)
	require.Error(t, err)
	require.Nil(t, repo.refund)
	require.False(t, gateway.refundCalled)
}

func TestPrepayForOrder_CapabilitiesErrorPreventsProviderPrepay(t *testing.T) {
	tx := &paymentTestTx{}
	gateway := &paymentTestGateway{txActive: &tx.active, capabilitiesErr: stderrors.New("capabilities unavailable")}
	repo := &paymentTestRepo{}
	orders := &orderTestRepo{order: Order{ID: 5, UserID: 42, TotalAmount: 10000, Currency: "CNY", Status: OrderStatusPendingPayment, OutTradeNo: "order_5"}}
	uc := NewPaymentUsecase(gateway, repo, nil, orders, nil, tx, paymentTestID{}, log.DefaultLogger)

	_, err := uc.PrepayForOrder(context.Background(), PrepayForOrderArgs{OrderNo: "order_5", UserID: 42, Method: PaymentMethod{Provider: "alipay", Product: "wap"}})
	require.Error(t, err)
	require.False(t, gateway.prepayCalled, "provider prepay must not run when capabilities lookup fails")
	require.Nil(t, repo.payment, "unsupported methods must not create an active payment row")
}

func TestHandleNotification_RejectsVerifiedAmountMismatchAndRequiresReconciliation(t *testing.T) {
	payment := &PaymentDO{ID: 7, Amount: 10000, Currency: "CNY", Method: "alipay:wap", OutTradeNo: "payment_7"}
	repo := &paymentTestRepo{payment: payment}
	notifications := &paymentTestNotifications{}
	gateway := &paymentTestGateway{notification: &PaymentNotification{
		Provider: "alipay", OutTradeNo: payment.OutTradeNo, TransactionID: "trade_7", Amount: 1, Currency: "CNY",
	}}
	uc := NewPaymentUsecase(gateway, repo, notifications, &orderTestRepo{}, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	err := uc.HandleNotification(context.Background(), "alipay", nil)
	require.Error(t, err)
	require.False(t, notifications.enqueued)
	require.NotNil(t, repo.reconciliationFailure)
	require.Equal(t, "callback_amount_mismatch", repo.reconciliationFailure.Reason)
}

func TestPrepayForOrder_RejectsDifferentOwner(t *testing.T) {
	orders := &orderTestRepo{order: Order{ID: 5, UserID: 42, TotalAmount: 10000, Currency: "CNY", Status: OrderStatusPendingPayment}}
	uc := NewPaymentUsecase(&paymentTestGateway{}, &paymentTestRepo{}, nil, orders, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	_, err := uc.PrepayForOrder(context.Background(), PrepayForOrderArgs{OrderNo: "order_5", UserID: 7, Method: PaymentMethod{Provider: "alipay", Product: "wap"}})
	require.Error(t, err)
}

func TestPaymentMethodRequiresProviderAndProduct(t *testing.T) {
	method, err := ParsePaymentMethod(" WeChat:JSAPI ")
	require.NoError(t, err)
	require.Equal(t, "wechat:jsapi", method.String())
	_, err = ParsePaymentMethod("wechat")
	require.Error(t, err)
}

func TestPaymentGatewayWithoutProvidersReturnsAvailabilityError(t *testing.T) {
	gateway := NewPaymentGateway(nil)
	_, err := gateway.Prepay(context.Background(), PaymentPrepayRequest{Method: PaymentMethod{Provider: "alipay", Product: "wap"}})
	require.ErrorIs(t, err, ErrPaymentProviderUnavailable)
}

var _ = time.Second

var refundSignedAction = PaymentAction{Type: PaymentActionRedirect, Payload: json.RawMessage(`{"payload":"signed","channel_expires_at":"2026-04-01T00:00:00Z","provider_account":"original-account"}`)}

func refundFixture(status string) (*PaymentDO, *PaymentRefund) {
	payment := &PaymentDO{
		ID: 7, OrderID: 5, UserID: 42, Amount: 10000, Currency: "CNY",
		Method: "alipay:wap", OutTradeNo: "payment_7", Status: PaymentStatusSuccess, Action: refundSignedAction,
	}
	refund := &PaymentRefund{
		ID: 11, PaymentID: payment.ID, OrderID: payment.OrderID, UserID: payment.UserID,
		OutRefundNo: "refund_11", TotalAmount: payment.Amount, RefundAmount: payment.Amount,
		Currency: payment.Currency, Status: status,
	}
	return payment, refund
}

func TestRefundPayment_TransientErrorKeepsRefundPending(t *testing.T) {
	payment, refund := refundFixture(PaymentRefundStatusPending)
	repo := &paymentTestRepo{payment: payment, refund: refund}
	gateway := &paymentTestGateway{
		capabilities: PaymentCapabilities{SupportsRefund: true},
		// A 5xx-shaped provider failure carries a RawCode but no Rejection:
		// it must not be recorded as a definitive failure.
		refundResult: &PaymentRefundResult{RawCode: "2000"},
		refundErr:    stderrors.New("alipay system busy"),
	}
	uc := NewPaymentUsecase(gateway, repo, nil, &orderTestRepo{}, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	_, err := uc.RefundPayment(context.Background(), Actor{ID: 1, Role: RoleAdmin}, payment.ID)
	require.Error(t, err)
	require.NotNil(t, repo.refundDefinitive)
	require.False(t, *repo.refundDefinitive)
	require.False(t, repo.refundApplied)
}

func TestRefundPayment_BusinessRejectionMarksDefinitiveFailure(t *testing.T) {
	payment, refund := refundFixture(PaymentRefundStatusPending)
	repo := &paymentTestRepo{payment: payment, refund: refund}
	gateway := &paymentTestGateway{
		capabilities: PaymentCapabilities{SupportsRefund: true},
		refundResult: &PaymentRefundResult{RawCode: "ACQ.TRADE_STATUS_ERROR", Rejection: true},
		refundErr:    stderrors.New("refund rejected"),
	}
	uc := NewPaymentUsecase(gateway, repo, nil, &orderTestRepo{}, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	_, err := uc.RefundPayment(context.Background(), Actor{ID: 1, Role: RoleAdmin}, payment.ID)
	require.Error(t, err)
	require.NotNil(t, repo.refundDefinitive)
	require.True(t, *repo.refundDefinitive)
}

func TestReconcilePendingRefunds_RetriesStuckRefundWithOriginalNumber(t *testing.T) {
	payment, refund := refundFixture(PaymentRefundStatusPending)
	repo := &paymentTestRepo{payment: payment, refund: refund, staleRefunds: []PaymentRefund{*refund}}
	gateway := &paymentTestGateway{
		capabilities: PaymentCapabilities{SupportsRefund: true},
		refundResult: &PaymentRefundResult{Success: true, OutRefundNo: refund.OutRefundNo},
	}
	uc := NewPaymentUsecase(gateway, repo, nil, &orderTestRepo{}, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	settled, err := uc.ReconcilePendingRefunds(context.Background(), 10*time.Minute, 100)
	require.NoError(t, err)
	require.Equal(t, 1, settled)
	require.True(t, gateway.refundCalled)
	require.Equal(t, refund.OutRefundNo, gateway.refundReq.OutRefundNo)
	require.Equal(t, "original-account", gateway.refundReq.ExpectedProviderAccount)
	require.True(t, repo.refundApplied)
}

func TestRefundPaymentWithoutIssuerStaysPending(t *testing.T) {
	payment, refund := refundFixture(PaymentRefundStatusPending)
	payment.Action = PaymentAction{}
	repo := &paymentTestRepo{payment: payment, refund: refund, staleRefunds: []PaymentRefund{*refund}}
	gateway := &paymentTestGateway{capabilities: PaymentCapabilities{SupportsRefund: true}}
	uc := NewPaymentUsecase(gateway, repo, nil, nil, nil, nil, paymentTestID{}, log.DefaultLogger)
	ctx := context.Background()

	_, err := uc.RefundPayment(ctx, Actor{ID: 1, Role: RoleAdmin}, payment.ID)
	require.ErrorContains(t, err, "PAYMENT_REFUND_ACCOUNT_UNKNOWN")
	settled, err := uc.ReconcilePendingRefunds(ctx, time.Minute, 1)
	require.NoError(t, err)
	require.Zero(t, settled)
	require.False(t, gateway.refundCalled)
	require.Equal(t, 2, repo.refundErrorCalls)
	require.NotNil(t, repo.refundDefinitive)
	require.False(t, *repo.refundDefinitive)
}

func TestReconcilePendingRefunds_SkipsConflictWithoutSettling(t *testing.T) {
	_, refund := refundFixture(PaymentRefundStatusPending)
	// The stored refund points at a different payment record than the one
	// re-preparation returns, so the reconciler must skip it.
	conflicting := *refund
	conflicting.ID = 99
	repo := &paymentTestRepo{payment: &PaymentDO{ID: 7, OrderID: 5, UserID: 42, Method: "alipay:wap", Status: PaymentStatusSuccess}, refund: &conflicting, staleRefunds: []PaymentRefund{*refund}}
	gateway := &paymentTestGateway{capabilities: PaymentCapabilities{SupportsRefund: true}}
	uc := NewPaymentUsecase(gateway, repo, nil, &orderTestRepo{}, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	settled, err := uc.ReconcilePendingRefunds(context.Background(), 10*time.Minute, 100)
	require.NoError(t, err)
	require.Equal(t, 0, settled)
	require.False(t, gateway.refundCalled)
}

// Records that fail before any gateway attempt must not occupy the head of the
// sweep batch forever: each failure is recorded as a non-definitive error,
// which keeps the refund pending while advancing updated_at, rotating it
// behind later recoverable refunds until the next grace period.
func TestReconcilePendingRefunds_FailingRecordDefersInsteadOfStarving(t *testing.T) {
	payment, refund := refundFixture(PaymentRefundStatusPending)
	conflicting := *refund
	conflicting.ID = 99
	second := *refund
	second.ID = 13
	repo := &paymentTestRepo{payment: payment, refund: &conflicting, staleRefunds: []PaymentRefund{*refund, second}}
	gateway := &paymentTestGateway{capabilities: PaymentCapabilities{SupportsRefund: true}}
	uc := NewPaymentUsecase(gateway, repo, nil, &orderTestRepo{}, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	settled, err := uc.ReconcilePendingRefunds(context.Background(), 10*time.Minute, 100)
	require.NoError(t, err)
	require.Equal(t, 0, settled)
	require.Equal(t, 2, repo.refundErrorCalls, "every failing record must be deferred, including those failing before the gateway call")
	require.NotNil(t, repo.refundDefinitive)
	require.False(t, *repo.refundDefinitive, "deferral must keep the refund pending for a later retry with the original number")
	require.False(t, gateway.refundCalled)
}

func TestClosePayment_ConflictingCloseSettlesActualPaidState(t *testing.T) {
	payment := &PaymentDO{ID: 7, UserID: 42, Method: "alipay:wap", OutTradeNo: "pay_7", Status: PaymentStatusPending}
	repo := &paymentTestRepo{payment: payment}
	gateway := &paymentTestGateway{capabilities: PaymentCapabilities{SupportsClose: true}, closeErr: ErrProviderTradeStateConflict,
		queryResult: &PaymentQueryResult{Method: PaymentMethod{Provider: "alipay", Product: "wap"}, OutTradeNo: "pay_7", TradeState: TradeStateSuccess}}
	uc := NewPaymentUsecase(gateway, repo, nil, nil, &paymentTestJobs{}, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
	result, err := uc.ClosePayment(context.Background(), Actor{ID: 42, Role: RoleUser}, "pay_7")
	require.NoError(t, err)
	require.False(t, result.Success, "payment won; close was not successful")
	require.True(t, repo.applied)
	require.Equal(t, TradeStateSuccess, repo.appliedResult.TradeState)
}

func TestPrepayForOrder_UnsupportedMethodsNeverCreateRows(t *testing.T) {
	gateway := NewPaymentGateway([]PaymentAdapter{&gatewayTestAdapter{provider: "alipay"}})
	for _, method := range []PaymentMethod{{Provider: "unknown", Product: "wap"}, {Provider: "alipay", Product: "unknown"}} {
		repo := &paymentTestRepo{}
		uc := NewPaymentUsecase(gateway, repo, nil, nil, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)
		_, err := uc.PrepayForOrder(context.Background(), PrepayForOrderArgs{Method: method})
		require.ErrorIs(t, err, ErrPaymentProviderUnavailable)
		require.Nil(t, repo.payment)
	}
}

type gatewayTestAdapter struct {
	PaymentAdapter
	provider string
}

func (a *gatewayTestAdapter) Provider() string                   { return a.provider }
func (a *gatewayTestAdapter) Supports(method PaymentMethod) bool { return method.Product == "wap" }

// An over-long description is refused before a payment row is created, because
// Wechat rejects >127 bytes and Alipay >256 bytes instead of truncating.
func TestPrepayForOrder_RejectsOverlongDescription(t *testing.T) {
	gateway := &paymentTestGateway{}
	repo := &paymentTestRepo{}
	orders := &orderTestRepo{order: Order{ID: 5, UserID: 42, TotalAmount: 100, Currency: "CNY", Status: OrderStatusPendingPayment, OutTradeNo: "order_5", ExpiresAt: time.Now().Add(time.Minute)}}
	uc := NewPaymentUsecase(gateway, repo, nil, orders, nil, &paymentTestTx{}, paymentTestID{}, log.DefaultLogger)

	_, err := uc.PrepayForOrder(context.Background(), PrepayForOrderArgs{
		OrderNo: "order_5", UserID: 42, Method: PaymentMethod{Provider: "wechat", Product: "native"},
		Description: strings.Repeat("x", MaxPaymentDescriptionBytes+1),
	})
	require.ErrorIs(t, err, ErrPaymentDescriptionTooLong)
	require.Nil(t, repo.payment, "no payment may be created for a rejected description")
}

func (r *paymentTestRepo) GetPaymentForJob(ctx context.Context, id int64) (*PaymentDO, error) {
	return r.GetPayment(ctx, id)
}

func TestClosePaymentRequiresResolvedReviewEvenWhenClosed(t *testing.T) {
	for _, status := range []string{ReconciliationStatusRequired, ReconciliationStatusProcessing, ReconciliationStatusResolved} {
		t.Run(status, func(t *testing.T) {
			payment := &PaymentDO{ID: 7, UserID: 42, Method: "alipay:app", OutTradeNo: "pay_7", Status: PaymentStatusClosed, ReconciliationStatus: status}
			repo := &paymentTestRepo{payment: payment}
			gateway := &paymentTestGateway{capabilities: PaymentCapabilities{SupportsClose: true}}
			uc := NewPaymentUsecase(gateway, repo, nil, nil, nil, nil, nil, log.DefaultLogger)
			result, err := uc.ClosePayment(context.Background(), Actor{ID: 42, Role: RoleUser}, payment.OutTradeNo)
			if status == ReconciliationStatusResolved {
				require.NoError(t, err)
				require.True(t, result.Success)
			} else {
				require.ErrorIs(t, err, ErrPaymentReconciliationRequired)
				require.Nil(t, result)
			}
			require.False(t, repo.closePending)
			require.False(t, repo.applied)
		})
	}
}

func TestClosePaymentRecordsWrongTradeForReview(t *testing.T) {
	payment := &PaymentDO{ID: 7, UserID: 42, Method: "alipay:app", OutTradeNo: "pay_7", Status: PaymentStatusPending}
	repo := &paymentTestRepo{payment: payment}
	gateway := &paymentTestGateway{capabilities: PaymentCapabilities{SupportsClose: true}, closeResult: &PaymentCloseResult{Success: true, OutTradeNo: "pay_other"}}
	uc := NewPaymentUsecase(gateway, repo, nil, nil, &paymentTestJobs{}, nil, nil, log.DefaultLogger)
	result, err := uc.ClosePayment(context.Background(), Actor{ID: 42, Role: RoleUser}, payment.OutTradeNo)
	require.ErrorIs(t, err, ErrPaymentReconciliationRequired)
	require.Nil(t, result)
	require.False(t, repo.applied)
	require.NotNil(t, repo.reconciliationFailure)
	require.Equal(t, "provider_mismatch", repo.reconciliationFailure.Reason)
}
