package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/media"
	_ "github.com/mattn/go-sqlite3"
	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" {
		fmt.Println("StickerMoney: pair | pair-code -phone NUMBER | panel | serve | serve -allow CHAT (spike) | convert -input VIDEO -output DIR | uncertain | resolve -job ID -result delivered|release | reconcile -payment-id ID")
		return nil
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	stateDir := os.Getenv("STICKER_STATE_DIR")
	if stateDir == "" {
		stateDir = "data"
	}
	state := fs.String("state", stateDir, "private session directory")
	allow := fs.String("allow", "", "exact private test chat JID")
	input := fs.String("input", "", "local MP4 file")
	output := fs.String("output", "", "new output directory")
	job := fs.Int64("job", 0, "uncertain job ID")
	result := fs.String("result", "", "delivered or release")
	paymentID := fs.String("payment-id", "", "provider payment ID")
	if args[0] == "pair-code" {
		phone := fs.String("phone", "", "international phone number (prefer STICKER_PAIR_PHONE in a private console)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if len(fs.Args()) != 0 {
			return errors.New("unexpected pair-code arguments")
		}
		return runPairCode(ctx, *state, *phone, os.Getenv("STICKER_PAIR_PHONE"))
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "convert":
		return convertLocal(ctx, *input, *output)
	case "panel":
		return runPanel(ctx, *state)
	case "reconcile":
		return reconcilePayment(ctx, *state, *paymentID)
	case "uncertain":
		return listUncertain(ctx, *state)
	case "resolve":
		return resolveJob(ctx, *state, *job, *result)
	case "pair", "serve":
	default:
		return errors.New("unknown command; use help")
	}
	var chat types.JID
	if args[0] == "serve" && *allow != "" {
		var err error
		chat, err = types.ParseJID(*allow)
		if err != nil || chat.User == "" || chat.Device != 0 || (chat.Server != types.DefaultUserServer && chat.Server != types.HiddenUserServer) {
			return errors.New("serve requires one exact private test chat via -allow")
		}
	}
	if args[0] == "serve" && *allow == "" {
		if len(fs.Args()) != 0 {
			return errors.New("unexpected serve arguments")
		}
		return runApp(ctx, *state)
	}
	unlock, err := lockState(*state)
	if err != nil {
		return err
	}
	defer unlock()
	path, err := filepath.Abs(filepath.Join(*state, "session.db"))
	if err != nil {
		return err
	}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "_foreign_keys=on&_busy_timeout=5000&_journal_mode=WAL"}).String()
	db, err := sqlstore.New(ctx, "sqlite3", dsn, nil)
	if err != nil {
		return errors.New("could not open private session store")
	}
	defer db.Close()
	device, err := db.GetFirstDevice(ctx)
	if err != nil {
		return errors.New("could not load private session")
	}
	cli := whatsmeow.NewClient(device, nil)
	defer cli.Disconnect()
	if args[0] == "pair" {
		return pair(ctx, cli, *state)
	}
	if cli.Store.ID == nil {
		return errors.New("pair the dedicated test account first")
	}
	cli.SetMediaHTTPClient(&http.Client{Transport: boundedMedia{http.DefaultTransport}, Timeout: 20 * time.Second})
	queue := make(chan *events.Message, 1)
	cli.AddEventHandler(func(raw any) {
		evt, ok := raw.(*events.Message)
		if !ok || evt.Info.Chat != chat || evt.Info.IsFromMe || evt.Info.IsGroup || evt.IsViewOnce || evt.Message.GetVideoMessage() == nil {
			return
		}
		select {
		case queue <- evt:
		default:
		} // Spike only: no durable queue or customer traffic.
	})
	if err := cli.ConnectContext(ctx); err != nil {
		return errors.New("WhatsApp connection failed")
	}
	fmt.Println("Experimental listener running for one private test chat")
	for {
		select {
		case <-ctx.Done():
			return nil
		case evt := <-queue:
			if ctx.Err() != nil {
				return nil
			}
			job, cancel := context.WithTimeout(ctx, 90*time.Second)
			if err := reply(job, cli, evt); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
			cancel()
		}
	}
}

func pair(parent context.Context, cli *whatsmeow.Client, state string) error {
	if cli.Store.ID != nil {
		return errors.New("session already paired")
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	events, err := cli.GetQRChannel(ctx)
	if err != nil {
		return errors.New("cannot start pairing")
	}
	if err := cli.ConnectContext(ctx); err != nil {
		return errors.New("cannot connect for pairing")
	}
	path := filepath.Join(state, "pair.png")
	defer os.Remove(path)
	for evt := range events {
		switch evt.Event {
		case "code":
			png, err := qrcode.Encode(evt.Code, qrcode.Medium, 360)
			if err != nil {
				return errors.New("cannot render QR")
			}
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
			if err != nil {
				return err
			}
			_, err = f.Write(png)
			closeErr := f.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			fmt.Println("Abra pair.png no diretório privado da sessão e escaneie em Aparelhos conectados.")
		case "success":
			return nil
		default:
			return errors.New("pairing not completed")
		}
	}
	return errors.New("pairing expired or interrupted")
}

func convertLocal(ctx context.Context, input, output string) error {
	if input == "" || output == "" {
		return errors.New("convert requires -input and -output")
	}
	info, err := os.Stat(input)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > media.MaxInput {
		return media.ErrInput
	}
	f, err := os.Open(input)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, media.MaxInput+1))
	if err != nil {
		return err
	}
	s, err := media.ConvertMP4(ctx, data)
	if err != nil {
		return err
	}
	if err := os.Mkdir(output, 0700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(output, "sticker.webp"), s.WebP, 0600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(output, "audio.ogg"), s.Opus, 0600)
}

func reply(ctx context.Context, cli *whatsmeow.Client, evt *events.Message) error {
	video := evt.Message.GetVideoMessage()
	if video.GetFileLength() == 0 || video.GetFileLength() > media.MaxInput {
		return media.ErrInput
	}
	data, err := cli.Download(ctx, video)
	if err != nil {
		return errors.New("video download failed")
	}
	s, err := media.ConvertMP4(ctx, data)
	if err != nil {
		return err
	}
	image, err := cli.Upload(ctx, s.WebP, whatsmeow.MediaImage)
	if err != nil {
		return errors.New("sticker upload failed")
	}
	audio, err := cli.Upload(ctx, s.Opus, whatsmeow.MediaAudio)
	if err != nil {
		return errors.New("audio upload failed")
	}
	if s.Cut {
		text := fmt.Sprintf("Vídeo longo: vou usar apenas os primeiros %d segundos.", media.MaxSeconds)
		if _, err := cli.SendMessage(ctx, evt.Info.Chat, &waE2E.Message{Conversation: &text}); err != nil {
			return errors.New("cut notice send failed")
		}
	}
	_, err = cli.SendMessage(ctx, evt.Info.Chat, soundMessage(image, audio, s.Seconds))
	if err != nil {
		return errors.New("sticker send failed or uncertain; not retried")
	}
	fmt.Println("Experimental sticker sent; playback must be checked on the receiving device")
	return nil
}

func soundMessage(image, audio whatsmeow.UploadResponse, seconds float64) *waE2E.Message {
	return soundMessageAt(image, audio, seconds, time.Time{})
}

func soundMessageAt(image, audio whatsmeow.UploadResponse, seconds float64, now time.Time) *waE2E.Message {
	// UploadResponse has no per-key timestamp, so use payload construction time
	// for both keys. Match Baileys: key timestamps in seconds, sent TS in ms.
	sticker := &waE2E.StickerMessage{
		URL:           &image.URL,
		DirectPath:    &image.DirectPath,
		MediaKey:      image.MediaKey,
		FileSHA256:    image.FileSHA256,
		FileEncSHA256: image.FileEncSHA256,
		FileLength:    &image.FileLength,
		Mimetype:      proto.String("image/webp"),
		IsAnimated:    proto.Bool(true),
		Width:         proto.Uint32(512),
		Height:        proto.Uint32(512),
		Audio: &waE2E.StickerMessage_AudioMessage{AudioMessage: &waE2E.AudioMessage{
			URL:           &audio.URL,
			DirectPath:    &audio.DirectPath,
			MediaKey:      audio.MediaKey,
			FileSHA256:    audio.FileSHA256,
			FileEncSHA256: audio.FileEncSHA256,
			FileLength:    &audio.FileLength,
			Mimetype:      proto.String("audio/ogg; codecs=opus"),
			Seconds:       proto.Uint32(uint32(math.Ceil(seconds))),
		}},
	}
	if !now.IsZero() {
		sticker.MediaKeyTimestamp = proto.Int64(now.Unix())
		sticker.StickerSentTS = proto.Int64(now.UnixMilli())
		sticker.GetAudioMessage().MediaKeyTimestamp = proto.Int64(now.Unix())
	}
	return &waE2E.Message{AudioStickerMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{StickerMessage: sticker}}}
}

type boundedMedia struct{ next http.RoundTripper }

func (b boundedMedia) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return nil, errors.New("media transport requires HTTPS")
	}
	r, err := b.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if req.Method == http.MethodGet {
		r.Body = &boundedBody{ReadCloser: r.Body, remaining: media.MaxInput + 1024}
	}
	return r, nil
}

type boundedBody struct {
	io.ReadCloser
	remaining int64
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining == 0 {
		return 0, errors.New("media response exceeds byte limit")
	}
	p = p[:min(int64(len(p)), b.remaining)]
	n, err := b.ReadCloser.Read(p)
	b.remaining -= int64(n)
	return n, err
}
