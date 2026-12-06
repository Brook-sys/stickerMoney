package payment

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const testToken = "TEST-not-real"

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mpWithTransport(t *testing.T, cfg MercadoPagoConfig, transport transportFunc) *MercadoPago {
	t.Helper()
	cfg.AccessToken, cfg.WebhookSecret = testToken, testSecret
	cfg.HTTPClient = &http.Client{Transport: transport}
	mp, err := NewMercadoPago(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return mp
}

func jsonResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}
}

var sampleCheckout = CheckoutRequest{ExternalReference: "order-1", Title: "Créditos", AmountCents: 301, Currency: CurrencyBRL}

func TestMercadoPagoCreateCheckout(t *testing.T) {
	for _, sandbox := range []bool{false, true} {
		const hook = "https://payments.example.invalid/webhook"
		mp := mpWithTransport(t, MercadoPagoConfig{NotificationURL: hook, Sandbox: sandbox}, func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != mercadoPagoAPI+"/checkout/preferences" || r.Method != http.MethodPost ||
				r.Header.Get("Authorization") != "Bearer "+testToken || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("unexpected preference request: %s %s", r.Method, r.URL)
			}
			var body struct {
				Reference string `json:"external_reference"`
				Webhook   string `json:"notification_url"`
				Items     []struct {
					Title    string          `json:"title"`
					Quantity int             `json:"quantity"`
					Price    json.RawMessage `json:"unit_price"`
					Currency string          `json:"currency_id"`
				} `json:"items"`
				Methods struct {
					Excluded []struct {
						ID string `json:"id"`
					} `json:"excluded_payment_types"`
				} `json:"payment_methods"`
			}
			err := json.NewDecoder(r.Body).Decode(&body)
			if err != nil || body.Reference != sampleCheckout.ExternalReference || body.Webhook != hook || len(body.Items) != 1 {
				t.Fatalf("unexpected request body: %+v (%v)", body, err)
			}
			item := body.Items[0]
			if item.Title != sampleCheckout.Title || item.Quantity != 1 || string(item.Price) != "3.01" || item.Currency != CurrencyBRL {
				t.Errorf("unexpected checkout item: %+v", item)
			}
			var exclusions []string
			for _, v := range body.Methods.Excluded {
				exclusions = append(exclusions, v.ID)
			}
			wantExclusions := "debit_card,prepaid_card,ticket"
			if !sandbox {
				wantExclusions = "credit_card," + wantExclusions
			}
			if strings.Join(exclusions, ",") != wantExclusions {
				t.Errorf("sandbox=%t: exclusion types = %v, want %s", sandbox, exclusions, wantExclusions)
			}
			return jsonResponse(http.StatusCreated, `{"id":"pref-1","init_point":"https://www.mercadopago.com.br/checkout/v1/redirect?pref_id=pref-1","sandbox_init_point":"https://sandbox.mercadopago.com.br/checkout/v1/redirect?pref_id=pref-1"}`), nil
		})
		wantHost := "www.mercadopago.com.br"
		if sandbox {
			wantHost = "sandbox.mercadopago.com.br"
		}
		got, err := mp.CreateCheckout(context.Background(), sampleCheckout)
		if err != nil || got.ID != "pref-1" || got.URL != "https://"+wantHost+"/checkout/v1/redirect?pref_id=pref-1" {
			t.Fatalf("unexpected checkout: %+v (%v)", got, err)
		}
	}
}

func TestMercadoPagoFetchPayment(t *testing.T) {
	const id = "9223372036854775808"
	mp := mpWithTransport(t, MercadoPagoConfig{}, func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.String() != mercadoPagoAPI+"/v1/payments/"+id || r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("unexpected payment request: %s %s", r.Method, r.URL)
		}
		return jsonResponse(200, `{"id":9223372036854775808,"external_reference":"order-1","status":"approved","status_detail":"partially_refunded","payment_method_id":"pix","transaction_amount":3.0100,"transaction_amount_refunded":0.10,"currency_id":"BRL","date_last_updated":"2026-12-05T10:00:00.000-03:00"}`), nil
	})
	got, err := mp.FetchPayment(context.Background(), id)
	if err != nil || got.ID != id || got.ExternalReference != "order-1" || got.Status != StatusApproved || got.StatusDetail != "partially_refunded" || got.Method != "pix" || got.AmountCents != 301 || got.RefundedCents != 10 || got.Currency != CurrencyBRL || !got.UpdatedAt.Equal(time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC)) {
		t.Fatalf("unexpected payment: %+v (%v)", got, err)
	}
	if _, err := mp.FetchPayment(context.Background(), "../12345"); !errors.Is(err, ErrInvalidNotification) {
		t.Fatalf("unsafe id: %v", err)
	}
}

func TestMercadoPagoSandboxRejectsLivePaymentsAndCheckoutFallback(t *testing.T) {
	for _, tc := range []struct {
		field   string
		wantErr bool
	}{
		{`,"live_mode":false`, false}, {`,"live_mode":true`, true}, {"", true},
	} {
		mp := mpWithTransport(t, MercadoPagoConfig{Sandbox: true}, func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost {
				return jsonResponse(201, `{"id":"pref-1","init_point":"https://www.mercadopago.com.br/checkout/v1/redirect"}`), nil
			}
			return jsonResponse(200, `{"id":123,"status":"pending","currency_id":"BRL","transaction_amount":3`+tc.field+`}`), nil
		})
		if _, err := mp.CreateCheckout(t.Context(), sampleCheckout); err == nil {
			t.Fatal("sandbox fell back to live link")
		}
		if p, err := mp.FetchPayment(t.Context(), "123"); (err != nil) != tc.wantErr || (err == nil && p.Status != StatusPending) {
			t.Fatalf("sandbox payment: %v (%v)", p.Status, err)
		}
	}
}

func TestSandboxRejectsLiveHostEvenInSandboxField(t *testing.T) {
	mp := mpWithTransport(t, MercadoPagoConfig{Sandbox: true}, func(*http.Request) (*http.Response, error) {
		return jsonResponse(201, `{"id":"pref-1","sandbox_init_point":"https://www.mercadopago.com.br/checkout/v1/redirect"}`), nil
	})
	if _, err := mp.CreateCheckout(t.Context(), sampleCheckout); err == nil {
		t.Fatal("sandbox let a non-sandbox host through")
	}
}

func TestMercadoPagoRejectsInvalidResponses(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		code       int
		checkout   bool
	}{
		{"foreign checkout", `{"id":"ok","init_point":"https://www.mercadopago.com.br.evil.invalid/"}`, 201, true},
		{"redirect blocked", "", 307, true},
		{"untrusted error body", `{"message":"sensitive test-data"}`, 503, false},
		{"not found", "", 404, false},
		{"different ID", `{"id":12,"status":"approved","transaction_amount":1,"currency_id":"BRL"}`, 200, false},
		{"wrong currency", `{"id":12345,"status":"approved","transaction_amount":1,"currency_id":"USD"}`, 200, false},
		{"fractional cents", `{"id":12345,"status":"approved","transaction_amount":0.011,"currency_id":"BRL"}`, 200, false},
		{"oversized body", strings.Repeat(" ", maxResponseBytes+1), 200, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			mp := mpWithTransport(t, MercadoPagoConfig{}, func(r *http.Request) (*http.Response, error) {
				calls++
				resp := jsonResponse(tt.code, tt.body)
				if tt.code == 307 {
					resp.Header = http.Header{"Location": {"https://evil.invalid/"}}
				}
				return resp, nil
			})
			var err error
			if tt.checkout {
				_, err = mp.CreateCheckout(context.Background(), sampleCheckout)
			} else {
				_, err = mp.FetchPayment(context.Background(), "12345")
			}
			if calls != 1 || err == nil || strings.Contains(err.Error(), "sensitive") || (tt.code == 404 && !errors.Is(err, ErrNotFound)) {
				t.Fatalf("unexpected result: calls=%d, err=%v", calls, err)
			}
		})
	}
}

func TestCents(t *testing.T) {
	for _, tt := range []struct {
		in    string
		want  int64
		valid bool
	}{
		{"0", 0, true}, {"50.1", 5010, true}, {"0.01", 1, true}, {"92233720368547758.07", 1<<63 - 1, true},
		{"92233720368547758.08", 0, false}, {"-1", 0, false}, {"1.005", 0, false}, {"1.", 0, false}, {"", 0, false},
	} {
		if got, ok := cents(json.Number(tt.in)); ok != tt.valid || (ok && got != tt.want) {
			t.Errorf("cents(%q): (%d, %t), want (%d, %t)", tt.in, got, ok, tt.want, tt.valid)
		}
	}
}
