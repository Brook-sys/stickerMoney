package payment

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	ordersTestID   = "ORDTST01EXAMPLE"
	ordersTestPath = "https://www.mercadopago.com.br/checkout/v1/redirect?"
	ordersTestURL  = ordersTestPath + "order_id=" + ordersTestID + "&pref_id=pref-1"
	ordersBaseJSON = `"id":"` + ordersTestID + `","type":"online","processing_mode":"manual","external_reference":"smord_order-1","country_code":"BRA","currency":"BRL","user_id":"42","total_amount":"3.01"`
	ordersPaidTxn  = `{"id":"PAY01","amount":"3.01","paid_amount":"3.01","status":"processed","status_detail":"accredited","payment_method":{"id":"pix"}}`
	ordersPaidJSON = `{` + ordersBaseJSON + `,"status":"processed","status_detail":"accredited","total_paid_amount":"3.01","last_updated_date":"2026-12-05T13:00:00Z","transactions":{"payments":[` + ordersPaidTxn + `]}}`
)

func ordersWithTransport(t *testing.T, transport transportFunc) *MercadoPagoOrders {
	t.Helper()
	m, err := NewMercadoPagoOrders(MercadoPagoConfig{AccessToken: testToken, WebhookSecret: testSecret, Sandbox: true,
		HTTPClient: &http.Client{Transport: transport}}, "42")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestOrdersConfigRequiresSandboxCredentialsAndDashboardWebhook(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*MercadoPagoConfig, *string)
	}{
		{"live mode", func(c *MercadoPagoConfig, _ *string) { c.Sandbox = false }},
		{"empty APP_USR suffix", func(c *MercadoPagoConfig, _ *string) { c.AccessToken = "APP_USR-" }},
		{"unrecognized token prefix", func(c *MercadoPagoConfig, _ *string) { c.AccessToken = "unknown" }},
		{"empty test token suffix", func(c *MercadoPagoConfig, _ *string) { c.AccessToken = "TEST-" }},
		{"whitespace in token", func(c *MercadoPagoConfig, _ *string) { c.AccessToken += "\n" }},
		{"missing secret", func(c *MercadoPagoConfig, _ *string) { c.WebhookSecret = " " }},
		{"legacy notification override", func(c *MercadoPagoConfig, _ *string) { c.NotificationURL = "https://example.invalid/hook" }},
		{"invalid merchant", func(_ *MercadoPagoConfig, id *string) { *id = "merchant" }},
		{"noncanonical merchant", func(_ *MercadoPagoConfig, id *string) { *id = "042" }},
		{"zero merchant", func(_ *MercadoPagoConfig, id *string) { *id = "0" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, merchant := MercadoPagoConfig{AccessToken: testToken, WebhookSecret: testSecret, Sandbox: true}, "42"
			tc.change(&cfg, &merchant)
			if m, err := NewMercadoPagoOrders(cfg, merchant); err == nil || m != nil {
				t.Fatalf("invalid configuration accepted: %v", err)
			}
		})
	}
}

func TestOrdersAcceptsAPPUSRTestCredentialButRequiresSandboxResponse(t *testing.T) {
	const token = "APP_USR-not-real"
	m, err := NewMercadoPagoOrders(MercadoPagoConfig{AccessToken: token, WebhookSecret: testSecret, Sandbox: true,
		HTTPClient: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Fatal("credential was not sent to Orders")
			}
			live := strings.Replace(ordersBaseJSON, ordersTestID, "ORD01LIVE", 1)
			return jsonResponse(http.StatusCreated, `{`+live+`,"checkout_url":"`+ordersTestURL+`"}`), nil
		})}}, "42")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := m.CreateCheckout(t.Context(), sampleCheckout); !errors.Is(err, errInvalidOrdersSnapshot) || got != (Checkout{}) {
		t.Fatalf("checkout = %+v, %v", got, err)
	}
}

func TestLiveOrdersRejectsSandboxAndChecksMerchant(t *testing.T) {
	const liveID = "ORD01EXAMPLE"
	live := strings.ReplaceAll(ordersPaidJSON, ordersTestID, liveID)
	response := live
	calls := 0
	m, err := NewMercadoPagoOrders(MercadoPagoConfig{AccessToken: "APP_USR-fixture", WebhookSecret: testSecret,
		HTTPClient: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Method == http.MethodPost {
				return jsonResponse(http.StatusCreated, response), nil
			}
			return jsonResponse(http.StatusOK, response), nil
		})}}, "42")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.FetchPayment(t.Context(), ordersTestID); !errors.Is(err, ErrInvalidNotification) || calls != 0 {
		t.Fatalf("sandbox lookup reached the live API: %v (%d calls)", err, calls)
	}
	if p, err := m.FetchPayment(t.Context(), liveID); err != nil || p.Status != StatusApproved || p.CollectorID != "42" {
		t.Fatalf("live payment: %+v, %v", p, err)
	}
	for _, invalid := range []string{ordersPaidJSON, strings.Replace(live, `"user_id":"42"`, `"user_id":"43"`, 1), `{"live_mode":false,` + live[1:]} {
		response = invalid
		if _, err := m.FetchPayment(t.Context(), liveID); !errors.Is(err, errInvalidOrdersSnapshot) {
			t.Fatalf("invalid response not rejected: %v", err)
		}
	}
	response = `{` + strings.ReplaceAll(ordersBaseJSON, ordersTestID, liveID) + `,"status":"created","checkout_url":"` + strings.ReplaceAll(ordersTestURL, ordersTestID, liveID) + `"}`
	if checkout, err := m.CreateCheckout(t.Context(), sampleCheckout); err != nil || checkout.ID != liveID {
		t.Fatalf("live checkout: %+v, %v", checkout, err)
	}
}

func TestOrdersCreateUsesHostedProtocolAndStableIdempotency(t *testing.T) {
	response := `{` + ordersBaseJSON + `,"status":"created","checkout_url":"` + ordersTestURL + `"}`
	var keys []string
	m := ordersWithTransport(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != mercadoPagoAPI+"/v1/orders" || r.Method != "POST" ||
			r.Header.Get("Authorization") != "Bearer "+testToken || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("Accept") != "application/json" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
		}
		keys = append(keys, r.Header.Get("X-Idempotency-Key"))
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{
			"type": `"online"`, "processing_mode": `"manual"`, "total_amount": `"3.01"`,
			"external_reference": `"smord_order-1"`, "items": `[{"title":"Créditos","quantity":1,"unit_price":"3.01"}]`,
		}
		if len(body) != len(want) {
			t.Fatalf("unexpected body keys: %v", body)
		}
		for k, value := range want {
			if string(body[k]) != value {
				t.Errorf("%s = %s, want %s", k, body[k], value)
			}
		}
		return jsonResponse(http.StatusCreated, response), nil
	})
	for range 2 {
		got, err := m.CreateCheckout(t.Context(), sampleCheckout)
		if err != nil || got.ID != ordersTestID || got.URL != ordersTestURL {
			t.Fatalf("checkout = %+v (%v)", got, err)
		}
	}
	const pattern = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
	if len(keys) != 2 || !regexp.MustCompile(pattern).MatchString(keys[0]) || keys[0] != keys[1] ||
		keys[0] == ordersIdempotencyKey("smord_order-2") {
		t.Fatalf("unexpected idempotency keys: %v", keys)
	}
}

func TestOrdersCreateRejectsInconsistentResponse(t *testing.T) {
	// Keeping a legacy init_point cannot rescue a bad/missing Orders checkout URL.
	good := `{` + ordersBaseJSON + `,"checkout_url":"` + ordersTestURL + `","init_point":"` + ordersTestURL + `"}`
	for _, tc := range []struct{ name, old, replacement string }{
		{"mismatched total", `"3.01"`, `"3.02"`},
		{"mismatched reference", `"smord_order-1"`, `"smord_order-2"`},
		{"no checkout url", `"checkout_url"`, `"ignored"`},
		{"wrong merchant", `"42"`, `"41"`},
		{"live flag", `"type"`, `"live_mode":true,"type"`},
		{"production ID", `"` + ordersTestID + `"`, `"ORD01EXAMPLE"`},
		{"wrong country", `"BRA"`, `"ARG"`},
		{"wrong currency", `"BRL"`, `"ARS"`},
		{"automatic", `"manual"`, `"automatic"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := ordersWithTransport(t, func(*http.Request) (*http.Response, error) {
				return jsonResponse(http.StatusCreated, strings.Replace(good, tc.old, tc.replacement, 1)), nil
			})
			if got, err := m.CreateCheckout(t.Context(), sampleCheckout); !errors.Is(err, errInvalidOrdersSnapshot) || got != (Checkout{}) {
				t.Fatalf("checkout = %+v, %v", got, err)
			}
		})
	}
}

func TestOrdersCheckoutURLValidation(t *testing.T) {
	if !validOrdersCheckoutURL(ordersTestURL, ordersTestID) {
		t.Fatal("observed provider URL was rejected")
	}
	for _, u := range []string{
		"", "http://www.mercadopago.com.br/checkout/v1/redirect?order_id=" + ordersTestID + "&pref_id=a",
		strings.Replace(ordersTestURL, ".com.br", ".com.br.example.invalid", 1),
		strings.Replace(ordersTestURL, ".com.br", ".com.br:444", 1),
		strings.Replace(ordersTestURL, "www.", "name@www.", 1),
		strings.Replace(ordersTestURL, "/redirect?", "/continue?", 1),
		strings.Replace(ordersTestURL, "order_id=", "other_id=", 1),
		strings.Replace(ordersTestURL, ordersTestID, "ORDTSTOTHER", 1),
		ordersTestPath + "pref_id=a", ordersTestPath + "order_id=" + ordersTestID,
		ordersTestURL + "&order_id=" + ordersTestID, ordersTestURL + "&pref_id=more",
		ordersTestURL + "&malformed=%xx", ordersTestURL + "#fragment",
	} {
		if validOrdersCheckoutURL(u, ordersTestID) {
			t.Errorf("accepted invalid redirect %q", u)
		}
	}
}

func TestOrdersFetchAuthoritativePayment(t *testing.T) {
	pending := `{` + ordersBaseJSON + `,"status":"created","total_paid_amount":"0.00"}`
	first := strings.ReplaceAll(ordersPaidTxn, "3.01", "1.01")
	second := strings.NewReplacer("3.01", "2", "PAY01", "PAY02", "pix", "visa").Replace(ordersPaidTxn)
	for _, tc := range []struct {
		name, body, status, method string
		want                       error
	}{
		{"approved without live_mode", ordersPaidJSON, StatusApproved, "pix", nil},
		{"approved with live_mode false and numeric merchant", strings.NewReplacer(`"user_id":"42"`, `"user_id":42`, `"type"`, `"live_mode":false,"type"`).Replace(ordersPaidJSON), StatusApproved, "pix", nil},
		{"all distinct payments sum to order", strings.Replace(ordersPaidJSON, ordersPaidTxn, first+","+second, 1), StatusApproved, "", nil},
		{"created without transactions", pending, StatusPending, "", nil},
		{"paid amounts do not override pending", strings.Replace(ordersPaidJSON, `"status":"processed"`, `"status":"action_required"`, 1), StatusPending, "", nil},
		{"unknown detail", strings.Replace(ordersPaidJSON, `"status_detail":"accredited"`, `"status_detail":"pending"`, 1), StatusPending, "", nil},
		{"failed", strings.Replace(pending, `"status":"created"`, `"status":"failed"`, 1), StatusRejected, "", nil},
		{"canceled", strings.Replace(pending, `"status":"created"`, `"status":"canceled"`, 1), StatusCancelled, "", nil},
		{"live mode", strings.Replace(ordersPaidJSON, `"type"`, `"live_mode":true,"type"`, 1), "", "", errInvalidOrdersSnapshot},
		{"wrong returned ID", strings.Replace(ordersPaidJSON, ordersTestID, "ORDTSTOTHER", 1), "", "", errInvalidOrdersSnapshot},
		{"wrong merchant", strings.Replace(ordersPaidJSON, `"42"`, `"43"`, 1), "", "", errInvalidOrdersSnapshot},
		{"wrong country", strings.Replace(ordersPaidJSON, `"BRA"`, `"ARG"`, 1), "", "", errInvalidOrdersSnapshot},
		{"wrong currency", strings.Replace(ordersPaidJSON, `"BRL"`, `"ARS"`, 1), "", "", errInvalidOrdersSnapshot},
		{"automatic not hosted", strings.Replace(ordersPaidJSON, `"manual"`, `"automatic"`, 1), "", "", errInvalidOrdersSnapshot},
		{"legacy external reference", strings.Replace(ordersPaidJSON, "smord_order-1", "order-1", 1), "", "", errInvalidOrdersSnapshot},
		{"empty local reference", strings.Replace(ordersPaidJSON, "smord_order-1", "smord_", 1), "", "", errInvalidOrdersSnapshot},
		{"mismatched total paid", strings.Replace(ordersPaidJSON, `"total_paid_amount":"3.01"`, `"total_paid_amount":"3.00"`, 1), "", "", errInvalidOrdersSnapshot},
		{"missing total paid", strings.Replace(ordersPaidJSON, `"total_paid_amount"`, `"ignored"`, 1), "", "", errInvalidOrdersSnapshot},
		{"fractional sub-cent total", strings.Replace(ordersPaidJSON, `"total_paid_amount":"3.01"`, `"total_paid_amount":"3.011"`, 1), "", "", errInvalidOrdersSnapshot},
		{"numeric amount instead of string", strings.Replace(ordersPaidJSON, `"total_paid_amount":"3.01"`, `"total_paid_amount":3.01`, 1), "", "", nil},
		{"no payments", strings.Replace(ordersPaidJSON, ordersPaidTxn, "", 1), "", "", errInvalidOrdersSnapshot},
		{"duplicate payment", strings.Replace(ordersPaidJSON, ordersPaidTxn, first+","+strings.Replace(second, "PAY02", "PAY01", 1), 1), "", "", errInvalidOrdersSnapshot},
		{"underpaid transaction", strings.Replace(ordersPaidJSON, ordersPaidTxn, strings.Replace(ordersPaidTxn, `"paid_amount":"3.01"`, `"paid_amount":"3.00"`, 1), 1), "", "", errInvalidOrdersSnapshot},
		{"transactions less than order", strings.Replace(ordersPaidJSON, ordersPaidTxn, first, 1), "", "", errInvalidOrdersSnapshot},
		{"transactions more than order", strings.Replace(ordersPaidJSON, ordersPaidTxn, ordersPaidTxn+","+second, 1), "", "", errInvalidOrdersSnapshot},
		{"failed payment mixed in", strings.Replace(ordersPaidJSON, ordersPaidTxn, first+","+strings.Replace(second, `"status":"processed"`, `"status":"failed"`, 1), 1), "", "", errInvalidOrdersSnapshot},
		{"refund list", strings.Replace(ordersPaidJSON, `"payments":`, `"refunds":[{"id":"REF01"}],"payments":`, 1), "", "", ErrOrdersReversalReview},
		{"chargeback list", strings.Replace(ordersPaidJSON, `"payments":`, `"chargebacks":[{"id":"CBK01"}],"payments":`, 1), "", "", ErrOrdersReversalReview},
		{"order refunded", strings.Replace(ordersPaidJSON, `"status":"processed"`, `"status":"refunded"`, 1), "", "", ErrOrdersReversalReview},
		{"order charged back", strings.Replace(ordersPaidJSON, `"status":"processed"`, `"status":"charged_back"`, 1), "", "", ErrOrdersReversalReview},
		{"transaction partially refunded", strings.Replace(ordersPaidJSON, ordersPaidTxn, strings.Replace(ordersPaidTxn, `"accredited"`, `"partially_refunded"`, 1), 1), "", "", ErrOrdersReversalReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := ordersWithTransport(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != mercadoPagoAPI+"/v1/orders/"+ordersTestID || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+testToken {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
				}
				return jsonResponse(http.StatusOK, tc.body), nil
			})
			got, err := m.FetchPayment(t.Context(), ordersTestID)
			if tc.status == "" {
				if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || got != (Payment{}) {
					t.Fatalf("payment = %+v, %v; want error %v", got, err, tc.want)
				}
				return
			}
			if err != nil || got.ID != ordersTestID || got.ExternalReference != "order-1" || got.Status != tc.status || got.Method != tc.method ||
				got.AmountCents != 301 || got.RefundedCents != 0 || got.CollectorID != "42" || got.Currency != "BRL" {
				t.Fatalf("payment = %+v, %v", got, err)
			}
			if got.Status == StatusApproved && !got.UpdatedAt.Equal(time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC)) {
				t.Fatalf("unexpected timestamp: %v", got.UpdatedAt)
			}
		})
	}
}

func TestOrdersInvalidInputsNeverReachProvider(t *testing.T) {
	m := ordersWithTransport(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid input reached provider")
		return nil, nil
	})
	for _, id := range []string{"12345", "ORD01LIVE", "ORDTST", "ORDTST../a", "ordtst01", "ORDTST" + strings.Repeat("X", 128)} {
		if _, err := m.FetchPayment(t.Context(), id); !errors.Is(err, ErrInvalidNotification) {
			t.Errorf("id %q: %v", id, err)
		}
	}
	for _, req := range []CheckoutRequest{
		{}, {"order-1", "Title", 1, "USD"}, {" order-1", "Title", 1, "BRL"}, {"order-1", "Title", -1, "BRL"},
	} {
		if _, err := m.CreateCheckout(t.Context(), req); !errors.Is(err, ErrInvalidCheckout) {
			t.Errorf("request %+v: %v", req, err)
		}
	}
}

func TestOrdersHTTPErrorsDoNotFallBack(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       error
	}{
		{"not found", "", http.StatusNotFound, ErrNotFound},
		{"redirect", "", http.StatusTemporaryRedirect, nil},
		{"unexpected success status", ordersPaidJSON, http.StatusCreated, nil},
		{"malformed response", `{"`, http.StatusOK, nil},
		{"oversize response", ordersPaidJSON + strings.Repeat(" ", maxResponseBytes), http.StatusOK, nil},
		{"upstream denial", `{"hint":"secret data"}`, http.StatusUnauthorized, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			m := ordersWithTransport(t, func(*http.Request) (*http.Response, error) {
				calls++
				r := jsonResponse(tc.status, tc.body)
				r.Header = http.Header{"Location": []string{mercadoPagoAPI + "/v1/payments/12345"}}
				return r, nil
			})
			if p, err := m.FetchPayment(t.Context(), ordersTestID); calls != 1 || p != (Payment{}) || err == nil ||
				(tc.want != nil && !errors.Is(err, tc.want)) || strings.Contains(err.Error(), "secret data") {
				t.Fatalf("got %+v, %v after %d calls", p, err, calls)
			}
		})
	}
	m := ordersWithTransport(t, func(r *http.Request) (*http.Response, error) { return nil, r.Context().Err() })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.FetchPayment(ctx, ordersTestID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request: %v", err)
	}
}

func TestOrdersNotificationID(t *testing.T) {
	m := ordersWithTransport(t, nil)
	sign := func(id, requestID string) string {
		const ts = "1704908010123"
		mac := hmac.New(sha256.New, []byte(testSecret))
		fmt.Fprintf(mac, "id:%s;", strings.ToLower(id))
		if requestID != "" {
			fmt.Fprintf(mac, "request-id:%s;", requestID)
		}
		fmt.Fprintf(mac, "ts:%s;", ts)
		return fmt.Sprintf("ts=%s,v1=%x", ts, mac.Sum(nil))
	}
	for _, tc := range []struct {
		name, query, signedID, headerID, signedHeader string
		want                                          error
	}{
		{"valid with header", "data.id=" + ordersTestID + "&type=order", ordersTestID, "request-abc", "request-abc", nil},
		{"valid without header", "data.id=" + ordersTestID + "&type=order", ordersTestID, "", "", nil},
		{"missing topic", "data.id=" + ordersTestID, ordersTestID, "", "", ErrInvalidNotification},
		{"legacy payment topic", "data.id=" + ordersTestID + "&type=payment", ordersTestID, "", "", ErrUnsupportedTopic},
		{"legacy ID", "data.id=12345&type=order", "12345", "", "", ErrInvalidNotification},
		{"live ID", "data.id=ORD01LIVE&type=order", "ORD01LIVE", "", "", ErrInvalidNotification},
		{"duplicate topics", "data.id=" + ordersTestID + "&type=order&type=order", ordersTestID, "", "", ErrInvalidNotification},
		{"duplicate resource ID", "data.id=" + ordersTestID + "&type=order&data.id=OTHER", ordersTestID, "", "", ErrInvalidNotification},
		{"tampered resource ID", "data.id=ORDTSTOTHER&type=order", ordersTestID, "", "", ErrInvalidSignature},
		{"tampered request ID", "data.id=" + ordersTestID + "&type=order", ordersTestID, "one", "two", ErrInvalidSignature},
		{"missing query id ignores body", "type=order", ordersTestID, "", "", ErrInvalidNotification},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/notify?"+tc.query, strings.NewReader(`{"data":{"id":"ORDTSTWRONG"},"status":"approved"}`))
			r.Header.Set("X-Signature", sign(tc.signedID, tc.signedHeader))
			if tc.headerID != "" {
				r.Header.Set("X-Request-Id", tc.headerID)
			}
			id, err := m.NotificationID(r)
			if !errors.Is(err, tc.want) || (tc.want == nil && id != ordersTestID) || (tc.want != nil && id != "") {
				t.Fatalf("id = %q, error = %v, want %v", id, err, tc.want)
			}
		})
	}
}
