package tracova

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHeartbeat(t *testing.T) {
	var pings atomic.Int32
	var answer atomic.Int32
	answer.Store(200)
	var first atomic.Int32 // status of the first request, once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pings.Add(1)
		if r.URL.Path != "/ping/s3cret" {
			t.Errorf("followed to %s", r.URL.Path)
		}
		w.Header().Set("Location", "/elsewhere")
		if code := first.Swap(0); code != 0 {
			w.WriteHeader(int(code))
			return
		}
		w.WriteHeader(int(answer.Load()))
	}))
	defer srv.Close()
	h, err := NewHeartbeat(srv.URL + "/ping/s3cret")
	if err != nil {
		t.Fatal(err)
	}
	h.pause = func(int) time.Duration { return time.Millisecond }
	ctx := context.Background()
	check := func(what string, got error, contains string, n int32) {
		t.Helper()
		text := fmt.Sprint(got)
		if (contains == "") != (got == nil) || !strings.Contains(text, contains) && contains != "" || strings.Contains(text, "s3cret") {
			t.Errorf("%s: %v", what, got)
		}
		if p := pings.Swap(0); p != n {
			t.Errorf("%s: %d pings, want %d", what, p, n)
		}
	}
	first.Store(503)
	check("retry", h.Ping(ctx), "", 2)
	for code, c := range map[int32]struct {
		text string
		n    int32
	}{404: {"not in use", 1}, 307: {"answered 307", 1}, 500: {"answered 500", 3}} {
		answer.Store(code)
		check(fmt.Sprint(code), h.Ping(ctx), c.text, c.n)
	}
	answer.Store(500)
	check("a lost ping is not the job's error", h.Do(ctx, func(context.Context) error { return nil }), "", 3)
	answer.Store(200)
	check("failed job", h.Do(ctx, func(context.Context) error { return errors.New("disk full") }), "disk full", 0)
	ended, cancel := context.WithCancel(ctx)
	check("job done as its context ends", h.Do(ended, func(context.Context) error { cancel(); return nil }), "", 1)

	ctx2, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	h.Every(ctx2, time.Hour)
	check("every pings at once and stops", nil, "", 1)

	if s := fmt.Sprintf("%v %+v %#v %s", h, h, h, h); strings.Contains(s, "s3cret") {
		t.Error(s)
	}
	srv.Close()
	check("server away", h.Ping(ctx), "not sent", 0)
}

func TestHeartbeatAddresses(t *testing.T) {
	t.Setenv("TRACOVA_HEARTBEAT_URL", "")
	h, err := NewHeartbeat("")
	if err != nil || h.Ping(context.Background()) != nil {
		t.Errorf("disabled: %v", err)
	}
	h.Every(context.Background(), time.Second) // returns
	for _, bad := range []string{"s3cret", "ftp://h/s3cret", "http://h/\x7fs3cret"} {
		if _, err := NewHeartbeat(bad); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	t.Setenv("TRACOVA_HEARTBEAT_URL", "https://h/x")
	if h, err := NewHeartbeat(""); err != nil || h.address != "https://h/x" {
		t.Error(h, err)
	}
}

func get(h http.Handler, method string) (int, string) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, "/health", nil))
	return w.Code, w.Body.String()
}

func TestHealthHandler(t *testing.T) {
	if code, body := get(HealthHandler(nil), "GET"); code != 200 || body != `{"status":"ok"}` {
		t.Errorf("%d %s", code, body)
	}
	if code, _ := get(HealthHandler(nil), "POST"); code != 405 {
		t.Errorf("POST: %d", code)
	}
	release := make(chan struct{})
	defer close(release)
	var stuck atomic.Int32
	h := HealthHandler(map[string]Check{
		"cache": func(context.Context) error { return nil },
		"db":    func(context.Context) error { return errors.New("password=hunter2") },
		"mail":  func(context.Context) error { panic("nil map") },
		"queue": func(context.Context) error { stuck.Add(1); <-release; return nil }, // ignores its deadline
	}).(*health)
	h.timeout, h.fresh = 50*time.Millisecond, 0
	for range 3 {
		code, body := get(h, "GET")
		if code != 503 || body != `{"status":"failing","checks":{"cache":"ok","db":"failing","mail":"failing","queue":"failing"}}` {
			t.Errorf("%d %s", code, body)
		}
	}
	if n := stuck.Load(); n != 1 {
		t.Errorf("the stuck check was started %d times", n)
	}
}

func TestHealthIsSharedAndRecovers(t *testing.T) {
	var runs atomic.Int32
	var broken atomic.Bool
	h := HealthHandler(map[string]Check{"db": func(context.Context) error {
		runs.Add(1)
		if broken.Load() {
			return errors.New("down")
		}
		return nil
	}}).(*health)
	h.fresh = time.Hour
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, _ := get(h, "HEAD"); code != 200 {
				t.Errorf("%d", code)
			}
		}()
	}
	wg.Wait()
	if n := runs.Load(); n != 1 {
		t.Errorf("%d runs for 50 callers", n)
	}
	h.fresh = 0
	broken.Store(true)
	if code, _ := get(h, "GET"); code != 503 {
		t.Errorf("down: %d", code)
	}
	broken.Store(false)
	if code, _ := get(h, "GET"); code != 200 {
		t.Errorf("up again: %d", code)
	}
}

func TestHealthRequestsAreNotSessions(t *testing.T) {
	f := newIngest(t)
	start(t, f, func(o *Options) { o.Release = "1.0" })
	mux := http.NewServeMux()
	mux.Handle("GET /health", HealthHandler(map[string]Check{"db": func(context.Context) error { return errors.New("down") }}))
	mux.HandleFunc("GET /ok", func(http.ResponseWriter, *http.Request) {})
	for _, path := range []string{"/health", "/health", "/ok"} {
		Middleware(mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	flush(t)
	s := f.of("sessions")
	if len(s) != 1 {
		t.Fatalf("%v", s)
	}
	want(t, dig(s[0], "aggregates", 0, "exited"), float64(1))
	want(t, dig(s[0], "aggregates", 0, "errored"), nil)
}
