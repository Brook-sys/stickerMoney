package payment

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
)

// NotificationID verifies the Mercado Pago v1 signature over the URL data.id,
// X-Request-Id (if present), and ts. It never reads or trusts the body. Configure
// the webhook for payment events only: the type query parameter is not signed.
//
// The timestamp is used verbatim in the MAC (not converted to seconds or
// milliseconds). No age cutoff is applied so delayed provider retries can be
// reconciled; callers must make replay/duplicate processing idempotent.
//
// https://www.mercadopago.com.br/developers/pt/docs/checkout-pro-preferences/payment-notifications
func (m *MercadoPago) NotificationID(r *http.Request) (string, error) {
	q, id, err := notificationQuery(r)
	if err != nil || !validID(id) {
		return "", ErrInvalidNotification
	}
	signatures, requestIDs := r.Header.Values("X-Signature"), r.Header.Values("X-Request-Id")
	if len(signatures) != 1 || len(requestIDs) > 1 {
		return "", ErrInvalidSignature
	}
	var requestID string
	if len(requestIDs) == 1 {
		requestID = strings.TrimSpace(requestIDs[0])
		if strings.ContainsAny(requestID, ";,\r\n") {
			return "", ErrInvalidSignature
		}
	}
	if !verifySignature(m.secret, id, requestID, signatures[0]) {
		return "", ErrInvalidSignature
	}
	if err := checkTopic(q); err != nil {
		return "", err
	}
	if !isPaymentID(id) {
		return "", ErrInvalidNotification
	}
	return id, nil
}

func verifySignature(secret, id, requestID, signature string) bool {
	if secret == "" || len(signature) > 1024 {
		return false
	}
	var ts, v1 string
	for _, pair := range strings.Split(signature, ",") {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(value) == "" {
			return false
		}
		switch strings.TrimSpace(key) {
		case "ts":
			if ts != "" {
				return false
			}
			ts = strings.TrimSpace(value)
		case "v1":
			if v1 != "" {
				return false
			}
			v1 = strings.TrimSpace(value)
		}
	}
	if !digits(ts) || len(v1) != sha256.Size*2 {
		return false
	}
	if timestamp, err := strconv.ParseInt(ts, 10, 64); err != nil || timestamp <= 0 {
		return false
	}
	want, err := hex.DecodeString(v1)
	if err != nil {
		return false
	}

	var manifest strings.Builder
	if id != "" {
		manifest.WriteString("id:" + strings.ToLower(id) + ";")
	}
	if requestID != "" {
		manifest.WriteString("request-id:" + requestID + ";")
	}
	manifest.WriteString("ts:" + ts + ";")

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(manifest.String()))
	return hmac.Equal(mac.Sum(nil), want)
}
