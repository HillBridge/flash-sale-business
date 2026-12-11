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

// CheckReady checks both connectivity and the required schema version.
func CheckReady(ctx context.Context, db *sql.DB) error {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM flash_sale.schema_migrations WHERE version = 6) AND EXISTS (SELECT 1 FROM flash_sale.purchase_admission_config WHERE id=1)`).Scan(&exists); err != nil {
		return fmt.Errorf("check schema: %w", err)
	}
	if !exists {
		return fmt.Errorf("required migration or purchase admission configuration missing")
	}
	return nil
}

// Migrate applies schema changes atomically and serializes concurrent runners.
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
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM flash_sale.schema_migrations WHERE version = 2)`).Scan(&applied); err != nil {
		return fmt.Errorf("check migration 2: %w", err)
	}
	if !applied {
		for _, stmt := range purchaseSchema {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("apply migration 2: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO flash_sale.schema_migrations (version) VALUES (2)`); err != nil {
			return fmt.Errorf("record migration 2: %w", err)
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM flash_sale.schema_migrations WHERE version = 3)`).Scan(&applied); err != nil {
		return fmt.Errorf("check migration 3: %w", err)
	}
	if !applied {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE flash_sale.inventory_movements (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			order_id text NOT NULL REFERENCES flash_sale.orders(id),
			action text NOT NULL CHECK (action IN ('reserve', 'confirm', 'release')),
			quantity bigint NOT NULL DEFAULT 1 CHECK (quantity = 1),
			created_at timestamptz NOT NULL DEFAULT now(),
			UNIQUE (order_id, action)
		)`); err != nil {
			return fmt.Errorf("apply migration 3: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO flash_sale.schema_migrations (version) VALUES (3)`); err != nil {
			return fmt.Errorf("record migration 3: %w", err)
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM flash_sale.schema_migrations WHERE version = 4)`).Scan(&applied); err != nil {
		return fmt.Errorf("check migration 4: %w", err)
	}
	if !applied {
		statements := []string{
			`LOCK TABLE flash_sale.inventories IN SHARE ROW EXCLUSIVE MODE`,
			`CREATE TABLE flash_sale.inventory_baselines (
				event_id text PRIMARY KEY REFERENCES flash_sale.inventories(event_id),
				available_quantity bigint NOT NULL CHECK (available_quantity >= 0),
				reserved_quantity bigint NOT NULL CHECK (reserved_quantity >= 0),
				confirmed_quantity bigint NOT NULL CHECK (confirmed_quantity >= 0),
				through_movement_id bigint NOT NULL CHECK (through_movement_id >= 0),
				created_at timestamptz NOT NULL DEFAULT clock_timestamp()
			)`,
			`INSERT INTO flash_sale.inventory_baselines (event_id, available_quantity, reserved_quantity, confirmed_quantity, through_movement_id)
			 SELECT event_id, available_quantity, reserved_quantity, confirmed_quantity, COALESCE((SELECT max(id) FROM flash_sale.inventory_movements), 0) FROM flash_sale.inventories`,
			`CREATE FUNCTION flash_sale.capture_inventory_baseline() RETURNS trigger LANGUAGE plpgsql AS $$
			 BEGIN
			   INSERT INTO flash_sale.inventory_baselines (event_id, available_quantity, reserved_quantity, confirmed_quantity, through_movement_id)
			   VALUES (NEW.event_id, NEW.available_quantity, NEW.reserved_quantity, NEW.confirmed_quantity, COALESCE((SELECT max(id) FROM flash_sale.inventory_movements), 0));
			   RETURN NEW;
			 END $$`,
			`CREATE TRIGGER inventory_baseline_after_insert AFTER INSERT ON flash_sale.inventories FOR EACH ROW EXECUTE FUNCTION flash_sale.capture_inventory_baseline()`,
			`INSERT INTO flash_sale.schema_migrations (version) VALUES (4)`,
		}
		for _, statement := range statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply migration 4: %w", err)
			}
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM flash_sale.schema_migrations WHERE version = 5)`).Scan(&applied); err != nil {
		return fmt.Errorf("check migration 5: %w", err)
	}
	if !applied {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE flash_sale.purchase_admission_config (
			id smallint PRIMARY KEY CHECK (id=1),
			max_in_flight integer NOT NULL CHECK (max_in_flight BETWEEN 0 AND 1000),
			updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
		)`); err != nil {
			return fmt.Errorf("apply migration 5: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO flash_sale.purchase_admission_config (id,max_in_flight) VALUES (1,0)`); err != nil {
			return fmt.Errorf("initialize purchase admission: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO flash_sale.schema_migrations (version) VALUES (5)`); err != nil {
			return fmt.Errorf("record migration 5: %w", err)
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM flash_sale.schema_migrations WHERE version = 6)`).Scan(&applied); err != nil {
		return fmt.Errorf("check migration 6: %w", err)
	}
	if !applied {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE flash_sale.local_payment_receipts (
			id text PRIMARY KEY,
			order_id text NOT NULL UNIQUE REFERENCES flash_sale.orders(id),
			amount_fen bigint NOT NULL CHECK (amount_fen >= 0),
			currency text NOT NULL CHECK (currency='CNY'),
			created_at timestamptz NOT NULL DEFAULT clock_timestamp()
		)`); err != nil {
			return fmt.Errorf("apply migration 6: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO flash_sale.schema_migrations (version) VALUES (6)`); err != nil {
			return fmt.Errorf("record migration 6: %w", err)
		}
	}
	return tx.Commit()
}

var purchaseSchema = []string{
	`CREATE TABLE flash_sale.sale_events (
		id text PRIMARY KEY,
		product_name text NOT NULL CHECK (length(btrim(product_name)) > 0),
		price_fen bigint NOT NULL CHECK (price_fen >= 0),
		starts_at timestamptz NOT NULL,
		ends_at timestamptz NOT NULL CHECK (ends_at > starts_at),
		status text NOT NULL CHECK (status IN ('draft', 'published', 'closed')),
		created_at timestamptz NOT NULL DEFAULT now()
	)`,
	`CREATE TABLE flash_sale.inventories (
		event_id text PRIMARY KEY REFERENCES flash_sale.sale_events(id),
		initial_quantity bigint NOT NULL CHECK (initial_quantity >= 0),
		available_quantity bigint NOT NULL CHECK (available_quantity >= 0),
		reserved_quantity bigint NOT NULL DEFAULT 0 CHECK (reserved_quantity >= 0),
		confirmed_quantity bigint NOT NULL DEFAULT 0 CHECK (confirmed_quantity >= 0),
		CHECK (initial_quantity = available_quantity + reserved_quantity + confirmed_quantity)
	)`,
	`CREATE TABLE flash_sale.orders (
		id text PRIMARY KEY,
		event_id text NOT NULL REFERENCES flash_sale.sale_events(id),
		user_id text NOT NULL CHECK (length(btrim(user_id)) > 0),
		status text NOT NULL CHECK (status IN ('pending_payment', 'paid', 'cancelled', 'payment_review')),
		amount_fen bigint NOT NULL CHECK (amount_fen >= 0),
		currency text NOT NULL DEFAULT 'CNY' CHECK (currency = 'CNY'),
		created_at timestamptz NOT NULL,
		expires_at timestamptz NOT NULL CHECK (expires_at > created_at)
	)`,
	`CREATE UNIQUE INDEX orders_one_active_per_user ON flash_sale.orders (event_id, user_id) WHERE status IN ('pending_payment', 'paid', 'payment_review')`,
	`CREATE TABLE flash_sale.purchase_requests (
		user_id text NOT NULL CHECK (length(btrim(user_id)) > 0),
		idempotency_key text NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 128),
		event_id text NOT NULL REFERENCES flash_sale.sale_events(id),
		request_hash text NOT NULL CHECK (length(request_hash) > 0),
		status text NOT NULL CHECK (status IN ('processing', 'completed', 'sold_out')),
		order_id text REFERENCES flash_sale.orders(id),
		created_at timestamptz NOT NULL DEFAULT now(),
		PRIMARY KEY (user_id, idempotency_key),
		CHECK ((status = 'completed' AND order_id IS NOT NULL) OR (status <> 'completed' AND order_id IS NULL))
	)`,
}
