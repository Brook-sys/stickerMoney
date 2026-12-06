package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	interactiveTTL   = 10 * time.Minute
	interactiveLimit = 256
	SupportTextLimit = 2000 // UTF-8 bytes
)

type interactiveKey struct{ account, chat string }
type interactiveMode uint8

const (
	awaitSupport interactiveMode = iota + 1
	awaitVideo
	awaitFraming
)

type interactiveSession struct {
	mode     interactiveMode
	expires  time.Time
	video    Video
	videoKey Key
}

// interactiveEvent intercepts only an active conversation or an explicit request.
// An editor choice carries the ORIGINAL video message ID into durable admission.
func (e *Engine) interactiveEvent(ctx context.Context, event Event) (bool, error) {
	if e.cfg.SaveSupport == nil && !e.cfg.Advanced {
		return false, nil
	}
	if (event.Video != nil || event.Attachment != NoAttachment) && !e.hasInteractive(event.Key) {
		return false, nil
	}
	unlock, err := e.lockChat(ctx, event.Key)
	if err != nil {
		return true, err
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	key := interactiveKey{event.AccountID, event.ChatID}
	now := time.Now()
	e.interactiveMu.Lock()
	state := e.interactive[key]
	if state.mode != 0 && !now.Before(state.expires) {
		delete(e.interactive, key)
		state = interactiveSession{}
	}
	e.interactiveMu.Unlock()
	set := func(s interactiveSession) bool {
		e.interactiveMu.Lock()
		defer e.interactiveMu.Unlock()
		if s.mode == 0 {
			delete(e.interactive, key)
			return true
		}
		if e.interactive == nil {
			e.interactive = make(map[interactiveKey]interactiveSession)
		}
		if len(e.interactive) >= interactiveLimit {
			for k, v := range e.interactive {
				if !now.Before(v.expires) {
					delete(e.interactive, k)
				}
			}
			if _, exists := e.interactive[key]; !exists && len(e.interactive) >= interactiveLimit {
				return false
			}
		}
		e.interactive[key] = s
		return true
	}
	reply := func(text string) (bool, error) { return true, e.text(ctx, event.Key, text) }
	raw := strings.TrimSpace(event.Text)
	hasMedia := event.Video != nil || event.Attachment != NoAttachment
	if state.mode == 0 {
		if hasMedia || event.TextTooLong {
			return false, nil
		}
		intent, _ := chatIntent(raw)
		if e.cfg.SaveSupport != nil && intent == supportIntent && raw != "5" {
			state.mode = awaitSupport
		} else if e.cfg.SaveSupport != nil && raw == "5" {
			// Numeric options in an open shop belong to the shop, not the main menu.
			if shop, ok := e.shop.(interface{ HasPackageMenu(Key) bool }); ok && shop.HasPackageMenu(event.Key) {
				return false, nil
			}
			state.mode = awaitSupport
		} else if e.cfg.Advanced && (strings.EqualFold(raw, "editar") || raw == "6") {
			if shop, ok := e.shop.(interface{ HasPackageMenu(Key) bool }); ok && raw == "6" && shop.HasPackageMenu(event.Key) {
				return false, nil
			}
			state.mode = awaitVideo
		} else {
			return false, nil
		}
		if shop, ok := e.shop.(NumberedShop); ok {
			shop.ClosePackageMenu(event.Key)
		}
		state.expires = now.Add(interactiveTTL)
		if !set(state) {
			return reply("Há muitas sessões abertas. Tente novamente daqui a pouco.")
		}
		msg := "🎬 *Criação avançada*\nMande um vídeo com som para escolher o enquadramento. Digite *0* para cancelar."
		if state.mode == awaitSupport {
			msg = "💬 *Fale com o suporte*\nSua próxima mensagem de texto será lida pela equipe de suporte do StickerMoney. Conte o que aconteceu e o que você esperava.\n\nNão envie senhas, CPF ou dados de cartão. Digite *0* para cancelar."
		}
		_, err := reply(msg + " Esta sessão expira em 10 minutos.")
		if err != nil {
			set(interactiveSession{})
		}
		return true, err
	}
	if !hasMedia && raw == "0" {
		set(interactiveSession{})
		return reply("Cancelei. Digite *menu* para ver as opções ou mande um vídeo direto.")
	}
	switch state.mode {
	case awaitSupport:
		if event.TextTooLong || len(raw) > SupportTextLimit {
			return reply("Seu relato é longo demais. Envie um resumo em texto ou digite *0* para cancelar.")
		}
		if hasMedia || raw == "" {
			return reply("O suporte recebe apenas texto. Descreva o problema ou digite *0* para cancelar. Não baixei nem converti a mídia.")
		}
		call, cancel := context.WithTimeout(ctx, e.cfg.CallTimeout)
		protocol, err := e.cfg.SaveSupport(call, event.Key, raw)
		cancel()
		if err != nil {
			return true, errors.Join(err, e.text(ctx, event.Key, "Não consegui registrar seu relato agora. Tente enviar o texto novamente ou digite *0* para cancelar."))
		}
		if _, replyErr := reply(fmt.Sprintf("✅ Recebemos seu relato! Protocolo: *#%d*.", protocol)); replyErr != nil {
			// Keep the session open only after a confirmed save. A WhatsApp send
			// failure must not invite the user to resend the same stanza just to
			// get a protocol; the report is already durable in the inbox.
			return true, replyErr
		}
		set(interactiveSession{})
		return true, nil
	case awaitVideo:
		if event.Video == nil || !e.valid(*event.Video) {
			return reply(invalidTip + " Digite *0* para cancelar.")
		}
		state.mode, state.video, state.videoKey = awaitFraming, *event.Video, event.Key
		set(state)
		return reply(framingPrompt)
	case awaitFraming:
		if hasMedia || (raw != "1" && raw != "2") {
			return reply(framingPrompt)
		}
		set(interactiveSession{})
		state.video.FillSquare = raw == "1"
		unlock()
		unlock = nil
		return true, e.videos(ctx, []Event{{Key: state.videoKey, Private: true, Video: &state.video}})
	}
	return false, nil
}

const framingPrompt = "Como você quer sua figurinha?\n*1* — Preencher o quadrado (recorte central)\n*2* — Manter o vídeo inteiro (sem corte)\n*0* — Cancelar"

func (e *Engine) hasInteractive(key Key) bool {
	e.interactiveMu.Lock()
	defer e.interactiveMu.Unlock()
	return time.Now().Before(e.interactive[interactiveKey{key.AccountID, key.ChatID}].expires)
}
