package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"flash-sale/backend/internal/purchase"
)

type EventReader interface {
	GetEvent(context.Context, string) (purchase.Event, error)
}

func eventHandler(reader EventReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "" || len(id) > 128 {
			respond(w, http.StatusBadRequest, "invalid event id")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		event, err := reader.GetEvent(ctx, id)
		if errors.Is(err, purchase.ErrEventNotFound) {
			respond(w, http.StatusNotFound, "event not found")
			return
		}
		if err != nil {
			respond(w, http.StatusServiceUnavailable, "event query unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(event)
	}
}
