package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store/sqlstore"
	waevents "go.mau.fi/whatsmeow/types/events"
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
		return fmt.Errorf("não foi possível abrir a sessão privada: %w", err)
	}
	defer db.Close()
	device, err := db.GetFirstDevice(parent)
	if err != nil {
		return fmt.Errorf("não foi possível carregar a sessão privada: %w", err)
	}
	if device.ID != nil {
		return errors.New("já existe uma sessão vinculada; não foi alterada")
	}
	cli := whatsmeow.NewClient(device, nil)
	defer cli.Disconnect()
	ctx, cancel := context.WithTimeout(parent, 4*time.Minute)
	defer cancel()
	authenticated := make(chan struct{}, 1)
	failures := make(chan error, 1)
	diagnostics := log.New(os.Stderr, "pair-code: ", log.LstdFlags|log.LUTC)
	cli.AddEventHandler(func(raw any) {
		switch evt := raw.(type) {
		case *waevents.Connected:
			select {
			case authenticated <- struct{}{}:
			default:
			}
		case *waevents.ConnectFailure:
			recordPairFailure(failures, fmt.Errorf("login recusado pelo WhatsApp: %d", evt.Reason))
		case *waevents.LoggedOut:
			recordPairFailure(failures, fmt.Errorf("sessão removida pelo WhatsApp: %d (durante login: %t)", evt.Reason, evt.OnConnect))
		case *waevents.TemporaryBan:
			recordPairFailure(failures, fmt.Errorf("restrição temporária do WhatsApp: %d, duração %s", evt.Code, evt.Expire))
		case *waevents.StreamError:
			recordPairFailure(failures, fmt.Errorf("erro de stream do WhatsApp: %q", evt.Code))
		case *waevents.ClientOutdated:
			recordPairFailure(failures, errors.New("WhatsApp recusou a versão do cliente"))
		case *waevents.StreamReplaced:
			recordPairFailure(failures, errors.New("conexão substituída por outra sessão"))
		case *waevents.Disconnected:
			diagnostics.Print("socket desconectado")
		}
	})
	qr, err := cli.GetQRChannel(ctx)
	if err != nil {
		return fmt.Errorf("não foi possível iniciar o vínculo: %w", err)
	}
	diagnostics.Print("iniciando conexão para vínculo")
	if err := cli.ConnectContext(ctx); err != nil {
		return fmt.Errorf("não foi possível conectar para o vínculo: %w", err)
	}
	if err := awaitPairCode(ctx, qr, func(ctx context.Context) (string, error) {
		return cli.PairPhone(ctx, phone, false, whatsmeow.PairClientChrome, "Chrome (Linux)")
	}, os.Stdout); err != nil {
		select {
		case failure := <-failures:
			return errors.Join(err, failure)
		default:
			return err
		}
	}
	diagnostics.Print("vínculo gravado localmente; aguardando login do WhatsApp")
	loginCtx, stop := context.WithTimeout(ctx, 45*time.Second)
	defer stop()
	if err := awaitPairLogin(loginCtx, authenticated, failures, func() bool {
		return cli.IsConnected() && cli.IsLoggedIn()
	}); err != nil {
		return err
	}
	diagnostics.Print("conexão autenticada pelo WhatsApp")
	return nil
}

func recordPairFailure(failures chan<- error, err error) {
	select {
	case failures <- err:
	default:
	}
}

func awaitPairLogin(ctx context.Context, authenticated <-chan struct{}, failures <-chan error, loggedIn func() bool) error {
	for {
		select {
		case err := <-failures:
			return err
		default:
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("vínculo gravado localmente, mas login não confirmado: %w", ctx.Err())
		case err := <-failures:
			return err
		case <-authenticated:
			if ctx.Err() == nil && loggedIn() {
				select {
				case err := <-failures:
					return err
				default:
					return nil
				}
			}
		}
	}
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
				if err != nil {
					return fmt.Errorf("o WhatsApp não forneceu um código de vínculo: %w", err)
				}
				if code == "" {
					return errors.New("o WhatsApp devolveu um código vazio")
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
				if event.Error != nil {
					return fmt.Errorf("vínculo não confirmado (%s): %w", event.Event, event.Error)
				}
				return fmt.Errorf("vínculo não confirmado (%s)", event.Event)
			}
		}
	}
}
