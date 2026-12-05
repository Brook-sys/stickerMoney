package payment

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	testSecret = "test-webhook-secret"
	// Independent HMAC known-answer vectors. The manifest is not built by code
	// under test when signing these fixtures.
	testSignature        = "ts=1704908010,v1=06875dcacda23d0a463835051717d84bb67a9f7fcc54546190b1ab65a7a8c846"
	noRequestIDSignature = "ts=1704908010123,v1=547e9c810d96fd4bd594e1009351f2fe31b69d3c08be517a9e5977065db32ffe"
)

func TestMercadoPagoNotificationID(t *testing.T) {
	mp, err := NewMercadoPago(MercadoPagoConfig{AccessToken: "test-token", WebhookSecret: testSecret})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, method, query, signature, requestID string
		modify                                    func(*http.Request)
		want                                      error
	}{
		{"signed query not body", "POST", "data.id=12345&type=payment", testSignature, "request-ABC", nil, nil},
		{"missing request id omitted", "POST", "data.id=12345", noRequestIDSignature, "", nil, nil},
		{"wrong method", "GET", "data.id=12345", testSignature, "request-ABC", nil, ErrInvalidNotification},
		{"body is not a fallback", "POST", "type=payment", testSignature, "request-ABC", nil, ErrInvalidNotification},
		{"IPN is not a fallback", "POST", "id=12345&topic=payment", testSignature, "request-ABC", nil, ErrInvalidNotification},
		{"duplicate query ID", "POST", "data.id=12345&data.id=8", testSignature, "request-ABC", nil, ErrInvalidNotification},
		{"malformed query", "POST", "data.id=12345&broken=%zz", testSignature, "request-ABC", nil, ErrInvalidNotification},
		{"tampered ID", "POST", "data.id=12346", testSignature, "request-ABC", nil, ErrInvalidSignature},
		{"tampered timestamp", "POST", "data.id=12345", strings.Replace(testSignature, "8010", "8011", 1), "request-ABC", nil, ErrInvalidSignature},
		{"tampered request id", "POST", "data.id=12345", testSignature, "request-XYZ", nil, ErrInvalidSignature},
		{"missing signature", "POST", "data.id=12345", "", "request-ABC", nil, ErrInvalidSignature},
		{"duplicate timestamp", "POST", "data.id=12345", testSignature + ",ts=1704908010", "request-ABC", nil, ErrInvalidSignature},
		{"duplicate signature header", "POST", "data.id=12345", testSignature, "request-ABC", func(r *http.Request) { r.Header.Add("X-Signature", testSignature) }, ErrInvalidSignature},
		{"duplicate request id header", "POST", "data.id=12345", testSignature, "request-ABC", func(r *http.Request) { r.Header.Add("X-Request-Id", "request-DEF") }, ErrInvalidSignature},
		{"other topic", "POST", "data.id=12345&type=subscription_preapproval", testSignature, "request-ABC", nil, ErrUnsupportedTopic},
		{"path traversal", "POST", "data.id=%2F12", testSignature, "request-ABC", nil, ErrInvalidNotification},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, "/notify?"+tt.query, strings.NewReader(`{"id":1,"status":"approved","data":{"id":"9999"}}`))
			if tt.signature != "" {
				r.Header.Set("X-Signature", tt.signature)
			}
			if tt.requestID != "" {
				r.Header.Set("X-Request-Id", tt.requestID)
			}
			if tt.modify != nil {
				tt.modify(r)
			}
			id, err := mp.NotificationID(r)
			if !errors.Is(err, tt.want) || (tt.want == nil && id != "12345") || (tt.want != nil && id != "") {
				t.Fatalf("got (%q, %v), want error %v", id, err, tt.want)
			}
		})
	}
}

func TestSignatureCanonicalizesAlphanumericID(t *testing.T) {
	const signature = "ts=1704908010,v1=e6fe6fa3c41d33da0525659e9406b0b88e8707fd3eb068334c9ae2c09fc04cda"
	if !verifySignature(testSecret, "ABC9", "", signature) {
		t.Fatal("must lowercase alphanumeric IDs in the manifest")
	}
	if verifySignature("wrong-secret", "ABC9", "", signature) {
		t.Fatal("accepted the wrong secret")
	}
}
