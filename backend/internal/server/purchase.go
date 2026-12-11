package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"flash-sale/backend/internal/purchase"
)

type Buyer interface {
	Buy(context.Context, string, string, string) (purchase.Result, error)
}

func purchaseHandler(buyer Buyer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID := strings.TrimSpace(r.Header.Get("X-Local-User"))
		key := r.Header.Get("Idempotency-Key")
		if userID == "" || len(userID) > 128 || strings.TrimSpace(key) == "" || len(key) > 128 {
			respond(w, http.StatusBadRequest, "valid local user and idempotency key required")
			return
		}
		var req struct {
			EventID string `json:"event_id"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			respond(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			respond(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if strings.TrimSpace(req.EventID) == "" || len(req.EventID) > 128 {
			respond(w, http.StatusBadRequest, "invalid event_id")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		result, err := buyer.Buy(ctx, userID, req.EventID, key)
		if err != nil {
			switch {
			case errors.Is(err, ErrPurchaseBusy):
				w.Header().Set("Retry-After", "1")
				w.Header().Set("X-Admission-Scope", "local")
				respond(w, http.StatusServiceUnavailable, "busy; retry using the same idempotency key")
			case errors.Is(err, purchase.ErrGlobalBusy):
				w.Header().Set("Retry-After", "1")
				w.Header().Set("X-Admission-Scope", "global")
				respond(w, http.StatusServiceUnavailable, "busy; retry using the same idempotency key")
			case errors.Is(err, purchase.ErrInvalid):
				respond(w, http.StatusBadRequest, "invalid purchase request")
			case errors.Is(err, purchase.ErrEventUnavailable):
				respond(w, http.StatusConflict, "event unavailable")
			case errors.Is(err, purchase.ErrIdempotencyConflict):
				respond(w, http.StatusConflict, "idempotency key conflict")
			case errors.Is(err, purchase.ErrAlreadyPurchased):
				respond(w, http.StatusConflict, "user already has an active order")
			default:
				respond(w, http.StatusServiceUnavailable, "result uncertain; retry using the same idempotency key")
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if result.Status == "sold_out" {
			w.WriteHeader(http.StatusConflict)
		} else {
			w.WriteHeader(http.StatusOK)
		}
		_ = json.NewEncoder(w).Encode(struct {
			Status  string `json:"status"`
			OrderID string `json:"order_id,omitempty"`
		}{result.Status, result.OrderID})
	}
}
