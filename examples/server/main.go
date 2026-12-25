// A small server that shows every way to report. Run it with a project's DSN:
//
//	TRACOVA_DSN=http://<key>@localhost:8000/<project_id> go run ./examples/server
//	curl localhost:8099/error ; curl localhost:8099/panic/7 ; curl localhost:8099/log ; curl localhost:8099/ok ; curl localhost:8099/report ; curl localhost:8099/health
package main

import (
	"context"
	"crypto/sha256"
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

// allowBrowser lets the React example call this server; a trace header from
// another origin must be allowed by name.
func allowBrowser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "http://localhost:8098")
		w.Header().Set("Access-Control-Allow-Headers", "traceparent")
		if r.Method == http.MethodOptions {
			return
		}
		next.ServeHTTP(w, r)
	})
}

func main() {
	if err := tracova.Init(tracova.Options{Release: "example@1.0.0", Environment: "development", Debug: true,
		ProfileEvery: 10 * time.Minute, RuntimeMetrics: true, ReportBots: true}); err != nil {
		log.Fatal(err)
	}
	defer tracova.Close(3 * time.Second)
	defer tracova.Recover(context.Background())
	slog.SetDefault(slog.New(tracova.NewSlogHandler(slog.NewTextHandler(os.Stdout, nil), &tracova.SlogOptions{SendLevel: slog.LevelInfo})))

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
	client := &http.Client{Transport: tracova.Transport(nil), Timeout: 5 * time.Second}
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) {
		ctx, span := tracova.StartSpan(r.Context(), "db", "SELECT stock WHERE sku = ?")
		span.SetData("db.system", "postgresql")
		time.Sleep(30 * time.Millisecond) // stands for a query
		span.End()
		slog.InfoContext(ctx, "stock read", "sku", "A-1")
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://localhost:8099/health", nil)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /report", func(w http.ResponseWriter, r *http.Request) {
		ctx, start := r.Context(), time.Now()
		tracova.Profile(ctx, func(context.Context) {
			sum := []byte("report")
			for time.Since(start) < 300*time.Millisecond { // stands for real work
				h := sha256.Sum256(sum)
				sum = h[:]
			}
		})
		tracova.Count("reports.built", 1, slog.String("kind", "monthly"))
		tracova.Timing("report.duration", time.Since(start))
		tracova.Attach(ctx, tracova.Attachment{Name: "report.csv", Data: []byte("sku,stock\nA-1,0\n")})
		tracova.CaptureMessage(ctx, tracova.LevelWarning, "the report is empty")
		fmt.Fprintln(w, "built")
	})
	mux.Handle("GET /health", tracova.HealthHandler(map[string]tracova.Check{
		"stock": func(context.Context) error { return nil }, // e.g. db.PingContext
	}))

	srv := &http.Server{Addr: "localhost:8099", Handler: allowBrowser(tracova.Middleware(mux)), ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); _ = srv.Shutdown(context.Background()) }()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server stopped", "err", err)
	}
}
