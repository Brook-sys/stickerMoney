package payment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	mercadoPagoAPI   = "https://api.mercadopago.com"
	maxResponseBytes = 1 << 20
)

// MercadoPagoConfig must be supplied explicitly. The default notification
// destination is the payment Webhook configured in the provider dashboard.
type MercadoPagoConfig struct {
	AccessToken     string
	WebhookSecret   string
	NotificationURL string       // Optional HTTPS override; prefer the dashboard.
	Sandbox         bool         // Select sandbox_init_point and allow test credit cards.
	HTTPClient      *http.Client // Optional; redirects are disabled on a copy.
}

type MercadoPago struct {
	token, secret, notificationURL string
	sandbox                        bool
	client                         http.Client
}

var _ Gateway = (*MercadoPago)(nil)

func NewMercadoPago(cfg MercadoPagoConfig) (*MercadoPago, error) {
	if strings.TrimSpace(cfg.AccessToken) == "" || strings.TrimSpace(cfg.WebhookSecret) == "" ||
		strings.ContainsAny(cfg.AccessToken, " \t\r\n") {
		return nil, errors.New("Mercado Pago access token and webhook secret are required")
	}
	if cfg.NotificationURL != "" {
		u, err := url.Parse(cfg.NotificationURL)
		if err != nil || !isHTTPS(u) || u.Fragment != "" {
			return nil, errors.New("Mercado Pago notification URL must be HTTPS without credentials or fragment")
		}
	}
	client := http.Client{}
	if cfg.HTTPClient != nil {
		client = *cfg.HTTPClient
	}
	if client.Timeout <= 0 || client.Timeout > 10*time.Second {
		client.Timeout = 10 * time.Second
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &MercadoPago{token: cfg.AccessToken, secret: cfg.WebhookSecret,
		notificationURL: cfg.NotificationURL, sandbox: cfg.Sandbox, client: client}, nil
}

// CreateCheckout creates a preference, not a payment. Do not retry an
// ambiguous creation blindly: more than one preference may charge the buyer.
func (m *MercadoPago) CreateCheckout(ctx context.Context, request CheckoutRequest) (Checkout, error) {
	if !request.valid() {
		return Checkout{}, ErrInvalidCheckout
	}
	type item struct {
		Title     string      `json:"title"`
		Quantity  int         `json:"quantity"`
		Currency  string      `json:"currency_id"`
		UnitPrice json.Number `json:"unit_price"`
	}
	type paymentType struct {
		ID string `json:"id"`
	}
	type paymentMethods struct {
		ExcludedTypes []paymentType `json:"excluded_payment_types"`
	}
	// Exclusions cover common non-Pix instruments, not a Pix-only allowlist.
	// Only sandbox leaves credit cards available for test purchases.
	var excluded []paymentType
	if !m.sandbox {
		excluded = append(excluded, paymentType{ID: "credit_card"})
	}
	excluded = append(excluded, paymentType{ID: "debit_card"}, paymentType{ID: "prepaid_card"}, paymentType{ID: "ticket"})
	body := struct {
		Items             []item         `json:"items"`
		ExternalReference string         `json:"external_reference"`
		NotificationURL   string         `json:"notification_url,omitempty"`
		PaymentMethods    paymentMethods `json:"payment_methods"`
	}{
		Items: []item{{Title: request.Title, Quantity: 1, Currency: request.Currency,
			UnitPrice: json.Number(fmt.Sprintf("%d.%02d", request.AmountCents/100, request.AmountCents%100))}},
		ExternalReference: request.ExternalReference,
		NotificationURL:   m.notificationURL,
		PaymentMethods:    paymentMethods{ExcludedTypes: excluded},
	}
	var result struct {
		ID               string `json:"id"`
		InitPoint        string `json:"init_point"`
		SandboxInitPoint string `json:"sandbox_init_point"`
	}
	if err := m.do(ctx, http.MethodPost, "/checkout/preferences", body, &result); err != nil {
		return Checkout{}, err
	}
	redirect := result.InitPoint
	if m.sandbox {
		redirect = result.SandboxInitPoint
	}
	u, err := url.Parse(redirect)
	if err != nil || !isHTTPS(u) || !validCheckoutHost(u) || result.ID == "" {
		return Checkout{}, errors.New("Mercado Pago returned an invalid checkout")
	}
	if m.sandbox && !strings.EqualFold(u.Hostname(), "sandbox.mercadopago.com.br") && !strings.EqualFold(u.Hostname(), "sandbox.mercadopago.com") {
		return Checkout{}, errors.New("Mercado Pago did not return a sandbox checkout host")
	}
	return Checkout{ID: result.ID, URL: u.String()}, nil
}

func (m *MercadoPago) FetchPayment(ctx context.Context, id string) (Payment, error) {
	if !isPaymentID(id) {
		return Payment{}, ErrInvalidNotification
	}
	var result struct {
		ID                json.Number `json:"id"`
		LiveMode          *bool       `json:"live_mode"`
		ExternalReference string      `json:"external_reference"`
		Status            string      `json:"status"`
		StatusDetail      string      `json:"status_detail"`
		Method            string      `json:"payment_method_id"`
		Collector         json.Number `json:"collector_id"`
		Amount            json.Number `json:"transaction_amount"`
		Refunded          json.Number `json:"transaction_amount_refunded"`
		Currency          string      `json:"currency_id"`
		UpdatedAt         time.Time   `json:"date_last_updated"`
	}
	if err := m.do(ctx, http.MethodGet, "/v1/payments/"+id, nil, &result); err != nil {
		return Payment{}, err
	}
	if m.sandbox && (result.LiveMode == nil || *result.LiveMode) {
		return Payment{}, errors.New("Mercado Pago sandbox requires a verified test payment")
	}
	if result.ID.String() != id || result.Status == "" || result.Currency != CurrencyBRL {
		return Payment{}, errors.New("Mercado Pago returned an invalid payment")
	}
	amount, ok := cents(result.Amount)
	if !ok || amount <= 0 {
		return Payment{}, errors.New("Mercado Pago returned an invalid payment amount")
	}
	var refunded int64
	if result.Refunded != "" {
		refunded, ok = cents(result.Refunded)
		if !ok || refunded > amount {
			return Payment{}, errors.New("Mercado Pago returned an invalid refunded amount")
		}
	}
	return Payment{ID: id, ExternalReference: result.ExternalReference, Status: result.Status,
		StatusDetail: result.StatusDetail, Method: result.Method, CollectorID: result.Collector.String(), AmountCents: amount, RefundedCents: refunded,
		Currency: result.Currency, UpdatedAt: result.UpdatedAt}, nil
}

func (m *MercadoPago) do(ctx context.Context, method, path string, payload, result any) error {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, mercadoPagoAPI+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+m.token)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := m.client.Do(req)
	if err != nil {
		// Do not propagate transport error text that could include request data.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return context.DeadlineExceeded
		}
		return errors.New("Mercado Pago request failed")
	}
	defer res.Body.Close()
	if method == http.MethodGet && res.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("Mercado Pago returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes || json.Unmarshal(data, result) != nil {
		return errors.New("Mercado Pago returned an unreadable response")
	}
	return nil
}

func isHTTPS(u *url.URL) bool {
	return u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Opaque == ""
}

func validCheckoutHost(u *url.URL) bool {
	if port := u.Port(); port != "" && port != "443" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "mercadopago.com.br", "www.mercadopago.com.br", "sandbox.mercadopago.com.br",
		"mercadopago.com", "www.mercadopago.com", "sandbox.mercadopago.com":
		return true
	}
	return false
}

// cents parses a nonnegative decimal value without floating-point rounding.
func cents(n json.Number) (int64, bool) {
	whole, frac, _ := strings.Cut(n.String(), ".")
	if !digits(whole) || (strings.Contains(n.String(), ".") && !digits(frac)) {
		return 0, false
	}
	frac = strings.TrimRight(frac, "0")
	if len(frac) > 2 {
		return 0, false
	}
	v, err := strconv.ParseInt(whole+frac+strings.Repeat("0", 2-len(frac)), 10, 64)
	return v, err == nil
}

func digits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func isPaymentID(id string) bool {
	return len(id) <= 20 && digits(id) && id[0] != '0'
}
