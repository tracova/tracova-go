// A small server that shows every way to report. Run it with a project's DSN:
//
//	TRACOVA_DSN=http://<key>@localhost:8000/<project_id> go run ./examples/server
//	curl localhost:8099/error ; curl localhost:8099/panic/7 ; curl localhost:8099/log ; curl localhost:8099/health
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tracova/tracova-go"
)

var errStock = errors.New("out of stock")

func reserve(id string) error { return fmt.Errorf("reserve %s: %w", id, errStock) }

func main() {
	if err := tracova.Init(tracova.Options{Release: "example@1.0.0", Environment: "development", Debug: true}); err != nil {
		log.Fatal(err)
	}
	defer tracova.Close(3 * time.Second)
	defer tracova.Recover(context.Background())
	slog.SetDefault(slog.New(tracova.NewSlogHandler(slog.NewTextHandler(os.Stdout, nil), nil)))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /error", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		tracova.SetUser(ctx, tracova.User{ID: "user-42"})
		tracova.SetTag(ctx, "plan", "pro")
		slog.InfoContext(ctx, "reserving", "sku", "A-1")
		if err := reserve("A-1"); err != nil {
			tracova.CaptureError(ctx, err)
			http.Error(w, "sorry", http.StatusConflict)
		}
	})
	mux.HandleFunc("GET /panic/{id}", func(_ http.ResponseWriter, r *http.Request) { panic("cannot load " + r.PathValue("id")) })
	mux.HandleFunc("GET /log", func(_ http.ResponseWriter, r *http.Request) {
		slog.ErrorContext(r.Context(), "payment refused", "err", errors.New("card declined"), "order", 7)
	})
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.Handle("GET /health", tracova.HealthHandler(map[string]tracova.Check{
		"stock": func(context.Context) error { return nil }, // e.g. db.PingContext
	}))

	srv := &http.Server{Addr: "localhost:8099", Handler: tracova.Middleware(mux), ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); _ = srv.Shutdown(context.Background()) }()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server stopped", "err", err)
	}
}
