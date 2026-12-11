package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
)

func TestHTTPOverloadWithPostgres(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL to a disposable database")
	}
	db, err := database.Open(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	event := "overload-test-" + hex.EncodeToString(random[:])
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'test', 100, now() - interval '1 minute', now() + interval '1 hour', 'published')`, event); err != nil {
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
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	blocked := buyerFunc(func(ctx context.Context, u, e, k string) (purchase.Result, error) {
		entered <- struct{}{}
		select {
		case <-release:
			return service.Buy(ctx, u, e, k)
		case <-ctx.Done():
			return purchase.Result{}, ctx.Err()
		}
	})
	h := NewLocalHandler(nil, NewLimitedBuyer(blocked, 4), service, service, service, service)
	testServer := httptest.NewServer(h)
	t.Cleanup(testServer.Close)
	t.Cleanup(unblock)
	send := func(user string) (*http.Response, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, testServer.URL+"/api/v1/orders", strings.NewReader(fmt.Sprintf(`{"event_id":%q}`, event)))
		if err != nil {
			return nil, err
		}
		r.Header.Set("X-Local-User", user)
		r.Header.Set("Idempotency-Key", "same-key")
		return testServer.Client().Do(r)
	}
	results := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func(i int) {
			resp, err := send(fmt.Sprintf("user-%d", i))
			if err != nil {
				results <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				results <- fmt.Errorf("admitted response: %d", resp.StatusCode)
				return
			}
			results <- nil
		}(i)
	}
	for i := 0; i < 4; i++ {
		select {
		case <-entered:
		case <-ctx.Done():
			unblock()
			t.Fatal("admitted requests did not enter")
		}
	}
	resp, err := send("rejected-user")
	if err != nil {
		unblock()
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Errorf("overload status=%d retry-after=%q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	resp.Body.Close()
	unblock()
	for i := 0; i < 4; i++ {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	var available, reserved, orders, rejectedRecords int
	if err := db.QueryRowContext(ctx, `SELECT available_quantity, reserved_quantity, (SELECT count(*) FROM flash_sale.orders WHERE event_id = $1), (SELECT count(*) FROM flash_sale.purchase_requests WHERE event_id = $1 AND user_id = 'rejected-user') FROM flash_sale.inventories WHERE event_id = $1`, event).Scan(&available, &reserved, &orders, &rejectedRecords); err != nil {
		t.Fatal(err)
	}
	if available != 6 || reserved != 4 || orders != 4 || rejectedRecords != 0 {
		t.Errorf("available=%d reserved=%d orders=%d rejected_records=%d", available, reserved, orders, rejectedRecords)
	}
	// The rejected request can retry safely with the same user and key.
	resp, err = send("rejected-user")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("retry status=%d", resp.StatusCode)
	}
}
