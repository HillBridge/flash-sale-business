package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"flash-sale/backend/internal/purchase"
)

func TestLocalReceiptFailureRollsBackPayment(t *testing.T) {
	db, event := recoveryFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	svc := purchase.Service{DB: db}
	order, err := svc.Buy(ctx, "receipt-fault-user", event, "key")
	if err != nil {
		t.Fatal(err)
	}
	// Inject an inconsistent duplicate receipt so the insert fails after the
	// order, inventory and movement updates have been attempted.
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.local_payment_receipts (id,order_id,amount_fen,currency) VALUES ('injected-'||$1,$1,100,'CNY')`, order.OrderID); err != nil {
		t.Fatal(err)
	}
	if err := svc.PayLocal(ctx, "receipt-fault-user", order.OrderID); err == nil {
		t.Fatal("expected duplicate local receipt failure")
	}
	var status string
	var available, reserved, confirmed, confirmMovements int
	if err := db.QueryRowContext(ctx, `SELECT o.status,i.available_quantity,i.reserved_quantity,i.confirmed_quantity,(SELECT count(*) FROM flash_sale.inventory_movements WHERE order_id=o.id AND action='confirm') FROM flash_sale.orders o JOIN flash_sale.inventories i ON i.event_id=o.event_id WHERE o.id=$1`, order.OrderID).Scan(&status, &available, &reserved, &confirmed, &confirmMovements); err != nil {
		t.Fatal(err)
	}
	if status != "pending_payment" || available != 0 || reserved != 1 || confirmed != 0 || confirmMovements != 0 {
		t.Fatalf("status=%s available=%d reserved=%d confirmed=%d confirm_movements=%d", status, available, reserved, confirmed, confirmMovements)
	}
}

func TestLegacyPaidOrderDoesNotGetInventedReceipt(t *testing.T) {
	db, event := recoveryFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	svc := purchase.Service{DB: db}
	order, err := svc.Buy(ctx, "legacy-paid-user", event, "key")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE flash_sale.orders SET status='paid' WHERE id=$1`, order.OrderID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE flash_sale.inventories SET reserved_quantity=0,confirmed_quantity=1 WHERE event_id=$1`, event); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := svc.PayLocal(ctx, "legacy-paid-user", order.OrderID); err != nil {
		t.Fatal(err)
	}
	receipt, err := svc.GetLocalReceipt(ctx, "legacy-paid-user", order.OrderID)
	if err != nil || receipt.State != "not_recorded" || receipt.OrderStatus != "paid" || receipt.ID != "" {
		t.Fatalf("legacy receipt=%+v err=%v", receipt, err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flash_sale.local_payment_receipts WHERE order_id=$1`, order.OrderID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("legacy receipts=%d err=%v", count, err)
	}
}

func TestLocalPaymentResponseLostDoesNotDuplicateReceipt(t *testing.T) {
	db, event := recoveryFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	svc := purchase.Service{DB: db}
	order, err := svc.Buy(ctx, "payment-response-loss-user", event, "key")
	if err != nil {
		t.Fatal(err)
	}
	h := NewLocalHandler(nil, svc, svc, svc, svc, svc)
	committed := make(chan bool, 1)
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Drop") != "1" {
			h.ServeHTTP(w, r)
			return
		}
		recorded := httptest.NewRecorder()
		h.ServeHTTP(recorded, r)
		committed <- recorded.Code == http.StatusOK
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(testServer.Close)
	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	send := func(drop bool) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, testServer.URL+"/api/v1/orders/"+order.OrderID+"/test-pay", nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Local-User", "payment-response-loss-user")
		if drop {
			req.Header.Set("X-Test-Drop", "1")
		}
		return client.Do(req)
	}
	resp, err := send(true)
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected payment response loss")
	}
	select {
	case ok := <-committed:
		if !ok {
			t.Fatal("payment did not commit")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	first, err := svc.GetLocalReceipt(ctx, "payment-response-loss-user", order.OrderID)
	if err != nil || first.State != "recorded" || first.ID == "" {
		t.Fatalf("first receipt=%+v err=%v", first, err)
	}
	resp, err = send(false)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("retry status=%d", resp.StatusCode)
	}
	again, err := svc.GetLocalReceipt(ctx, "payment-response-loss-user", order.OrderID)
	if err != nil || again.ID != first.ID {
		t.Fatalf("receipt changed: first=%+v again=%+v err=%v", first, again, err)
	}
	var receipts, movements, confirmed int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM flash_sale.local_payment_receipts WHERE order_id=$1),(SELECT count(*) FROM flash_sale.inventory_movements WHERE order_id=$1 AND action='confirm'),(SELECT confirmed_quantity FROM flash_sale.inventories WHERE event_id=$2)`, order.OrderID, event).Scan(&receipts, &movements, &confirmed); err != nil {
		t.Fatal(err)
	}
	if receipts != 1 || movements != 1 || confirmed != 1 {
		t.Fatalf("receipts=%d confirm_movements=%d confirmed=%d", receipts, movements, confirmed)
	}
}
