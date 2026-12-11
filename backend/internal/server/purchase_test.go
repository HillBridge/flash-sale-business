package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"flash-sale/backend/internal/purchase"
)

type buyerFunc func(context.Context, string, string, string) (purchase.Result, error)

func (f buyerFunc) Buy(ctx context.Context, u, e, k string) (purchase.Result, error) {
	return f(ctx, u, e, k)
}

func TestPurchaseEndpoint(t *testing.T) {
	calls := 0
	buyer := buyerFunc(func(_ context.Context, u, e, k string) (purchase.Result, error) {
		calls++
		if u != "u1" || e != "event1" || k != "key1" {
			t.Errorf("unexpected inputs %q %q %q", u, e, k)
		}
		return purchase.Result{Status: "completed", OrderID: "order1"}, nil
	})
	request := func(handler http.Handler, body, user string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/orders", strings.NewReader(body))
		r.Header.Set("X-Local-User", user)
		r.Header.Set("Idempotency-Key", "key1")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := request(NewHandler(nil), `{"event_id":"event1"}`, "u1"); w.Code != http.StatusNotFound {
		t.Fatalf("disabled status %d", w.Code)
	}
	h := NewLocalHandler(nil, buyer, nil, nil, nil, nil)
	if w := request(h, `{"event_id":"event1"}`, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("missing user status %d", w.Code)
	}
	if w := request(h, `{"event_id":"event1","user_id":"u2"}`, "u1"); w.Code != http.StatusBadRequest {
		t.Fatalf("unexpected field status %d", w.Code)
	}
	if w := request(h, `{"event_id":"event1"}`, "u1"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"order_id":"order1"`) {
		t.Fatalf("success status %d body %s", w.Code, w.Body.String())
	}
	if calls != 1 {
		t.Fatalf("calls %d", calls)
	}
}
