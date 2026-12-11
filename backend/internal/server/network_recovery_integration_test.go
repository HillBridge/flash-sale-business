package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/purchase"
)

// testDBProxy only owns connections opened by this test; it never stops the DB.
type testDBProxy struct {
	listener    net.Listener
	upstream    string
	mu          sync.Mutex
	down        bool
	connections map[net.Conn]struct{}
	acceptDone  chan struct{}
	workers     sync.WaitGroup
}

func newTestDBProxy(t *testing.T, upstream string) *testDBProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &testDBProxy{listener: ln, upstream: upstream, connections: make(map[net.Conn]struct{}), acceptDone: make(chan struct{})}
	go p.accept()
	t.Cleanup(func() { _ = p.listener.Close(); <-p.acceptDone; p.setDown(true); p.workers.Wait() })
	return p
}

func (p *testDBProxy) accept() {
	defer close(p.acceptDone)
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		if p.down {
			p.mu.Unlock()
			_ = client.Close()
			continue
		}
		p.connections[client] = struct{}{}
		p.workers.Add(1)
		p.mu.Unlock()
		go func() {
			defer p.workers.Done()
			defer func() { _ = client.Close(); p.mu.Lock(); delete(p.connections, client); p.mu.Unlock() }()
			upstream, err := net.DialTimeout("tcp", p.upstream, 2*time.Second)
			if err != nil {
				return
			}
			p.mu.Lock()
			if p.down {
				p.mu.Unlock()
				_ = upstream.Close()
				return
			}
			p.connections[upstream] = struct{}{}
			p.mu.Unlock()
			defer func() { _ = upstream.Close(); p.mu.Lock(); delete(p.connections, upstream); p.mu.Unlock() }()
			done := make(chan struct{}, 2)
			go func() { _, _ = io.Copy(upstream, client); done <- struct{}{} }()
			go func() { _, _ = io.Copy(client, upstream); done <- struct{}{} }()
			<-done
			_ = client.Close()
			_ = upstream.Close()
			<-done
		}()
	}
}

func (p *testDBProxy) setDown(down bool) {
	p.mu.Lock()
	p.down = down
	var connections []net.Conn
	if down {
		for conn := range p.connections {
			connections = append(connections, conn)
		}
	}
	p.mu.Unlock()
	for _, conn := range connections {
		_ = conn.Close()
	}
}

func TestDatabaseNetworkDisconnectAndRecovery(t *testing.T) {
	db, event := recoveryFixture(t)
	dsn := os.Getenv("TEST_DATABASE_URL")
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Fatal("TEST_DATABASE_URL must be a PostgreSQL URL")
	}
	port := parsed.Port()
	if port == "" {
		port = "5432"
	}
	proxy := newTestDBProxy(t, net.JoinHostPort(parsed.Hostname(), port))
	parsed.Host = proxy.listener.Addr().String()
	proxied, err := database.Open(parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxied.Close() })
	svc := purchase.Service{DB: proxied}
	h := NewLocalHandler(func(ctx context.Context) error { return database.CheckReady(ctx, proxied) }, svc, svc, svc, svc, svc)
	request := func(method, path string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("X-Local-User", "network-user")
		r.Header.Set("Idempotency-Key", "network-key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := request(http.MethodGet, "/health/ready", nil); w.Code != http.StatusOK {
		t.Fatalf("initial readiness=%d body=%s", w.Code, w.Body.String())
	}
	proxy.setDown(true)
	if w := request(http.MethodGet, "/health/ready", nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("disconnected readiness=%d body=%s", w.Code, w.Body.String())
	}
	body := []byte(fmt.Sprintf(`{"event_id":%q}`, event))
	if w := request(http.MethodPost, "/api/v1/orders", body); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("disconnected purchase=%d body=%s", w.Code, w.Body.String())
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM flash_sale.purchase_requests WHERE event_id=$1`, event).Scan(&count); err != nil || count != 0 {
		t.Fatalf("requests=%d err=%v", count, err)
	}
	proxy.setDown(false)
	ready := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if w := request(http.MethodGet, "/health/ready", nil); w.Code == http.StatusOK {
			ready = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !ready {
		t.Fatal("readiness did not recover after network restoration")
	}
	w := request(http.MethodPost, "/api/v1/orders", body)
	if w.Code != http.StatusOK {
		t.Fatalf("recovered purchase=%d body=%s", w.Code, w.Body.String())
	}
	w = request(http.MethodPost, "/api/v1/orders", body)
	if w.Code != http.StatusOK {
		t.Fatalf("replayed purchase=%d body=%s", w.Code, w.Body.String())
	}
	var available, reserved, orders, movements int
	if err := db.QueryRow(`SELECT available_quantity,reserved_quantity,(SELECT count(*) FROM flash_sale.orders WHERE event_id=$1),(SELECT count(*) FROM flash_sale.inventory_movements m JOIN flash_sale.orders o ON o.id=m.order_id WHERE o.event_id=$1 AND m.action='reserve') FROM flash_sale.inventories WHERE event_id=$1`, event).Scan(&available, &reserved, &orders, &movements); err != nil {
		t.Fatal(err)
	}
	if available != 0 || reserved != 1 || orders != 1 || movements != 1 {
		t.Fatalf("available=%d reserved=%d orders=%d movements=%d", available, reserved, orders, movements)
	}
}
