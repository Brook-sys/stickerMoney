package payment

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	ordersPath      = "/v1/orders"
	ordersReference = "smord_"
)

var (
	errInvalidOrdersSnapshot = errors.New("Mercado Pago returned an invalid order")
	// ErrOrdersReversalReview means the order shows a possible reversal. Do
	// not grant credit or assume a full reversal; reconcile it manually.
	ErrOrdersReversalReview = errors.New("Mercado Pago order reversal requires manual review")
)

// MercadoPagoOrders uses Brazilian Checkout Pro Orders without falling back
// to Preferences or accepting orders from a different environment.
type MercadoPagoOrders struct {
	token, secret, collector string
	client                   http.Client
	sandbox                  bool
}

var _ Gateway = (*MercadoPagoOrders)(nil)

func NewMercadoPagoOrders(cfg MercadoPagoConfig, collector string) (*MercadoPagoOrders, error) {
	// Orders test credentials may use APP_USR-, which is not proof of their
	// environment. Use the dashboard credential for the configured environment.
	// Every response must carry an order ID for that environment.
	testToken := strings.HasPrefix(cfg.AccessToken, "TEST-") && len(cfg.AccessToken) > len("TEST-")
	appToken := strings.HasPrefix(cfg.AccessToken, "APP_USR-") && len(cfg.AccessToken) > len("APP_USR-")
	if !appToken && !(cfg.Sandbox && testToken) {
		return nil, errors.New("Mercado Pago Orders requires an access token for the configured environment")
	}
	if cfg.NotificationURL != "" {
		return nil, errors.New("Mercado Pago Orders notifications must be configured in the provider dashboard")
	}
	id, err := strconv.ParseUint(collector, 10, 64)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != collector {
		return nil, errors.New("Mercado Pago Orders requires a numeric merchant ID")
	}
	// Use the same credential and HTTP client policy as the legacy gateway;
	// no Orders request is routed through its Preferences/Payments methods.
	base, err := NewMercadoPago(cfg)
	if err != nil {
		return nil, err
	}
	return &MercadoPagoOrders{token: base.token, secret: base.secret, client: base.client, collector: collector, sandbox: cfg.Sandbox}, nil
}

type ordersPayment struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	StatusDetail string `json:"status_detail"`
	Amount       string `json:"amount"`
	PaidAmount   string `json:"paid_amount"`
	Method       struct {
		ID string `json:"id"`
	} `json:"payment_method"`
}

type ordersSnapshot struct {
	ID                string      `json:"id"`
	LiveMode          *bool       `json:"live_mode"`
	Type              string      `json:"type"`
	ProcessingMode    string      `json:"processing_mode"`
	ExternalReference string      `json:"external_reference"`
	Status            string      `json:"status"`
	StatusDetail      string      `json:"status_detail"`
	Country           string      `json:"country_code"`
	Currency          string      `json:"currency"`
	Merchant          json.Number `json:"user_id"`
	TotalAmount       string      `json:"total_amount"`
	TotalPaidAmount   string      `json:"total_paid_amount"`
	CheckoutURL       string      `json:"checkout_url"`
	UpdatedAt         time.Time   `json:"last_updated_date"`
	Transactions      struct {
		Payments    []ordersPayment   `json:"payments"`
		Refunds     []json.RawMessage `json:"refunds"`
		Chargebacks []json.RawMessage `json:"chargebacks"`
	} `json:"transactions"`
}

func (m *MercadoPagoOrders) CreateCheckout(ctx context.Context, request CheckoutRequest) (Checkout, error) {
	if !request.valid() || strings.TrimSpace(request.ExternalReference) != request.ExternalReference {
		return Checkout{}, ErrInvalidCheckout
	}
	total := fmt.Sprintf("%d.%02d", request.AmountCents/100, request.AmountCents%100)
	ref := ordersReference + request.ExternalReference
	type item struct {
		Title     string `json:"title"`
		Quantity  int    `json:"quantity"`
		UnitPrice string `json:"unit_price"`
	}
	body := struct {
		Type              string `json:"type"`
		ProcessingMode    string `json:"processing_mode"`
		TotalAmount       string `json:"total_amount"`
		ExternalReference string `json:"external_reference"`
		Items             []item `json:"items"`
	}{"online", "manual", total, ref, []item{{request.Title, 1, total}}}

	var result ordersSnapshot
	if err := m.do(ctx, http.MethodPost, ordersPath, ordersIdempotencyKey(ref), body, &result); err != nil {
		return Checkout{}, err
	}
	localRef, amount, ok := m.identity(result)
	if !ok || localRef != request.ExternalReference || amount != request.AmountCents ||
		!validOrdersCheckoutURL(result.CheckoutURL, result.ID) {
		return Checkout{}, errInvalidOrdersSnapshot
	}
	return Checkout{ID: result.ID, URL: result.CheckoutURL}, nil
}

// Orders authentication signs data.id, not type or the body. Only the order
// topic and a resource ID for this environment can reach FetchPayment.
func (m *MercadoPagoOrders) NotificationID(r *http.Request) (string, error) {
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
	topics := q["type"]
	if len(topics) != 1 || topics[0] == "" {
		return "", ErrInvalidNotification
	}
	if topics[0] != "order" {
		return "", ErrUnsupportedTopic
	}
	if !m.validOrderID(id) {
		return "", ErrInvalidNotification
	}
	return id, nil
}

func (m *MercadoPagoOrders) FetchPayment(ctx context.Context, id string) (Payment, error) {
	if !m.validOrderID(id) {
		return Payment{}, ErrInvalidNotification
	}
	var result ordersSnapshot
	if err := m.do(ctx, http.MethodGet, ordersPath+"/"+id, "", nil, &result); err != nil {
		return Payment{}, err
	}
	ref, amount, ok := m.identity(result)
	if !ok || result.ID != id || result.Status == "" ||
		(result.CheckoutURL != "" && !validOrdersCheckoutURL(result.CheckoutURL, id)) {
		return Payment{}, errInvalidOrdersSnapshot
	}
	if result.reversal() {
		return Payment{}, ErrOrdersReversalReview
	}
	p := Payment{ID: id, ExternalReference: ref, CollectorID: result.Merchant.String(),
		AmountCents: amount, Currency: result.Currency, UpdatedAt: result.UpdatedAt,
		Status: StatusPending, StatusDetail: result.StatusDetail}
	switch result.Status {
	case "processed":
		if result.StatusDetail == "accredited" {
			method, ok := result.accredited(amount)
			if !ok {
				return Payment{}, errInvalidOrdersSnapshot
			}
			p.Status, p.Method = StatusApproved, method
		}
	case "failed":
		p.Status = StatusRejected
	case "canceled":
		p.Status = StatusCancelled
	}
	return p, nil
}

func (m *MercadoPagoOrders) identity(s ordersSnapshot) (string, int64, bool) {
	if !m.validOrderID(s.ID) || (s.LiveMode != nil && *s.LiveMode == m.sandbox) || s.Country != "BRA" ||
		s.Currency != CurrencyBRL || s.Merchant.String() != m.collector ||
		s.Type != "online" || s.ProcessingMode != "manual" {
		return "", 0, false
	}
	ref, ok := strings.CutPrefix(s.ExternalReference, ordersReference)
	if !ok || ref == "" || strings.TrimSpace(ref) != ref {
		return "", 0, false
	}
	amount, ok := cents(json.Number(s.TotalAmount))
	return ref, amount, ok && amount > 0
}

func (s ordersSnapshot) accredited(amount int64) (string, bool) {
	totalPaid, ok := cents(json.Number(s.TotalPaidAmount))
	if !ok || totalPaid != amount || len(s.Transactions.Payments) == 0 {
		return "", false
	}
	// Require all transactions to be distinct, fully paid and accredited.
	// Mixed successful/failed attempts may be valid but need manual review.
	var sum int64
	method := s.Transactions.Payments[0].Method.ID
	seen := make(map[string]struct{}, len(s.Transactions.Payments))
	for _, p := range s.Transactions.Payments {
		if !validID(p.ID) || p.Status != "processed" || p.StatusDetail != "accredited" {
			return "", false
		}
		if _, duplicate := seen[p.ID]; duplicate {
			return "", false
		}
		seen[p.ID] = struct{}{}
		expected, validAmount := cents(json.Number(p.Amount))
		paid, validPaid := cents(json.Number(p.PaidAmount))
		if !validAmount || !validPaid || paid <= 0 || paid != expected || paid > amount-sum {
			return "", false
		}
		sum += paid
		if p.Method.ID != method {
			method = "" // No single provider method represents this order.
		}
	}
	return method, sum == amount
}

func (s ordersSnapshot) reversal() bool {
	if len(s.Transactions.Refunds) != 0 || len(s.Transactions.Chargebacks) != 0 ||
		ordersReversalStatus(s.Status) || ordersReversalStatus(s.StatusDetail) {
		return true
	}
	for _, p := range s.Transactions.Payments {
		if ordersReversalStatus(p.Status) || ordersReversalStatus(p.StatusDetail) {
			return true
		}
	}
	return false
}

func ordersReversalStatus(status string) bool {
	return strings.Contains(status, "refund") || strings.Contains(status, "charged_back") ||
		strings.Contains(status, "chargeback") || status == "in_mediation"
}

func (m *MercadoPagoOrders) validOrderID(id string) bool {
	if m.sandbox {
		return strings.HasPrefix(id, "ORDTST") && len(id) > len("ORDTST") && validID(id)
	}
	// Production IDs documented by Orders use ORD followed by a numeric
	// leading character. Do not treat arbitrary non-ORDTST IDs as live.
	return len(id) > 4 && strings.HasPrefix(id, "ORD") && id[3] >= '0' && id[3] <= '9' && validID(id)
}

func validOrdersCheckoutURL(raw, id string) bool {
	u, err := url.Parse(raw)
	if err != nil || !isHTTPS(u) || !strings.EqualFold(u.Host, "www.mercadopago.com.br") ||
		u.EscapedPath() != "/checkout/v1/redirect" || strings.Contains(raw, "#") {
		return false
	}
	q, err := url.ParseQuery(u.RawQuery)
	return err == nil && len(q["order_id"]) == 1 && q.Get("order_id") == id &&
		len(q["pref_id"]) == 1 && strings.TrimSpace(q.Get("pref_id")) != ""
}

// The same local order always sends the same key, including after an ambiguous
// timeout. A version-8 UUID provides a deterministic provider idempotency key.
func ordersIdempotencyKey(ref string) string {
	h := sha256.Sum256([]byte("mercadopago-checkout-pro-orders-sandbox:" + ref))
	h[6], h[8] = h[6]&0x0f|0x80, h[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

func (m *MercadoPagoOrders) do(ctx context.Context, method, path, key string, payload any, result *ordersSnapshot) error {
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
	expected := http.StatusOK
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Idempotency-Key", key)
		expected = http.StatusCreated
	}
	res, err := m.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return context.DeadlineExceeded
		}
		return errors.New("Mercado Pago Orders request failed")
	}
	defer res.Body.Close()
	if method == http.MethodGet && res.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if res.StatusCode != expected {
		return fmt.Errorf("Mercado Pago Orders returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes || json.Unmarshal(data, result) != nil {
		return errors.New("Mercado Pago Orders returned an unreadable response")
	}
	return nil
}
