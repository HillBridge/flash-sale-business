package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/purchase"
)

func recoveryFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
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
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		t.Fatal(err)
	}
	event := "http-recovery-" + hex.EncodeToString(token[:])
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'recovery', 100, now()-interval '1 minute', now()+interval '1 hour', 'published')`, event); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, q := range []string{`DELETE FROM flash_sale.purchase_requests WHERE event_id=$1`, `DELETE FROM flash_sale.inventory_movements WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id=$1)`, `DELETE FROM flash_sale.local_payment_receipts WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.orders WHERE event_id=$1`, `DELETE FROM flash_sale.inventory_baselines WHERE event_id=$1`, `DELETE FROM flash_sale.inventories WHERE event_id=$1`, `DELETE FROM flash_sale.sale_events WHERE id=$1`} {
			if _, err := db.ExecContext(ctx, q, event); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id,initial_quantity,available_quantity) VALUES ($1,1,1)`, event); err != nil {
		t.Fatal(err)
	}
	return db, event
}

func TestResponseLostAfterCommitRetriesSameOrder(t *testing.T) {
	db, event := recoveryFixture(t)
	svc := purchase.Service{DB: db}
	h := NewLocalHandler(nil, svc, svc, svc, svc, svc)
	committed := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Drop") != "1" {
			h.ServeHTTP(w, r)
			return
		}
		recorded := httptest.NewRecorder()
		h.ServeHTTP(recorded, r)
		var result struct {
			Status  string `json:"status"`
			OrderID string `json:"order_id"`
		}
		if err := json.Unmarshal(recorded.Body.Bytes(), &result); err != nil || recorded.Code != http.StatusOK || result.OrderID == "" {
			committed <- ""
			return
		}
		committed <- result.OrderID
		panic(http.ErrAbortHandler) // Drop the response after the business handler commits.
	}))
	t.Cleanup(server.Close)
	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	send := func(drop bool) (*http.Response, error) {
		req, err := http.NewRequest(http.MethodPost, server.URL+"/api/v1/orders", bytes.NewReader([]byte(fmt.Sprintf(`{"event_id":%q}`, event))))
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Local-User", "lost-user")
		req.Header.Set("Idempotency-Key", "original-key")
		if drop {
			req.Header.Set("X-Test-Drop", "1")
		}
		return client.Do(req)
	}
	resp, err := send(true)
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected response to be lost")
	}
	var firstID string
	select {
	case firstID = <-committed:
	case <-time.After(5 * time.Second):
		t.Fatal("business handler did not commit")
	}
	if firstID == "" {
		t.Fatal("business handler failed to create order")
	}
	resp, err = send(false)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var replay struct {
		Status  string `json:"status"`
		OrderID string `json:"order_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&replay); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || replay.Status != "completed" || replay.OrderID != firstID {
		t.Fatalf("replay status=%d result=%+v", resp.StatusCode, replay)
	}
	var available, reserved, orders, movements int
	if err := db.QueryRow(`SELECT available_quantity,reserved_quantity,(SELECT count(*) FROM flash_sale.orders WHERE event_id=$1),(SELECT count(*) FROM flash_sale.inventory_movements m JOIN flash_sale.orders o ON o.id=m.order_id WHERE o.event_id=$1 AND m.action='reserve') FROM flash_sale.inventories WHERE event_id=$1`, event).Scan(&available, &reserved, &orders, &movements); err != nil {
		t.Fatal(err)
	}
	if available != 0 || reserved != 1 || orders != 1 || movements != 1 {
		t.Fatalf("available=%d reserved=%d orders=%d movements=%d", available, reserved, orders, movements)
	}
}

func TestClosedDatabaseHandleFailsAndFreshHandleRecovers(t *testing.T) {
	db, event := recoveryFixture(t)
	offline, err := database.Open(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	if err := offline.Close(); err != nil {
		t.Fatal(err)
	}
	broken := purchase.Service{DB: offline}
	brokenHandler := NewLocalHandler(func(ctx context.Context) error { return database.CheckReady(ctx, offline) }, broken, broken, broken, broken, broken)
	ready := httptest.NewRecorder()
	brokenHandler.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	if ready.Code != http.StatusServiceUnavailable {
		t.Fatalf("readiness status=%d", ready.Code)
	}
	makeRequest := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/orders", bytes.NewReader([]byte(fmt.Sprintf(`{"event_id":%q}`, event))))
		r.Header.Set("X-Local-User", "outage-user")
		r.Header.Set("Idempotency-Key", "original-key")
		return r
	}
	failed := httptest.NewRecorder()
	brokenHandler.ServeHTTP(failed, makeRequest())
	if failed.Code != http.StatusServiceUnavailable {
		t.Fatalf("outage purchase status=%d", failed.Code)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM flash_sale.purchase_requests WHERE event_id=$1`, event).Scan(&count); err != nil || count != 0 {
		t.Fatalf("request records=%d err=%v", count, err)
	}
	svc := purchase.Service{DB: db}
	recovered := NewLocalHandler(nil, svc, svc, svc, svc, svc)
	response := httptest.NewRecorder()
	recovered.ServeHTTP(response, makeRequest())
	if response.Code != http.StatusOK {
		t.Fatalf("retry status=%d body=%s", response.Code, response.Body.String())
	}
}
