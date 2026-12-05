package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store/sqlstore"
)

func pairingPhone(arg, env string) (string, error) {
	if arg != "" && env != "" {
		return "", errors.New("informe o telefone por apenas uma origem")
	}
	if arg == "" {
		arg = env
	}
	phone := strings.TrimPrefix(strings.TrimSpace(arg), "+")
	phone = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(phone)
	if len(phone) >= 7 && len(phone) <= 15 && phone[0] != '0' && strings.IndexFunc(phone, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
		return phone, nil
	}
	return "", errors.New("informe um telefone internacional com código do país")
}

func runPairCode(parent context.Context, state, arg, env string) error {
	phone, err := pairingPhone(arg, env)
	if err != nil {
		return err
	}
	unlock, err := lockState(state)
	if err != nil {
		return err
	}
	defer unlock()
	path, err := filepath.Abs(filepath.Join(state, "session.db"))
	if err != nil {
		return err
	}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "_foreign_keys=on&_busy_timeout=5000&_journal_mode=WAL"}).String()
	db, err := sqlstore.New(parent, "sqlite3", dsn, nil)
	if err != nil {
		return errors.New("não foi possível abrir a sessão privada")
	}
	defer db.Close()
	device, err := db.GetFirstDevice(parent)
	if err != nil {
		return errors.New("não foi possível carregar a sessão privada")
	}
	if device.ID != nil {
		return errors.New("já existe uma sessão vinculada; não foi alterada")
	}
	cli := whatsmeow.NewClient(device, nil)
	defer cli.Disconnect()
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	events, err := cli.GetQRChannel(ctx)
	if err != nil {
		return errors.New("não foi possível iniciar o vínculo")
	}
	if err := cli.ConnectContext(ctx); err != nil {
		return errors.New("não foi possível conectar para o vínculo")
	}
	return awaitPairCode(ctx, events, func(ctx context.Context) (string, error) {
		return cli.PairPhone(ctx, phone, false, whatsmeow.PairClientChrome, "Chrome (Linux)")
	}, os.Stdout)
}

// The first QR event is a readiness signal only. Never display or persist it.
func awaitPairCode(ctx context.Context, events <-chan whatsmeow.QRChannelItem, request func(context.Context) (string, error), privateOutput io.Writer) error {
	requested := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-events:
			if !ok {
				return errors.New("conexão encerrada sem confirmar o vínculo")
			}
			switch event.Event {
			case "code":
				if requested {
					continue
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				requested = true
				code, err := request(ctx)
				if err != nil || code == "" {
					return errors.New("o WhatsApp não forneceu um código de vínculo")
				}
				if _, err := fmt.Fprintln(privateOutput, code); err != nil {
					return errors.New("não foi possível mostrar o código na saída privada")
				}
			case "success":
				if !requested {
					return errors.New("vínculo confirmado sem solicitação de código")
				}
				return nil
			default:
				return errors.New("vínculo não confirmado: sessão expirada, encerrada ou recusada")
			}
		}
	}
}
