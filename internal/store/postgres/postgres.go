// Package postgres keeps the links and the users in PostgreSQL, the source of
// truth of the service.
package postgres

import (
	"context"
	_ "embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

// uniqueViolation is the SQLSTATE of a unique constraint that refused a row.
const uniqueViolation = "23505"

// Migrate creates the tables and the indexes that are missing. It can run
// again.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	// Several statements in one Exec need the simple protocol.
	if _, err := pool.Exec(ctx, schema, pgx.QueryExecModeSimpleProtocol); err != nil {
		return fmt.Errorf("postgres: apply schema: %w", err)
	}
	return nil
}

// isUniqueViolation reports whether err is a unique violation of constraint.
func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == constraint
}
