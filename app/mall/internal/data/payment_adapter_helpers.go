package data

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/errors"
)

const (
	EnvPaymentCallbackBaseURL = "PAYMENT_CALLBACK_BASE_URL"
	EnvAlipayNotifyURL        = "ALIPAY_NOTIFY_URL"
	EnvAlipayReturnURLOrigins = "ALIPAY_RETURN_URL_ORIGINS"
	maxNotificationBody       = 1 << 20
)

func alipayNotifyURLFromEnv() (string, error) {
	if base := os.Getenv(EnvPaymentCallbackBaseURL); base != "" {
		u, err := paymentHTTPSURL(base)
		if err != nil || u.RawQuery != "" || u.ForceQuery {
			return "", fmt.Errorf("PAYMENT_CALLBACK_BASE_URL must be an HTTPS base URL without query parameters")
		}
		return u.JoinPath("v1/payments/alipay/notify").String(), nil
	}
	u, err := paymentHTTPSURL(os.Getenv(EnvAlipayNotifyURL))
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func paymentHTTPSURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "#\\ \t\r\n") {
		return nil, fmt.Errorf("expected an absolute HTTPS URL without credentials or fragment")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("invalid HTTPS port")
		}
	}
	return u, nil
}

func paymentURLOrigin(u *url.URL) string {
	host := strings.ToLower(u.Host)
	if u.Port() == "443" {
		host = strings.TrimSuffix(host, ":443")
	}
	return "https://" + host
}

func validateCNYAmount(amount int64, currency string) error {
	if amount <= 0 {
		return errors.BadRequest("PAYMENT_AMOUNT_INVALID", "payment amount must be positive")
	}
	if strings.ToUpper(strings.TrimSpace(currency)) != biz.DefaultCurrency {
		return errors.BadRequest("PAYMENT_CURRENCY_UNSUPPORTED", "payment provider only supports CNY")
	}
	return nil
}

func paymentAction(actionType biz.PaymentActionType, payload any) biz.PaymentAction {
	encoded, _ := json.Marshal(payload)
	return biz.PaymentAction{Type: actionType, Payload: encoded}
}

func boundedRequestBody(request *http.Request) ([]byte, error) {
	if request == nil || request.Body == nil {
		return nil, fmt.Errorf("request body is required")
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, maxNotificationBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxNotificationBody {
		return nil, fmt.Errorf("request body exceeds %d bytes", maxNotificationBody)
	}
	return body, nil
}

func sha256Hex(value []byte) string {
	digest := sha256.Sum256(value)
	return hex.EncodeToString(digest[:])
}

func paymentProviderNotConfigured(provider string) error {
	return errors.ServiceUnavailable("PAYMENT_PROVIDER_NOT_AVAILABLE", provider+" payment provider is not configured")
}

func orEmpty(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}
