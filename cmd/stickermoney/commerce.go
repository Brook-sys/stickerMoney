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
	"sync"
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
	menusMu   sync.Mutex
	menus     map[packageChat]packageMenu
}

type packageChat struct{ account, chat string }

type packageChoice struct {
	id      string
	version int
}

type packageMenu struct {
	choices []packageChoice
	expires time.Time
}

const (
	packageMenuTTL    = 10 * time.Minute
	maxPackageMenus   = 256
	maxPackageChoices = 20
)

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

const salesPausedText = "As compras estão pausadas por enquanto. Digite *2* para ver os créditos que você ainda pode usar."

func (c *commerce) openPackageMenu(k bot.Key, offers []store.Offer) {
	choices := make([]packageChoice, len(offers))
	for i, o := range offers {
		choices[i] = packageChoice{o.ID, o.Version}
	}
	now := time.Now()
	c.menusMu.Lock()
	defer c.menusMu.Unlock()
	if c.menus == nil {
		c.menus = make(map[packageChat]packageMenu)
	}
	var oldest packageChat
	var oldestExpiry time.Time
	for key, menu := range c.menus {
		if oldestExpiry.IsZero() || menu.expires.Before(oldestExpiry) {
			oldest, oldestExpiry = key, menu.expires
		}
	}
	key := packageChat{k.AccountID, k.ChatID}
	if _, exists := c.menus[key]; !exists && len(c.menus) >= maxPackageMenus {
		delete(c.menus, oldest)
	}
	c.menus[key] = packageMenu{choices: choices, expires: now.Add(packageMenuTTL)}
}

func (c *commerce) ClosePackageMenu(k bot.Key) {
	c.menusMu.Lock()
	defer c.menusMu.Unlock()
	delete(c.menus, packageChat{k.AccountID, k.ChatID})
}

func (c *commerce) PickPackage(ctx context.Context, k bot.Key, number int) (string, bool, error) {
	key := packageChat{k.AccountID, k.ChatID}
	c.menusMu.Lock()
	menu, ok := c.menus[key]
	if !ok {
		c.menusMu.Unlock()
		return "", false, nil
	}
	if !time.Now().Before(menu.expires) {
		delete(c.menus, key)
		c.menusMu.Unlock()
		return "Essa lista expirou. Digite *3* para ver os pacotes de novo.", true, nil
	}
	if number < 1 || number > len(menu.choices) {
		c.menusMu.Unlock()
		return fmt.Sprintf("Escolha um número de 1 a %d ou digite *menu* para sair da loja.", len(menu.choices)), true, nil
	}
	choice := menu.choices[number-1]
	delete(c.menus, key)
	c.menusMu.Unlock()
	msg, err := c.Buy(ctx, k, fmt.Sprintf("%s:%d", choice.id, choice.version))
	return msg, true, err
}

func (c *commerce) Buy(ctx context.Context, k bot.Key, selection string) (string, error) {
	if c.provider == "off" {
		return "Compras indisponíveis por enquanto. Digite *2* para ver seus créditos.", nil
	}
	fields := strings.Fields(selection)
	if len(fields) == 2 && strings.EqualFold(fields[0], "confirmar") && c.provider == payment.ProviderFake {
		o, err := c.db.GetOrder(ctx, fields[1])
		if errors.Is(err, store.ErrNotFound) || (err == nil && (o.Bot != k.AccountID || o.Chat != k.ChatID || o.Provider != c.provider)) {
			return "Não encontrei essa simulação neste chat. Digite *3* para ver os pacotes.", nil
		}
		if err != nil {
			return "", err
		}
		if err := c.apply(ctx, payment.Payment{ID: "fake" + o.ID, ExternalReference: o.ID, Status: payment.StatusApproved, AmountCents: o.PriceCents, Currency: o.Currency, UpdatedAt: time.Now()}); err != nil {
			return "", err
		}
		return "*Simulação confirmada!* Não houve cobrança. Digite *2* para ver seus créditos.", nil
	}
	paused, err := c.db.SalesPaused(ctx)
	if err != nil {
		return "", err
	}
	if paused {
		return salesPausedText, nil
	}
	if len(fields) == 0 {
		offers, err := c.db.ListOffers(ctx, true)
		if err != nil {
			return "", err
		}
		if len(offers) == 0 {
			c.ClosePackageMenu(k)
			return "Não temos pacotes disponíveis agora. Digite *2* para ver seus créditos.", nil
		}
		offers = offers[:min(len(offers), maxPackageChoices)]
		c.openPackageMenu(k, offers)
		return c.offerMenu(offers), nil
	}
	c.ClosePackageMenu(k)
	const invalidSelection = "Não reconheci esse pacote. Digite *3* e responda com o número da opção que você quer."
	if len(fields) != 1 {
		return invalidSelection, nil
	}
	id, ver, ok := strings.Cut(fields[0], ":")
	version, err := strconv.Atoi(ver)
	if !ok || id == "" || err != nil || version < 1 {
		return invalidSelection, nil
	}
	sum := sha256.Sum256([]byte(k.AccountID + "\x00" + k.ChatID + "\x00" + k.MessageID))
	orderID := fmt.Sprintf("%x", sum[:16])
	if previous, err := c.db.GetOrder(ctx, orderID); err == nil {
		if previous.Provider == payment.ProviderFake {
			return fakePrompt(previous), nil
		}
		return "Esse pedido já foi registrado. Se você já pagou, aguarde a confirmação e confira com *2*. Não pague de novo. Se não recebeu o link, digite *5* para falar com o suporte.", nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	order, err := c.db.CreateOrder(ctx, store.NewOrder{ID: orderID, Bot: k.AccountID, Chat: k.ChatID, OfferID: id, OfferVersion: version, Provider: c.provider})
	if errors.Is(err, store.ErrStaleOffer) {
		return "Esse código não está mais disponível. Digite *3* para ver os pacotes e preços atuais.", nil
	}
	if errors.Is(err, store.ErrSalesPaused) {
		return salesPausedText, nil
	}
	if err != nil {
		return "", err
	}
	if c.provider == payment.ProviderFake {
		return fakePrompt(order), nil
	}
	checkout, err := c.gateway.CreateCheckout(ctx, payment.CheckoutRequest{ExternalReference: order.ID, Title: order.OfferName, AmountCents: order.PriceCents, Currency: order.Currency})
	if err != nil {
		return "Não consegui enviar o link deste pedido. Se você já pagou, não pague de novo: aguarde a confirmação e confira com *2*. Se precisar de ajuda, digite *5*.", nil
	}
	const pending = "Enquanto o pagamento estiver pendente, os créditos não entram. Depois da confirmação, digite *2* para conferir."
	if c.provider == payment.ProviderMercadoPagoTest {
		return fmt.Sprintf("*Mercado Pago • modo teste*\n%d créditos de teste — %s\n\nAbra com uma conta de comprador de teste. Escolha *cartão de crédito* e use um cartão de teste com titular *APRO*. Não use saldo da carteira nem dinheiro real.\n%s\n\n%s", order.Credits, brl(order.PriceCents), checkout.URL, pending), nil
	}
	return fmt.Sprintf("*Pagamento pelo Mercado Pago*\n%d créditos — %s\n\nAbra o link oficial para pagar. Escolha Pix se estiver disponível.\n%s\n\n%s", order.Credits, brl(order.PriceCents), checkout.URL, pending), nil
}

func (c *commerce) offerMenu(offers []store.Offer) string {
	mode := "Pagamento pelo Mercado Pago."
	switch c.provider {
	case payment.ProviderFake:
		mode = "Modo simulação • sem cobrança."
	case payment.ProviderMercadoPagoTest:
		mode = "Mercado Pago • modo teste. Use só uma conta de comprador de teste e não use dinheiro real."
	}
	lines := []string{"🛍️ *Pacotes de créditos*", mode, ""}
	for i, o := range offers {
		credits := fmt.Sprintf("%d créditos", o.Credits)
		if o.Credits == 1 {
			credits = "1 crédito"
		}
		if o.Name != credits {
			credits = o.Name + " · " + credits
		}
		lines = append(lines, fmt.Sprintf("*%d* · %s — %s", i+1, credits, brl(o.PriceCents)))
	}
	lines = append(lines, "", "Responda só com o número do pacote para receber o link. Digite *menu* para sair da loja.")
	return strings.Join(lines, "\n")
}

func brl(c int64) string { return fmt.Sprintf("R$ %d,%02d", c/100, c%100) }
func fakePrompt(o store.Order) string {
	if o.State == store.OrderPaid {
		return "Essa simulação já foi confirmada. Digite *2* para ver seus créditos."
	}
	return fmt.Sprintf("*Simulação • sem cobrança*\n%d créditos — %s (valor de teste)\n\nPara confirmar, copie e envie:\ncomprar confirmar %s", o.Credits, brl(o.PriceCents), o.ID)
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
