package database_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/reconciliation"
)

func TestUpgradeVersion3CapturesExistingInventory(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to a disposable database")
	}
	admin, err := database.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var canCreate bool
	if err := admin.QueryRowContext(ctx, `SELECT rolsuper OR rolcreatedb FROM pg_roles WHERE rolname=current_user`).Scan(&canCreate); err != nil {
		t.Fatal(err)
	}
	if !canCreate {
		t.Skip("role needs CREATEDB to test an isolated version-3 upgrade")
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	name := "flash_upgrade_test_" + hex.EncodeToString(random[:])
	// Name is generated from a fixed prefix and hexadecimal digits only.
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanupCtx, `DROP DATABASE `+name); err != nil {
			t.Errorf("drop isolated test database: %v", err)
		}
	})
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Fatal("TEST_DATABASE_URL must be a PostgreSQL URL")
	}
	parsed.Path = "/" + name
	legacy, err := database.Open(parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = legacy.Close() })
	statements := []string{
		`CREATE SCHEMA flash_sale`,
		`CREATE TABLE flash_sale.schema_migrations (version bigint PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`,
		`INSERT INTO flash_sale.schema_migrations (version) VALUES (1),(2),(3)`,
		`CREATE TABLE flash_sale.inventories (event_id text PRIMARY KEY, initial_quantity bigint NOT NULL, available_quantity bigint NOT NULL, reserved_quantity bigint NOT NULL, confirmed_quantity bigint NOT NULL)`,
		`CREATE TABLE flash_sale.orders (id text PRIMARY KEY, event_id text NOT NULL, status text NOT NULL, amount_fen bigint NOT NULL, currency text NOT NULL)`,
		`CREATE TABLE flash_sale.inventory_movements (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, order_id text NOT NULL REFERENCES flash_sale.orders(id), action text NOT NULL, quantity bigint NOT NULL DEFAULT 1)`,
		`INSERT INTO flash_sale.inventories VALUES ('legacy', 10, 7, 2, 1)`,
		`INSERT INTO flash_sale.orders VALUES ('old-order', 'legacy', 'pending_payment',100,'CNY')`,
		`INSERT INTO flash_sale.orders VALUES ('legacy-paid', 'legacy', 'paid',100,'CNY')`,
		`INSERT INTO flash_sale.inventory_movements (order_id, action) VALUES ('old-order', 'reserve')`,
	}
	for _, stmt := range statements {
		if _, err := legacy.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("legacy setup: %v", err)
		}
	}
	if err := database.Migrate(ctx, legacy); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if err := database.Migrate(ctx, legacy); err != nil {
		t.Fatalf("repeat upgrade: %v", err)
	}
	if err := database.CheckReady(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	var legacyReceiptCount int
	if err := legacy.QueryRowContext(ctx, `SELECT count(*) FROM flash_sale.local_payment_receipts WHERE order_id='legacy-paid'`).Scan(&legacyReceiptCount); err != nil || legacyReceiptCount != 0 {
		t.Fatalf("legacy receipt count=%d err=%v", legacyReceiptCount, err)
	}
	report, err := reconciliation.Inventory(ctx, legacy, "legacy")
	if err != nil || report.Issues != 0 || report.Total != 1 {
		t.Fatalf("legacy report=%+v err=%v", report, err)
	}
	item := report.Items[0]
	if item.ReceiptIssues != 0 {
		t.Fatalf("legacy orders incorrectly flagged for missing receipt: %+v", item)
	}
	if item.Baseline == nil || item.Baseline.Available != 7 || item.Baseline.Reserved != 2 || item.Baseline.Confirmed != 1 || item.Baseline.ThroughMovementID != 1 || item.Movements.Reserved != 0 {
		t.Fatalf("baseline = %+v", item)
	}
	if _, err := legacy.ExecContext(ctx, `INSERT INTO flash_sale.inventories VALUES ('new', 3, 3, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	report, err = reconciliation.Inventory(ctx, legacy, "new")
	if err != nil || report.Total != 1 || report.Issues != 0 || report.Items[0].Baseline == nil || report.Items[0].Baseline.Available != 3 {
		t.Fatalf("new baseline report=%+v err=%v", report, err)
	}
	if _, err := legacy.ExecContext(ctx, `UPDATE flash_sale.inventories SET available_quantity=available_quantity-1, reserved_quantity=reserved_quantity+1 WHERE event_id='new'`); err != nil {
		t.Fatal(err)
	}
	report, err = reconciliation.Inventory(ctx, legacy, "new")
	if err != nil || report.Issues != 1 || report.Items[0].Status != "mismatch" {
		t.Fatalf("drift report=%+v err=%v", report, err)
	}
}
