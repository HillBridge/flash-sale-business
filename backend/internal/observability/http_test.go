package observability

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMetricsAndLogsExcludeSensitiveValues(t *testing.T) {
	var logs bytes.Buffer
	o := New(slog.New(slog.NewJSONHandler(&logs, nil)), nil)
	h := o.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	for _, path := range []string{"/api/v1/orders/secret-order?token=secret-token", "/api/v1/orders/another-order"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-Local-User", "secret-user")
		r.Header.Set("Idempotency-Key", "secret-key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if len(w.Header().Get("X-Request-ID")) != 32 {
			t.Errorf("request id: %q", w.Header().Get("X-Request-ID"))
		}
	}
	for _, secret := range []string{"secret-order", "another-order", "secret-token", "secret-user", "secret-key"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("log includes %q", secret)
		}
	}
	metrics := o.Snapshot().HTTP
	if len(metrics) != 1 || metrics[0].Route != "/api/v1/orders/{id}" || metrics[0].Count != 2 || metrics[0].Status != http.StatusServiceUnavailable {
		t.Fatalf("metrics: %+v", metrics)
	}
	w := httptest.NewRecorder()
	o.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/debug/metrics", nil))
	var got Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.HTTP) != 1 {
		t.Fatalf("metrics response: %s error=%v", w.Body.String(), err)
	}
}

func TestLatencyBucketsAreCumulative(t *testing.T) {
	o := New(nil, nil)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/orders", nil)
	for _, duration := range []time.Duration{5 * time.Millisecond, 50 * time.Millisecond, 7 * time.Second} {
		o.record(r, http.StatusOK, duration, "id", "")
	}
	entries := o.Snapshot().HTTP
	if len(entries) != 1 || entries[0].Count != 3 || len(entries[0].LatencyBuckets) != 9 {
		t.Fatalf("entries: %+v", entries)
	}
	buckets := entries[0].LatencyBuckets
	if buckets[0].UpperBoundMS == nil || *buckets[0].UpperBoundMS != 10 || buckets[0].Count != 1 {
		t.Fatalf("10ms bucket: %+v", buckets[0])
	}
	if buckets[1].UpperBoundMS == nil || *buckets[1].UpperBoundMS != 50 || buckets[1].Count != 2 {
		t.Fatalf("50ms bucket: %+v", buckets[1])
	}
	if buckets[7].Count != 2 || buckets[8].UpperBoundMS != nil || buckets[8].Count != 3 {
		t.Fatalf("final buckets: %+v", buckets)
	}
}

func TestAdmissionScopeMetricsAreBounded(t *testing.T) {
	o := New(nil, nil)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/orders", nil)
	for _, scope := range []string{"local", "global", "untrusted-value"} {
		o.record(r, http.StatusServiceUnavailable, time.Millisecond, "id", scope)
	}
	got := map[string]uint64{}
	for _, entry := range o.Snapshot().HTTP {
		got[entry.AdmissionScope] = entry.Count
	}
	if len(got) != 3 || got["local"] != 1 || got["global"] != 1 || got[""] != 1 {
		t.Fatalf("admission scopes: %+v", got)
	}
}

func TestConcurrentMetrics(t *testing.T) {
	o := New(nil, nil)
	h := o.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/orders", nil))
		}()
	}
	wg.Wait()
	entries := o.Snapshot().HTTP
	if len(entries) != 1 || entries[0].Count != 100 || entries[0].Status != 200 {
		t.Fatalf("metrics: %+v", entries)
	}
}
