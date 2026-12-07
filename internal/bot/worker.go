package bot

import (
	"context"
	"errors"
	"fmt"
	"time"
)

func conversionTip(diagnostics []MediaDiagnostic, fallback string) string {
	for _, d := range diagnostics {
		if d.Severity != "error" {
			continue
		}
		switch {
		case d.Stage == "probe" && d.Code == "audio_missing":
			return "O vídeo veio sem áudio. Abra o vídeo na galeria e veja se tem som. Depois mande de novo com o áudio ligado."
		case d.Stage == "probe" && d.Code == "duration_out_of_range":
			return "Corte na galeria um trecho de alguns segundos que tenha som e mande só esse trecho."
		case d.Stage == "webp" && d.Code == "output_size":
			return "A figurinha ficou grande demais. Tente mandar um trecho mais curto do vídeo, com som."
		}
	}
	return fallback
}

func (e *Engine) worker(ctx context.Context) {
	ticker := time.NewTicker(e.cfg.PollInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		call, cancel := context.WithTimeout(ctx, e.cfg.CallTimeout)
		job, ok, err := e.store.Claim(call)
		cancel()
		if err != nil && ctx.Err() == nil {
			e.report("claim failed")
		}
		if err == nil && ok {
			e.process(ctx, job)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		case <-ticker.C:
		}
	}
}

func (e *Engine) process(parent context.Context, job Job) {
	started := time.Now()
	observation := Observation{Job: job}
	if !job.QueuedAt.IsZero() {
		observation.QueueWait = max(0, started.Sub(job.QueuedAt))
	}
	addFault := func(err error) {
		var fault MediaFault
		if errors.As(err, &fault) {
			observation.Diagnostics = append(observation.Diagnostics, MediaDiagnostic{Stage: fault.Stage, Code: fault.Code, Severity: "error"})
		}
	}
	finish := func(c Completion, msg string) {
		if c.Reason != "" {
			hasError := false
			for _, d := range observation.Diagnostics {
				hasError = hasError || d.Severity == "error"
			}
			if !hasError {
				observation.Diagnostics = append(observation.Diagnostics, MediaDiagnostic{Stage: "worker", Code: c.Reason, Severity: "error"})
			}
		}
		observation.Total = time.Since(started)
		observation.Outcome, observation.Reason = c.State, c.Reason
		e.complete(parent, observation, c, msg)
	}
	fail := func(reason, tip string) {
		if parent.Err() == nil {
			finish(Completion{State: Failed, Reason: reason}, "Não consegui fazer a figurinha e não usei seu crédito. "+tip)
		}
	}
	ctx, cancel := context.WithTimeout(parent, e.cfg.JobTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return // shutdown before send: the store can recover this conversion
	}
	stage := time.Now()
	src, err := e.transport.Download(ctx, job.Key, job.Video, e.cfg.MaxInputBytes)
	observation.Download = time.Since(stage)
	observation.InputBytes = int64(len(src))
	addFault(err)
	if err != nil || ctx.Err() != nil {
		if errors.Is(err, ErrInvalidMedia) {
			fail("invalid_input", invalidTip)
		} else {
			fail("download", "Mande o vídeo novamente.")
		}
		return
	}
	if len(src) == 0 || int64(len(src)) > e.cfg.MaxInputBytes {
		fail("invalid_input", invalidTip)
		return
	}
	stage = time.Now()
	var sticker Sticker
	if converter, ok := e.converter.(FramedConverter); ok {
		sticker, err = converter.ConvertFramed(ctx, src, job.Video.FillSquare)
	} else {
		sticker, err = e.converter.Convert(ctx, src)
	}
	observation.Conversion = time.Since(stage)
	observation.Diagnostics = append(observation.Diagnostics, sticker.Diagnostics...)
	addFault(err)
	observation.OutputBytes = int64(len(sticker.WebP)) + int64(len(sticker.Opus))
	observation.OutputSeconds, observation.Cut, observation.Stats = sticker.Seconds, sticker.Cut, sticker.Stats
	if err != nil || ctx.Err() != nil {
		if errors.Is(err, ErrInvalidMedia) {
			fail("invalid_input", conversionTip(sticker.Diagnostics, invalidTip))
		} else {
			fail("conversion", conversionTip(sticker.Diagnostics, "Tente mandar o vídeo novamente."))
		}
		return
	}
	if len(sticker.WebP) == 0 || len(sticker.Opus) == 0 {
		fail("invalid_output", "Tente mandar o vídeo novamente.")
		return
	}
	unlock, err := e.lockChat(ctx, job.Key)
	if err != nil {
		fail("timeout", "Tente mandar o vídeo novamente.")
		return
	}
	if sticker.Cut && ctx.Err() == nil {
		message := fmt.Sprintf("O vídeo é mais longo que o limite. Vou usar os primeiros %g segundos.", sticker.Seconds)
		if err := e.text(ctx, job.Key, message); err != nil && ctx.Err() == nil {
			e.report("cut notice failed")
		}
	}
	if ctx.Err() != nil {
		unlock()
		fail("timeout", "Tente mandar o vídeo novamente.")
		return
	}
	call, cancelCall := context.WithTimeout(ctx, e.cfg.CallTimeout)
	err = e.store.BeginSend(call, job.ID)
	cancelCall()
	unlock()
	if err != nil {
		// The durable transition may already have committed. No send or
		// speculative rollback; recovery can inspect the recorded state.
		e.report("begin send failed")
		return
	}
	if ctx.Err() != nil {
		finish(Completion{State: Failed, Reason: "canceled_before_send"}, stateText(Failed))
		return
	}
	stage = time.Now()
	result, sendErr := e.transport.SendSticker(ctx, job.Key, sticker)
	addFault(sendErr)
	observation.Upload = time.Since(stage)
	c := Completion{Ref: result.Ref}
	msg := ""
	switch {
	case result.Delivery == Sent && sendErr == nil:
		c.State = Delivered
	case result.Delivery == NotSent:
		c.State, c.Reason, msg = Failed, "send_rejected", stateText(Failed)
	default:
		c.State, c.Reason, msg = Uncertain, "send_unconfirmed", stateText(Uncertain)
	}
	finish(c, msg)
}

func (e *Engine) complete(parent context.Context, observation Observation, c Completion, msg string) {
	job := observation.Job
	// DNS/network cancellation during send must not cancel the recording of
	// the uncertain result. Bound this finalization independently.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), e.cfg.CallTimeout)
	err := e.store.Complete(ctx, job.ID, c)
	cancel()
	if err != nil {
		e.report("completion failed; recovery needed")
		return
	}
	e.signal()
	recorded := e.cfg.Observe != nil && e.cfg.Observe(observation)
	if msg != "" {
		if recorded && (c.State == Failed || c.State == Uncertain) {
			msg += " Registrei o problema para a equipe técnica analisar."
		}
		e.terminalNotice(parent, job, msg)
	}
}

// The store transition never waits for a text acknowledgement on the chat.
// Serialize the terminal notice itself so a delay notice cannot follow it.
func (e *Engine) terminalNotice(parent context.Context, job Job, msg string) {
	ctx, cancel := context.WithTimeout(parent, e.cfg.CallTimeout)
	defer cancel()
	unlock, err := e.lockChat(ctx, job.Key)
	if err == nil {
		defer unlock()
		err = e.text(ctx, job.Key, msg)
	}
	if err != nil && parent.Err() == nil {
		e.report("terminal notice failed")
	}
}

func (e *Engine) maintain(ctx context.Context, m Maintenance) {
	ticker := time.NewTicker(e.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			call, cancel := context.WithTimeout(ctx, e.cfg.CallTimeout)
			expired, delayed, err := m.Maintain(call, now, e.cfg.QueueTTL, e.cfg.DelayNotice)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					e.report("maintenance failed")
				}
				continue
			}
			for _, job := range expired {
				e.terminalNotice(ctx, job, stateText(Expired))
			}
			for _, job := range delayed {
				e.delay(ctx, m, job)
			}
		}
	}
}

func (e *Engine) delay(parent context.Context, m Maintenance, job Job) {
	ctx, cancel := context.WithTimeout(parent, e.cfg.CallTimeout)
	defer cancel()
	unlock, err := e.lockChat(ctx, job.Key)
	if err != nil {
		return
	}
	defer unlock()
	state, err := m.JobState(ctx, job.ID)
	if err != nil {
		return
	}
	var msg string
	switch state {
	case Queued:
		msg = "Seu pedido está demorando um pouco mais. Ele continua na fila; não precisa reenviar."
	case Processing:
		msg = "Ainda estou preparando sua figurinha. Não precisa reenviar."
	default:
		return
	}
	if err := e.text(ctx, job.Key, msg); err != nil && parent.Err() == nil {
		e.report("delay notice failed")
	}
}
