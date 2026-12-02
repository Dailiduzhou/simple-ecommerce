package data

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/go-pay/gopay"
	alipayv3 "github.com/go-pay/gopay/alipay/v3"
	"github.com/stretchr/testify/require"
)

func validatePayment() db.Payment {
	return db.Payment{ID: 1, OrderID: 2, AmountMinor: 10000, Currency: "CNY", PayChannel: "wechat:native", OutTradeNo: "pay_1"}
}

func validateResult(state biz.TradeState, amount int64, currency string) *biz.PaymentQueryResult {
	return &biz.PaymentQueryResult{
		Method: biz.PaymentMethod{Provider: "wechat", Product: "native"}, OutTradeNo: "pay_1",
		TradeState: state, Amount: amount, Currency: currency,
	}
}

func TestValidateProviderResult_AmountOnlyCheckedWhenMoneyMoved(t *testing.T) {
	method, err := biz.ParsePaymentMethod("wechat:native")
	require.NoError(t, err)
	payment := validatePayment()

	tests := []struct {
		name   string
		result *biz.PaymentQueryResult
		want   string
	}{
		{"closed with zero amount passes", validateResult(biz.TradeStateClosed, 0, ""), ""},
		{"pay_error with wrong currency passes", validateResult(biz.TradeStatePayError, 0, "USD"), ""},
		{"success amount mismatch caught", validateResult(biz.TradeStateSuccess, 1, "CNY"), "amount mismatch"},
		{"success currency mismatch caught", validateResult(biz.TradeStateSuccess, 10000, "USD"), "currency mismatch"},
		{"refund amount mismatch caught", validateResult(biz.TradeStateRefund, 1, "CNY"), "amount mismatch"},
		{"success exact match passes", validateResult(biz.TradeStateSuccess, 10000, "CNY"), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, validateProviderResult(payment, method, tt.result))
		})
	}

	t.Run("out_trade_no mismatch caught in any state", func(t *testing.T) {
		result := validateResult(biz.TradeStateClosed, 0, "")
		result.OutTradeNo = "other"
		require.Equal(t, "out_trade_no mismatch", validateProviderResult(payment, method, result))
	})
}

func testAlipayAdapter(t *testing.T, status int, responseJSON string) *AlipayPaymentAdapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(responseJSON))
	}))
	t.Cleanup(srv.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	// gopay 期望不带 PEM 头尾的单行 base64 私钥,由其自行补齐 PEM 包装。
	rawKey := base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(key))
	client, err := alipayv3.NewClientV3("app_1", rawKey, false)
	require.NoError(t, err)
	client.SetProxyHost(srv.URL)
	return NewAlipayPaymentAdapter(client, log.DefaultLogger)
}

func TestAlipayQuery_TradeNotExistReturnsSentinel(t *testing.T) {
	adapter := testAlipayAdapter(t, http.StatusBadRequest, `{"code":"ACQ.TRADE_NOT_EXIST","message":"trade not exist"}`)
	_, err := adapter.Query(context.Background(), biz.PaymentQueryRequest{
		Method: biz.PaymentMethod{Provider: "alipay", Product: "wap"}, OutTradeNo: "pay_1",
	})
	require.ErrorIs(t, err, biz.ErrProviderOrderNotExist)
}

func TestAlipayQuery_OtherBusinessErrorSurfaces(t *testing.T) {
	adapter := testAlipayAdapter(t, http.StatusBadRequest, `{"code":"ACQ.SYSTEM_ERROR","message":"system busy"}`)
	_, err := adapter.Query(context.Background(), biz.PaymentQueryRequest{
		Method: biz.PaymentMethod{Provider: "alipay", Product: "wap"}, OutTradeNo: "pay_1",
	})
	require.Error(t, err)
	require.NotErrorIs(t, err, biz.ErrProviderOrderNotExist)
	require.Contains(t, err.Error(), "ACQ.SYSTEM_ERROR")
}

func TestAlipayNotification_BindsConfiguredAppAndSuccessfulTrade(t *testing.T) {
	adapter := &AlipayPaymentAdapter{expectedAppID: "app_1"}
	valid := gopay.BodyMap{
		"app_id": "app_1", "trade_status": "TRADE_SUCCESS", "notify_id": "notify_1",
		"out_trade_no": "pay_1", "trade_no": "trade_1",
	}
	require.NoError(t, adapter.validateAlipayNotification(valid))

	valid.Set("app_id", "other_app")
	require.ErrorContains(t, adapter.validateAlipayNotification(valid), "app_id")
	valid.Set("app_id", "app_1").Set("trade_status", "WAIT_BUYER_PAY")
	require.ErrorContains(t, adapter.validateAlipayNotification(valid), "successful payment")
}
