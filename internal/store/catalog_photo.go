package store

import "context"

// CatalogPhotoTarget returns the identity needed to request the already visible
// WhatsApp profile thumbnail without loading or aggregating catalog history.
func (s *Store) CatalogPhotoTarget(ctx context.Context, id int64) (account, chat string, err error) {
	if id < 1 {
		return "", "", ErrInvalid
	}
	err = notFound(s.db.QueryRowContext(ctx, `SELECT bot,chat FROM users WHERE id=?`, id).Scan(&account, &chat))
	return
}
