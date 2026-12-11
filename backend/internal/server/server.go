package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// ReadyCheck must respect cancellation of its context.
type ReadyCheck func(context.Context) error

// A nil check keeps readiness closed until all required dependencies are wired.
func NewHandler(check ReadyCheck) http.Handler {
	return newHandler(check, nil, nil, nil, nil, nil)
}

func NewLocalHandler(check ReadyCheck, buyer Buyer, reader OrderReader, payer LocalPayer, requestReader RequestReader, events EventReader) http.Handler {
	return newHandler(check, buyer, reader, payer, requestReader, events)
}

func newHandler(check ReadyCheck, buyer Buyer, reader OrderReader, payer LocalPayer, requestReader RequestReader, events EventReader) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, "alive")
	})
	mux.HandleFunc("GET /health/ready", func(w http.ResponseWriter, r *http.Request) {
		if check == nil {
			respond(w, http.StatusServiceUnavailable, "not ready")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := check(ctx); err != nil || ctx.Err() != nil {
			respond(w, http.StatusServiceUnavailable, "not ready")
			return
		}
		respond(w, http.StatusOK, "ready")
	})
	if buyer != nil {
		mux.HandleFunc("POST /api/v1/orders", purchaseHandler(buyer))
	}
	if reader != nil {
		mux.HandleFunc("GET /api/v1/orders/{id}", orderHandler(reader))
	}
	if payer != nil {
		mux.HandleFunc("POST /api/v1/orders/{id}/test-pay", localPayHandler(payer))
		if reader, ok := payer.(LocalReceiptReader); ok {
			mux.HandleFunc("GET /api/v1/orders/{id}/test-receipt", localReceiptHandler(reader))
		}
	}
	if requestReader != nil {
		mux.HandleFunc("GET /api/v1/purchase-requests", requestHandler(requestReader))
	}
	if events != nil {
		mux.HandleFunc("GET /api/v1/sale-events/{id}", eventHandler(events))
	}
	return mux
}

func respond(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": message})
}
