// Package observability provides bounded-cardinality local HTTP telemetry.
package observability

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

type metricKey struct {
	route, method, admissionScope string
	status                        int
}
type measurement struct {
	count      uint64
	durationUS uint64
	buckets    [9]uint64
}

// Upper bounds are milliseconds; the final bucket has no upper bound.
var latencyBoundsMS = [...]int64{10, 50, 100, 250, 500, 1000, 2500, 5000}

type Observer struct {
	mu      sync.Mutex
	metrics map[metricKey]measurement
	logger  *slog.Logger
	db      *sql.DB
}

type HTTPMetric struct {
	Route                string          `json:"route"`
	Method               string          `json:"method"`
	Status               int             `json:"status"`
	Count                uint64          `json:"count"`
	DurationMicroseconds uint64          `json:"duration_microseconds_total"`
	LatencyBuckets       []LatencyBucket `json:"latency_buckets"`
	AdmissionScope       string          `json:"admission_scope,omitempty"`
}

// Count is cumulative. A nil upper bound represents +Inf (all observations).
type LatencyBucket struct {
	UpperBoundMS *int64 `json:"upper_bound_ms"`
	Count        uint64 `json:"count"`
}

type Snapshot struct {
	HTTP     []HTTPMetric `json:"http"`
	Database *sql.DBStats `json:"database,omitempty"`
}

func New(logger *slog.Logger, db *sql.DB) *Observer {
	return &Observer{metrics: make(map[metricKey]measurement), logger: logger, db: db}
}

func (o *Observer) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		var token [16]byte
		requestID := "unavailable"
		if _, err := rand.Read(token[:]); err == nil {
			requestID = hex.EncodeToString(token[:])
		}
		w.Header().Set("X-Request-ID", requestID)
		recorder := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if v := recover(); v != nil {
				o.record(r, http.StatusInternalServerError, time.Since(start), requestID, "")
				panic(v)
			}
			o.record(r, recorder.status, time.Since(start), requestID, recorder.Header().Get("X-Admission-Scope"))
		}()
		next.ServeHTTP(recorder, r)
	})
}

func (o *Observer) record(r *http.Request, status int, elapsed time.Duration, requestID, scope string) {
	route, method := routeName(r.URL.Path), methodName(r.Method)
	if scope != "local" && scope != "global" {
		scope = ""
	}
	key := metricKey{route: route, method: method, admissionScope: scope, status: status}
	o.mu.Lock()
	m := o.metrics[key]
	m.count++
	m.durationUS += uint64(elapsed.Microseconds())
	bucket := len(latencyBoundsMS)
	for i, bound := range latencyBoundsMS {
		if elapsed <= time.Duration(bound)*time.Millisecond {
			bucket = i
			break
		}
	}
	m.buckets[bucket]++
	o.metrics[key] = m
	o.mu.Unlock()
	if o.logger != nil {
		o.logger.Info("http_request", "request_id", requestID, "method", method, "route", route, "status", status, "admission_scope", scope, "duration_ms", float64(elapsed.Microseconds())/1000)
	}
}

func (o *Observer) Snapshot() Snapshot {
	o.mu.Lock()
	entries := make([]HTTPMetric, 0, len(o.metrics))
	for key, value := range o.metrics {
		buckets := make([]LatencyBucket, 0, len(value.buckets))
		var cumulative uint64
		for i, count := range value.buckets {
			cumulative += count
			var bound *int64
			if i < len(latencyBoundsMS) {
				v := latencyBoundsMS[i]
				bound = &v
			}
			buckets = append(buckets, LatencyBucket{UpperBoundMS: bound, Count: cumulative})
		}
		entries = append(entries, HTTPMetric{Route: key.route, Method: key.method, Status: key.status, Count: value.count, DurationMicroseconds: value.durationUS, LatencyBuckets: buckets, AdmissionScope: key.admissionScope})
	}
	o.mu.Unlock()
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Route != entries[j].Route {
			return entries[i].Route < entries[j].Route
		}
		if entries[i].Method != entries[j].Method {
			return entries[i].Method < entries[j].Method
		}
		if entries[i].Status != entries[j].Status {
			return entries[i].Status < entries[j].Status
		}
		return entries[i].AdmissionScope < entries[j].AdmissionScope
	})
	result := Snapshot{HTTP: entries}
	if o.db != nil {
		stats := o.db.Stats()
		result.Database = &stats
	}
	return result
}

func (o *Observer) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(o.Snapshot())
	})
}

type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusWriter) WriteHeader(status int) {
	if !w.wroteHeader {
		w.status = status
		w.wroteHeader = true
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func methodName(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodHead:
		return method
	default:
		return "OTHER"
	}
}
func routeName(path string) string {
	switch path {
	case "/api/v1/orders":
		return "/api/v1/orders"
	case "/api/v1/purchase-requests":
		return "/api/v1/purchase-requests"
	case "/health/live", "/health/ready", "/debug/metrics":
		return path
	case "/", "/app.js", "/style.css":
		return "static"
	}
	if strings.HasPrefix(path, "/api/v1/sale-events/") {
		return "/api/v1/sale-events/{id}"
	}
	if strings.HasPrefix(path, "/api/v1/orders/") {
		if strings.HasSuffix(path, "/test-receipt") {
			return "/api/v1/orders/{id}/test-receipt"
		}
		if strings.HasSuffix(path, "/test-pay") {
			return "/api/v1/orders/{id}/test-pay"
		}
		return "/api/v1/orders/{id}"
	}
	return "other"
}
