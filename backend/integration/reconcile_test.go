package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/reconciliation"
)

func TestReconcileCLIExitCodes(t *testing.T) {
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
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	event := "cli-reconcile-" + hex.EncodeToString(random[:])
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status) VALUES ($1, 'cli', 100, now()-interval '1 minute', now()+interval '1 hour', 'published')`, event); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		for _, q := range []string{`DELETE FROM flash_sale.inventory_baselines WHERE event_id=$1`, `DELETE FROM flash_sale.inventories WHERE event_id=$1`, `DELETE FROM flash_sale.sale_events WHERE id=$1`} {
			if _, err := db.ExecContext(cleanupCtx, q, event); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_sale.inventories (event_id,initial_quantity,available_quantity) VALUES ($1,3,3)`, event); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "reconcile")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "../cmd/reconcile")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, output)
	}
	run := func(wantExit int, wantStatus string) {
		cmd := exec.CommandContext(ctx, binary, "-event", event)
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "DATABASE_URL=") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		cmd.Env = append(cmd.Env, "DATABASE_URL="+dsn)
		output, err := cmd.Output()
		code := 0
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatal(err)
			}
			code = exit.ExitCode()
		}
		if code != wantExit {
			t.Fatalf("exit=%d want=%d stderr/error=%v", code, wantExit, err)
		}
		var report reconciliation.Report
		if err := json.Unmarshal(output, &report); err != nil {
			t.Fatal(err)
		}
		if report.Total != 1 || report.Items[0].Status != wantStatus {
			t.Fatalf("report=%+v", report)
		}
	}
	run(0, "match")
	if _, err := db.ExecContext(ctx, `UPDATE flash_sale.inventories SET available_quantity=2,reserved_quantity=1 WHERE event_id=$1`, event); err != nil {
		t.Fatal(err)
	}
	run(2, "mismatch")
	if _, err := db.ExecContext(ctx, `DELETE FROM flash_sale.inventory_baselines WHERE event_id=$1`, event); err != nil {
		t.Fatal(err)
	}
	run(2, "missing_baseline")
}
