package bot

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	helpIntro   = "👋 *Oi! Eu sou o StickerMoney.*\nMande um vídeo aqui e eu transformo em uma figurinha com som. Você começa com 2 criações grátis."
	helpOptions = "*O que você quer fazer?*\n1 · Criar figurinha\n2 · Ver meu saldo\n3 · Ver pacotes\n4 · Acompanhar meu vídeo\n5 · Falar com suporte\n\nResponda com o número ou mande seu vídeo direto."
	createText  = "🎬 *Vamos criar uma figurinha!*\nMande um vídeo MP4 ou MOV com som, de até 16 MB. Envie como vídeo, não como documento.\nUso os primeiros 5 segundos e te aviso se precisar cortar. Cada vídeo usa 1 crédito; você começa com 2 grátis.\n\nDigite *menu* para voltar."
	invalidTip  = "Mande um vídeo MP4 ou MOV com som, de até 16 MB."
	noCreditTip = "Digite *3* para ver os pacotes. Depois, reenvie só os vídeos que não entraram."
	pausedText  = "As conversões e compras estão pausadas por enquanto. Você ainda pode consultar seu saldo com *2*."
	queueText   = "✅ Seu vídeo entrou na fila! Não precisa mandar de novo. Digite *4* para acompanhar."
)

func private(event Event) bool {
	return event.Private && !event.FromSelf && event.AccountID != "" && event.ChatID != "" && event.MessageID != ""
}

func (e *Engine) Handle(ctx context.Context, event Event) error {
	return e.HandleBatch(ctx, []Event{event})
}

// HandleBatch accepts an adapter-provided album or short burst in observed
// order. Contiguous videos from the same chat share an acknowledgement, but
// each admission is atomic and may wake a worker immediately. Call in observed
// order for a given chat; concurrent calls are serialized, not resequenced.
func (e *Engine) HandleBatch(ctx context.Context, events []Event) error {
	var firstErr error
	for i := 0; i < len(events); {
		if err := ctx.Err(); err != nil {
			return errors.Join(firstErr, err)
		}
		event := events[i]
		if !private(event) {
			i++
			continue
		}
		handled, interactiveErr := e.interactiveEvent(ctx, event)
		if handled {
			if firstErr == nil {
				firstErr = interactiveErr
			}
			i++
			continue
		}
		var err error
		if event.Video == nil {
			err = e.command(ctx, event)
			i++
		} else {
			end := i + 1
			for end < len(events) {
				v := events[end]
				if !private(v) || v.Video == nil || v.AccountID != event.AccountID || v.ChatID != event.ChatID || e.hasInteractive(v.Key) {
					break
				}
				end++
			}
			err = e.videos(ctx, events[i:end])
			i = end
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (e *Engine) valid(v Video) bool {
	if v.Ref == "" || v.SizeBytes < 0 || v.SizeBytes > e.cfg.MaxInputBytes {
		return false
	}
	mime, _, _ := strings.Cut(strings.ToLower(v.MIME), ";")
	switch strings.TrimSpace(mime) {
	case "video/mp4", "video/quicktime", "application/octet-stream", "":
		return true
	case "video/webm", "video/x-matroska", "video/x-msvideo", "video/avi", "video/mpeg", "video/mp2t", "video/ogg", "video/x-flv", "video/3gpp", "video/3gpp2", "application/ogg":
		return e.cfg.MediaCompatibility
	default:
		return false
	}
}

type outcome uint8

const (
	admitted outcome = iota
	duplicate
	invalid
	noCredit
	full
	paused
	unavailable
	outcomeCount
)

func (e *Engine) videos(ctx context.Context, events []Event) error {
	if shop, ok := e.shop.(NumberedShop); ok {
		shop.ClosePackageMenu(events[0].Key)
	}
	unlock, err := e.lockChat(ctx, events[0].Key)
	if err != nil {
		return err
	}
	defer unlock()
	var ids [outcomeCount][]int
	var dupState State
	var firstErr error
	for i, event := range events {
		if err := ctx.Err(); err != nil {
			return errors.Join(firstErr, err)
		}
		result := paused
		if !e.valid(*event.Video) {
			result = invalid
		} else if e.cfg.Workers > 0 && !e.stopping.Load() {
			admitCtx, cancel := context.WithTimeout(ctx, e.cfg.CallTimeout)
			a, err := e.store.Admit(admitCtx, event.Key, *event.Video)
			cancel()
			result = unavailable
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
			} else {
				switch a.Decision {
				case Accepted:
					result = admitted
					e.signal()
				case Duplicate:
					result, dupState = duplicate, a.Job.State
				case NoCredit:
					result = noCredit
				case QueueFull:
					result = full
				default:
					if firstErr == nil {
						firstErr = errors.New("bot: unknown admission decision")
					}
				}
			}
		}
		ids[result] = append(ids[result], i+1)
	}
	msg := admissionText(ids, len(events), dupState)
	anchor := events[0].Key
	if len(events) > 1 {
		var rejected []Key
		for i, event := range events {
			for kind := invalid; kind < outcomeCount; kind++ {
				group := ids[kind]
				if len(group) > 0 && group[0] == i+1 {
					rejected = append(rejected, event.Key)
					ids[kind] = group[1:]
					break
				}
			}
		}
		if len(rejected) > 0 {
			anchor = rejected[0]
		}
		if notifier, ok := e.transport.(BatchNotifier); ok {
			call, cancel := context.WithTimeout(ctx, e.cfg.CallTimeout)
			defer cancel()
			if call.Err() != nil {
				return errors.Join(firstErr, call.Err())
			}
			return errors.Join(firstErr, notifier.SendBatchText(call, anchor, msg, rejected))
		}
	}
	return errors.Join(firstErr, e.text(ctx, anchor, msg))
}

func admissionText(ids [outcomeCount][]int, n int, dupState State) string {
	if n == 1 {
		single := [outcomeCount]string{
			queueText,
			"Já recebi esse vídeo. " + statusText(dupState),
			"Esse vídeo não entrou na fila e não usei crédito. " + invalidTip,
			"Não gerei a figurinha porque faltam créditos. " + noCreditTip,
			"A fila está cheia agora. Seu vídeo não entrou e não usei crédito. Tente daqui a pouco.",
			pausedText,
			"Não consegui confirmar a entrada do vídeo. Digite *4* para conferir antes de reenviar.",
		}
		for i := range ids {
			if len(ids[i]) != 0 {
				return single[i]
			}
		}
	}
	var lines []string
	if len(ids[admitted]) == n {
		return fmt.Sprintf("Coloquei %d vídeos na fila. Não precisa mandar de novo.", n)
	}
	labels := [outcomeCount]string{
		"Na fila (não precisa reenviar)",
		"Já recebidos (digite 4 para acompanhar)",
		"Formato ou tamanho não aceito. " + invalidTip,
		"Sem créditos. " + noCreditTip,
		"Fila cheia; tente esses de novo daqui a pouco",
		pausedText,
		"Entrada não confirmada; confira em status antes de reenviar",
	}
	lines = append(lines, fmt.Sprintf("Dos %d vídeos recebidos juntos (na ordem em que chegaram):", n))
	for i, group := range ids {
		if len(group) == 0 {
			continue
		}
		positions := make([]string, len(group))
		for j, pos := range group {
			positions[j] = strconv.Itoa(pos)
		}
		lines = append(lines, fmt.Sprintf("%d [%s] — %s", len(group), strings.Join(positions, ", "), labels[i]))
	}
	return strings.Join(lines, "\n")
}

func (e *Engine) command(parent context.Context, event Event) error {
	if event.Attachment != NoAttachment {
		if shop, ok := e.shop.(NumberedShop); ok {
			shop.ClosePackageMenu(event.Key)
		}
		what := "um arquivo"
		switch event.Attachment {
		case Photo:
			what = "uma foto"
		case Audio:
			what = "um áudio"
		case StickerAttachment:
			what = "uma figurinha"
		}
		return e.text(parent, event.Key, "Recebi "+what+". Para fazer uma nova figurinha com som, preciso de um *vídeo com áudio*. Mande como vídeo aqui no chat.\n\nDigite *1* se quiser ver os limites.")
	}
	if strings.TrimSpace(event.Text) == "" {
		return nil
	}
	intent, selection := chatIntent(event.Text)
	ctx, cancel := context.WithTimeout(parent, e.cfg.CallTimeout)
	defer cancel()
	var msg string
	var err error
	if request, ok := parsePackageRequest(event.Text); ok {
		if e.cfg.Workers == 0 || e.stopping.Load() {
			return e.commandReply(parent, event.Key, pausedText, nil)
		}
		if shop, ok := e.shop.(PackageRequestShop); ok {
			msg, err = shop.BuyPackage(ctx, event.Key, request)
			return e.commandReply(parent, event.Key, msg, err)
		}
	}
	if shop, ok := e.shop.(NumberedShop); ok {
		raw := strings.TrimSpace(event.Text)
		if number, parseErr := strconv.Atoi(raw); parseErr == nil && number > 0 && strconv.Itoa(number) == raw {
			if e.cfg.Workers > 0 && !e.stopping.Load() {
				var handled bool
				msg, handled, err = shop.PickPackage(ctx, event.Key, number)
				if handled || err != nil {
					return e.commandReply(parent, event.Key, msg, err)
				}
			} else {
				shop.ClosePackageMenu(event.Key)
			}
		} else if intent != unknownIntent && intent != thanksIntent && intent != shopIntent {
			shop.ClosePackageMenu(event.Key)
		}
	}
	switch intent {
	case menuIntent:
		msg = helpIntro + "\n\n" + e.menuOptions()
	case adWelcomeIntent:
		msg = "👋 *Boas-vindas ao StickerMoney!*\nSabe aquele vídeo que sempre faz o grupo rir? Manda ele aqui e eu transformo em uma *figurinha com som*, direto no WhatsApp.\n\n🎁 *Teste antes de comprar:* você começa com 2 criações grátis. É só enviar um vídeo com som, sem pagar nada."
		if shop, ok := e.shop.(interface {
			AdOffers(context.Context) (string, error)
		}); ok && e.cfg.Workers > 0 && !e.stopping.Load() {
			if offers, offerErr := shop.AdOffers(ctx); offerErr != nil {
				e.report("ad offers unavailable")
			} else if offers != "" {
				msg += "\n\n" + offers + "\n\nJá escolheu um pacote? Mande o preço atual ou escreva quantos créditos quer. Pra ver as opções, digite *pacotes*. Prefere testar primeiro? Manda seu vídeo!"
			}
		}
	case createIntent:
		msg = createText
	case thanksIntent:
		msg = "De nada! 😊 Quando quiser outra figurinha, é só mandar o vídeo."
	case balanceIntent:
		var balance Credit
		balance, err = e.store.Balance(ctx, event.Key)
		msg = fmt.Sprintf("💳 *Seu saldo*\nGrátis: %d · Comprados: %d", balance.Free, balance.Paid)
		if balance.Manual != 0 {
			msg += fmt.Sprintf(" · Cortesias: %d", balance.Manual)
		}
		msg += "\nCada vídeo usa 1 crédito.\n\nDigite *3* para ver os pacotes ou *menu* para voltar."
	case statusIntent:
		var job Job
		var ok bool
		job, ok, err = e.store.Status(ctx, event.Key)
		if ok {
			msg = statusText(job.State)
		} else {
			msg = "Ainda não encontrei vídeos seus. Mande um vídeo para começar."
		}
	case shopIntent:
		switch {
		case e.cfg.Workers == 0 || e.stopping.Load():
			msg = pausedText
		case e.shop == nil:
			msg = "Compras ainda não estão disponíveis. Use saldo para ver seus créditos."
		default:
			msg, err = e.shop.Buy(ctx, event.Key, selection)
		}
	case supportIntent:
		msg = "O contato de suporte ainda não foi configurado."
		if e.cfg.Support != "" {
			msg = "Para falar com o suporte: " + e.cfg.Support
		}
	case cancelIntent:
		if c, ok := e.store.(Canceller); ok {
			if unlock, lockErr := e.lockChat(ctx, event.Key); lockErr == nil {
				defer unlock()
				var canceled bool
				_, canceled, err = c.CancelQueued(ctx, event.Key)
				if canceled {
					msg = "Cancelei o pedido que estava na fila. Não usei seu crédito."
					e.signal()
				} else {
					msg = "Não encontrei pedido aguardando para cancelar. Use status para consultar."
				}
			} else {
				err = lockErr
			}
		} else {
			msg = "O cancelamento pelo chat não está disponível. Use status para consultar."
		}
	default:
		if shop, ok := e.shop.(NumberedShop); ok {
			shop.ClosePackageMenu(event.Key)
		}
		msg = "Não reconheci sua resposta.\n\n" + e.menuOptions()
	}
	return e.commandReply(parent, event.Key, msg, err)
}

func (e *Engine) menuOptions() string {
	options := helpOptions
	if e.cfg.Advanced {
		options = strings.Replace(options, "\n\nResponda", "\n6 · Criação avançada\n\nResponda", 1)
	}
	return options
}

func (e *Engine) commandReply(parent context.Context, key Key, msg string, err error) error {
	if err != nil || msg == "" {
		msg = "❌ Não consegui consultar isso agora. Digite *menu* para recomeçar ou *5* para falar com o suporte."
	}
	return errors.Join(err, e.text(parent, key, msg))
}

func statusText(s State) string {
	switch s {
	case Queued:
		return "⏳ *Na fila*: seu vídeo está aguardando processamento. Não precisa reenviar."
	case Processing, Sending:
		return "🛠️ *Em preparo*: estou gerando e enviando sua figurinha. Não precisa reenviar."
	case Delivered:
		return "✅ *Pronta!* Sua figurinha com som já foi enviada aqui no chat."
	case Failed:
		return "❌ *Não consegui gerar* a figurinha e não usei seu crédito. Mande o vídeo novamente."
	case Uncertain:
		return "⚠️ *Em verificação*: não consegui confirmar o envio. Não precisa reenviar agora."
	case Expired:
		return "⌛ *Expirado*: o pedido ficou tempo demais na fila e não usei seu crédito. Mande o vídeo novamente."
	case Canceled:
		return "🚫 *Cancelado*: não usei seu crédito. Para começar, mande um vídeo ou digite *1*."
	default:
		return "Não consegui consultar o estado do vídeo. Digite *4* novamente ou *5* para falar com o suporte."
	}
}

func stateText(s State) string {
	switch s {
	case Failed:
		return "❌ Não consegui enviar sua figurinha. Seu crédito continua disponível. Mande o vídeo novamente."
	case Uncertain:
		return "⚠️ Não consegui confirmar o envio. Seu pedido ficou em verificação; não precisa reenviar agora."
	case Expired:
		return "⌛ Esse pedido expirou na fila. Seu crédito continua disponível. Mande o vídeo novamente."
	default:
		return "Não consegui concluir este vídeo agora. Confira com *4* ou fale com *5*."
	}
}
