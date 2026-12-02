package data

import (
	"context"
	"net/http"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/errors"
)

// WechatPaymentAdapter is deliberately a stub. It has neither credentials nor
// an HTTP client, even when WeChat is enabled or production credentials exist.
type WechatPaymentAdapter struct{}

var errWechatNotImplemented = errors.New(http.StatusNotImplemented, "WECHAT_PAYMENT_NOT_IMPLEMENTED", "wechat payment is a stub")

func (*WechatPaymentAdapter) Provider() string { return "wechat" }

func (*WechatPaymentAdapter) Supports(method biz.PaymentMethod) bool {
	method = method.Normalize()
	return method.Provider == "wechat" && (method.Product == "jsapi" || method.Product == "native" || method.Product == "app")
}

func (*WechatPaymentAdapter) Capabilities(biz.PaymentMethod) (biz.PaymentCapabilities, error) {
	// Fail before the use case creates a payment row or reserves prepay.
	return biz.PaymentCapabilities{}, errWechatNotImplemented
}

func (*WechatPaymentAdapter) ValidatePrepay(biz.PaymentMethod, map[string]string) error {
	return errWechatNotImplemented
}

func (*WechatPaymentAdapter) Prepay(context.Context, biz.PaymentPrepayRequest) (*biz.PaymentPrepayResult, error) {
	return nil, errWechatNotImplemented
}

func (*WechatPaymentAdapter) Query(context.Context, biz.PaymentQueryRequest) (*biz.PaymentQueryResult, error) {
	return nil, errWechatNotImplemented
}

func (*WechatPaymentAdapter) Close(context.Context, biz.PaymentCloseRequest) (*biz.PaymentCloseResult, error) {
	return nil, errWechatNotImplemented
}

func (*WechatPaymentAdapter) Refund(context.Context, biz.PaymentRefundRequest) (*biz.PaymentRefundResult, error) {
	return nil, errWechatNotImplemented
}

func (*WechatPaymentAdapter) ParseAndVerifyNotification(*http.Request) (*biz.PaymentNotification, error) {
	return nil, errWechatNotImplemented
}

func (*WechatPaymentAdapter) NotificationAck(bool) biz.PaymentNotificationAck {
	return biz.PaymentNotificationAck{StatusCode: http.StatusNotImplemented, ContentType: "application/xml; charset=utf-8", Body: []byte("<xml><return_code>FAIL</return_code><return_msg>NOT_IMPLEMENTED</return_msg></xml>")}
}
