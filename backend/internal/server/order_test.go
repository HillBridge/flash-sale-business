package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"flash-sale/backend/internal/purchase"
)

type readerFunc func(context.Context, string, string) (purchase.Order, error)

func (f readerFunc) GetOrder(ctx context.Context, user, id string) (purchase.Order, error) {
	return f(ctx, user, id)
}

func TestOrderQuery(t *testing.T) {
	reader := readerFunc(func(_ context.Context, user, id string) (purchase.Order, error) {
		if user != "owner" || id != "123" {
			return purchase.Order{}, purchase.ErrOrderNotFound
		}
		return purchase.Order{ID: id, Status: "pending_payment", AmountFen: 1000, Currency: "CNY"}, nil
	})
	h := NewLocalHandler(nil, nil, reader, nil, nil, nil)
	for _, tc := range []struct {
		user     string
		code     int
		contains string
	}{
		{"owner", http.StatusOK, `"amount_fen":1000`},
		{"other", http.StatusNotFound, `"status":"order not found"`},
		{"", http.StatusBadRequest, "valid local user"},
	} {
		r := httptest.NewRequest("GET", "/api/v1/orders/123", nil)
		r.Header.Set("X-Local-User", tc.user)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.contains) {
			t.Errorf("user=%q code=%d body=%s", tc.user, w.Code, w.Body.String())
		}
	}
}
