//go:build integration

package data

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
	alipayv3 "github.com/go-pay/gopay/alipay/v3"
	"github.com/stretchr/testify/require"
)

func TestAlipayRefundWaitsForOriginalAccountIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	_, paymentID := fulfillmentOrder(t, f)
	originalRequester := &fakeAlipayTradeRequester{refundRsp: &alipayv3.TradeRefundRsp{StatusCode: http.StatusOK, RefundFee: "123.45", FundChange: "Y"}}
	original := newAlipayRefundTestAdapter(originalRequester)
	payload, err := json.Marshal(biz.SignedPaymentPayload{Payload: "signed-order", ExpiresAt: time.Now().Add(-time.Hour), ProviderAccount: original.providerAccount()})
	require.NoError(t, err)
	_, err = f.pool.Exec(f.ctx, `UPDATE payments SET pay_channel='alipay:wap', action_type=$2, action_payload=$3 WHERE id=$1`, paymentID, biz.PaymentActionRedirect, payload)
	require.NoError(t, err)

	otherRequester := &fakeAlipayTradeRequester{refundRsp: &alipayv3.TradeRefundRsp{
		StatusCode: http.StatusBadRequest, ErrResponse: alipayv3.ErrResponse{Code: "ACQ.TRADE_NOT_EXIST"},
	}}
	other := newAlipayPaymentAdapterForTest(&alipayv3.ClientV3{AppId: "different-sandbox-app"}, otherRequester, log.DefaultLogger)
	payments := NewPaymentRepo(f.data, f.tx, log.DefaultLogger)
	newUsecase := func(adapter *AlipayPaymentAdapter, repo biz.PaymentRepo) biz.PaymentUsecase {
		return biz.NewPaymentUsecase(biz.NewPaymentGateway([]biz.PaymentAdapter{adapter}), repo, nil, nil, nil, f.tx, shippingIDGenerator{prefix: f.prefix}, log.DefaultLogger)
	}
	refundState := func() (status, number, lastError string) {
		t.Helper()
		require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT status, out_refund_no, COALESCE(last_error, '') FROM order_refunds WHERE payment_id=$1`, paymentID).Scan(&status, &number, &lastError))
		return
	}
	age := func() {
		t.Helper()
		_, err := f.pool.Exec(f.ctx, `UPDATE order_refunds SET updated_at=clock_timestamp()-INTERVAL '1 hour' WHERE payment_id=$1`, paymentID)
		require.NoError(t, err)
	}

	actor := biz.Actor{ID: f.merchantID, Role: biz.RoleMerchant}
	wrongAccount := newUsecase(other, payments)
	_, err = wrongAccount.RefundPayment(f.ctx, actor, paymentID)
	require.ErrorContains(t, err, "PAYMENT_REFUND_ACCOUNT_MISMATCH")
	status, originalNumber, _ := refundState()
	require.Equal(t, biz.PaymentRefundStatusPending, status)
	require.NotEmpty(t, originalNumber)

	// The original provider accepts the refund, but local settlement fails.
	_, err = newUsecase(original, crashRefundRepo{payments}).RefundPayment(f.ctx, actor, paymentID)
	require.ErrorIs(t, err, simulatedRefundCrash)
	require.Equal(t, originalNumber, originalRequester.refundBody.GetString("out_request_no"))

	age()
	settled, err := wrongAccount.ReconcilePendingRefunds(f.ctx, time.Minute, 100)
	require.NoError(t, err)
	require.Zero(t, settled)
	require.Nil(t, otherRequester.refundBody, "neither refund path may send the trade to the wrong account")
	status, number, lastError := refundState()
	require.Equal(t, biz.PaymentRefundStatusPending, status)
	require.Equal(t, originalNumber, number)
	require.Contains(t, lastError, "PAYMENT_REFUND_ACCOUNT_MISMATCH")

	age()
	originalRequester.refundBody = nil
	originalRequester.refundRsp.FundChange = "N" // idempotent replay, no second transfer
	settled, err = newUsecase(original, payments).ReconcilePendingRefunds(f.ctx, time.Minute, 100)
	require.NoError(t, err)
	require.Equal(t, 1, settled)
	require.Equal(t, originalNumber, originalRequester.refundBody.GetString("out_request_no"))
	status, number, _ = refundState()
	require.Equal(t, biz.PaymentRefundStatusSuccess, status)
	require.Equal(t, originalNumber, number)
}
