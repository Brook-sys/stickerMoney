package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/bot"
	"github.com/Brook-sys/stickerMoney/internal/payment"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

type commerce struct {
	db        *store.Store
	provider  string
	collector string
	gateway   payment.Gateway
	slots     chan struct{}
}

func newCommerce(cfg settings, db *store.Store) (*commerce, error) {
	c := &commerce{db: db, provider: cfg.provider, collector: cfg.mpCollector, slots: make(chan struct{}, 4)}
	if isMercadoPago(cfg.provider) {
		gw, err := payment.NewMercadoPago(payment.MercadoPagoConfig{AccessToken: cfg.mpToken, WebhookSecret: cfg.mpSecret, NotificationURL: cfg.mpURL, Sandbox: cfg.provider == payment.ProviderMercadoPagoTest})
		if err != nil {
			return nil, err
		}
		c.gateway = gw
	}
	return c, nil
}
func isMercadoPago(provider string) bool {
	return provider == payment.ProviderMercadoPago || provider == payment.ProviderMercadoPagoTest
}

func (c *commerce) Buy(ctx context.Context, k bot.Key, selection string) (string, error) {
	if c.provider == "off" {
		return "Compras ainda não estão disponíveis. Use saldo para consultar seus créditos.", nil
	}
	fields := strings.Fields(selection)
	if len(fields) == 2 && strings.EqualFold(fields[0], "confirmar") && c.provider == payment.ProviderFake {
		o, err := c.db.GetOrder(ctx, fields[1])
		if errors.Is(err, store.ErrNotFound) || (err == nil && (o.Bot != k.AccountID || o.Chat != k.ChatID || o.Provider != c.provider)) {
			return "Pedido de simulação não encontrado neste chat.", nil
		}
		if err != nil {
			return "", err
		}
		if err := c.apply(ctx, payment.Payment{ID: "fake" + o.ID, ExternalReference: o.ID, Status: payment.StatusApproved, AmountCents: o.PriceCents, Currency: o.Currency, UpdatedAt: time.Now()}); err != nil {
			return "", err
		}
		return "Simulação confirmada. Nenhum dinheiro foi movimentado. Use saldo para consultar os créditos.", nil
	}
	paused, err := c.db.SalesPaused(ctx)
	if err != nil {
		return "", err
	}
	if paused {
		return "Novas compras estão pausadas. Créditos existentes continuam disponíveis.", nil
	}
	offers, err := c.db.ListOffers(ctx, true)
	if err != nil {
		return "", err
	}
	if len(offers) == 0 {
		return "Nenhum pacote está disponível no momento.", nil
	}
	if len(fields) != 1 {
		lines := []string{"Pacotes de créditos:"}
		if c.provider == payment.ProviderFake {
			lines[0] = "Simulação — nenhum dinheiro será movimentado."
		} else if c.provider == payment.ProviderMercadoPagoTest {
			lines[0] = "Mercado Pago — ambiente de teste. Use somente uma conta de comprador de teste."
		}
		for _, o := range offers {
			lines = append(lines, fmt.Sprintf("comprar %s:%d — %s: %d créditos por %s", o.ID, o.Version, o.Name, o.Credits, brl(o.PriceCents)))
		}
		return strings.Join(lines, "\n"), nil
	}
	id, ver, ok := strings.Cut(fields[0], ":")
	version, _ := strconv.Atoi(ver)
	if !ok || version < 1 {
		return "Use comprar para ver os códigos e os preços atuais.", nil
	}
	sum := sha256.Sum256([]byte(k.AccountID + "\x00" + k.ChatID + "\x00" + k.MessageID))
	orderID := fmt.Sprintf("%x", sum[:16])
	if previous, err := c.db.GetOrder(ctx, orderID); err == nil {
		if previous.Provider == payment.ProviderFake {
			return fakePrompt(previous), nil
		}
		return "Já registrei esse pedido. Não vou gerar um segundo link automaticamente.", nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	order, err := c.db.CreateOrder(ctx, store.NewOrder{ID: orderID, Bot: k.AccountID, Chat: k.ChatID, OfferID: id, OfferVersion: version, Provider: c.provider})
	if errors.Is(err, store.ErrStaleOffer) {
		return "Esse pacote mudou. Use comprar para ver a versão e o preço atuais.", nil
	}
	if errors.Is(err, store.ErrSalesPaused) {
		return "Novas compras estão pausadas.", nil
	}
	if err != nil {
		return "", err
	}
	if c.provider == payment.ProviderFake {
		return fakePrompt(order), nil
	}
	checkout, err := c.gateway.CreateCheckout(ctx, payment.CheckoutRequest{ExternalReference: order.ID, Title: order.OfferName, AmountCents: order.PriceCents, Currency: order.Currency})
	if err != nil {
		return "Não consegui confirmar o link de pagamento. Se você recebeu um link antes, não pague duas vezes. Procure o suporte em caso de dúvida.", nil
	}
	if c.provider == payment.ProviderMercadoPagoTest {
		return fmt.Sprintf("Checkout de teste: %d créditos de teste por %s. Use somente uma conta de comprador de teste; não pague com dinheiro real.\n%s", order.Credits, brl(order.PriceCents), checkout.URL), nil
	}
	return fmt.Sprintf("Pedido de %d créditos por %s. Para pagar, abra o checkout oficial do Mercado Pago e selecione Pix se estiver disponível. Os créditos só entram após confirmação.\n%s", order.Credits, brl(order.PriceCents), checkout.URL), nil
}
func brl(c int64) string { return fmt.Sprintf("R$ %d,%02d", c/100, c%100) }
func fakePrompt(o store.Order) string {
	return fmt.Sprintf("Simulação de %d créditos por %s. Nenhuma cobrança. Para simular a confirmação, envie:\ncomprar confirmar %s", o.Credits, brl(o.PriceCents), o.ID)
}

func (c *commerce) apply(ctx context.Context, p payment.Payment) error {
	switch p.Status {
	case payment.StatusApproved, payment.StatusRefunded, payment.StatusChargedBack:
	default:
		return nil
	}
	o, err := c.db.GetOrder(ctx, p.ExternalReference)
	if err != nil {
		return err
	}
	if (isMercadoPago(c.provider) && (c.collector == "" || p.CollectorID != c.collector)) || p.ID == "" || o.Provider != c.provider || p.AmountCents != o.PriceCents || p.Currency != o.Currency {
		return store.ErrPaymentMismatch
	}
	change := store.Payment{OrderID: o.ID, Provider: o.Provider, ProviderRef: p.ID, Currency: p.Currency, AmountCents: p.AmountCents}
	switch p.Status {
	case payment.StatusApproved:
		if p.RefundedCents != 0 {
			return store.ErrPaymentMismatch
		}
		return c.db.ApplyVerified(ctx, change, false)
	case payment.StatusRefunded, payment.StatusChargedBack:
		return c.db.ApplyVerified(ctx, change, true)
	}
	return nil
}
func reconcilePayment(ctx context.Context, state, id string) error {
	if id == "" {
		return errors.New("informe -payment-id do provedor")
	}
	cfg, err := config(state, os.Getenv)
	if err != nil {
		return err
	}
	if !isMercadoPago(cfg.provider) {
		return errors.New("reconciliação requer configuração do Mercado Pago")
	}
	unlock, err := lockState(state)
	if err != nil {
		return err
	}
	defer unlock()
	db, err := store.Open(ctx, filepath.Join(state, databaseName(cfg.provider)))
	if err != nil {
		return errors.New("não foi possível abrir banco da aplicação")
	}
	defer db.Close()
	c, err := newCommerce(cfg, db)
	if err != nil {
		return err
	}
	p, err := c.gateway.FetchPayment(ctx, id)
	if err != nil {
		return errors.New("não foi possível consultar o pagamento no provedor")
	}
	if err := c.apply(ctx, p); err != nil {
		return errors.New("pagamento não conciliado; verifique pedido e transação no provedor")
	}
	fmt.Println("Consulta registrada; créditos só são concedidos quando o pagamento é aprovado.")
	return nil
}

func (c *commerce) webhook(w http.ResponseWriter, r *http.Request) {
	// Report stages only; never log provider payloads, IDs or signatures.
	testLog := func(stage string) {
		if c.provider == payment.ProviderMercadoPagoTest {
			fmt.Println("webhook Mercado Pago teste:", stage)
		}
	}
	id, err := c.gateway.NotificationID(r)
	if errors.Is(err, payment.ErrUnsupportedTopic) {
		w.WriteHeader(http.StatusOK)
		return
	}
	if err != nil {
		http.Error(w, "notificação inválida", http.StatusUnauthorized)
		return
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	default:
		http.Error(w, "tente mais tarde", http.StatusServiceUnavailable)
		return
	}
	p, err := c.gateway.FetchPayment(r.Context(), id)
	if err != nil {
		testLog("notificação assinada, mas a consulta não confirmou um pagamento de teste")
		http.Error(w, "tente mais tarde", http.StatusServiceUnavailable)
		return
	}
	if p.Status == payment.StatusPending {
		testLog("pagamento pendente; nenhum crédito concedido")
	}
	if err := c.apply(r.Context(), p); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			w.WriteHeader(http.StatusOK)
			return
		}
		if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrPaymentMismatch) {
			report(errors.New("pagamento divergente; revisão manual necessária"))
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "tente mais tarde", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}
