package main

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/store"
	"go.mau.fi/whatsmeow"
)

func catalogPhoto(account string, cli *whatsmeow.Client) func(context.Context, string, string) ([]byte, string, error) {
	// Only permit HTTPS on Meta's media hosts, and never follow redirects.
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	slot := make(chan struct{}, 2)
	return func(ctx context.Context, botAccount, chat string) ([]byte, string, error) {
		if botAccount != account || !cli.IsLoggedIn() {
			return nil, "", store.ErrNotFound
		}
		j, err := privateJID(chat)
		if err != nil {
			return nil, "", store.ErrNotFound
		}
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		default:
			return nil, "", store.ErrNotFound
		}
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		pic, err := cli.GetProfilePictureInfo(ctx, j, &whatsmeow.GetProfilePictureParams{Preview: true})
		if err != nil || pic == nil || !allowedProfilePhotoURL(pic.URL) {
			return nil, "", store.ErrNotFound
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, pic.URL, nil)
		if err != nil {
			return nil, "", store.ErrNotFound
		}
		r, err := client.Do(req)
		if err != nil {
			return nil, "", store.ErrNotFound
		}
		defer r.Body.Close()
		const limit = 256 << 10
		if r.StatusCode != http.StatusOK || r.ContentLength > limit {
			return nil, "", store.ErrNotFound
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
		if err != nil || len(data) > limit {
			return nil, "", store.ErrNotFound
		}
		kind := http.DetectContentType(data)
		switch kind {
		case "image/jpeg", "image/png", "image/webp":
			return data, kind, nil
		}
		return nil, "", store.ErrNotFound
	}
}

func allowedProfilePhotoURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return strings.HasSuffix(host, ".whatsapp.net") || strings.HasSuffix(host, ".fbcdn.net")
}
