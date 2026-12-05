package main

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
)

func TestPairingPhone(t *testing.T) {
	for _, tc := range []struct{ arg, env, want string }{
		{"+1 (202) 555-0101", "", "12025550101"}, {"", "12025550101", "12025550101"},
		{"", "", ""}, {"12025550101", "12025550102", ""}, {"+012025550101", "", ""}, {"+1abc", "", ""}, {"1202555010112345", "", ""},
	} {
		got, err := pairingPhone(tc.arg, tc.env)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("got %q, %v; want %q", got, err, tc.want)
		}
	}
}

func TestPairCodeRequestsOnceAndDoesNotExposeQR(t *testing.T) {
	events := make(chan whatsmeow.QRChannelItem, 3)
	events <- whatsmeow.QRChannelItem{Event: "code", Code: "qr secret"}
	events <- whatsmeow.QRChannelItem{Event: "code", Code: "another qr secret"}
	events <- whatsmeow.QRChannelSuccess
	var out bytes.Buffer
	calls := 0
	err := awaitPairCode(t.Context(), events, func(context.Context) (string, error) { calls++; return "TEST-CODE", nil }, &out)
	if err != nil || calls != 1 || out.String() != "TEST-CODE\n" {
		t.Fatalf("err=%v calls=%d output=%q", err, calls, out.String())
	}
}

func TestPairCodeFailsClosed(t *testing.T) {
	for _, evt := range []whatsmeow.QRChannelItem{whatsmeow.QRChannelSuccess, whatsmeow.QRChannelTimeout, {Event: "code"}} {
		events := make(chan whatsmeow.QRChannelItem, 1)
		events <- evt
		close(events)
		var out bytes.Buffer
		cause := errors.New("provider refusal")
		err := awaitPairCode(t.Context(), events, func(context.Context) (string, error) { return "", cause }, &out)
		if err == nil || errors.Is(err, cause) != (evt.Event == "code") || out.Len() != 0 {
			t.Fatalf("unexpected error or output: %v, %q", err, out.String())
		}
	}
}

func TestPairCodePreservesPairError(t *testing.T) {
	cause := errors.New("identity storage refused")
	qr := make(chan whatsmeow.QRChannelItem, 1)
	qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventError, Error: cause}
	if err := awaitPairCode(t.Context(), qr, nil, &bytes.Buffer{}); !errors.Is(err, cause) {
		t.Fatalf("pair error was lost: %v", err)
	}
}

func TestAwaitPairLogin(t *testing.T) {
	cause := errors.New("login refused")
	for _, tt := range []struct {
		name                string
		connected, loggedIn bool
		failure, want       error
	}{
		{name: "locally saved only", want: context.DeadlineExceeded},
		{name: "stale connected event", connected: true, want: context.DeadlineExceeded},
		{name: "authenticated", connected: true, loggedIn: true},
		{name: "server rejected", failure: cause, want: cause},
		{name: "revoked", connected: true, loggedIn: true, failure: cause, want: cause},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			auth := make(chan struct{}, 1)
			failures := make(chan error, 1)
			if tt.connected {
				auth <- struct{}{}
			}
			if tt.failure != nil {
				failures <- tt.failure
			}
			if err := awaitPairLogin(ctx, auth, failures, func() bool { return tt.loggedIn }); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
}
