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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/reconciliation"
)

func TestGlobalAdmissionAcrossProcesses(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to a disposable database")
	}
	admin, err := database.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var canCreate bool
	if err := admin.QueryRowContext(ctx, `SELECT rolsuper OR rolcreatedb FROM pg_roles WHERE rolname=current_user`).Scan(&canCreate); err != nil {
		t.Fatal(err)
	}
	if !canCreate {
		if os.Getenv("FLASH_SALE_GLOBAL_STRESS") == "1" {
			t.Fatal("role needs CREATEDB for the isolated global stress test")
		}
		t.Skip("role needs CREATEDB to isolate global admission configuration")
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	name := "flash_global_test_" + hex.EncodeToString(random[:])
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanupCtx, `DROP DATABASE `+name); err != nil {
			t.Errorf("drop isolated test database: %v", err)
		}
	})
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Fatal("TEST_DATABASE_URL must be a PostgreSQL URL")
	}
	parsed.Path = "/" + name
	isolatedDSN := parsed.String()
	db, err := database.Open(isolatedDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var initial int
	if err := db.QueryRowContext(ctx, `SELECT max_in_flight FROM flash_sale.purchase_admission_config WHERE id=1`).Scan(&initial); err != nil || initial != 0 {
		t.Fatalf("default limit=%d error=%v", initial, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE flash_sale.purchase_admission_config SET max_in_flight=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id,product_name,price_fen,starts_at,ends_at,status) VALUES ('event','global',100,now()-interval '1 minute',now()+interval '1 hour','published')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id,initial_quantity,available_quantity) VALUES ('event',4,4)`); err != nil {
		t.Fatal(err)
	}
	serverBinary := filepath.Join(t.TempDir(), "server")
	if output, err := exec.CommandContext(ctx, "go", "build", "-o", serverBinary, "../cmd/server").CombinedOutput(); err != nil {
		t.Fatalf("build server: %v: %s", err, output)
	}
	admissionBinary := filepath.Join(t.TempDir(), "admission")
	if output, err := exec.CommandContext(ctx, "go", "build", "-o", admissionBinary, "../cmd/admission").CombinedOutput(); err != nil {
		t.Fatalf("build admission: %v: %s", err, output)
	}
	withApp := func(app string) string {
		u := *parsed
		q := u.Query()
		q.Set("application_name", app)
		u.RawQuery = q.Encode()
		return u.String()
	}
	environment := func(databaseURL string) []string {
		var env []string
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "DATABASE_URL=") && !strings.HasPrefix(entry, "LISTEN_ADDR=") && !strings.HasPrefix(entry, "ENABLE_LOCAL_AUTH=") && !strings.HasPrefix(entry, "FRONTEND_DIR=") && !strings.HasPrefix(entry, "PURCHASE_MAX_IN_FLIGHT=") {
				env = append(env, entry)
			}
		}
		return append(env, "DATABASE_URL="+databaseURL)
	}
	client := &http.Client{Timeout: 8 * time.Second}
	defer client.CloseIdleConnections()
	type process struct {
		cmd      *exec.Cmd
		url, app string
	}
	start := func(index int) process {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		app := fmt.Sprintf("global-%s-%d", name, index)
		cmd := exec.Command(serverBinary)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		cmd.Env = append(environment(withApp(app)), "LISTEN_ADDR="+addr, "ENABLE_LOCAL_AUTH=true", "PURCHASE_MAX_IN_FLIGHT=32")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		base := "http://" + addr
		ready := false
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
			resp, err := client.Get(base + "/health/ready")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == 200 {
					ready = true
					break
				}
			}
			time.Sleep(30 * time.Millisecond)
		}
		if !ready {
			t.Fatal("instance did not become ready")
		}
		return process{cmd, base, app}
	}
	first, second := start(1), start(2)
	type response struct {
		status     int
		retryAfter string
		scope      string
		body       string
		err        error
	}
	post := func(base, user string) response {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/orders", bytes.NewBufferString(`{"event_id":"event"}`))
		if err != nil {
			return response{err: err}
		}
		req.Header.Set("X-Local-User", user)
		req.Header.Set("Idempotency-Key", "key")
		resp, err := client.Do(req)
		if err != nil {
			return response{err: err}
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return response{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After"), scope: resp.Header.Get("X-Admission-Scope"), body: string(body), err: err}
	}
	lockInventory := func() func() {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var event string
		if err := tx.QueryRowContext(ctx, `SELECT event_id FROM flash_sale.inventories WHERE event_id='event' FOR UPDATE`).Scan(&event); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		var once sync.Once
		unlock := func() {
			once.Do(func() {
				if err := tx.Rollback(); err != nil {
					t.Errorf("release fixture lock: %v", err)
				}
			})
		}
		t.Cleanup(unlock)
		return unlock
	}
	waitLock := func(app, pattern string) {
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			var waiting bool
			if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE application_name=$1 AND wait_event_type='Lock' AND state='active' AND query LIKE $2)`, app, pattern).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s did not reach expected lock wait", app)
	}
	unlock := lockInventory()
	done := make(chan response, 1)
	go func() { done <- post(first.url, "first") }()
	waitLock(first.app, "UPDATE flash_sale.inventories SET available_quantity%")
	blocked := post(second.url, "second")
	if blocked.err != nil || blocked.status != http.StatusServiceUnavailable || blocked.retryAfter == "" || blocked.scope != "global" {
		unlock()
		t.Fatalf("global block: %+v", blocked)
	}
	metricsResponse, err := client.Get(second.url + "/debug/metrics")
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	var metrics struct {
		HTTP []struct {
			Route          string `json:"route"`
			Status         int    `json:"status"`
			AdmissionScope string `json:"admission_scope"`
			Count          int    `json:"count"`
		} `json:"http"`
	}
	err = json.NewDecoder(metricsResponse.Body).Decode(&metrics)
	metricsResponse.Body.Close()
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	foundGlobal := false
	for _, entry := range metrics.HTTP {
		if entry.Route == "/api/v1/orders" && entry.Status == http.StatusServiceUnavailable && entry.AdmissionScope == "global" && entry.Count >= 1 {
			foundGlobal = true
		}
	}
	if !foundGlobal {
		unlock()
		t.Fatalf("global rejection missing in metrics: %+v", metrics)
	}
	var recorded int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flash_sale.purchase_requests WHERE user_id='second'`).Scan(&recorded); err != nil || recorded != 0 {
		unlock()
		t.Fatalf("rejected request records=%d err=%v", recorded, err)
	}
	setterName := "setter-" + name
	setter := exec.CommandContext(ctx, admissionBinary, "-set", "2")
	setter.Env = environment(withApp(setterName))
	var setterOutput bytes.Buffer
	setter.Stdout = &setterOutput
	setter.Stderr = &setterOutput
	if err := setter.Start(); err != nil {
		unlock()
		t.Fatal(err)
	}
	setterDone := make(chan error, 1)
	go func() { setterDone <- setter.Wait() }()
	waitLock(setterName, "UPDATE flash_sale.purchase_admission_config%")
	unlock()
	result := <-done
	if result.err != nil || result.status != http.StatusOK {
		t.Fatalf("first purchase: %+v", result)
	}
	if err := <-setterDone; err != nil {
		t.Fatalf("set limit: %v %s", err, setterOutput.String())
	}
	var config struct {
		Max     int  `json:"max_in_flight"`
		Enabled bool `json:"enabled"`
	}
	if err := json.Unmarshal(setterOutput.Bytes(), &config); err != nil || config.Max != 2 || !config.Enabled {
		t.Fatalf("set result=%s err=%v", setterOutput.String(), err)
	}
	// With limit 2, hold two admitted purchases in separate processes and
	// confirm a third is rejected before releasing their inventory lock.
	unlock = lockInventory()
	secondPending, fourthPending := make(chan response, 1), make(chan response, 1)
	go func() { secondPending <- post(second.url, "second") }()
	go func() { fourthPending <- post(first.url, "fourth") }()
	waitLock(first.app, "UPDATE flash_sale.inventories SET available_quantity%")
	waitLock(second.app, "UPDATE flash_sale.inventories SET available_quantity%")
	blocked = post(second.url, "probe")
	if blocked.err != nil || blocked.status != http.StatusServiceUnavailable || blocked.retryAfter == "" || blocked.scope != "global" {
		unlock()
		t.Fatalf("limit 2 block: %+v", blocked)
	}
	unlock()
	for _, result := range []response{<-secondPending, <-fourthPending} {
		if result.err != nil || result.status != http.StatusOK {
			t.Fatalf("admitted purchase after release: %+v", result)
		}
	}
	// The optional larger run uses the same isolated DB and both processes.
	burstTotal, burstStock, burstWorkers, burstLimit := 200, 20, 20, 2
	if os.Getenv("FLASH_SALE_GLOBAL_STRESS") == "1" {
		burstTotal, burstStock, burstWorkers, burstLimit = 10000, 100, 64, 16
		if _, err := db.ExecContext(ctx, `UPDATE flash_sale.purchase_admission_config SET max_in_flight=$1 WHERE id=1`, burstLimit); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id,product_name,price_fen,starts_at,ends_at,status) VALUES ('burst','burst',100,now()-interval '1 minute',now()+interval '1 hour','published')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id,initial_quantity,available_quantity) VALUES ('burst',$1,$1)`, burstStock); err != nil {
		t.Fatal(err)
	}
	type burstResult struct {
		status        int
		globalRetries int
		localRetries  int
		duration      time.Duration
		err           error
	}
	jobs := make(chan int)
	results := make(chan burstResult, burstTotal)
	var wg sync.WaitGroup
	started := time.Now()
	for i := 0; i < burstWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				requestStarted := time.Now()
				var result burstResult
				base := first.url
				if job%2 == 1 {
					base = second.url
				}
				for attempt := 0; attempt < 60; attempt++ {
					req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/orders", bytes.NewBufferString(`{"event_id":"burst"}`))
					if err != nil {
						result.err = err
						break
					}
					req.Header.Set("X-Local-User", fmt.Sprintf("burst-%d", job))
					req.Header.Set("Idempotency-Key", "key")
					resp, err := client.Do(req)
					if err != nil {
						result.err = err
						break
					}
					var body struct {
						Status string `json:"status"`
					}
					err = json.NewDecoder(resp.Body).Decode(&body)
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					if err != nil {
						result.err = err
						break
					}
					if resp.StatusCode == http.StatusServiceUnavailable {
						switch resp.Header.Get("X-Admission-Scope") {
						case "global":
							result.globalRetries++
						case "local":
							result.localRetries++
						default:
							result.err = fmt.Errorf("unexpected non-admission 503: %s", body.Status)
						}
						if result.err != nil {
							break
						}
						select {
						case <-ctx.Done():
							result.err = ctx.Err()
						case <-time.After(time.Second + time.Duration(job%50)*time.Millisecond):
						}
						if result.err != nil {
							break
						}
						continue
					}
					if (resp.StatusCode == http.StatusOK && body.Status == "completed") || (resp.StatusCode == http.StatusConflict && body.Status == "sold_out") {
						result.status = resp.StatusCode
						break
					}
					result.err = fmt.Errorf("unexpected burst response: %d %s", resp.StatusCode, body.Status)
					break
				}
				if result.status == 0 && result.err == nil {
					result.err = fmt.Errorf("burst retry limit reached")
				}
				result.duration = time.Since(requestStarted)
				results <- result
			}
		}()
	}
	for i := 0; i < burstTotal; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	burstElapsed := time.Since(started)
	close(results)
	var burstSuccess, burstSold, burstErrors, burstGlobalRetries, burstLocalRetries int
	latencies := make([]time.Duration, 0, burstTotal)
	for result := range results {
		burstGlobalRetries += result.globalRetries
		burstLocalRetries += result.localRetries
		latencies = append(latencies, result.duration)
		if result.err != nil {
			burstErrors++
			if burstErrors <= 3 {
				t.Log(result.err)
			}
		} else if result.status == http.StatusOK {
			burstSuccess++
		} else {
			burstSold++
		}
	}
	var burstAvailable, burstReserved, burstOrders, burstMovements int
	if err := db.QueryRowContext(ctx, `SELECT available_quantity,reserved_quantity,(SELECT count(*) FROM flash_sale.orders WHERE event_id='burst'),(SELECT count(*) FROM flash_sale.inventory_movements m JOIN flash_sale.orders o ON o.id=m.order_id WHERE o.event_id='burst' AND m.action='reserve') FROM flash_sale.inventories WHERE event_id='burst'`).Scan(&burstAvailable, &burstReserved, &burstOrders, &burstMovements); err != nil {
		t.Fatal(err)
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	t.Logf("global limit=%d, processes=2, workers=%d, logical requests=%d, elapsed=%s, p95=%s, p99=%s", burstLimit, burstWorkers, burstTotal, burstElapsed.Round(time.Millisecond), latencies[burstTotal*95/100-1].Round(time.Millisecond), latencies[burstTotal*99/100-1].Round(time.Millisecond))
	t.Logf("burst success=%d sold_out=%d errors=%d global_retries=%d local_retries=%d", burstSuccess, burstSold, burstErrors, burstGlobalRetries, burstLocalRetries)
	if burstSuccess != burstStock || burstSold != burstTotal-burstStock || burstErrors != 0 || burstAvailable != 0 || burstReserved != burstStock || burstOrders != burstStock || burstMovements != burstStock {
		t.Fatalf("burst invariant failed: available=%d reserved=%d orders=%d movements=%d", burstAvailable, burstReserved, burstOrders, burstMovements)
	}
	burstReport, err := reconciliation.Inventory(ctx, db, "burst")
	if err != nil || burstReport.Total != 1 || burstReport.Issues != 0 {
		t.Fatalf("burst reconciliation=%+v err=%v", burstReport, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE flash_sale.purchase_admission_config SET max_in_flight=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	unlock = lockInventory()
	crashed := make(chan response, 1)
	go func() { crashed <- post(first.url, "third") }()
	waitLock(first.app, "UPDATE flash_sale.inventories SET available_quantity%")
	if err := first.cmd.Process.Kill(); err != nil {
		unlock()
		t.Fatal(err)
	}
	if err := first.cmd.Wait(); err == nil {
		unlock()
		t.Fatal("expected killed process error")
	}
	_ = <-crashed
	unlock()
	var recovered response
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		recovered = post(second.url, "third")
		if recovered.err == nil && recovered.status == http.StatusOK {
			break
		}
		if recovered.err != nil || recovered.status != http.StatusServiceUnavailable {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if recovered.err != nil || recovered.status != http.StatusOK {
		t.Fatalf("slot not recovered after crash: %+v", recovered)
	}
	var available, reserved, orders, movements int
	if err := db.QueryRowContext(ctx, `SELECT available_quantity,reserved_quantity,(SELECT count(*) FROM flash_sale.orders WHERE event_id='event'),(SELECT count(*) FROM flash_sale.inventory_movements m JOIN flash_sale.orders o ON o.id=m.order_id WHERE o.event_id='event' AND m.action='reserve') FROM flash_sale.inventories WHERE event_id='event'`).Scan(&available, &reserved, &orders, &movements); err != nil {
		t.Fatal(err)
	}
	if available != 0 || reserved != 4 || orders != 4 || movements != 4 {
		t.Fatalf("available=%d reserved=%d orders=%d movements=%d", available, reserved, orders, movements)
	}
	report, err := reconciliation.Inventory(ctx, db, "event")
	if err != nil || report.Total != 1 || report.Issues != 0 {
		t.Fatalf("reconciliation=%+v err=%v", report, err)
	}
	disable := exec.CommandContext(ctx, admissionBinary, "-set", "0")
	disable.Env = environment(isolatedDSN)
	output, err := disable.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(output, &config); err != nil || config.Enabled || config.Max != 0 {
		t.Fatalf("disabled result=%s err=%v", output, err)
	}
	invalid := exec.CommandContext(ctx, admissionBinary, "-set", "1001")
	invalid.Env = environment(isolatedDSN)
	if err := invalid.Run(); err == nil {
		t.Fatal("out-of-range limit unexpectedly accepted")
	}
	statusCmd := exec.CommandContext(ctx, admissionBinary)
	statusCmd.Env = environment(isolatedDSN)
	output, err = statusCmd.Output()
	if err != nil || json.Unmarshal(output, &config) != nil || config.Enabled || config.Max != 0 {
		t.Fatalf("status after rejected update=%s err=%v", output, err)
	}
	// Missing configuration must fail closed, even when the last setting disabled the cap.
	if _, err := db.ExecContext(ctx, `DELETE FROM flash_sale.purchase_admission_config WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	ready, err := client.Get(second.url + "/health/ready")
	if err != nil {
		t.Fatal(err)
	}
	ready.Body.Close()
	if ready.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("missing configuration readiness=%d", ready.StatusCode)
	}
	missing := post(second.url, "missing-config")
	if missing.err != nil || missing.status != http.StatusServiceUnavailable {
		t.Fatalf("missing configuration purchase: %+v", missing)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flash_sale.purchase_requests WHERE user_id='missing-config'`).Scan(&recorded); err != nil || recorded != 0 {
		t.Fatalf("missing configuration wrote records=%d err=%v", recorded, err)
	}
}
