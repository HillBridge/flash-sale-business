package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthEndpoints(t *testing.T) {
	for _, tc := range []struct {
		name  string
		path  string
		check ReadyCheck
		want  int
	}{
		{"live without dependencies", "/health/live", nil, http.StatusOK},
		{"missing dependency check", "/health/ready", nil, http.StatusServiceUnavailable},
		{"healthy dependency", "/health/ready", func(context.Context) error { return nil }, http.StatusOK},
		{"unhealthy dependency", "/health/ready", func(context.Context) error { return errors.New("database unavailable") }, http.StatusServiceUnavailable},
		{"cancelled check", "/health/ready", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.name == "cancelled check" {
				ctx, cancel := context.WithCancel(r.Context())
				cancel()
				r = r.WithContext(ctx)
			}
			w := httptest.NewRecorder()
			NewHandler(tc.check).ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d", w.Code, tc.want)
			}
		})
	}
}
