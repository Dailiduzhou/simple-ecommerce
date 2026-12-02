package data

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/conf"
	"github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/require"
)

func TestNewPaymentAdapters_AllProvidersOptional(t *testing.T) {
	adapters, err := NewPaymentAdapters(nil, log.DefaultLogger)
	require.NoError(t, err)
	require.Empty(t, adapters)

	adapters, err = NewPaymentAdapters(&conf.Payment{Wechat: &conf.Wechat{}, Alipay: &conf.Alipay{}}, log.DefaultLogger)
	require.NoError(t, err)
	require.Empty(t, adapters)
}

func TestPaymentNotificationVerificationFailsClosedWithoutConfiguration(t *testing.T) {
	wechat := &WechatPaymentAdapter{}
	_, err := wechat.ParseAndVerifyNotification(httptest.NewRequest("POST", "/", strings.NewReader("<xml/>")))
	require.Error(t, err)
	alipay := NewAlipayPaymentAdapter(nil, log.DefaultLogger)
	_, err = alipay.ParseAndVerifyNotification(httptest.NewRequest("POST", "/", strings.NewReader("a=b")))
	require.Error(t, err)
}

func TestNewPaymentAdaptersRejectsProductionAndMissingCallback(t *testing.T) {
	t.Setenv(EnvPaymentCallbackBaseURL, "")
	for _, tc := range []struct {
		production        bool
		notify, wantError string
	}{
		{true, "https://merchant.example/notify", "only supports sandbox"},
		{false, "", "requires an HTTPS notification URL"},
		{false, "http://merchant.example/notify", "requires an HTTPS notification URL"},
		{false, "https://merchant.example/notify", "required key or certificate"},
	} {
		t.Setenv(EnvAlipayNotifyURL, tc.notify)
		_, err := NewPaymentAdapters(&conf.Payment{Alipay: &conf.Alipay{Enabled: true, IsProduction: tc.production}}, log.DefaultLogger)
		require.ErrorContains(t, err, tc.wantError)
	}
}

func TestWechatEnabledRegistersOnlyStub(t *testing.T) {
	for _, config := range []*conf.Wechat{
		{Enabled: true}, {Enabled: true, IsProduction: true, AppId: "app", MchId: "merchant", ApiKey: "test-only"},
	} {
		adapters, err := NewPaymentAdapters(&conf.Payment{Wechat: config}, log.DefaultLogger)
		require.NoError(t, err)
		require.Len(t, adapters, 1)
		require.IsType(t, &WechatPaymentAdapter{}, adapters[0])
		gateway := biz.NewPaymentGateway(adapters)
		method := biz.PaymentMethod{Provider: "wechat", Product: "native"}
		ctx := context.Background()
		_, err = gateway.Capabilities(method)
		require.Equal(t, "WECHAT_PAYMENT_NOT_IMPLEMENTED", errors.Reason(err))
		_, err = gateway.Prepay(ctx, biz.PaymentPrepayRequest{Method: method})
		require.Equal(t, "WECHAT_PAYMENT_NOT_IMPLEMENTED", errors.Reason(err))
		_, err = gateway.Query(ctx, biz.PaymentQueryRequest{Method: method})
		require.Equal(t, "WECHAT_PAYMENT_NOT_IMPLEMENTED", errors.Reason(err))
		_, err = gateway.Close(ctx, biz.PaymentCloseRequest{Method: method})
		require.Equal(t, "WECHAT_PAYMENT_NOT_IMPLEMENTED", errors.Reason(err))
		_, err = gateway.Refund(ctx, biz.PaymentRefundRequest{Method: method})
		require.Equal(t, "WECHAT_PAYMENT_NOT_IMPLEMENTED", errors.Reason(err))
	}
}

func TestPaymentActionIsProviderNeutralJSON(t *testing.T) {
	action := paymentAction(biz.PaymentActionInvoke, map[string]string{"sdk": "opaque"})
	require.Equal(t, biz.PaymentActionInvoke, action.Type)
	require.JSONEq(t, `{"sdk":"opaque"}`, string(action.Payload))
}

func TestPaymentAdaptersExposeCapabilitiesByMethod(t *testing.T) {
	wechat := &WechatPaymentAdapter{}
	require.True(t, wechat.Supports(biz.PaymentMethod{Provider: "wechat", Product: "native"}))
	require.False(t, wechat.Supports(biz.PaymentMethod{Provider: "alipay", Product: "wap"}))
	caps, err := wechat.Capabilities(biz.PaymentMethod{})
	require.ErrorIs(t, err, errWechatNotImplemented)
	require.Equal(t, biz.PaymentCapabilities{}, caps)

	alipay := NewAlipayPaymentAdapter(nil, log.DefaultLogger)
	require.True(t, alipay.Supports(biz.PaymentMethod{Provider: "alipay", Product: "app"}))
	caps, err = alipay.Capabilities(biz.PaymentMethod{})
	require.NoError(t, err)
	require.False(t, caps.RequiresPoll)
}

func TestPaymentAdaptersOwnProviderAcknowledgements(t *testing.T) {
	wechat := &WechatPaymentAdapter{}
	require.Contains(t, string(wechat.NotificationAck(true).Body), "FAIL")
	require.Contains(t, string(wechat.NotificationAck(false).Body), "FAIL")

	alipay := NewAlipayPaymentAdapter(nil, log.DefaultLogger)
	require.Equal(t, "success", string(alipay.NotificationAck(true).Body))
	require.Equal(t, "fail", string(alipay.NotificationAck(false).Body))
}
