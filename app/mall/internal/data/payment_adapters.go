package data

import (
	"fmt"
	"os"
	"strings"
	_ "time/tzdata" // Keep the Shanghai signer independent of image tzdata.

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/conf"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/go-pay/gopay/alipay"
)

// NewPaymentAdapters registers only explicitly enabled providers. A missing or
// disabled provider is not an application startup dependency; an enabled but
// incomplete provider fails startup so signature verification cannot degrade.
func NewPaymentAdapters(c *conf.Payment, logger log.Logger) ([]biz.PaymentAdapter, error) {
	if c == nil {
		return nil, nil
	}
	adapters := make([]biz.PaymentAdapter, 0, 2)
	if c.Wechat != nil && c.Wechat.Enabled {
		adapters = append(adapters, &WechatPaymentAdapter{})
	}
	if c.Alipay != nil && c.Alipay.Enabled {
		if c.Alipay.IsProduction {
			return nil, fmt.Errorf("alipay payment only supports sandbox mode")
		}
		notifyURL, err := alipayNotifyURLFromEnv()
		if err != nil {
			return nil, fmt.Errorf("enabled alipay requires an HTTPS notification URL (ALIPAY_NOTIFY_URL or PAYMENT_CALLBACK_BASE_URL): %w", err)
		}
		origins := make(map[string]struct{})
		for _, raw := range strings.Split(os.Getenv(EnvAlipayReturnURLOrigins), ",") {
			if raw = strings.TrimSpace(raw); raw == "" {
				continue
			}
			u, err := paymentHTTPSURL(raw)
			if err != nil || (u.EscapedPath() != "" && u.EscapedPath() != "/") || u.RawQuery != "" || u.ForceQuery {
				return nil, fmt.Errorf("%s must contain only HTTPS origins", EnvAlipayReturnURLOrigins)
			}
			origins[paymentURLOrigin(u)] = struct{}{}
		}
		if c.Alipay.AppId == "" || c.Alipay.PrivateKey == "" || c.Alipay.AppCertPath == "" || c.Alipay.AlipayPublicCertPath == "" || c.Alipay.AlipayRootCertPath == "" {
			return nil, fmt.Errorf("alipay payment is enabled but required key or certificate configuration is missing")
		}
		client, err := NewAlipayClient(c)
		if err != nil {
			return nil, err
		}
		adapter := NewAlipayPaymentAdapter(client, logger)
		// Both v2 helpers sign locally. v3 WAP forces the PAGE product and
		// v3 APP uses the host's timezone for its public timestamp.
		signer, err := alipay.NewClient(client.AppId, c.Alipay.PrivateKey, false)
		if err != nil {
			return nil, err
		}
		signer.AppCertSN, signer.AliPayRootCertSN = client.AppCertSN, client.AliPayRootCertSN
		signer.AppAuthToken = client.AppAuthToken
		signer.SetLocation("Asia/Shanghai")
		adapter.signer = signer
		adapter.notifyURL = notifyURL
		adapter.returnURLOrigins = origins
		adapter.publicCertPath = c.Alipay.AlipayPublicCertPath
		adapters = append(adapters, adapter)
	}
	return adapters, nil
}

var (
	_ biz.PaymentAdapter          = (*WechatPaymentAdapter)(nil)
	_ biz.PaymentAdapter          = (*AlipayPaymentAdapter)(nil)
	_ biz.PaymentRepo             = (*PaymentRepo)(nil)
	_ biz.PaymentMQRepo           = (*PaymentMQRepo)(nil)
	_ biz.PaymentNotificationRepo = (*PaymentNotificationRepo)(nil)
)
