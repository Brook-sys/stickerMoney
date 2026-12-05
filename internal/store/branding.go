package store

import (
	"context"
	"database/sql"

	"github.com/Brook-sys/stickerMoney/internal/media"
)

// Each revision is both a snapshot and its audit record; the prior revision
// records the before values. The latest revision is the effective setting.
const brandingSchema = `
CREATE TABLE sticker_branding (
 version INTEGER PRIMARY KEY CHECK(version>=0), package_name TEXT NOT NULL,
 author TEXT NOT NULL, mark TEXT NOT NULL, actor TEXT NOT NULL, at INTEGER NOT NULL
);
INSERT INTO sticker_branding VALUES (0,'','','','',0);
`

type BrandingSettings struct {
	Version int64
	media.Branding
}

const selectBranding = `SELECT version,package_name,author,mark FROM sticker_branding ORDER BY version DESC LIMIT 1`

func (s *Store) StickerBranding(ctx context.Context) (BrandingSettings, error) {
	return scanBranding(s.db.QueryRowContext(ctx, selectBranding))
}

func scanBranding(row scanner) (b BrandingSettings, err error) {
	err = row.Scan(&b.Version, &b.Package, &b.Author, &b.Mark)
	return
}

func (s *Store) SaveStickerBranding(ctx context.Context, b BrandingSettings, actor string) error {
	if b.Version < 0 || b.Validate() != nil || actor == "" || len(actor) > 100 {
		return ErrInvalid
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		current, err := scanBranding(tx.QueryRowContext(ctx, selectBranding))
		if err != nil {
			return err
		}
		if b.Version != current.Version || b.Branding == current.Branding {
			return ErrConflict
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO sticker_branding VALUES (?,?,?,?,?,?)`, b.Version+1, b.Package, b.Author, b.Mark, actor, nowMillis())
		return err
	})
}
