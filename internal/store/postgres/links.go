package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jh2wnemwx/rd-linkforge/internal/link"
)

// linksCodeKey is the name PostgreSQL gives the UNIQUE constraint of
// links.code.
const linksCodeKey = "links_code_key"

const linkColumns = `id, code, target_url, owner_id, expires_at, created_at`

// LinkStore is the link.Store of PostgreSQL. It is safe for concurrent use.
type LinkStore struct {
	pool *pgxpool.Pool
}

var _ link.Store = (*LinkStore)(nil)

// NewLinkStore returns a store that uses pool.
func NewLinkStore(pool *pgxpool.Pool) *LinkStore {
	return &LinkStore{pool: pool}
}

// Create stores l and returns it with the ID that the database assigned; the
// ID of l is ignored. A code that is taken gives an error wrapping
// link.ErrAliasTaken.
func (s *LinkStore) Create(ctx context.Context, l link.Link) (link.Link, error) {
	var id int64
	var createdAt time.Time
	err := s.pool.QueryRow(ctx,
		`INSERT INTO links (code, target_url, owner_id, expires_at, created_at)
		 VALUES ($1, $2, $3, $4, COALESCE($5, now()))
		 RETURNING id, created_at`,
		l.Code, l.Target, l.OwnerID, nullTime(l.ExpiresAt), nullTime(l.CreatedAt),
	).Scan(&id, &createdAt)
	if isUniqueViolation(err, linksCodeKey) {
		return link.Link{}, fmt.Errorf("postgres: create link %q: %w", l.Code, link.ErrAliasTaken)
	}
	if err != nil {
		return link.Link{}, fmt.Errorf("postgres: create link %q: %w", l.Code, err)
	}

	l.ID = uint64(id)
	l.CreatedAt = createdAt.UTC()
	if !l.ExpiresAt.IsZero() {
		l.ExpiresAt = l.ExpiresAt.UTC()
	}
	return l, nil
}

// ByCode returns the link of code, expired or not. An unknown code gives
// link.ErrNotFound.
func (s *LinkStore) ByCode(ctx context.Context, code string) (link.Link, error) {
	l, err := scanLink(s.pool.QueryRow(ctx, `SELECT `+linkColumns+` FROM links WHERE code = $1`, code))
	if errors.Is(err, pgx.ErrNoRows) {
		return link.Link{}, fmt.Errorf("postgres: find link %q: %w", code, link.ErrNotFound)
	}
	if err != nil {
		return link.Link{}, fmt.Errorf("postgres: find link %q: %w", code, err)
	}
	return l, nil
}

// ListByOwner returns one page of the links of ownerID, in ascending order of
// ID, after the ID of the page's cursor.
func (s *LinkStore) ListByOwner(ctx context.Context, ownerID string, page link.Page) ([]link.Link, error) {
	page = page.Normalize()
	after, err := page.AfterID()
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx,
		`SELECT `+linkColumns+` FROM links
		 WHERE owner_id = $1 AND id > $2
		 ORDER BY id
		 LIMIT $3`,
		ownerID, int64(after), page.Limit,
	)
	if err != nil {
		return nil, fmt.Errorf("postgres: list links of %q: %w", ownerID, err)
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (link.Link, error) {
		return scanLink(row)
	})
	if err != nil {
		return nil, fmt.Errorf("postgres: list links of %q: %w", ownerID, err)
	}
	return links, nil
}

// Delete removes the link with id. An unknown ID gives link.ErrNotFound.
func (s *LinkStore) Delete(ctx context.Context, id uint64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM links WHERE id = $1`, int64(id))
	if err != nil {
		return fmt.Errorf("postgres: delete link %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("postgres: delete link %d: %w", id, link.ErrNotFound)
	}
	return nil
}

func scanLink(row pgx.Row) (link.Link, error) {
	var (
		l         link.Link
		id        int64
		expiresAt *time.Time
	)
	if err := row.Scan(&id, &l.Code, &l.Target, &l.OwnerID, &expiresAt, &l.CreatedAt); err != nil {
		return link.Link{}, err
	}
	l.ID = uint64(id)
	l.CreatedAt = l.CreatedAt.UTC()
	if expiresAt != nil {
		l.ExpiresAt = expiresAt.UTC()
	}
	return l, nil
}

// nullTime maps the zero time, which the domain uses for "not set", to NULL.
func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
