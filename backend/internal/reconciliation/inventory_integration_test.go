package reconciliation

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/purchase"
)

func TestWatermarkAndConcurrentSnapshots(t *testing.T) {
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
	event := fmt.Sprintf("reconcile-test-%d", time.Now().UnixNano())
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'reconcile', 100, now()-interval '1 minute', now()+interval '1 hour', 'published')`, event); err != nil {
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
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity) VALUES ($1, 40, 40)`, event); err != nil {
		t.Fatal(err)
	}
	svc := purchase.Service{DB: db}
	beforeUser := event + "-before"
	before, err := svc.Buy(ctx, beforeUser, event, "key")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a version-4 cutover after a preexisting reservation. The watermark
	// must exclude that historical movement while counting future transitions.
	if _, err := db.ExecContext(ctx, `UPDATE flash_sale.inventory_baselines b SET available_quantity=i.available_quantity, reserved_quantity=i.reserved_quantity, confirmed_quantity=i.confirmed_quantity, through_movement_id=(SELECT max(id) FROM flash_sale.inventory_movements) FROM flash_sale.inventories i WHERE b.event_id=$1 AND i.event_id=b.event_id`, event); err != nil {
		t.Fatal(err)
	}
	if err := svc.PayLocal(ctx, beforeUser, before.OrderID); err != nil {
		t.Fatal(err)
	}
	report, err := Inventory(ctx, db, event)
	if err != nil || report.Issues != 0 || report.Total != 1 || report.Items[0].Movements.Reserved != 0 || report.Items[0].Movements.Confirmed != 1 {
		t.Fatalf("watermark report=%+v err=%v", report, err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 30)
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			user := fmt.Sprintf("%s-user-%d", event, i)
			result, err := svc.Buy(ctx, user, event, "key")
			if err == nil && i%2 == 0 {
				err = svc.PayLocal(ctx, user, result.OrderID)
			}
			errs <- err
		}(i)
	}
	for i := 0; i < 50; i++ {
		report, err := Inventory(ctx, db, event)
		if err != nil || report.Total != 1 || report.Issues != 0 {
			t.Errorf("concurrent report=%+v err=%v", report, err)
			break
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("purchase: %v", err)
		}
	}
	report, err = Inventory(ctx, db, event)
	if err != nil || report.Issues != 0 || report.Items[0].Movements.Reserved != 30 || report.Items[0].Movements.Confirmed != 16 {
		t.Fatalf("final report=%+v err=%v", report, err)
	}
	// Swap two order states without changing any aggregate inventory values.
	// A quantity-only check would incorrectly report a match.
	var paidID, pendingID string
	if err := db.QueryRowContext(ctx, `SELECT (SELECT id FROM flash_sale.orders WHERE event_id=$1 AND status='paid' AND id<>$2 LIMIT 1), (SELECT id FROM flash_sale.orders WHERE event_id=$1 AND status='pending_payment' LIMIT 1)`, event, before.OrderID).Scan(&paidID, &pendingID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE flash_sale.orders SET status=CASE WHEN id=$1 THEN 'pending_payment' ELSE 'paid' END WHERE id IN ($1,$2)`, paidID, pendingID); err != nil {
		t.Fatal(err)
	}
	report, err = Inventory(ctx, db, event)
	if err != nil || report.Total != 1 || report.Issues != 1 || report.Items[0].Status != "mismatch" || report.Items[0].OrderIssues != 2 || report.Items[0].Expected == nil || *report.Items[0].Expected != report.Items[0].Actual {
		t.Fatalf("offsetting order anomalies report=%+v err=%v", report, err)
	}
	issueReasons := make(map[string]string)
	for _, issue := range report.Items[0].OrderIssueSamples {
		issueReasons[issue.OrderID] = issue.Reason
	}
	if issueReasons[paidID] != "confirmation_status_mismatch" || issueReasons[pendingID] != "missing_confirmation" {
		t.Fatalf("unexpected issue samples: %+v", report.Items[0].OrderIssueSamples)
	}
	if report.Items[0].ReceiptIssues != 1 || len(report.Items[0].ReceiptIssueSamples) != 1 || report.Items[0].ReceiptIssueSamples[0].OrderID != paidID || report.Items[0].ReceiptIssueSamples[0].Reason != "receipt_order_status_mismatch" {
		t.Fatalf("receipt anomalies: %+v", report.Items[0].ReceiptIssueSamples)
	}
	if _, err := db.ExecContext(ctx, `UPDATE flash_sale.orders SET status=CASE WHEN status='paid' THEN 'pending_payment' ELSE 'paid' END WHERE event_id=$1 AND id<>$2`, event, before.OrderID); err != nil {
		t.Fatal(err)
	}
	report, err = Inventory(ctx, db, event)
	if err != nil || report.Items[0].OrderIssues != 28 || len(report.Items[0].OrderIssueSamples) != 20 || report.Items[0].ReceiptIssues != 14 {
		t.Fatalf("bounded issue samples report=%+v err=%v", report, err)
	}
}
