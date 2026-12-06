package main

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/bot"
	"github.com/Brook-sys/stickerMoney/internal/media"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// whatsappTransport is replaceable without changing credits, the queue or payments.
type whatsappTransport struct{ client *whatsmeow.Client }

func privateJID(s string) (types.JID, error) {
	j, err := types.ParseJID(s)
	if err != nil || j.User == "" || j.Device != 0 || (j.Server != types.DefaultUserServer && j.Server != types.HiddenUserServer) {
		return types.JID{}, errors.New("invalid private WhatsApp chat")
	}
	return j, nil
}

type incoming struct {
	chat, id, text string
	ref            []byte
	size           int64
	mime           string
	attachment     bot.Attachment
	name           string
	textTooLong    bool
}

func incomingMessage(raw any, allowed map[types.JID]bool) (incoming, bool) {
	evt, ok := raw.(*events.Message)
	if !ok || evt.Info.IsFromMe || evt.Info.IsGroup || evt.IsViewOnce || evt.Info.ID == "" {
		return incoming{}, false
	}
	j := evt.Info.Chat.ToNonAD()
	if _, err := privateJID(j.String()); err != nil || (len(allowed) > 0 && !allowed[j]) {
		return incoming{}, false
	}
	if len(evt.Info.ID) > 128 {
		return incoming{}, false
	}
	msg := incoming{chat: j.String(), id: evt.Info.ID, name: evt.Info.PushName, text: strings.TrimSpace(evt.Message.GetConversation())}
	if msg.text == "" {
		msg.text = strings.TrimSpace(evt.Message.GetExtendedTextMessage().GetText())
	}
	if v := evt.Message.GetVideoMessage(); v != nil {
		msg.mime = v.GetMimetype()
		if v.GetFileLength() > media.MaxInput || v.GetFileLength() == 0 {
			msg.size = -1
			return msg, true
		}
		msg.size = int64(v.GetFileLength())
		// Only persist fields needed to retrieve the already-encrypted media.
		ref := &waE2E.VideoMessage{DirectPath: v.DirectPath, MediaKey: v.MediaKey, FileEncSHA256: v.FileEncSHA256, FileSHA256: v.FileSHA256, FileLength: v.FileLength}
		var err error
		msg.ref, err = proto.Marshal(ref)
		if err != nil || len(msg.ref) > 4096 {
			msg.ref = nil
			msg.size = -1
		}
	} else {
		switch {
		case evt.Message.GetImageMessage() != nil:
			msg.attachment = bot.Photo
		case evt.Message.GetAudioMessage() != nil:
			msg.attachment = bot.Audio
		case evt.Message.GetStickerMessage() != nil:
			msg.attachment = bot.StickerAttachment
		case evt.Message.GetDocumentMessage() != nil:
			msg.attachment = bot.File
		}
	}
	if len(msg.text) > bot.SupportTextLimit {
		msg.text, msg.textTooLong = "", true
	}
	return msg, msg.size != 0 || msg.text != "" || msg.textTooLong || msg.attachment != bot.NoAttachment
}

func (w whatsappTransport) Download(ctx context.Context, _ bot.Key, video bot.Video, limit int64) ([]byte, error) {
	if video.SizeBytes > limit {
		return nil, bot.ErrInvalidMedia
	}
	ref, err := base64.RawStdEncoding.DecodeString(video.Ref)
	if err != nil {
		return nil, bot.ErrInvalidMedia
	}
	data, err := w.download(ctx, ref)
	if errors.Is(err, media.ErrInput) {
		return nil, bot.ErrInvalidMedia
	}
	return data, err
}

func (w whatsappTransport) SendText(ctx context.Context, key bot.Key, text string) error {
	if key.MessageID == "" {
		return w.text(ctx, key.ChatID, text)
	}
	j, err := privateJID(key.ChatID)
	if err != nil {
		return err
	}
	p := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &text, ContextInfo: &waE2E.ContextInfo{StanzaID: &key.MessageID, Participant: proto.String(j.String())}}}
	if _, err := w.client.SendMessage(ctx, j, p); err != nil {
		return errors.New("envio de texto falhou")
	}
	return nil
}

func (w whatsappTransport) SendSticker(ctx context.Context, key bot.Key, s bot.Sticker) (bot.SendResult, error) {
	send, err := w.prepare(ctx, key.ChatID, media.Sticker{WebP: s.WebP, Opus: s.Opus, Seconds: s.Seconds, AudioSeconds: s.AudioSeconds, Cut: s.Cut})
	if err != nil {
		return bot.SendResult{Delivery: bot.NotSent}, err
	}
	if err := ctx.Err(); err != nil {
		return bot.SendResult{Delivery: bot.NotSent}, err
	}
	if err := send(ctx); err != nil {
		return bot.SendResult{Delivery: bot.Unknown}, err
	}
	return bot.SendResult{Delivery: bot.Sent}, nil
}

func (w whatsappTransport) download(ctx context.Context, ref []byte) ([]byte, error) {
	var v waE2E.VideoMessage
	if len(ref) > 4096 || proto.Unmarshal(ref, &v) != nil || v.GetFileLength() == 0 || v.GetFileLength() > media.MaxInput {
		return nil, media.ErrInput
	}
	data, err := w.client.Download(ctx, &v)
	if err != nil {
		return nil, bot.MediaFault{Stage: "download", Code: "video_download_failed"}
	}
	if len(data) == 0 || len(data) > media.MaxInput {
		return nil, media.ErrInput
	}
	return data, nil
}

func (w whatsappTransport) text(ctx context.Context, chat, msg string) error {
	j, err := privateJID(chat)
	if err != nil {
		return err
	}
	if _, err = w.client.SendMessage(ctx, j, &waE2E.Message{Conversation: &msg}); err != nil {
		return errors.New("envio de texto falhou")
	}
	return nil
}

// prepare uploads, but leaves the potentially ambiguous message send to the caller.
func (w whatsappTransport) prepare(ctx context.Context, chat string, s media.Sticker) (func(context.Context) error, error) {
	j, err := privateJID(chat)
	if err != nil {
		return nil, err
	}
	image, err := w.client.Upload(ctx, s.WebP, whatsmeow.MediaImage)
	if err != nil {
		return nil, bot.MediaFault{Stage: "upload", Code: "webp_upload_failed"}
	}
	audio, err := w.client.Upload(ctx, s.Opus, whatsmeow.MediaAudio)
	if err != nil {
		return nil, bot.MediaFault{Stage: "upload", Code: "opus_upload_failed"}
	}
	payload := soundMessage(image, audio, s.Seconds)
	if s.AudioSeconds > 0 {
		payload = soundMessageAt(image, audio, s.AudioSeconds, time.Now())
	}
	return func(ctx context.Context) error {
		if _, err := w.client.SendMessage(ctx, j, payload); err != nil {
			return bot.MediaFault{Stage: "send", Code: "delivery_unconfirmed"}
		}
		return nil
	}, nil
}
