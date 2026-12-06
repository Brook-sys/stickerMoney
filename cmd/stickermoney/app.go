package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/bot"
	"github.com/Brook-sys/stickerMoney/internal/capacity"
	"github.com/Brook-sys/stickerMoney/internal/media"
	"github.com/Brook-sys/stickerMoney/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func runApp(parent context.Context, state string) error {
	cfg, err := config(state, os.Getenv)
	if err != nil {
		return err
	}
	workers, err := capacity.Workers(cfg.workers)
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
	sessions, err := sqlstore.New(parent, "sqlite3", dsn, nil)
	if err != nil {
		return errors.New("não foi possível abrir sessão do WhatsApp")
	}
	defer sessions.Close()
	device, err := sessions.GetFirstDevice(parent)
	if err != nil || device.ID == nil {
		return errors.New("execute pair com um número dedicado primeiro")
	}
	db, err := store.Open(parent, filepath.Join(state, databaseName(cfg.provider)))
	if err != nil {
		return errors.New("não foi possível abrir banco da aplicação")
	}
	defer db.Close()
	repo := appStore{db: db}
	if err := db.EnsureSupportSchema(parent); err != nil {
		return errors.New("não foi possível preparar caixa de suporte")
	}
	if err := repo.start(parent); err != nil {
		return errors.New("não foi possível preparar banco da aplicação")
	}
	cli := whatsmeow.NewClient(device, nil)
	defer cli.Disconnect()
	cli.SetMediaHTTPClient(&http.Client{Transport: boundedMedia{http.DefaultTransport}, Timeout: 20 * time.Second})
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	connected := make(chan struct{})
	var connection sync.Once
	inbound := make(chan incoming, 128)
	cli.AddEventHandler(func(raw any) {
		if _, ok := raw.(*events.Connected); ok {
			connection.Do(func() { close(connected) })
		}
		if ctx.Err() != nil {
			return
		}
		if msg, ok := incomingMessage(raw, cfg.allowed); ok {
			select {
			case inbound <- msg:
			default:
				report(errors.New("limite da entrada em memória atingido; mensagem não admitida"))
			}
		}
	})
	shop, err := newCommerce(cfg, db)
	if err != nil {
		return err
	}
	engineCfg := bot.DefaultConfig()
	engineCfg.Workers = workers
	engineCfg.JobTimeout = 90 * time.Second
	engineCfg.OnError = report
	engineCfg.Observe = repo.observe
	engineCfg.Support = os.Getenv("STICKER_SUPPORT")
	engineCfg.Advanced = os.Getenv("STICKER_ADVANCED_EDITOR") == "1"
	if cfg.adminAddr != "" && os.Getenv("STICKER_SUPPORT_INBOX") == "1" {
		engineCfg.SaveSupport = func(ctx context.Context, k bot.Key, text string) (int64, error) {
			return db.SaveSupport(ctx, k.AccountID, k.ChatID, k.MessageID, text)
		}
	}
	transport := whatsappTransport{client: cli}
	account := device.ID.ToNonAD().String()
	shop.confirmPurchase = purchaseConfirmation(account, transport.SendText)
	transparent := os.Getenv("STICKER_TRANSPARENT_STICKERS") == "1"
	compatible := os.Getenv("STICKER_MEDIA_COMPATIBILITY") == "1"
	engineCfg.MediaCompatibility = compatible
	engine, err := bot.New(engineCfg, repo, transport, bot.FramedConvertFunc(func(ctx context.Context, src []byte, fillSquare bool) (bot.Sticker, error) {
		brand, err := db.StickerBranding(ctx)
		if err != nil {
			return bot.Sticker{}, bot.MediaFault{Stage: "setup", Code: "branding_unavailable"}
		}
		framing := media.FramingPreserve
		if fillSquare {
			framing = media.FramingFill
		} else if !transparent {
			framing = media.FramingLegacy
		}
		return convertWithProfile(ctx, src, brand.Branding, framing, compatible)
	}), shop)
	if err != nil {
		return err
	}
	failures := make(chan error, 2)
	if cfg.adminAddr != "" {
		p := panelStore{db: db, state: state, workers: workers, connected: cli.IsLoggedIn, samples: &resourceSamples{}}
		if os.Getenv("STICKER_CATALOG_PHOTOS") == "1" {
			p.photo = catalogPhoto(account, cli)
		}
		panel, err := makePanel(cfg, p)
		if err != nil {
			return err
		}
		stop, err := listener(ctx, cfg.adminAddr, panel, failures)
		if err != nil {
			return err
		}
		defer stop()
	}
	if isMercadoPago(cfg.provider) {
		mux := http.NewServeMux()
		mux.HandleFunc("POST /webhook/pix", shop.webhook)
		stop, err := listener(ctx, cfg.webhookAddr, mux, failures)
		if err != nil {
			return err
		}
		defer stop()
	}
	if err := cli.ConnectContext(ctx); err != nil {
		return errors.New("conexão do WhatsApp falhou")
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-failures:
		return err
	case <-connected:
	case <-time.After(30 * time.Second):
		return errors.New("WhatsApp não confirmou a sessão em 30 segundos")
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = engine.Run(ctx) })
	wg.Go(func() {
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case msg := <-inbound:
				group := []incoming{msg}
				if msg.size != 0 {
					group = collectBurst(ctx, inbound, group)
				}
				batch := make([]bot.Event, 0, len(group))
				for _, m := range group {
					event := bot.Event{Key: bot.Key{AccountID: account, ChatID: m.chat, MessageID: m.id}, Private: true, Text: m.text, TextTooLong: m.textTooLong, Attachment: m.attachment}
					identity := store.InboundObservation{Bot: account, Chat: m.chat, MessageID: m.id, DisplayName: m.name}
					if j, err := privateJID(m.chat); err == nil && j.Server == types.DefaultUserServer {
						identity.Phone = j.User
					}
					fresh, err := db.TrackInbound(ctx, identity)
					if err != nil {
						report(errors.New("registro de entrada falhou"))
						continue
					}
					if m.size != 0 {
						event.Video = &bot.Video{Ref: base64.RawStdEncoding.EncodeToString(m.ref), SizeBytes: m.size, MIME: m.mime}
					}
					if !fresh {
						// A redelivered video with a job can still report the
						// recorded state. Without a job it must not become a new
						// simple conversion after an editor or support session:
						// ask for status instead of silently swallowing it.
						if m.size != 0 {
							_, jobErr := db.JobForMessage(ctx, identity.Bot, identity.Chat, identity.MessageID)
							switch {
							case jobErr == nil:
								batch = append(batch, event)
							case errors.Is(jobErr, store.ErrNotFound):
								event.Text, event.TextTooLong, event.Video, event.Attachment = "4", false, nil, bot.NoAttachment
								batch = append(batch, event)
							default:
								report(errors.New("consulta de mensagem repetida falhou"))
							}
						}
						continue
					}
					batch = append(batch, event)
				}
				if err := engine.HandleBatch(ctx, batch); err != nil && ctx.Err() == nil {
					report(errors.New("processamento da entrada falhou"))
				}
			}
		}
	})
	fmt.Printf("StickerMoney ativo: %d workers; modo de pagamento: %s\n", workers, cfg.provider)
	if cfg.mpOrders {
		fmt.Printf("Checkout Pro: Orders (%s)\n", cfg.provider)
	}
	select {
	case <-ctx.Done():
	case err = <-failures:
	}
	engine.StopAdmissions()
	cancel()
	wg.Wait()
	return err
}

func collectBurst(ctx context.Context, in <-chan incoming, group []incoming) []incoming {
	timer := time.NewTimer(350 * time.Millisecond)
	defer timer.Stop()
	for len(group) < 30 {
		select {
		case <-ctx.Done():
			return group
		case <-timer.C:
			return group
		case m := <-in:
			group = append(group, m)
		}
	}
	return group
}

func convertSticker(ctx context.Context, src []byte) (bot.Sticker, error) {
	return convertStickerWithBrand(ctx, src, media.Branding{})
}

func convertStickerWithBrand(ctx context.Context, src []byte, brand media.Branding) (bot.Sticker, error) {
	return convertStickerFramed(ctx, src, brand, media.FramingPreserve)
}

func convertStickerFramed(ctx context.Context, src []byte, brand media.Branding, framing media.Framing) (bot.Sticker, error) {
	return convertWithProfile(ctx, src, brand, framing, false)
}

func convertWithProfile(ctx context.Context, src []byte, brand media.Branding, framing media.Framing, compatible bool) (bot.Sticker, error) {
	ctx, usage := media.WithUsage(ctx)
	s, err := (media.FFmpeg{Branding: brand, Compatible: compatible}).ConvertFramed(ctx, src, framing)
	if errors.Is(err, media.ErrInput) {
		err = bot.ErrInvalidMedia
	}
	out := bot.Sticker{WebP: s.WebP, Opus: s.Opus, Seconds: s.Seconds, Cut: s.Cut, AudioSeconds: s.AudioSeconds}
	for _, d := range s.Diagnostics {
		detail, _ := json.Marshal(struct {
			media.Metadata
			InputBytes int  `json:"input_bytes,omitempty"`
			ExitCode   *int `json:"exit_code,omitempty"`
		}{s.Metadata, len(src), d.ExitCode})
		out.Diagnostics = append(out.Diagnostics, bot.MediaDiagnostic{Stage: d.Stage, Code: d.Code, Severity: d.Severity, Detail: string(detail)})
	}
	if usage.PeakRSSBytes > 0 {
		out.Stats = &bot.ConversionStats{CPUTime: &usage.CPU, PeakBytes: &usage.PeakRSSBytes}
	}
	return out, err
}

func report(err error) { fmt.Fprintln(os.Stderr, err) }
