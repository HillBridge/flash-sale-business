package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/observability"
	"flash-sale/backend/internal/purchase"
	"flash-sale/backend/internal/reconciliation"
)

// Fixed-concurrency local HTTP test; the request total is not an arrival rate.
func TestHTTPStress(t *testing.T) {
	if os.Getenv("FLASH_SALE_STRESS") != "1" {
		t.Skip("set FLASH_SALE_STRESS=1")
	}
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TEST_DATABASE_URL must point to a disposable database")
	}
	db, err := database.Open(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	event := "http-stress-" + hex.EncodeToString(random[:])
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'stress', 100, now() - interval '1 minute', now() + interval '1 hour', 'published')`, event); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		for _, q := range []string{`DELETE FROM flash_sale.purchase_requests WHERE event_id = $1`, `DELETE FROM flash_sale.inventory_movements WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.local_payment_receipts WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.orders WHERE event_id = $1`, `DELETE FROM flash_sale.inventory_baselines WHERE event_id = $1`, `DELETE FROM flash_sale.inventories WHERE event_id = $1`, `DELETE FROM flash_sale.sale_events WHERE id = $1`} {
			if _, err := db.ExecContext(cleanupCtx, q, event); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	const total, stock, workers, limit = 10000, 100, 100, 32
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity) VALUES ($1, $2, $2)`, event, stock); err != nil {
		t.Fatal(err)
	}
	service := purchase.Service{DB: db}
	observer := observability.New(slog.New(slog.NewJSONHandler(io.Discard, nil)), db)
	h := observer.Middleware(NewLocalHandler(nil, NewLimitedBuyer(service, limit), service, service, service, service))
	testServer := httptest.NewServer(h)
	t.Cleanup(testServer.Close)
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext, MaxIdleConns: 200, MaxIdleConnsPerHost: workers, MaxConnsPerHost: workers, IdleConnTimeout: 30 * time.Second}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	type result struct {
		status   string
		retries  int
		duration time.Duration
		err      error
	}
	jobs := make(chan int)
	results := make(chan result, total)
	var wg sync.WaitGroup
	var newConnections, reusedConnections atomic.Int64
	poolBefore := db.Stats()
	started := time.Now()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				start := time.Now()
				var item result
				for attempt := 0; attempt < 100; attempt++ {
					trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
						if info.Reused {
							reusedConnections.Add(1)
						} else {
							newConnections.Add(1)
						}
					}}
					requestContext := httptrace.WithClientTrace(ctx, trace)
					req, err := http.NewRequestWithContext(requestContext, http.MethodPost, testServer.URL+"/api/v1/orders", strings.NewReader(fmt.Sprintf(`{"event_id":%q}`, event)))
					if err != nil {
						item.err = err
						break
					}
					req.Header.Set("X-Local-User", fmt.Sprintf("%s-user-%d", event, job))
					req.Header.Set("Idempotency-Key", "stress-key")
					resp, err := client.Do(req)
					if err != nil {
						item.err = err
						break
					}
					var body struct {
						Status string `json:"status"`
					}
					err = json.NewDecoder(resp.Body).Decode(&body)
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					if err != nil {
						item.err = err
						break
					}
					if resp.StatusCode == http.StatusServiceUnavailable {
						item.retries++
						// Respect the service's one-second Retry-After and stagger clients.
						select {
						case <-ctx.Done():
							item.err = ctx.Err()
						case <-time.After(time.Second + time.Duration(job%100)*time.Millisecond):
						}
						if item.err != nil {
							break
						}
						continue
					}
					if resp.StatusCode == http.StatusOK && body.Status == "completed" {
						item.status = "completed"
						break
					}
					if resp.StatusCode == http.StatusConflict && body.Status == "sold_out" {
						item.status = "sold_out"
						break
					}
					item.err = fmt.Errorf("unexpected response: %d %s", resp.StatusCode, body.Status)
					break
				}
				if item.status == "" && item.err == nil {
					item.err = fmt.Errorf("retry limit reached")
				}
				item.duration = time.Since(start)
				results <- item
			}
		}()
	}
	for i := 0; i < total; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	elapsed := time.Since(started)
	close(results)
	var completed, soldOut, retries, failures int
	latencies := make([]time.Duration, 0, total)
	for item := range results {
		latencies = append(latencies, item.duration)
		retries += item.retries
		if item.err != nil {
			failures++
			if failures <= 3 {
				t.Logf("error: %v", item.err)
			}
			continue
		}
		if item.status == "completed" {
			completed++
		} else if item.status == "sold_out" {
			soldOut++
		}
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	var available, reserved, confirmed, orders, requests, movements int
	if err := db.QueryRowContext(ctx, `SELECT available_quantity, reserved_quantity, confirmed_quantity, (SELECT count(*) FROM flash_sale.orders WHERE event_id=$1), (SELECT count(*) FROM flash_sale.purchase_requests WHERE event_id=$1), (SELECT count(*) FROM flash_sale.inventory_movements m JOIN flash_sale.orders o ON o.id=m.order_id WHERE o.event_id=$1 AND m.action='reserve') FROM flash_sale.inventories WHERE event_id=$1`, event).Scan(&available, &reserved, &confirmed, &orders, &requests, &movements); err != nil {
		t.Fatal(err)
	}
	poolAfter := db.Stats()
	t.Logf("environment: Go=%s OS=%s arch=%s GOMAXPROCS=%d DB max connections=%d", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.GOMAXPROCS(0), poolAfter.MaxOpenConnections)
	t.Logf("HTTP workload: %d logical requests, %d workers, in-flight limit=%d, stock=%d, elapsed=%s, average logical requests/s=%.1f", total, workers, limit, stock, elapsed.Round(time.Millisecond), float64(total)/elapsed.Seconds())
	t.Logf("outcomes: success=%d sold_out=%d errors=%d overload_retries=%d; available=%d reserved=%d confirmed=%d orders=%d records=%d reserve_movements=%d", completed, soldOut, failures, retries, available, reserved, confirmed, orders, requests, movements)
	t.Logf("HTTP connections: new=%d reused=%d", newConnections.Load(), reusedConnections.Load())
	var observed uint64
	for _, metric := range observer.Snapshot().HTTP {
		if metric.Route == "/api/v1/orders" {
			observed += metric.Count
		}
	}
	t.Logf("instrumented HTTP requests observed=%d; JSON logs written to io.Discard", observed)
	t.Logf("end-to-end including retries: p95=%s p99=%s; DB pool waits=%d cumulative=%s", latencies[total*95/100-1].Round(time.Millisecond), latencies[total*99/100-1].Round(time.Millisecond), poolAfter.WaitCount-poolBefore.WaitCount, (poolAfter.WaitDuration - poolBefore.WaitDuration).Round(time.Millisecond))
	if completed != stock || soldOut != total-stock || failures != 0 || available != 0 || reserved != stock || confirmed != 0 || orders != stock || requests != total || movements != stock {
		t.Fatal("purchase or inventory invariant mismatch")
	}
	if observed != uint64(total+retries) {
		t.Fatalf("metrics counted %d requests, expected %d", observed, total+retries)
	}
	report, err := reconciliation.Inventory(ctx, db, event)
	if err != nil || report.Total != 1 || report.Issues != 0 {
		t.Fatalf("inventory reconciliation report=%+v error=%v", report, err)
	}
}
