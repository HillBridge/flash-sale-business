package config

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"time"
)

type Config struct {
	ListenAddr          string
	DatabaseURL         string
	LocalAuth           bool
	PurchaseMaxInFlight int
	ShutdownTimeout     time.Duration
}

func Load() (Config, error) {
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return Config{}, fmt.Errorf("invalid LISTEN_ADDR: %w", err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return Config{}, fmt.Errorf("invalid LISTEN_ADDR port: %q", port)
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}
	localAuth := os.Getenv("ENABLE_LOCAL_AUTH")
	if localAuth != "" && localAuth != "true" && localAuth != "false" {
		return Config{}, fmt.Errorf("ENABLE_LOCAL_AUTH must be true or false")
	}
	if localAuth == "true" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return Config{}, fmt.Errorf("local auth requires a loopback LISTEN_ADDR")
		}
	}
	maxInFlight := 32 // Local starting value; tune from measured capacity.
	if raw := os.Getenv("PURCHASE_MAX_IN_FLIGHT"); raw != "" {
		maxInFlight, err = strconv.Atoi(raw)
		if err != nil || maxInFlight < 1 || maxInFlight > 10000 {
			return Config{}, fmt.Errorf("PURCHASE_MAX_IN_FLIGHT must be between 1 and 10000")
		}
	}
	return Config{ListenAddr: addr, DatabaseURL: databaseURL, LocalAuth: localAuth == "true", PurchaseMaxInFlight: maxInFlight, ShutdownTimeout: 10 * time.Second}, nil
}
