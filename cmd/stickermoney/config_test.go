package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigKeepsLivePaymentsOptIn(t *testing.T) {
	env := map[string]string{}
	read := func(k string) string { return env[k] }
	if _, err := config("data", read); err == nil {
		t.Fatal("public listener implicitly enabled")
	}
	env["STICKER_ALLOWED_CHATS"] = "12345@s.whatsapp.net"
	c, err := config("data", read)
	if err != nil || c.provider != "off" || c.adminAddr != "" {
		t.Fatalf("provider=%s err=%v", c.provider, err)
	}
	env["STICKER_PAYMENT"] = "mercadopago"
	for k, v := range map[string]string{"STICKER_MP_TOKEN": "testing-only", "STICKER_MP_WEBHOOK_SECRET": "testing-only", "STICKER_MP_WEBHOOK_URL": "https://webhook.example.test/webhook/pix", "STICKER_WEBHOOK_ADDR": "localhost:8081", "STICKER_MP_COLLECTOR_ID": "123"} {
		env[k] = v
	}
	if _, err := config("data", read); err == nil {
		t.Fatal("live payment was not explicitly enabled")
	}
	env["STICKER_ENABLE_REAL_PAYMENTS"] = "1"
	if _, err := config("data", read); err != nil {
		t.Fatal(err)
	}
	env["STICKER_ALLOWED_CHATS"] = ""
	env["STICKER_ACCEPT_PUBLIC"] = "1"
	if _, err := config("data", read); err == nil {
		t.Fatal("live checkout exposed to public chats")
	}
}
func TestPrivateStateLockAndFileSecret(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if release, err := lockState(dir); err == nil {
		release()
		t.Fatal("same volume reused by concurrent service")
	}
	unlock()
	again, err := lockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	again()
	path := filepath.Join(dir, "secret")
	if err := os.WriteFile(path, []byte("local-test-value\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"TOKEN_FILE": path}
	read := func(k string) string { return env[k] }
	if v, err := secret(read, "TOKEN"); err != nil || v != "local-test-value" {
		t.Fatal("file secret not loaded")
	}
	env["TOKEN"] = "conflicting"
	if _, err := secret(read, "TOKEN"); err == nil {
		t.Fatal("conflicting secret sources accepted")
	}
}
