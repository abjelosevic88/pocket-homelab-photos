package store

import (
	"context"
	"database/sql"
)

// Durably runs fn in a write transaction that is on disk when Durably returns
// nil: the connection commits with synchronous=FULL (the WAL is fsynced at the
// commit), where the rest of the app runs with NORMAL (fsynced at checkpoints,
// so a power cut can take back the last commits). Use it for what the server
// acknowledges to a phone: a photo or sidecar taken in, an inbox entry. The
// transaction is BEGIN IMMEDIATE: it holds the write lock from its first
// statement, across processes too.
//
// fn must use c only: db is the one writer connection, and a second use of db
// inside fn would wait for itself.
func Durably(ctx context.Context, db *sql.DB, fn func(c *sql.Conn) error) error {
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	bg := context.WithoutCancel(ctx)
	if _, err := c.ExecContext(ctx, `PRAGMA synchronous=FULL`); err != nil {
		return err
	}
	defer func() { _, _ = c.ExecContext(bg, `PRAGMA synchronous=NORMAL`) }()
	if _, err := c.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	if err := fn(c); err != nil {
		_, _ = c.ExecContext(bg, `ROLLBACK`)
		return err
	}
	if _, err := c.ExecContext(bg, `COMMIT`); err != nil {
		_, _ = c.ExecContext(bg, `ROLLBACK`)
		return err
	}
	return nil
}

// Synchronous is the connection's synchronous setting (0 OFF, 1 NORMAL, 2 FULL, 3 EXTRA); for tests.
func Synchronous(ctx context.Context, c *sql.Conn) (int, error) {
	var n int
	err := c.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&n)
	return n, err
}
