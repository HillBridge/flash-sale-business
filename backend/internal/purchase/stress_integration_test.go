package purchase

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/reconciliation"
)

// This is a fixed-concurrency service/database correctness test, not an HTTP
// load test or a measurement of production capacity.
func TestTenThousandPurchases(t *testing.T) {
	if os.Getenv("FLASH_SALE_STRESS") != "1" {
		t.Skip("set FLASH_SALE_STRESS=1 to run the stress scenario")
	}
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TEST_DATABASE_URL must point to a disposable test database")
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
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	event := "stress-test-" + id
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
	const total, stock, workers = 10000, 100, 100
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity) VALUES ($1, $2, $2)`, event, stock); err != nil {
		t.Fatal(err)
	}
	var pgVersion string
	if err := db.QueryRowContext(ctx, `SHOW server_version`).Scan(&pgVersion); err != nil {
		t.Fatal(err)
	}
	svc := Service{DB: db}
	type response struct {
		status   string
		duration time.Duration
		err      error
	}
	jobs := make(chan int)
	results := make(chan response, total)
	var wg sync.WaitGroup
	statsBefore := db.Stats()
	start := time.Now()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				started := time.Now()
				result, err := svc.Buy(ctx, fmt.Sprintf("%s-user-%d", event, job), event, "stress-key")
				results <- response{result.Status, time.Since(started), err}
			}
		}()
	}
	for i := 0; i < total; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	elapsed := time.Since(start)
	close(results)
	var completed, soldOut, failures int
	latencies := make([]time.Duration, 0, total)
	for r := range results {
		latencies = append(latencies, r.duration)
		if r.err != nil {
			failures++
			if failures <= 3 {
				t.Logf("request error: %v", r.err)
			}
			continue
		}
		switch r.status {
		case "completed":
			completed++
		case "sold_out":
			soldOut++
		default:
			failures++
			t.Logf("unexpected status: %q", r.status)
		}
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	var available, reserved, confirmed, orders, requests, movements int
	err = db.QueryRowContext(ctx, `SELECT available_quantity, reserved_quantity, confirmed_quantity, (SELECT count(*) FROM flash_sale.orders WHERE event_id = $1), (SELECT count(*) FROM flash_sale.purchase_requests WHERE event_id = $1), (SELECT count(*) FROM flash_sale.inventory_movements m JOIN flash_sale.orders o ON o.id=m.order_id WHERE o.event_id=$1 AND m.action='reserve') FROM flash_sale.inventories WHERE event_id = $1`, event).Scan(&available, &reserved, &confirmed, &orders, &requests, &movements)
	if err != nil {
		t.Fatal(err)
	}
	statsAfter := db.Stats()
	t.Logf("environment: Go=%s OS=%s architecture=%s GOMAXPROCS=%d PostgreSQL=%s DB max connections=%d", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.GOMAXPROCS(0), pgVersion, statsAfter.MaxOpenConnections)
	t.Logf("workload: %d requests, %d concurrent workers, stock=%d, elapsed=%s, average throughput=%.1f requests/s", total, workers, stock, elapsed.Round(time.Millisecond), float64(total)/elapsed.Seconds())
	t.Logf("latency: p95=%s p99=%s; DB pool waits=%d total wait=%s", latencies[total*95/100-1].Round(time.Millisecond), latencies[total*99/100-1].Round(time.Millisecond), statsAfter.WaitCount-statsBefore.WaitCount, (statsAfter.WaitDuration - statsBefore.WaitDuration).Round(time.Millisecond))
	t.Logf("results: success=%d sold_out=%d errors=%d; available=%d reserved=%d confirmed=%d orders=%d request_records=%d reserve_movements=%d", completed, soldOut, failures, available, reserved, confirmed, orders, requests, movements)
	if completed != stock || soldOut != total-stock || failures != 0 || available != 0 || reserved != stock || confirmed != 0 || orders != stock || requests != total || movements != stock {
		t.Fatal("purchase results or inventory invariants do not match")
	}
	report, err := reconciliation.Inventory(ctx, db, event)
	if err != nil || report.Total != 1 || report.Issues != 0 {
		t.Fatalf("inventory reconciliation report=%+v error=%v", report, err)
	}
}
