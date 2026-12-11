package purchase

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/reconciliation"
)

func TestInventoryMovementsAndRollback(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to a disposable database")
	}
	db, err := database.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatalf("repeated migration: %v", err)
	}
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	event := "movement-test-" + id
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'movement', 100, now() - interval '1 minute', now() + interval '1 hour', 'published')`, event); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		for _, q := range []string{`DELETE FROM flash_sale.purchase_requests WHERE event_id=$1`, `DELETE FROM flash_sale.inventory_movements WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id=$1)`, `DELETE FROM flash_sale.local_payment_receipts WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.orders WHERE event_id=$1`, `DELETE FROM flash_sale.inventory_baselines WHERE event_id = $1`, `DELETE FROM flash_sale.inventories WHERE event_id=$1`, `DELETE FROM flash_sale.sale_events WHERE id=$1`} {
			if _, err := db.ExecContext(cleanupCtx, q, event); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity) VALUES ($1, 3, 3)`, event); err != nil {
		t.Fatal(err)
	}
	service := Service{DB: db}
	buy := func(user string) string {
		result, err := service.Buy(ctx, user, event, "key")
		if err != nil || result.Status != "completed" {
			t.Fatalf("buy user=%s result=%+v err=%v", user, result, err)
		}
		return result.OrderID
	}
	paid := buy("paid")
	expired := buy("expired")
	fault := buy("fault")
	if err := service.PayLocal(ctx, "paid", paid); err != nil {
		t.Fatal(err)
	}
	if err := service.PayLocal(ctx, "paid", paid); err != nil {
		t.Fatalf("repeat payment: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE flash_sale.orders SET created_at=now()-interval '30 minutes', expires_at=now()-interval '15 minutes' WHERE id=$1`, expired); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := service.ExpireBatch(ctx, 100); errs <- err }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("expiry: %v", err)
		}
	}
	for _, tc := range []struct {
		order, action string
		want          int
	}{
		{paid, "reserve", 1}, {paid, "confirm", 1}, {paid, "release", 0},
		{expired, "reserve", 1}, {expired, "confirm", 0}, {expired, "release", 1},
		{fault, "reserve", 1},
	} {
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flash_sale.inventory_movements WHERE order_id=$1 AND action=$2`, tc.order, tc.action).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != tc.want {
			t.Errorf("order=%s action=%s count=%d want=%d", tc.order, tc.action, count, tc.want)
		}
	}
	report, err := reconciliation.Inventory(ctx, db, event)
	if err != nil || report.Total != 1 || report.Issues != 0 || report.Items[0].Status != "match" || report.Items[0].Movements.Reserved != 3 || report.Items[0].Movements.Confirmed != 1 || report.Items[0].Movements.Released != 1 {
		t.Fatalf("reconciliation result=%+v err=%v", report, err)
	}
	// Inject a duplicate movement so the final insert fails after status/stock updates.
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventory_movements (order_id, action) VALUES ($1,'confirm')`, fault); err != nil {
		t.Fatal(err)
	}
	report, err = reconciliation.Inventory(ctx, db, event)
	if err != nil || report.Issues != 1 || report.Items[0].Status != "mismatch" {
		t.Fatalf("tampered reconciliation result=%+v err=%v", report, err)
	}
	if err := service.PayLocal(ctx, "fault", fault); err == nil {
		t.Fatal("expected movement insertion failure")
	}
	var status string
	var available, reserved, confirmed int
	if err := db.QueryRowContext(ctx, `SELECT o.status, i.available_quantity, i.reserved_quantity, i.confirmed_quantity FROM flash_sale.orders o JOIN flash_sale.inventories i ON i.event_id=o.event_id WHERE o.id=$1`, fault).Scan(&status, &available, &reserved, &confirmed); err != nil {
		t.Fatal(err)
	}
	if status != "pending_payment" || available != 1 || reserved != 1 || confirmed != 1 {
		t.Fatalf("failed movement left status=%s available=%d reserved=%d confirmed=%d", status, available, reserved, confirmed)
	}
	if _, err := db.ExecContext(ctx, `UPDATE flash_sale.orders SET created_at=now()-interval '30 minutes', expires_at=now()-interval '15 minutes' WHERE id=$1`, fault); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventory_movements (order_id, action) VALUES ($1,'release')`, fault); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ExpireBatch(ctx, 100); err == nil {
		t.Fatal("expected release movement insertion failure")
	}
	if err := db.QueryRowContext(ctx, `SELECT o.status, i.available_quantity, i.reserved_quantity, i.confirmed_quantity FROM flash_sale.orders o JOIN flash_sale.inventories i ON i.event_id=o.event_id WHERE o.id=$1`, fault).Scan(&status, &available, &reserved, &confirmed); err != nil {
		t.Fatal(err)
	}
	if status != "pending_payment" || available != 1 || reserved != 1 || confirmed != 1 {
		t.Fatalf("failed release left status=%s available=%d reserved=%d confirmed=%d", status, available, reserved, confirmed)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM flash_sale.inventory_baselines WHERE event_id=$1`, event); err != nil {
		t.Fatal(err)
	}
	report, err = reconciliation.Inventory(ctx, db, event)
	if err != nil || report.Issues != 1 || report.Items[0].Status != "missing_baseline" || report.Items[0].Expected != nil {
		t.Fatalf("missing baseline result=%+v err=%v", report, err)
	}
}
