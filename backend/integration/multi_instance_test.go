package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
)

func TestTwoProcessesShareInventory(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to a disposable database")
	}
	db, err := database.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	event := "multi-test-" + hex.EncodeToString(random[:])
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'multi', 100, now() - interval '1 minute', now() + interval '1 hour', 'published')`, event); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		for _, q := range []string{`DELETE FROM flash_sale.purchase_requests WHERE event_id=$1`, `DELETE FROM flash_sale.inventory_movements WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.local_payment_receipts WHERE order_id IN (SELECT id FROM flash_sale.orders WHERE event_id = $1)`, `DELETE FROM flash_sale.orders WHERE event_id=$1`, `DELETE FROM flash_sale.inventory_baselines WHERE event_id = $1`, `DELETE FROM flash_sale.inventories WHERE event_id=$1`, `DELETE FROM flash_sale.sale_events WHERE id=$1`} {
			if _, err := db.ExecContext(cleanupCtx, q, event); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	const stock, total, workers = 50, 500, 40
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity) VALUES ($1,$2,$2)`, event, stock); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "flash-sale-server")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "../cmd/server")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, output)
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{MaxIdleConns: 100, MaxIdleConnsPerHost: workers, MaxConnsPerHost: workers}}
	defer client.CloseIdleConnections()
	var endpoints []string
	for i := 0; i < 2; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close()
		cmd := exec.Command(binary)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "DATABASE_URL=") && !strings.HasPrefix(entry, "LISTEN_ADDR=") && !strings.HasPrefix(entry, "ENABLE_LOCAL_AUTH=") && !strings.HasPrefix(entry, "FRONTEND_DIR=") && !strings.HasPrefix(entry, "PURCHASE_MAX_IN_FLIGHT=") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		cmd.Env = append(cmd.Env, "DATABASE_URL="+dsn, "LISTEN_ADDR="+addr, "ENABLE_LOCAL_AUTH=true", "PURCHASE_MAX_IN_FLIGHT=32")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Signal(os.Interrupt)
				_ = cmd.Wait()
			}
		})
		base := "http://" + addr
		ready := false
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
			resp, err := client.Get(base + "/health/ready")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					ready = true
					break
				}
			}
			time.Sleep(30 * time.Millisecond)
		}
		if !ready {
			t.Fatal("instance did not become ready")
		}
		endpoints = append(endpoints, base)
	}
	type result struct {
		instance int
		status   string
		err      error
	}
	jobs := make(chan int)
	results := make(chan result, total)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				instance := job % len(endpoints)
				item := result{instance: instance}
				for attempt := 0; attempt < 15; attempt++ {
					req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoints[instance]+"/api/v1/orders", bytes.NewReader([]byte(fmt.Sprintf(`{"event_id":%q}`, event))))
					if err != nil {
						item.err = err
						break
					}
					req.Header.Set("X-Local-User", fmt.Sprintf("multi-user-%d", job))
					req.Header.Set("Idempotency-Key", "multi-key")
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
						select {
						case <-ctx.Done():
							item.err = ctx.Err()
						case <-time.After(time.Second):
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
				results <- item
			}
		}()
	}
	for i := 0; i < total; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	close(results)
	var completed, soldOut, failures int
	var handled [2]int
	for item := range results {
		handled[item.instance]++
		if item.err != nil {
			failures++
			if failures <= 3 {
				t.Log(item.err)
			}
			continue
		}
		if item.status == "completed" {
			completed++
		} else if item.status == "sold_out" {
			soldOut++
		}
	}
	var available, reserved, orders int
	if err := db.QueryRowContext(ctx, `SELECT available_quantity, reserved_quantity, (SELECT count(*) FROM flash_sale.orders WHERE event_id=$1) FROM flash_sale.inventories WHERE event_id=$1`, event).Scan(&available, &reserved, &orders); err != nil {
		t.Fatal(err)
	}
	t.Logf("two processes handled=%v success=%d sold_out=%d errors=%d available=%d reserved=%d orders=%d", handled, completed, soldOut, failures, available, reserved, orders)
	if handled[0] == 0 || handled[1] == 0 || completed != stock || soldOut != total-stock || failures != 0 || available != 0 || reserved != stock || orders != stock {
		t.Fatal("multi-instance purchase invariant mismatch")
	}
	var user, orderID string
	if err := db.QueryRowContext(ctx, `SELECT user_id,id FROM flash_sale.orders WHERE event_id=$1 LIMIT 1`, event).Scan(&user, &orderID); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range endpoints {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/api/v1/orders", bytes.NewReader([]byte(fmt.Sprintf(`{"event_id":%q}`, event))))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Local-User", user)
		req.Header.Set("Idempotency-Key", "multi-key")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Status  string `json:"status"`
			OrderID string `json:"order_id"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || body.Status != "completed" || body.OrderID != orderID {
			t.Fatalf("cross-instance retry: status=%d body=%+v err=%v", resp.StatusCode, body, err)
		}
	}
}
