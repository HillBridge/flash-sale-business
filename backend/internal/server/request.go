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

type RequestReader interface {
	GetRequest(context.Context, string, string) (purchase.RequestResult, error)
}

func requestHandler(reader RequestReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := strings.TrimSpace(r.Header.Get("X-Local-User"))
		key := r.Header.Get("Idempotency-Key")
		w.Header().Set("Cache-Control", "no-store")
		if user == "" || len(user) > 128 || strings.TrimSpace(key) == "" || len(key) > 128 {
			respond(w, http.StatusBadRequest, "valid local user and idempotency key required")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		result, err := reader.GetRequest(ctx, user, key)
		if errors.Is(err, purchase.ErrRequestNotFound) {
			respond(w, http.StatusNotFound, "request not found; retry using the same idempotency key")
			return
		}
		if err != nil {
			respond(w, http.StatusServiceUnavailable, "request query unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	}
}
