package purchase

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
)

func TestLockWaitCancellationRollsBackAndRetrySucceeds(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to a disposable database")
	}
	db, err := database.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	event := "fault-test-" + id
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'fault', 100, now() - interval '1 minute', now() + interval '1 hour', 'published')`, event); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		for _, q := range []string{`DELETE FROM flash_sale.purchase_requests WHERE event_id = $1`, `DELETE FROM flash_sale.inventory_movements WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.local_payment_receipts WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.orders WHERE event_id = $1`, `DELETE FROM flash_sale.inventory_baselines WHERE event_id = $1`, `DELETE FROM flash_sale.inventories WHERE event_id = $1`, `DELETE FROM flash_sale.sale_events WHERE id = $1`} {
			if _, err := db.ExecContext(cleanupCtx, q, event); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity) VALUES ($1, 1, 1)`, event); err != nil {
		t.Fatal(err)
	}
	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	var locked string
	if err := lock.QueryRowContext(ctx, `SELECT event_id FROM flash_sale.inventories WHERE event_id = $1 FOR UPDATE`, event).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Fatal("TEST_DATABASE_URL must be a PostgreSQL URL")
	}
	query := parsed.Query()
	appName := "flash-fault-" + id
	query.Set("application_name", appName)
	parsed.RawQuery = query.Encode()
	buyerDB, err := database.Open(parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = buyerDB.Close() })
	buyerDB.SetMaxOpenConns(1)
	buyCtx, stopBuy := context.WithCancel(ctx)
	defer stopBuy()
	finished := make(chan error, 1)
	go func() {
		_, err := (Service{DB: buyerDB}).Buy(buyCtx, "fault-user", event, "original-key")
		finished <- err
	}()
	waiting := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE application_name = $1 AND wait_event_type = 'Lock' AND state = 'active')`, appName).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-finished:
			t.Fatalf("purchase returned before lock wait: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if !waiting {
		t.Fatal("purchase did not enter database lock wait")
	}
	stopBuy()
	if err := <-finished; err == nil {
		t.Fatal("cancelled purchase unexpectedly succeeded")
	}
	var available, reserved, requests, orders int
	if err := db.QueryRowContext(ctx, `SELECT available_quantity, reserved_quantity, (SELECT count(*) FROM flash_sale.purchase_requests WHERE event_id = $1), (SELECT count(*) FROM flash_sale.orders WHERE event_id = $1) FROM flash_sale.inventories WHERE event_id = $1`, event).Scan(&available, &reserved, &requests, &orders); err != nil {
		t.Fatal(err)
	}
	if available != 1 || reserved != 0 || requests != 0 || orders != 0 {
		t.Fatalf("after cancellation: available=%d reserved=%d requests=%d orders=%d", available, reserved, requests, orders)
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	result, err := (Service{DB: db}).Buy(ctx, "fault-user", event, "original-key")
	if err != nil || result.Status != "completed" || result.OrderID == "" {
		t.Fatalf("retry result=%+v error=%v", result, err)
	}
	replayed, err := (Service{DB: db}).Buy(ctx, "fault-user", event, "original-key")
	if err != nil || replayed.OrderID != result.OrderID {
		t.Fatalf("repeat retry result=%+v error=%v", replayed, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT available_quantity, reserved_quantity, (SELECT count(*) FROM flash_sale.purchase_requests WHERE event_id = $1), (SELECT count(*) FROM flash_sale.orders WHERE event_id = $1) FROM flash_sale.inventories WHERE event_id = $1`, event).Scan(&available, &reserved, &requests, &orders); err != nil {
		t.Fatal(err)
	}
	if available != 0 || reserved != 1 || requests != 1 || orders != 1 {
		t.Fatalf("after retry: available=%d reserved=%d requests=%d orders=%d", available, reserved, requests, orders)
	}
}
