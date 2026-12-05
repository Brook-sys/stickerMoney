package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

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
		err := awaitPairCode(t.Context(), events, func(context.Context) (string, error) { return "", errors.New("private provider data") }, &out)
		if err == nil || strings.Contains(err.Error(), "private provider data") || out.Len() != 0 {
			t.Fatalf("unexpected error or output: %v, %q", err, out.String())
		}
	}
}
