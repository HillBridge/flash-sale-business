package config

import "testing"

func TestLocalAuthRequiresLoopback(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("ENABLE_LOCAL_AUTH", "true")
	for _, tc := range []struct {
		addr    string
		wantErr bool
	}{{":8080", true}, {"0.0.0.0:8080", true}, {"127.0.0.1:8080", false}, {"[::1]:8080", false}} {
		t.Run(tc.addr, func(t *testing.T) {
			t.Setenv("LISTEN_ADDR", tc.addr)
			_, err := Load()
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestPurchaseLimitConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://example")
	t.Setenv("LISTEN_ADDR", "127.0.0.1:8080")
	t.Setenv("ENABLE_LOCAL_AUTH", "true")
	for _, tc := range []struct {
		raw     string
		want    int
		wantErr bool
	}{
		{"", 32, false}, {"12", 12, false}, {"0", 0, true}, {"10001", 0, true}, {"invalid", 0, true},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			t.Setenv("PURCHASE_MAX_IN_FLIGHT", tc.raw)
			cfg, err := Load()
			if (err != nil) != tc.wantErr || (err == nil && cfg.PurchaseMaxInFlight != tc.want) {
				t.Fatalf("limit=%d error=%v", cfg.PurchaseMaxInFlight, err)
			}
		})
	}
}
