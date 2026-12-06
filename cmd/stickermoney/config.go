package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/Brook-sys/stickerMoney/internal/payment"
	"go.mau.fi/whatsmeow/types"
)

type settings struct {
	state                                                        string
	allowed                                                      map[types.JID]bool
	adminAddr, adminPassword, adminOrigin                        string
	webhookAddr, provider, mpToken, mpSecret, mpURL, mpCollector string
	workers                                                      int
	adminPrivate, mpOrders                                       bool
}

func config(state string, getenv func(string) string) (settings, error) {
	c := settings{state: state, allowed: make(map[types.JID]bool), adminAddr: getenv("STICKER_ADMIN_ADDR"), webhookAddr: getenv("STICKER_WEBHOOK_ADDR"), provider: getenv("STICKER_PAYMENT"), mpURL: getenv("STICKER_MP_WEBHOOK_URL")}
	if v := getenv("STICKER_ALLOWED_CHATS"); v != "" {
		for _, s := range strings.Split(v, ",") {
			j, err := privateJID(strings.TrimSpace(s))
			if err != nil {
				return c, errors.New("STICKER_ALLOWED_CHATS contém um chat inválido")
			}
			c.allowed[j] = true
		}
	}
	public := getenv("STICKER_ACCEPT_PUBLIC") == "1"
	if len(c.allowed) == 0 && !public {
		return c, errors.New("configure STICKER_ALLOWED_CHATS ou confirme STICKER_ACCEPT_PUBLIC=1")
	}
	if v := getenv("STICKER_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 8 {
			return c, errors.New("STICKER_WORKERS deve estar entre 0 e 8")
		}
		c.workers = n
	}
	c.adminPrivate = getenv("STICKER_ADMIN_PRIVATE_HTTP") == "1"
	if c.adminPrivate && c.adminAddr == "" {
		c.adminAddr = "0.0.0.0:8081"
	}
	var err error
	if c.adminAddr != "" && !c.adminPrivate {
		c.adminOrigin = getenv("STICKER_ADMIN_ORIGIN")
		if c.adminOrigin == "" {
			return c, errors.New("configure STICKER_ADMIN_ORIGIN com a origem HTTPS do painel")
		}
		if c.adminPassword, err = secret(getenv, "STICKER_ADMIN_PASSWORD"); err != nil {
			return c, err
		}
		if len(c.adminPassword) < 16 {
			return c, errors.New("senha administrativa deve ter ao menos 16 caracteres")
		}
	}
	if c.provider == "" {
		c.provider = "off"
	}
	switch c.provider {
	case "off":
	case "fake":
		if len(c.allowed) == 0 || public {
			return c, errors.New("simulação de créditos exige lista de chats de teste e admissão fechada")
		}
	case payment.ProviderMercadoPago, payment.ProviderMercadoPagoTest:
		if c.provider == payment.ProviderMercadoPago && getenv("STICKER_ENABLE_REAL_PAYMENTS") != "1" {
			return c, errors.New("pagamentos reais exigem confirmação explícita com STICKER_ENABLE_REAL_PAYMENTS=1")
		}
		if c.provider == payment.ProviderMercadoPagoTest && (getenv("STICKER_ENABLE_REAL_PAYMENTS") == "1" || getenv("STICKER_ACCEPT_PUBLIC") == "1") {
			return c, errors.New("Mercado Pago de teste não permite Pix real nem admissão pública")
		}
		if public && (c.provider != payment.ProviderMercadoPago || getenv("STICKER_MP_API") != "orders" || len(c.allowed) != 0) {
			return c, errors.New("admissão pública com pagamento exige Orders de produção e lista de chats vazia")
		}
		if !public && len(c.allowed) == 0 {
			return c, errors.New("Mercado Pago com admissão fechada exige lista de chats autorizados")
		}
		if c.mpToken, err = secret(getenv, "STICKER_MP_TOKEN"); err != nil {
			return c, err
		}
		if c.mpSecret, err = secret(getenv, "STICKER_MP_WEBHOOK_SECRET"); err != nil {
			return c, err
		}
		c.mpCollector = getenv("STICKER_MP_COLLECTOR_ID")
		collector, parseErr := strconv.ParseUint(c.mpCollector, 10, 64)
		if parseErr != nil || collector == 0 || strconv.FormatUint(collector, 10) != c.mpCollector {
			return c, errors.New("informe o ID numérico da conta recebedora em STICKER_MP_COLLECTOR_ID")
		}
		if c.webhookAddr == "" || c.mpURL == "" || c.mpToken == "" || c.mpSecret == "" {
			return c, errors.New("Mercado Pago exige token, segredo, listener e URL do webhook")
		}
	default:
		return c, errors.New("STICKER_PAYMENT deve ser off, fake, mercadopago_test ou mercadopago")
	}
	switch getenv("STICKER_MP_API") {
	case "", "preferences":
	case "orders":
		if c.provider != payment.ProviderMercadoPagoTest && c.provider != payment.ProviderMercadoPago {
			return c, errors.New("STICKER_MP_API=orders exige um modo Mercado Pago")
		}
		c.mpOrders = true
	default:
		return c, errors.New("STICKER_MP_API deve ser preferences ou orders")
	}
	for _, addr := range []string{c.adminAddr, c.webhookAddr} {
		if addr != "" {
			if _, _, err := net.SplitHostPort(addr); err != nil {
				return c, errors.New("listener HTTP inválido")
			}
		}
	}
	if c.adminAddr != "" && c.adminAddr == c.webhookAddr {
		return c, errors.New("listeners administrativo e de webhook devem ser separados")
	}
	return c, nil
}

func secret(getenv func(string) string, key string) (string, error) {
	val, file := getenv(key), getenv(key+"_FILE")
	if file == "" {
		return val, nil
	}
	if val != "" {
		return "", fmt.Errorf("configure somente uma origem para %s", key)
	}
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return "", fmt.Errorf("arquivo de %s inválido", key)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("não foi possível ler %s", key)
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

// lockState prevents multiple listeners or a concurrent pair from reusing the same session/queue.
func lockState(dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("diretório de dados já em uso ou sem suporte a lock")
	}
	return func() { _ = f.Close() }, nil
}
