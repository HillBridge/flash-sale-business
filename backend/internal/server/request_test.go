package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"flash-sale/backend/internal/purchase"
)

type requestReaderFunc func(context.Context, string, string) (purchase.RequestResult, error)

func (f requestReaderFunc) GetRequest(ctx context.Context, user, key string) (purchase.RequestResult, error) {
	return f(ctx, user, key)
}

func TestRequestQuery(t *testing.T) {
	reader := requestReaderFunc(func(_ context.Context, user, key string) (purchase.RequestResult, error) {
		if user != "owner" || key != "key" {
			return purchase.RequestResult{}, purchase.ErrRequestNotFound
		}
		return purchase.RequestResult{EventID: "sale", Status: "completed", OrderID: "order"}, nil
	})
	h := NewLocalHandler(nil, nil, nil, nil, reader, nil)
	for _, tc := range []struct {
		user, key string
		code      int
		contains  string
	}{
		{"owner", "key", http.StatusOK, `"order_id":"order"`},
		{"other", "key", http.StatusNotFound, "retry using the same idempotency key"},
		{"owner", "", http.StatusBadRequest, "idempotency key required"},
	} {
		r := httptest.NewRequest("GET", "/api/v1/purchase-requests", nil)
		r.Header.Set("X-Local-User", tc.user)
		r.Header.Set("Idempotency-Key", tc.key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.contains) || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("user=%q code=%d body=%s", tc.user, w.Code, w.Body.String())
		}
	}
}
