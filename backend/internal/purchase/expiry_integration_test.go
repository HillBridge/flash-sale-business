package purchase

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
)

func TestExpiryConcurrentAndIdempotent(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL to a disposable database")
	}
	db, err := database.Open(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	event := "expiry-test-" + id
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'expiry', 100, now() - interval '1 hour', now() + interval '1 hour', 'published')`, event); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		for _, q := range []string{`DELETE FROM flash_sale.inventory_movements WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.local_payment_receipts WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.orders WHERE event_id = $1`, `DELETE FROM flash_sale.inventory_baselines WHERE event_id = $1`, `DELETE FROM flash_sale.inventories WHERE event_id = $1`, `DELETE FROM flash_sale.sale_events WHERE id = $1`} {
			if _, err := db.ExecContext(cleanupCtx, q, event); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity, reserved_quantity, confirmed_quantity) VALUES ($1, 4, 0, 3, 1)`, event); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ suffix, status, created, expires string }{
		{"old1", "pending_payment", "-30 minutes", "-15 minutes"},
		{"old2", "pending_payment", "-30 minutes", "-15 minutes"},
		{"new", "pending_payment", "-1 minute", "14 minutes"},
		{"paid", "paid", "-30 minutes", "-15 minutes"},
	} {
		_, err := db.ExecContext(ctx, `INSERT INTO flash_sale.orders (id, event_id, user_id, status, amount_fen, created_at, expires_at) VALUES ($1, $2, $3, $4, 100, now() + $5::interval, now() + $6::interval)`, id+item.suffix, event, item.suffix, item.status, item.created, item.expires)
		if err != nil {
			t.Fatal(err)
		}
	}
	service := Service{DB: db}
	var wg sync.WaitGroup
	results := make(chan int, 2)
	errs := make(chan error, 2)
	payResult := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		payResult <- service.PayLocal(ctx, "old1", id+"old1")
	}()
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := service.ExpireBatch(ctx, 100)
			if err != nil {
				errs <- err
			}
			results <- n
		}()
	}
	wg.Wait()
	if err := <-payResult; !errors.Is(err, ErrPaymentUnavailable) {
		t.Errorf("expired order payment while expiring: %v", err)
	}
	close(results)
	close(errs)
	for err := range errs {
		t.Errorf("expiry: %v", err)
	}
	var total int
	for n := range results {
		total += n
	}
	if total != 2 {
		t.Errorf("expired=%d, want 2", total)
	}
	n, err := service.ExpireBatch(ctx, 100)
	if err != nil || n != 0 {
		t.Errorf("repeat: expired=%d err=%v", n, err)
	}
	var available, reserved, confirmed, cancelled, pending, paid int
	err = db.QueryRowContext(ctx, `SELECT available_quantity, reserved_quantity, confirmed_quantity, (SELECT count(*) FROM flash_sale.orders WHERE event_id = $1 AND status = 'cancelled'), (SELECT count(*) FROM flash_sale.orders WHERE event_id = $1 AND status = 'pending_payment'), (SELECT count(*) FROM flash_sale.orders WHERE event_id = $1 AND status = 'paid') FROM flash_sale.inventories WHERE event_id = $1`, event).Scan(&available, &reserved, &confirmed, &cancelled, &pending, &paid)
	if err != nil {
		t.Fatal(err)
	}
	if available != 2 || reserved != 1 || confirmed != 1 || cancelled != 2 || pending != 1 || paid != 1 {
		t.Errorf("inventory=%d,%d,%d orders=%d,%d,%d", available, reserved, confirmed, cancelled, pending, paid)
	}
}
