package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
	appSentry "github.com/opencrr/communityrapidresponse.net/internal/sentry"
)

// DB wraps the sql.DB with additional methods
type DB struct {
	*sql.DB
}

// New creates a new database connection
func New(cfg *config.DatabaseConfig) (*DB, error) {
	db, err := sql.Open("mysql", cfg.DSN())
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Configure connection pool from config
	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxIdleConns)
	db.SetConnMaxLifetime(cfg.ConnMaxLifetime)

	// Test connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("failed to ping database: %w", err)
	}

	return &DB{db}, nil
}

// Close closes the database connection
func (db *DB) Close() error {
	return db.DB.Close()
}

// Transaction executes a function within a database transaction
func (db *DB) Transaction(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return fmt.Errorf("transaction error: %v, rollback error: %v", err, rbErr)
		}
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

const (
	mysqlDeadlockCode       = 1213
	transactionRetryAttempt = 3
)

// TransactionWithRetry is Transaction with an automatic retry on deadlock (MySQL
// error 1213), up to 3 attempts in all, with a random 10-50 ms backoff times the
// attempt number between them.
//
// Retry is opt-in. fn may run more than once, so it must have no effects outside
// the transaction: no sending email, no appending to variables declared outside
// fn, no cache writes. fn must return any deadlock error it receives, because the
// server has already rolled the transaction back and later statements would run
// outside it. When all attempts deadlock, the error wraps ErrDeadlock and the
// last deadlock error.
func (db *DB) TransactionWithRetry(ctx context.Context, fn func(*sql.Tx) error) error {
	var lastErr error
	for attempt := 1; attempt <= transactionRetryAttempt; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := db.runTransactionOnce(ctx, fn)
		if err == nil {
			return nil
		}
		var myErr *mysql.MySQLError
		if !errors.As(err, &myErr) || myErr.Number != mysqlDeadlockCode {
			return err
		}
		lastErr = err
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if attempt == transactionRetryAttempt {
			break
		}
		wait := time.Duration(10+rand.IntN(41)) * time.Millisecond * time.Duration(attempt)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return fmt.Errorf("%w: %w", ErrDeadlock, lastErr)
}

func (db *DB) runTransactionOnce(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			return fmt.Errorf("transaction error: %w, rollback error: %v", err, rbErr)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}
	return nil
}

// ExecContext wraps sql.DB.ExecContext with a Sentry span.
func (db *DB) ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	if span := appSentry.StartSpan(ctx, "db.sql.exec", truncateQuery(query)); span != nil {
		defer span.Finish()
		ctx = span.Context()
	}
	return db.DB.ExecContext(ctx, query, args...)
}

// QueryContext wraps sql.DB.QueryContext with a Sentry span.
func (db *DB) QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	if span := appSentry.StartSpan(ctx, "db.sql.query", truncateQuery(query)); span != nil {
		defer span.Finish()
		ctx = span.Context()
	}
	return db.DB.QueryContext(ctx, query, args...)
}

// QueryRowContext wraps sql.DB.QueryRowContext with a Sentry span.
func (db *DB) QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row {
	if span := appSentry.StartSpan(ctx, "db.sql.query", truncateQuery(query)); span != nil {
		defer span.Finish()
		ctx = span.Context()
	}
	return db.DB.QueryRowContext(ctx, query, args...)
}

// truncateQuery normalizes whitespace and truncates a SQL query for use as a span description.
func truncateQuery(query string) string {
	q := strings.Join(strings.Fields(query), " ")
	if len(q) > 100 {
		return q[:100]
	}
	return q
}

// Querier interface for both *sql.DB and *sql.Tx
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}
