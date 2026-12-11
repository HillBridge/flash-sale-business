package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"flash-sale/backend/internal/purchase"
)

type payerFunc func(context.Context, string, string) error

func (f payerFunc) PayLocal(ctx context.Context, user, id string) error { return f(ctx, user, id) }

func TestLocalPaymentEndpoint(t *testing.T) {
	payer := payerFunc(func(_ context.Context, user, id string) error {
		if user != "owner" {
			return purchase.ErrOrderNotFound
		}
		if id == "expired" {
			return purchase.ErrPaymentUnavailable
		}
		if id == "error" {
			return errors.New("failure")
		}
		return nil
	})
	for _, tc := range []struct {
		user, id string
		want     int
	}{
		{"owner", "123", http.StatusOK}, {"other", "123", http.StatusNotFound}, {"owner", "expired", http.StatusConflict}, {"owner", "error", http.StatusServiceUnavailable}, {"", "123", http.StatusBadRequest},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/orders/"+tc.id+"/test-pay", nil)
		r.Header.Set("X-Local-User", tc.user)
		w := httptest.NewRecorder()
		NewLocalHandler(nil, nil, nil, payer, nil, nil).ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("user=%s id=%s status=%d want=%d", tc.user, tc.id, w.Code, tc.want)
		}
	}
}
