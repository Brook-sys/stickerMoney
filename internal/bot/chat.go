package bot

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	helpText    = "Mande um vídeo MP4 ou MOV com áudio para criar uma figurinha com som. Comandos: saldo, status, comprar, ajuda, suporte e cancelar."
	invalidTip  = "Mande um vídeo MP4 ou MOV com áudio dentro dos limites."
	noCreditTip = "Use comprar para ver os pacotes e reenvie só os vídeos que não entraram."
	pausedText  = "Novas conversões e compras estão pausadas. Tente mais tarde."
	queueText   = "Seu vídeo entrou na fila. Não precisa mandar de novo: te aviso aqui quando a figurinha estiver pronta."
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
		var err error
		if event.Video == nil {
			err = e.command(ctx, event)
			i++
		} else {
			end := i + 1
			for end < len(events) {
				v := events[end]
				if !private(v) || v.Video == nil || v.AccountID != event.AccountID || v.ChatID != event.ChatID {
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
			"Já recebi esse vídeo. " + stateText(dupState),
			"Esse vídeo não entrou na fila e não usei crédito. " + invalidTip,
			"Não gerei a figurinha porque faltam créditos. " + noCreditTip,
			"A fila está cheia agora. Seu vídeo não entrou e não usei crédito. Tente daqui a pouco.",
			pausedText,
			"Não consegui confirmar a entrada do vídeo. Confira em status antes de reenviar.",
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
		"Já recebidos (consulte status)",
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
	fields := strings.Fields(event.Text)
	if len(fields) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, e.cfg.CallTimeout)
	defer cancel()
	msg := helpText
	var err error
	switch strings.TrimPrefix(strings.ToLower(fields[0]), "/") {
	case "oi", "olá", "ola", "ajuda", "help":
	case "saldo":
		var balance Credit
		balance, err = e.store.Balance(ctx, event.Key)
		msg = fmt.Sprintf("Saldo disponível: %d grátis e %d pagos.", balance.Free, balance.Paid)
	case "status":
		var job Job
		var ok bool
		job, ok, err = e.store.Status(ctx, event.Key)
		if ok {
			msg = stateText(job.State)
		} else {
			msg = "Ainda não encontrei vídeos seus. Mande um vídeo para começar."
		}
	case "comprar":
		switch {
		case e.cfg.Workers == 0 || e.stopping.Load():
			msg = pausedText
		case e.shop == nil:
			msg = "Compras ainda não estão disponíveis. Use saldo para ver seus créditos."
		default:
			msg, err = e.shop.Buy(ctx, event.Key, strings.Join(fields[1:], " "))
		}
	case "suporte":
		msg = "O contato de suporte ainda não foi configurado."
		if e.cfg.Support != "" {
			msg = "Para falar com o suporte: " + e.cfg.Support
		}
	case "cancelar":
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
	}
	if err != nil || msg == "" {
		msg = "Não consegui consultar agora. Tente mais tarde."
	}
	return errors.Join(err, e.text(parent, event.Key, msg))
}

func stateText(s State) string {
	switch s {
	case Queued:
		return "Seu vídeo está na fila. Não precisa reenviar."
	case Processing, Sending:
		return "Estou preparando sua figurinha. Não precisa reenviar."
	case Delivered:
		return "Sua figurinha já foi enviada."
	case Failed:
		return "Não consegui fazer a figurinha e não usei seu crédito. Mande o vídeo novamente."
	case Uncertain:
		return "Não consegui confirmar o envio da figurinha. Seu pedido está em verificação; não precisa reenviar agora."
	case Expired:
		return "O pedido ficou tempo demais na fila e não usei seu crédito. Mande o vídeo novamente."
	case Canceled:
		return "O pedido foi cancelado e não usei seu crédito."
	default:
		return "Não consegui consultar o estado do vídeo."
	}
}
