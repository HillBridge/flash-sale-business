package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"flash-sale/backend/internal/purchase"
)

type OrderReader interface {
	GetOrder(context.Context, string, string) (purchase.Order, error)
}

func orderHandler(reader OrderReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := strings.TrimSpace(r.Header.Get("X-Local-User"))
		id := r.PathValue("id")
		if user == "" || len(user) > 128 || id == "" || len(id) > 128 {
			respond(w, http.StatusBadRequest, "valid local user and order id required")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		order, err := reader.GetOrder(ctx, user, id)
		if errors.Is(err, purchase.ErrOrderNotFound) {
			respond(w, http.StatusNotFound, "order not found")
			return
		}
		if err != nil {
			respond(w, http.StatusServiceUnavailable, "order query unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(order)
	}
}
