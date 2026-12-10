package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func Open(url string) (*sql.DB, error) {
	db, err := sql.Open("pgx", url)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	return db, nil
}

// CheckReady checks both connectivity and the required baseline migration.
func CheckReady(ctx context.Context, db *sql.DB) error {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM flash_sale.schema_migrations WHERE version = 1)`).Scan(&exists); err != nil {
		return fmt.Errorf("check schema: %w", err)
	}
	if !exists {
		return fmt.Errorf("baseline migration missing")
	}
	return nil
}

// Migrate installs the baseline atomically and serializes concurrent runners.
func Migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	statements := []string{
		`SELECT pg_advisory_xact_lock(76143801)`,
		`CREATE SCHEMA IF NOT EXISTS flash_sale`,
		`CREATE TABLE IF NOT EXISTS flash_sale.schema_migrations (version bigint PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`,
		`INSERT INTO flash_sale.schema_migrations (version) VALUES (1) ON CONFLICT (version) DO NOTHING`,
	}
	for _, stmt := range statements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply baseline migration: %w", err)
		}
	}
	return tx.Commit()
}
