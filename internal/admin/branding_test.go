package admin

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"
)

type fakeBrandingStore struct {
	fakeStore
	branding BrandingSettings
	changes  []BrandingChange
}

func (s *fakeBrandingStore) StickerBranding(context.Context) (BrandingSettings, error) {
	return s.branding, nil
}

func (s *fakeBrandingStore) ApplyBrandingChange(_ context.Context, change BrandingChange) error {
	if change.Before != s.branding {
		return ErrConflict
	}
	s.branding = change.After
	s.branding.Version++
	s.changes = append(s.changes, change)
	return nil
}

func TestBrandingPreviewAndConfirmation(t *testing.T) {
	s := &fakeBrandingStore{}
	h, err := New(Config{Origin: testOrigin, Username: "operator", Password: testPassword, SessionTTL: time.Minute, PaymentMode: "mercadopago_test"}, s)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, request(h, "GET", "/branding", nil, nil, ""), 303)
	cookie, csrf := signIn(t, h)
	page := request(h, "GET", "/branding", nil, cookie, "")
	expect(t, page, 200)
	if !strings.Contains(page.Body.String(), "ambiente de teste (mercadopago_test)") {
		t.Fatal("payment mode missing")
	}
	v := url.Values{"csrf": {csrf}, "version": {field(t, page, "version")}, "package": {"<script>"}, "author": {""}, "mark": {"Marca"}}
	expect(t, request(h, "POST", "/branding/preview", v, cookie, testOrigin), 400)
	v.Set("author", "Equipe")
	expect(t, request(h, "POST", "/branding/preview", v, cookie, "https://other.example.test"), 403)
	preview := request(h, "POST", "/branding/preview", v, cookie, testOrigin)
	expect(t, preview, 200)
	if !strings.Contains(preview.Body.String(), "&lt;script&gt;") || strings.Contains(preview.Body.String(), "<script>") || len(s.changes) != 0 {
		t.Fatal("preview escaped incorrectly or mutated the store")
	}
	confirm := url.Values{"csrf": {csrf}, "preview": {field(t, preview, "preview")}, "mark": {"untrusted override"}}
	applied := request(h, "POST", "/confirm", confirm, cookie, testOrigin)
	expect(t, applied, 303)
	if applied.Header().Get("Location") != "/branding?saved=1" || s.branding.Version != 1 || s.branding.Mark != "Marca" || s.changes[0].Actor != "operator" {
		t.Fatalf("unexpected confirmed branding: %+v %+v", s.branding, s.changes)
	}
	expect(t, request(h, "POST", "/confirm", confirm, cookie, testOrigin), 409)
	expect(t, request(h, "POST", "/branding/preview", v, cookie, testOrigin), 409)
	v.Set("version", "1")
	v.Set("mark", "")
	preview = request(h, "POST", "/branding/preview", v, cookie, testOrigin)
	expect(t, preview, 200)
	s.branding.Version++
	confirm.Set("preview", field(t, preview, "preview"))
	expect(t, request(h, "POST", "/confirm", confirm, cookie, testOrigin), 409)
}

func TestBrandingSaveButtonWritesAndShowsSuccess(t *testing.T) {
	s := &fakeBrandingStore{}
	h, err := New(Config{Origin: testOrigin, Username: "operator", Password: testPassword, SessionTTL: time.Minute}, s)
	if err != nil {
		t.Fatal(err)
	}
	cookie, csrf := signIn(t, h)
	page := request(h, "GET", "/branding", nil, cookie, "")
	if !strings.Contains(page.Body.String(), `action="/branding/save"`) || !strings.Contains(page.Body.String(), "Salvar marca") {
		t.Fatal("direct save missing")
	}
	values := url.Values{"csrf": {csrf}, "version": {field(t, page, "version")}, "package": {" Figurinhas "}, "author": {"Equipe "}, "mark": {" Feito aqui "}}
	expect(t, request(h, "POST", "/branding/save", values, cookie, "https://other.example.test"), 403)
	saved := request(h, "POST", "/branding/save", values, cookie, testOrigin)
	expect(t, saved, 303)
	page = request(h, "GET", saved.Header().Get("Location"), nil, cookie, "")
	if s.branding.Package != "Figurinhas" || s.branding.Author != "Equipe" || s.branding.Mark != "Feito aqui" || !strings.Contains(page.Body.String(), "Alterações salvas.") || !strings.Contains(page.Body.String(), `value="Feito aqui"`) {
		t.Fatal("save did not persist or display success")
	}
	expect(t, request(h, "POST", "/branding/save", values, cookie, testOrigin), 409)
}

func TestPaymentModeLabels(t *testing.T) {
	for mode, label := range map[string]string{"off": "Desativados", "fake": "Simulação local", "mercadopago_test": "ambiente de teste", "mercadopago": "cobranças reais", "": "Não informado", "unknown": "Não informado"} {
		if !strings.Contains(paymentModeLabel(mode), label) {
			t.Errorf("mode %q did not show %q", mode, label)
		}
	}
}
