package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/purchase"
	"flash-sale/backend/internal/reconciliation"
)

func TestPurchaseHTTPWithPostgres(t *testing.T) {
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
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	event := "http-test-" + hex.EncodeToString(random[:])
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'http test', 1000, now() - interval '1 minute', now() + interval '1 hour', 'published')`, event); err != nil {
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
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity) VALUES ($1, 10, 10)`, event); err != nil {
		t.Fatal(err)
	}
	service := purchase.Service{DB: db}
	h := NewLocalHandler(func(ctx context.Context) error { return database.CheckReady(ctx, db) }, service, service, service, service, service)
	eventResponse := httptest.NewRecorder()
	h.ServeHTTP(eventResponse, httptest.NewRequest(http.MethodGet, "/api/v1/sale-events/"+event, nil).WithContext(ctx))
	var eventData purchase.Event
	if eventResponse.Code != http.StatusOK {
		t.Fatalf("event status=%d body=%s", eventResponse.Code, eventResponse.Body.String())
	}
	if err := json.Unmarshal(eventResponse.Body.Bytes(), &eventData); err != nil {
		t.Fatal(err)
	}
	if eventData.ID != event || eventData.Status != "active" || eventData.AvailableQuantity != 10 || eventData.PriceFen != 1000 || eventData.Currency != "CNY" {
		t.Fatalf("event result: %+v", eventData)
	}
	type response struct {
		code            int
		status, orderID string
		err             error
	}
	doPurchase := func(key string) response {
		body := fmt.Sprintf(`{"event_id":%q}`, event)
		r := httptest.NewRequest(http.MethodPost, "/api/v1/orders", strings.NewReader(body)).WithContext(ctx)
		r.Header.Set("X-Local-User", "user-1")
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var got struct {
			Status  string `json:"status"`
			OrderID string `json:"order_id"`
		}
		err := json.Unmarshal(w.Body.Bytes(), &got)
		return response{w.Code, got.Status, got.OrderID, err}
	}
	var wg sync.WaitGroup
	results := make(chan response, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- doPurchase("same-key") }()
	}
	wg.Wait()
	close(results)
	var firstID string
	for got := range results {
		if got.err != nil || got.code != http.StatusOK || got.status != "completed" || got.orderID == "" {
			t.Errorf("purchase response: %+v", got)
			continue
		}
		if firstID == "" {
			firstID = got.orderID
		} else if got.orderID != firstID {
			t.Errorf("different order IDs: %s and %s", firstID, got.orderID)
		}
	}
	if firstID == "" {
		t.Fatal("no order created")
	}
	for _, tc := range []struct {
		user string
		want int
	}{{"user-1", http.StatusOK}, {"other-user", http.StatusNotFound}} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/purchase-requests", nil).WithContext(ctx)
		r.Header.Set("X-Local-User", tc.user)
		r.Header.Set("Idempotency-Key", "same-key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("request query user=%s status=%d body=%s", tc.user, w.Code, w.Body.String())
		}
		if tc.want == http.StatusOK {
			var result purchase.RequestResult
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.EventID != event || result.OrderID != firstID || result.Status != "completed" {
				t.Errorf("unexpected request result: %+v", result)
			}
		}
	}
	for _, tc := range []struct {
		user string
		want int
	}{{"user-1", http.StatusOK}, {"other-user", http.StatusNotFound}} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/orders/"+firstID, nil).WithContext(ctx)
		r.Header.Set("X-Local-User", tc.user)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("order query user=%s status=%d body=%s", tc.user, w.Code, w.Body.String())
		}
		if tc.want == http.StatusOK {
			var order purchase.Order
			if err := json.Unmarshal(w.Body.Bytes(), &order); err != nil {
				t.Fatal(err)
			}
			if order.ID != firstID || order.EventID != event || order.AmountFen != 1000 || order.Currency != "CNY" || order.Status != "pending_payment" || order.ExpiresAt.Sub(order.CreatedAt) != 15*time.Minute {
				t.Errorf("unexpected order: %+v", order)
			}
		}
	}
	got := doPurchase("different-key")
	if got.code != http.StatusConflict {
		t.Errorf("second purchase status = %d, want 409", got.code)
	}
	var available, reserved, orders int
	if err := db.QueryRowContext(ctx, `SELECT available_quantity, reserved_quantity, (SELECT count(*) FROM flash_sale.orders WHERE event_id = $1) FROM flash_sale.inventories WHERE event_id = $1`, event).Scan(&available, &reserved, &orders); err != nil {
		t.Fatal(err)
	}
	if available != 9 || reserved != 1 || orders != 1 {
		t.Errorf("available=%d reserved=%d orders=%d", available, reserved, orders)
	}
	readReceipt := func(user string) (int, purchase.LocalReceipt) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/orders/"+firstID+"/test-receipt", nil).WithContext(ctx)
		r.Header.Set("X-Local-User", user)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var receipt purchase.LocalReceipt
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
		}
		return w.Code, receipt
	}
	if code, receipt := readReceipt("user-1"); code != http.StatusOK || receipt.State != "not_recorded" || receipt.OrderStatus != "pending_payment" {
		t.Fatalf("unpaid receipt code=%d result=%+v", code, receipt)
	}
	if code, _ := readReceipt("other-user"); code != http.StatusNotFound {
		t.Fatalf("other user receipt code=%d", code)
	}
	pay := func(user string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/orders/"+firstID+"/test-pay", nil).WithContext(ctx)
		r.Header.Set("X-Local-User", user)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := pay("other-user"); code != http.StatusNotFound {
		t.Errorf("other user payment status = %d", code)
	}
	payResults := make(chan int, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); payResults <- pay("user-1") }()
	}
	wg.Wait()
	close(payResults)
	for code := range payResults {
		if code != http.StatusOK {
			t.Errorf("payment status = %d", code)
		}
	}
	var confirmed int
	var status string
	if err := db.QueryRowContext(ctx, `SELECT reserved_quantity, confirmed_quantity, (SELECT status FROM flash_sale.orders WHERE id = $2) FROM flash_sale.inventories WHERE event_id = $1`, event, firstID).Scan(&reserved, &confirmed, &status); err != nil {
		t.Fatal(err)
	}
	if reserved != 0 || confirmed != 1 || status != "paid" {
		t.Errorf("reserved=%d confirmed=%d status=%s", reserved, confirmed, status)
	}
	code, receipt := readReceipt("user-1")
	if code != http.StatusOK || receipt.State != "recorded" || receipt.ID == "" || receipt.AmountFen == nil || *receipt.AmountFen != 1000 || receipt.Currency != "CNY" || receipt.OrderStatus != "paid" || receipt.CreatedAt == nil {
		t.Fatalf("paid receipt code=%d result=%+v", code, receipt)
	}
	code, again := readReceipt("user-1")
	if code != http.StatusOK || again.ID != receipt.ID {
		t.Fatalf("receipt changed: first=%+v again=%+v", receipt, again)
	}
	var receiptCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flash_sale.local_payment_receipts WHERE order_id=$1`, firstID).Scan(&receiptCount); err != nil || receiptCount != 1 {
		t.Fatalf("receipt count=%d err=%v", receiptCount, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE flash_sale.local_payment_receipts SET amount_fen=amount_fen+1 WHERE order_id=$1`, firstID); err != nil {
		t.Fatal(err)
	}
	report, err := reconciliation.Inventory(ctx, db, event)
	if err != nil || report.Total != 1 || report.Issues != 1 || report.Items[0].ReceiptIssues != 1 || len(report.Items[0].ReceiptIssueSamples) != 1 || report.Items[0].ReceiptIssueSamples[0].Reason != "receipt_amount_or_currency_mismatch" {
		t.Fatalf("receipt reconciliation=%+v err=%v", report, err)
	}
}
