package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"flash-sale/backend/internal/purchase"
)

func TestPurchaseAdmissionRejectsAndRecovers(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	buyer := NewLimitedBuyer(buyerFunc(func(ctx context.Context, _, _, _ string) (purchase.Result, error) {
		once.Do(func() { close(entered) })
		select {
		case <-release:
			return purchase.Result{Status: "completed", OrderID: "one"}, nil
		case <-ctx.Done():
			return purchase.Result{}, ctx.Err()
		}
	}), 1)
	done := make(chan error, 1)
	go func() { _, err := buyer.Buy(context.Background(), "user", "event", "key"); done <- err }()
	<-entered
	if _, err := buyer.Buy(context.Background(), "other", "event", "key"); !errors.Is(err, ErrPurchaseBusy) {
		t.Fatalf("busy error: %v", err)
	}
	h := NewLocalHandler(nil, buyer, nil, nil, nil, nil)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/orders", strings.NewReader(`{"event_id":"event"}`))
	r.Header.Set("X-Local-User", "other")
	r.Header.Set("Idempotency-Key", "key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" || w.Header().Get("X-Admission-Scope") != "local" {
		t.Errorf("status=%d retry-after=%q", w.Code, w.Header().Get("Retry-After"))
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// A new operation can enter after the first returns.
	if _, err := buyer.Buy(context.Background(), "other", "event", "key"); errors.Is(err, ErrPurchaseBusy) {
		t.Fatal("slot was not released")
	}
}
