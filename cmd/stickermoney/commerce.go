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
	db              *store.Store
	provider        string
	collector       string
	gateway         payment.Gateway
	legacy          payment.Gateway // Reconciles existing Preferences links only when Orders is active.
	slots           chan struct{}
	confirmPurchase func(context.Context, store.Order) error
	menusMu         sync.Mutex
	menus           map[packageChat]packageMenu
	adPromo         adPromotion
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
	c := &commerce{db: db, provider: cfg.provider, collector: cfg.mpCollector, slots: make(chan struct{}, 4),
		adPromo: parseAdPromotion(os.Getenv("STICKER_AD_PROMO_UNTIL"), os.Getenv("STICKER_AD_PROMO_PRICES"))}
	if isMercadoPago(cfg.provider) {
		mp := payment.MercadoPagoConfig{AccessToken: cfg.mpToken, WebhookSecret: cfg.mpSecret, NotificationURL: cfg.mpURL, Sandbox: cfg.provider == payment.ProviderMercadoPagoTest}
		gw, err := payment.NewMercadoPago(mp)
		if err != nil {
			return nil, err
		}
		c.gateway = gw
		if cfg.mpOrders {
			mp.NotificationURL = "" // Orders uses the application's webhook dashboard.
			orders, err := payment.NewMercadoPagoOrders(mp, cfg.mpCollector)
			if err != nil {
				return nil, err
			}
			c.gateway, c.legacy = orders, gw
		}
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

// HasPackageMenu includes stale snapshots so a stale numeric reply is never
// reinterpreted as a different action.
func (c *commerce) HasPackageMenu(k bot.Key) bool {
	c.menusMu.Lock()
	defer c.menusMu.Unlock()
	_, ok := c.menus[packageChat{k.AccountID, k.ChatID}]
	return ok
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

func (c *commerce) BuyPackage(ctx context.Context, k bot.Key, request bot.PackageRequest) (string, error) {
	if c.provider == "off" {
		return c.Buy(ctx, k, "")
	}
	paused, err := c.db.SalesPaused(ctx)
	if err != nil {
		return "", err
	}
	if paused {
		return salesPausedText, nil
	}
	if request.Credits < 0 || request.PriceCents < 0 || (request.Credits == 0 && request.PriceCents == 0) {
		return "Não reconheci o pacote. Digite *pacotes* para ver as opções.", nil
	}
	offers, err := c.db.ListOffers(ctx, true)
	if err != nil {
		return "", err
	}
	var match store.Offer
	for _, offer := range offers {
		if (request.Credits != 0 && offer.Credits != request.Credits) || (request.PriceCents != 0 && offer.PriceCents != request.PriceCents) {
			continue
		}
		if match.ID != "" {
			return "Encontrei mais de um pacote que combina com seu pedido. Digite *pacotes* e escolha pelo número da lista.", nil
		}
		match = offer
	}
	if match.ID == "" {
		return "Não encontrei um pacote ativo com esse valor ou quantidade. Digite *pacotes* para ver as opções e os preços de agora.", nil
	}
	return c.Buy(ctx, k, fmt.Sprintf("%s:%d", match.ID, match.Version))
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
		instructions := "Abra com uma conta de comprador de teste e escolha um dos meios disponíveis. Para simular aprovação com cartão, use um cartão de teste com titular *APRO*. Não use dinheiro real."
		if c.legacy != nil {
			instructions = "Abra numa janela anônima, sem entrar no Mercado Pago. Para simular aprovação, use um cartão de teste com titular *APRO*. Não use dinheiro real."
		}
		return fmt.Sprintf("*Mercado Pago • modo teste*\n%d créditos de teste — %s\n\n%s\n%s\n\n%s", order.Credits, brl(order.PriceCents), instructions, checkout.URL, pending), nil
	}
	return fmt.Sprintf("*Pagamento pelo Mercado Pago*\n%d créditos — %s\n\nAbra o link oficial e escolha como pagar.\n%s\n\n%s", order.Credits, brl(order.PriceCents), checkout.URL, pending), nil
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
	lines = append(lines, "", "Para receber o link, mande o número da opção, o preço do pacote ou escreva quantos créditos quer. Digite *menu* para sair da loja.")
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
	_, err := c.applyPayment(ctx, p)
	return err
}

// applyPayment returns the original order only on the first committed credit grant.
func (c *commerce) applyPayment(ctx context.Context, p payment.Payment) (*store.Order, error) {
	switch p.Status {
	case payment.StatusApproved, payment.StatusRefunded, payment.StatusChargedBack:
	default:
		return nil, nil
	}
	o, err := c.db.GetOrder(ctx, p.ExternalReference)
	if err != nil {
		return nil, err
	}
	if (isMercadoPago(c.provider) && (c.collector == "" || p.CollectorID != c.collector)) || p.ID == "" || o.Provider != c.provider || p.AmountCents != o.PriceCents || p.Currency != o.Currency {
		return nil, store.ErrPaymentMismatch
	}
	if p.Status == payment.StatusApproved && p.RefundedCents != 0 {
		return nil, store.ErrPaymentMismatch
	}
	change := store.Payment{OrderID: o.ID, Provider: o.Provider, ProviderRef: p.ID, Currency: p.Currency, AmountCents: p.AmountCents}
	granted, err := c.db.ApplyVerified(ctx, change, p.Status != payment.StatusApproved)
	if err != nil || !granted {
		return nil, err
	}
	return &o, nil
}
func purchaseConfirmation(account string, send func(context.Context, bot.Key, string) error) func(context.Context, store.Order) error {
	return func(ctx context.Context, order store.Order) error {
		if account == "" || order.Bot != account {
			return errors.New("pedido pertence a outra conta do bot")
		}
		unit := "créditos"
		if order.Credits == 1 {
			unit = "crédito"
		}
		return send(ctx, bot.Key{AccountID: account, ChatID: order.Chat}, fmt.Sprintf("✅ Compra de *%d %s* realizada com sucesso!\n\nDigite *2* para conferir seu saldo.", order.Credits, unit))
	}
}

func reconcilePayment(ctx context.Context, state, id string) error {
	if id == "" {
		return errors.New("informe -payment-id com o ID do pagamento ou da order do provedor")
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
	gateway := c.gateway
	if c.legacy != nil && !strings.HasPrefix(id, "ORD") {
		gateway = c.legacy
	}
	p, err := gateway.FetchPayment(ctx, id)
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
	gateway := c.gateway
	// The topic chooses the parser, not whether the notification is trusted.
	// Each adapter still verifies the signature and its own resource ID.
	if c.legacy != nil && r.URL.Query().Get("type") != "order" {
		gateway = c.legacy
	}
	id, err := gateway.NotificationID(r)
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
	p, err := gateway.FetchPayment(r.Context(), id)
	if errors.Is(err, payment.ErrOrdersReversalReview) {
		report(errors.New("reversão em ordem do Mercado Pago; revisão manual necessária"))
		w.WriteHeader(http.StatusOK)
		return
	}
	if err != nil {
		testLog("notificação assinada, mas a consulta não confirmou um pagamento de teste")
		http.Error(w, "tente mais tarde", http.StatusServiceUnavailable)
		return
	}
	if p.Status == payment.StatusPending {
		testLog("pagamento pendente; nenhum crédito concedido")
	}
	order, err := c.applyPayment(r.Context(), p)
	if err != nil {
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
	if order != nil {
		testLog("pagamento aprovado conciliado")
		if c.confirmPurchase != nil {
			// After the commit, an HTTP disconnect must not cancel the send.
			// Do not retry an uncertain WhatsApp send on payment replay.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			err := c.confirmPurchase(ctx, *order)
			cancel()
			if err != nil {
				report(errors.New("créditos concedidos; não foi possível confirmar o envio da mensagem de compra"))
			}
		}
	}
	w.WriteHeader(http.StatusOK)
}
