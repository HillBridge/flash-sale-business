package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"flash-sale/backend/internal/config"
	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/observability"
	"flash-sale/backend/internal/purchase"
	"flash-sale/backend/internal/server"
	"flash-sale/backend/internal/worker"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	db, err := database.Open(cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	listener, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	check := func(ctx context.Context) error {
		return database.CheckReady(ctx, db)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	handler := server.NewHandler(check)
	var workerDone chan struct{}
	if cfg.LocalAuth {
		log.Print("local test authentication enabled")
		service := purchase.Service{DB: db}
		handler = server.NewLocalHandler(check, server.NewLimitedBuyer(service, cfg.PurchaseMaxInFlight), service, service, service, service)
		workerDone = make(chan struct{})
		go func() { defer close(workerDone); worker.RunLocalExpiry(ctx, service) }()
		if dir := os.Getenv("FRONTEND_DIR"); dir != "" {
			mux := http.NewServeMux()
			mux.Handle("/api/", handler)
			mux.Handle("/health/", handler)
			for path, file := range map[string]string{"GET /{$}": "index.html", "GET /app.js": "app.js", "GET /style.css": "style.css"} {
				filename := filepath.Join(dir, file)
				mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Cache-Control", "no-store")
					http.ServeFile(w, r, filename)
				})
			}
			handler = mux
		}
	}
	observer := observability.New(slog.New(slog.NewJSONHandler(os.Stdout, nil)), db)
	if cfg.LocalAuth {
		mux := http.NewServeMux()
		mux.Handle("GET /debug/metrics", observer.Handler())
		mux.Handle("/", handler)
		handler = mux
	}
	handler = observer.Middleware(handler)
	srv := &http.Server{Addr: cfg.ListenAddr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(listener) }()
	log.Printf("HTTP server listening on %s", cfg.ListenAddr)
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("graceful shutdown: %v", err)
			_ = srv.Close()
		}
	}
	stop()
	if workerDone != nil {
		<-workerDone
	}
}
