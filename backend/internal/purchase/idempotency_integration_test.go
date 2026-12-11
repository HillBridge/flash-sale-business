package purchase

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
)

func TestConcurrentKeyConflictWithMissingEvent(t *testing.T) {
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
	event := "idem-test-" + id
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id,product_name,price_fen,starts_at,ends_at,status) VALUES ($1,'idem',100,now()-interval '1 minute',now()+interval '1 hour','published')`, event); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		for _, q := range []string{`DELETE FROM flash_sale.purchase_requests WHERE event_id=$1`, `DELETE FROM flash_sale.inventory_movements WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id=$1)`, `DELETE FROM flash_sale.local_payment_receipts WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.orders WHERE event_id=$1`, `DELETE FROM flash_sale.inventory_baselines WHERE event_id=$1`, `DELETE FROM flash_sale.inventories WHERE event_id=$1`, `DELETE FROM flash_sale.sale_events WHERE id=$1`} {
			if _, err := db.ExecContext(cleanupCtx, q, event); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id,initial_quantity,available_quantity) VALUES ($1,1,1)`, event); err != nil {
		t.Fatal(err)
	}
	newClient := func(appName string) *Service {
		parsed, err := url.Parse(dsn)
		if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
			t.Fatal("TEST_DATABASE_URL must be a PostgreSQL URL")
		}
		query := parsed.Query()
		query.Set("application_name", appName)
		parsed.RawQuery = query.Encode()
		conn, err := database.Open(parsed.String())
		if err != nil {
			t.Fatal(err)
		}
		conn.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = conn.Close() })
		return &Service{DB: conn}
	}
	name1, name2 := "idem-a-"+id, "idem-b-"+id
	first, second := newClient(name1), newClient(name2)
	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	var ignored string
	if err := lock.QueryRowContext(ctx, `SELECT event_id FROM flash_sale.inventories WHERE event_id=$1 FOR UPDATE`, event).Scan(&ignored); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		result Result
		err    error
	}
	firstDone, secondDone := make(chan answer, 1), make(chan answer, 1)
	go func() { result, err := first.Buy(ctx, "user", event, "key"); firstDone <- answer{result, err} }()
	waitForLock := func(appName string, done <-chan answer) {
		for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
			var waiting bool
			if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE application_name=$1 AND wait_event_type='Lock' AND state='active')`, appName).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				return
			}
			select {
			case answer := <-done:
				t.Fatalf("request %s ended before waiting: %+v", appName, answer)
			case <-time.After(20 * time.Millisecond):
			}
		}
		t.Fatalf("request %s did not wait for lock", appName)
	}
	waitForLock(name1, firstDone)
	go func() {
		result, err := second.Buy(ctx, "user", event+"-nonexistent", "key")
		secondDone <- answer{result, err}
	}()
	waitForLock(name2, secondDone)
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	a := <-firstDone
	b := <-secondDone
	if a.err != nil || a.result.Status != "completed" || a.result.OrderID == "" {
		t.Fatalf("first: %+v", a)
	}
	if !errors.Is(b.err, ErrIdempotencyConflict) {
		t.Fatalf("second: %+v", b)
	}
	var available, reserved, orders int
	if err := db.QueryRowContext(ctx, `SELECT available_quantity,reserved_quantity,(SELECT count(*) FROM flash_sale.orders WHERE event_id=$1) FROM flash_sale.inventories WHERE event_id=$1`, event).Scan(&available, &reserved, &orders); err != nil {
		t.Fatal(err)
	}
	if available != 0 || reserved != 1 || orders != 1 {
		t.Fatalf("available=%d reserved=%d orders=%d", available, reserved, orders)
	}
}
