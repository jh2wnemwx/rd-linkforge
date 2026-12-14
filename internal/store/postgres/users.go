package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jh2wnemwx/rd-linkforge/internal/auth"
)

// usersEmailKey is the unique index on lower(email).
const usersEmailKey = "users_email_key"

// UserStore is the auth.UserStore of PostgreSQL. It is safe for concurrent
// use.
type UserStore struct {
	pool *pgxpool.Pool
}

var _ auth.UserStore = (*UserStore)(nil)

// NewUserStore returns a store that uses pool.
func NewUserStore(pool *pgxpool.Pool) *UserStore {
	return &UserStore{pool: pool}
}

// Create stores u and returns it with the ID and the creation time that the
// database assigned. An email that is taken, in any letter case, gives
// auth.ErrEmailTaken.
func (s *UserStore) Create(ctx context.Context, u auth.User) (auth.User, error) {
	err := s.pool.QueryRow(ctx,
		`INSERT INTO users (email, password_hash) VALUES ($1, $2)
		 RETURNING id::text, created_at`,
		u.Email, u.PasswordHash,
	).Scan(&u.ID, &u.CreatedAt)
	// The email stays out of the messages: it is personal data.
	if isUniqueViolation(err, usersEmailKey) {
		return auth.User{}, fmt.Errorf("postgres: create user: %w", auth.ErrEmailTaken)
	}
	if err != nil {
		return auth.User{}, fmt.Errorf("postgres: create user: %w", err)
	}
	u.CreatedAt = u.CreatedAt.UTC()
	return u, nil
}

// ByEmail returns the user of email, in any letter case. Nobody gives
// auth.ErrUserNotFound.
func (s *UserStore) ByEmail(ctx context.Context, email string) (auth.User, error) {
	var u auth.User
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, email, password_hash, created_at FROM users
		 WHERE lower(email) = lower($1)`,
		email,
	).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.User{}, fmt.Errorf("postgres: find user: %w", auth.ErrUserNotFound)
	}
	if err != nil {
		return auth.User{}, fmt.Errorf("postgres: find user: %w", err)
	}
	u.CreatedAt = u.CreatedAt.UTC()
	return u, nil
}
