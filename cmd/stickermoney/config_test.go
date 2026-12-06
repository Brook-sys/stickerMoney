package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStateDirectoryFromEnvironment(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "env")
	t.Setenv("STICKER_STATE_DIR", dir)
	t.Setenv("STICKER_PAYMENT", "fake")
	if err := run(t.Context(), []string{"uncertain"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "simulated.db")); err != nil {
		t.Fatal(err)
	}
	explicit := filepath.Join(t.TempDir(), "flag")
	if err := run(t.Context(), []string{"uncertain", "-state", explicit}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(explicit, "simulated.db")); err != nil {
		t.Fatal(err)
	}
}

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
func TestPanelCanRunWithoutLoginSettings(t *testing.T) {
	env := map[string]string{
		"STICKER_ALLOWED_CHATS":      "12345@lid",
		"STICKER_ADMIN_PRIVATE_HTTP": "1",
	}
	getenv := func(key string) string { return env[key] }
	if c, err := config(t.TempDir(), getenv); err != nil || !c.adminPrivate || c.adminAddr == "" {
		t.Fatalf("private HTTP mode not enabled: %v", err)
	}
	delete(env, "STICKER_ADMIN_PRIVATE_HTTP")
	env["STICKER_ADMIN_ADDR"] = "0.0.0.0:8081"
	if _, err := config(t.TempDir(), getenv); err == nil {
		t.Fatal("enabled an unauthenticated panel without explicit opt-in")
	}
}

func TestMercadoPagoTestIsIsolated(t *testing.T) {
	env := map[string]string{
		"STICKER_PAYMENT": "mercadopago_test", "STICKER_ALLOWED_CHATS": "12345@lid",
		"STICKER_MP_TOKEN": "fixture", "STICKER_MP_WEBHOOK_SECRET": "fixture",
		"STICKER_MP_WEBHOOK_URL": "https://webhook.example.test/webhook/pix",
		"STICKER_WEBHOOK_ADDR":   "localhost:8081", "STICKER_MP_COLLECTOR_ID": "123",
	}
	read := func(k string) string { return env[k] }
	c, err := config(t.TempDir(), read)
	if err != nil || databaseName(c.provider) == databaseName("mercadopago") || databaseName(c.provider) == databaseName("fake") {
		t.Fatalf("test environment not isolated: %v", err)
	}
	if c.mpOrders {
		t.Fatal("orders enabled without explicit configuration")
	}
	env["STICKER_MP_API"] = "orders"
	env["STICKER_MP_TOKEN"] = "APP_USR-fixture"
	cfg, err := config(t.TempDir(), read)
	if err != nil || !cfg.mpOrders {
		t.Fatalf("orders sandbox was not enabled: %v", err)
	}
	if c, err := newCommerce(cfg, nil); err != nil || c.gateway == nil || c.legacy == nil {
		t.Fatalf("orders and legacy adapters not configured: %v", err)
	}
	for _, key := range []string{"STICKER_ACCEPT_PUBLIC", "STICKER_ENABLE_REAL_PAYMENTS"} {
		env[key] = "1"
		if _, err := config(t.TempDir(), read); err == nil {
			t.Fatalf("accepted unsafe %s", key)
		}
		delete(env, key)
	}
	env["STICKER_PAYMENT"] = "mercadopago"
	if _, err := config(t.TempDir(), read); err == nil {
		t.Fatal("allowed live Orders without explicit opt-in")
	}
	env["STICKER_ENABLE_REAL_PAYMENTS"] = "1"
	if live, err := config(t.TempDir(), read); err != nil || !live.mpOrders || databaseName(live.provider) != "app.db" {
		t.Fatalf("live Orders configuration invalid: %v", err)
	} else if _, err := newCommerce(live, nil); err != nil {
		t.Fatalf("live Orders adapter invalid: %v", err)
	}
	env["STICKER_ACCEPT_PUBLIC"] = "1"
	if _, err := config(t.TempDir(), read); err == nil {
		t.Fatal("accepted a public flag and an allowlist together for live Orders")
	}
	delete(env, "STICKER_ALLOWED_CHATS")
	if live, err := config(t.TempDir(), read); err != nil || !live.mpOrders || len(live.allowed) != 0 {
		t.Fatalf("public live Orders not enabled: %v", err)
	}
	delete(env, "STICKER_ENABLE_REAL_PAYMENTS")
	if _, err := config(t.TempDir(), read); err == nil {
		t.Fatal("allowed public live Orders without explicit payment opt-in")
	}
	env["STICKER_PAYMENT"] = "fake"
	delete(env, "STICKER_MP_API")
	for _, allowlist := range []string{"", "12345@lid"} {
		env["STICKER_ALLOWED_CHATS"] = allowlist
		if _, err := config(t.TempDir(), read); err == nil {
			t.Fatal("allowed public fake payments")
		}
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
