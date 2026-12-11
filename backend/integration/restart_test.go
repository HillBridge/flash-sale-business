package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
)

func TestCommittedPurchaseSurvivesProcessRestart(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to a disposable database")
	}
	db, err := database.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		t.Fatal(err)
	}
	event := "restart-test-" + hex.EncodeToString(token[:])
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'restart', 100, now() - interval '1 minute', now() + interval '1 hour', 'published')`, event); err != nil {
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
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity) VALUES ($1, 1, 1)`, event); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "flash-sale-server")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "../cmd/server")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, output)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	base := "http://" + addr
	client := &http.Client{Timeout: 10 * time.Second}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Fatal("TEST_DATABASE_URL must be a PostgreSQL URL")
	}
	query := parsed.Query()
	appName := "flash-crash-" + hex.EncodeToString(token[:])
	query.Set("application_name", appName)
	parsed.RawQuery = query.Encode()
	serverDSN := parsed.String()
	start := func() *exec.Cmd {
		cmd := exec.Command(binary)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "DATABASE_URL=") && !strings.HasPrefix(entry, "LISTEN_ADDR=") && !strings.HasPrefix(entry, "ENABLE_LOCAL_AUTH=") && !strings.HasPrefix(entry, "FRONTEND_DIR=") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		cmd.Env = append(cmd.Env, "DATABASE_URL="+serverDSN, "LISTEN_ADDR="+addr, "ENABLE_LOCAL_AUTH=true")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		ready := false
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
			resp, err := client.Get(base + "/health/ready")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					ready = true
					break
				}
			}
			time.Sleep(30 * time.Millisecond)
		}
		if !ready {
			t.Fatal("server did not become ready")
		}
		return cmd
	}
	stop := func(cmd *exec.Cmd) {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("server shutdown: %v", err)
		}
	}
	post := func() (string, string) {
		body := []byte(fmt.Sprintf(`{"event_id":%q}`, event))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/orders", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Local-User", "restart-user")
		req.Header.Set("Idempotency-Key", "restart-key")
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var result struct {
			Status  string `json:"status"`
			OrderID string `json:"order_id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK || result.Status != "completed" || result.OrderID == "" {
			t.Fatalf("response status=%d body=%+v", resp.StatusCode, result)
		}
		requestID := resp.Header.Get("X-Request-ID")
		if len(requestID) != 32 {
			t.Fatalf("invalid request id: %q", requestID)
		}
		return result.OrderID, requestID
	}
	first := start()
	// Force a crash after the request has reached PostgreSQL but before it can
	// reserve stock or commit. The inventory lock makes this state observable.
	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	var locked string
	if err := lock.QueryRowContext(ctx, `SELECT event_id FROM flash_sale.inventories WHERE event_id=$1 FOR UPDATE`, event).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	pending := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/orders", bytes.NewReader([]byte(fmt.Sprintf(`{"event_id":%q}`, event))))
		if err != nil {
			pending <- err
			return
		}
		req.Header.Set("X-Local-User", "restart-user")
		req.Header.Set("Idempotency-Key", "restart-key")
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			pending <- fmt.Errorf("request unexpectedly returned HTTP %d", resp.StatusCode)
			return
		}
		pending <- nil // Connection loss is expected after process termination.
	}()
	waiting := false
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE application_name=$1 AND wait_event_type='Lock' AND state='active')`, appName).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-pending:
			t.Fatalf("request ended before lock wait: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if !waiting {
		t.Fatal("request did not enter lock wait before crash")
	}
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err == nil {
		t.Fatal("killed process unexpectedly exited successfully")
	}
	if err := <-pending; err != nil {
		t.Fatal(err)
	}
	var preRequests, preOrders int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM flash_sale.purchase_requests WHERE event_id=$1), (SELECT count(*) FROM flash_sale.orders WHERE event_id=$1)`, event).Scan(&preRequests, &preOrders); err != nil {
		t.Fatal(err)
	}
	if preRequests != 0 || preOrders != 0 {
		t.Fatalf("uncommitted data visible: requests=%d orders=%d", preRequests, preOrders)
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	second := start()
	firstID, _ := post()
	// Crash again after a committed purchase and verify replay after restart.
	if err := second.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := second.Wait(); err == nil {
		t.Fatal("killed process unexpectedly exited successfully")
	}
	third := start()
	defer stop(third)
	secondID, _ := post()
	if firstID != secondID {
		t.Fatalf("idempotent order changed after crash restart: %s vs %s", firstID, secondID)
	}
	resp, err := client.Get(base + "/debug/metrics")
	if err != nil {
		t.Fatal(err)
	}
	var metrics struct {
		HTTP []struct {
			Route          string `json:"route"`
			Status         int    `json:"status"`
			Count          int    `json:"count"`
			LatencyBuckets []struct {
				UpperBoundMS *int64 `json:"upper_bound_ms"`
				Count        int    `json:"count"`
			} `json:"latency_buckets"`
		} `json:"http"`
		Database *sql.DBStats `json:"database"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&metrics); err != nil {
		resp.Body.Close()
		t.Fatal(err)
	}
	resp.Body.Close()
	found := false
	for _, m := range metrics.HTTP {
		if m.Route == "/api/v1/orders" && m.Status == http.StatusOK && m.Count == 1 && len(m.LatencyBuckets) == 9 && m.LatencyBuckets[8].UpperBoundMS == nil && m.LatencyBuckets[8].Count == 1 {
			found = true
		}
	}
	if resp.StatusCode != http.StatusOK || !found || metrics.Database == nil {
		t.Fatalf("metrics status=%d body=%+v", resp.StatusCode, metrics)
	}
	var available, reserved, orders int
	if err := db.QueryRowContext(ctx, `SELECT available_quantity, reserved_quantity, (SELECT count(*) FROM flash_sale.orders WHERE event_id=$1) FROM flash_sale.inventories WHERE event_id=$1`, event).Scan(&available, &reserved, &orders); err != nil {
		t.Fatal(err)
	}
	if available != 0 || reserved != 1 || orders != 1 {
		t.Fatalf("available=%d reserved=%d orders=%d", available, reserved, orders)
	}
}
