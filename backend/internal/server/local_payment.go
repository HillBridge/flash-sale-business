package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"flash-sale/backend/internal/purchase"
)

type LocalPayer interface {
	PayLocal(context.Context, string, string) error
}

func localPayHandler(payer LocalPayer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := strings.TrimSpace(r.Header.Get("X-Local-User"))
		id := r.PathValue("id")
		if user == "" || len(user) > 128 || id == "" || len(id) > 128 {
			respond(w, http.StatusBadRequest, "valid local user and order id required")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		err := payer.PayLocal(ctx, user, id)
		switch {
		case errors.Is(err, purchase.ErrOrderNotFound):
			respond(w, http.StatusNotFound, "order not found")
		case errors.Is(err, purchase.ErrPaymentUnavailable):
			respond(w, http.StatusConflict, "order cannot be paid")
		case err != nil:
			respond(w, http.StatusServiceUnavailable, "result uncertain; retry the same order")
		default:
			respond(w, http.StatusOK, "paid")
		}
	}
}
