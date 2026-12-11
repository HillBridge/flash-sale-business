package purchase

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
)

// TEST_DATABASE_URL must point to a disposable PostgreSQL test database.
func TestConcurrentPurchases(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL to a disposable database")
	}
	db, err := database.Open(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	event := "test-" + id
	_, err = db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'test', 100, now() - interval '1 minute', now() + interval '1 hour', 'published')`, event)
	if err != nil {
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
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity) VALUES ($1, 20, 20)`, event); err != nil {
		t.Fatal(err)
	}
	svc := Service{DB: db}
	var wg sync.WaitGroup
	out := make(chan Result, 200)
	errs := make(chan error, 200)
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			result, err := svc.Buy(ctx, fmt.Sprintf("user-%d", i), event, "key")
			if err != nil {
				errs <- err
				return
			}
			out <- result
		}(i)
	}
	wg.Wait()
	close(errs)
	close(out)
	for err := range errs {
		t.Errorf("purchase: %v", err)
	}
	var completed, soldOut int
	for result := range out {
		switch result.Status {
		case "completed":
			completed++
		case "sold_out":
			soldOut++
		default:
			t.Errorf("unexpected status %q", result.Status)
		}
	}
	if completed != 20 || soldOut != 180 {
		t.Errorf("completed=%d sold_out=%d", completed, soldOut)
	}
	var available, reserved, orders int
	if err := db.QueryRowContext(ctx, `SELECT available_quantity, reserved_quantity, (SELECT count(*) FROM flash_sale.orders WHERE event_id = $1) FROM flash_sale.inventories WHERE event_id = $1`, event).Scan(&available, &reserved, &orders); err != nil {
		t.Fatal(err)
	}
	if available != 0 || reserved != 20 || orders != 20 {
		t.Errorf("available=%d reserved=%d orders=%d", available, reserved, orders)
	}
	var user, original string
	if err := db.QueryRowContext(ctx, `SELECT user_id, id FROM flash_sale.orders WHERE event_id = $1 LIMIT 1`, event).Scan(&user, &original); err != nil {
		t.Fatal(err)
	}
	result, err := svc.Buy(ctx, user, event, "key")
	if err != nil || result.OrderID != original || result.Status != "completed" {
		t.Errorf("retry: result=%+v err=%v", result, err)
	}
	otherEvent := event + "-other"
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'other', 100, now() - interval '1 minute', now() + interval '1 hour', 'published')`, otherEvent); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := db.ExecContext(cleanupCtx, `DELETE FROM flash_sale.sale_events WHERE id = $1`, otherEvent); err != nil {
			t.Errorf("cleanup other event: %v", err)
		}
	})
	if _, err := svc.Buy(ctx, user, otherEvent, "key"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Errorf("different event with same key: %v", err)
	}
	if _, err := svc.Buy(ctx, user, event+"-missing", "key"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Errorf("nonexistent event with same key: %v", err)
	}
	// Failed inventory checks must roll back the request and order together.
	if _, err := svc.Buy(ctx, "rollback-user", otherEvent, "retry-key"); err == nil {
		t.Error("purchase without inventory unexpectedly succeeded")
	}
	var requests, otherOrders int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM flash_sale.purchase_requests WHERE event_id = $1), (SELECT count(*) FROM flash_sale.orders WHERE event_id = $1)`, otherEvent).Scan(&requests, &otherOrders); err != nil {
		t.Fatal(err)
	}
	if requests != 0 || otherOrders != 0 {
		t.Errorf("rollback left requests=%d orders=%d", requests, otherOrders)
	}
}
