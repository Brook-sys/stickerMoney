package store

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/Brook-sys/stickerMoney/internal/media"
)

func TestStickerBrandingRevisions(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	start, err := s.StickerBranding(ctx)
	if err != nil || start != (BrandingSettings{}) {
		t.Fatalf("default: %+v, %v", start, err)
	}
	invalid := BrandingSettings{Branding: media.Branding{Author: "Only author"}}
	if err := s.SaveStickerBranding(ctx, invalid, "operator"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid save: %v", err)
	}
	b := BrandingSettings{Branding: media.Branding{Package: "Álbum", Author: "Equipe", Mark: "Marca"}}
	if err := s.SaveStickerBranding(ctx, b, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveStickerBranding(ctx, BrandingSettings{}, "operator"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	b.Version++
	current, err := s.StickerBranding(ctx)
	if err != nil || current != b {
		t.Fatalf("persisted: %+v, %v", current, err)
	}
	if err := s.SaveStickerBranding(ctx, b, "operator"); !errors.Is(err, ErrConflict) {
		t.Fatalf("unchanged save: %v", err)
	}
	if err := s.SaveStickerBranding(ctx, BrandingSettings{Version: 1}, "operator"); err != nil {
		t.Fatal(err)
	}
	current, err = s.StickerBranding(ctx)
	if err != nil || current != (BrandingSettings{Version: 2}) {
		t.Fatalf("disabled: %+v, %v", current, err)
	}
	var actor, name string
	var at int64
	if err := s.db.QueryRowContext(ctx, `SELECT actor,package_name,at FROM sticker_branding WHERE version=1`).Scan(&actor, &name, &at); err != nil || actor != "operator" || name != "Álbum" || at <= 0 {
		t.Fatalf("audit: %q, %q, %d, %v", actor, name, at, err)
	}
}
