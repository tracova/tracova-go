package tracova

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type item struct {
	Type   string
	Header map[string]any
	Body   map[string]any // nil when the payload is not JSON
	Raw    []byte
}

// fakeIngest keeps the items it accepts; answer may refuse a request first.
type fakeIngest struct {
	*httptest.Server
	mu       sync.Mutex
	items    []item
	requests int
	configs  int
	config   string // answer of the settings endpoint
	answer   func(n int, w http.ResponseWriter) bool
}

func newIngest(t *testing.T) *fakeIngest {
	f := &fakeIngest{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/api/v1/ingest/p1/config" {
			f.configs++
			fmt.Fprint(w, f.config)
			return
		}
		f.requests++
		otlp := r.URL.Path == "/api/v1/ingest/otlp/v1/metrics" && r.Header.Get("Content-Type") == "application/json"
		if (r.URL.Path != "/api/v1/ingest/p1/envelope" && !otlp) || !strings.HasPrefix(r.Header.Get("X-Tracova-Auth"), "key=k1, sdk=tracova.go/") {
			t.Errorf("request %s with auth %q", r.URL.Path, r.Header.Get("X-Tracova-Auth"))
		}
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Errorf("not gzip: %v", err)
			return
		}
		body, _ := io.ReadAll(zr)
		if f.answer != nil && f.answer(f.requests, w) {
			return
		}
		if otlp {
			it := item{Type: "metrics", Raw: body}
			if err := json.Unmarshal(body, &it.Body); err != nil {
				t.Errorf("metrics %q: %v", body, err)
			}
			f.items = append(f.items, it)
			return
		}
		f.items = append(f.items, parse(t, body)...)
		_, _ = w.Write([]byte(`{"id":"x"}`))
	}))
	t.Cleanup(f.Close)
	return f
}

// parse reads the framing the way Ingest does.
func parse(t *testing.T, body []byte) (out []item) {
	br := bufio.NewReader(bytes.NewReader(body))
	_, _ = br.ReadBytes('\n')
	for {
		line, _ := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) == 0 {
			return out
		}
		var h struct {
			Type   string
			Length *int
		}
		if err := json.Unmarshal(line, &h); err != nil {
			t.Fatalf("item header %q: %v", line, err)
		}
		var p []byte
		if h.Length != nil {
			p = make([]byte, *h.Length)
			_, _ = io.ReadFull(br, p)
			_, _ = br.ReadByte()
		} else {
			p, _ = br.ReadBytes('\n')
		}
		it := item{Type: h.Type, Raw: p}
		_ = json.Unmarshal(line, &it.Header)
		if err := json.Unmarshal(p, &it.Body); err != nil && h.Type != "attachment" && h.Type != "profile" {
			t.Fatalf("payload %q: %v", p, err)
		}
		out = append(out, it)
	}
}

func (f *fakeIngest) of(typ string) (out []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, i := range f.items {
		if i.Type == typ {
			out = append(out, i.Body)
		}
	}
	return out
}

func start(t *testing.T, f *fakeIngest, change func(*Options)) *Client {
	o := Options{DSN: strings.Replace(f.URL, "://", "://k1@", 1) + "/p1", Release: "1.0", Environment: "test"}
	if change != nil {
		change(&o)
	}
	global = &scope{}
	if err := Init(o); err != nil {
		t.Fatal(err)
	}
	c := current.Load()
	c.transport.backoff = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() { c.Close(time.Second); current.Store(nil) })
	return c
}

func flush(t *testing.T) {
	t.Helper()
	if !Flush(5 * time.Second) {
		t.Fatal("flush timed out")
	}
}

func dig(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k < 0 {
				k += len(l)
			}
			if k < 0 || k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func want(t *testing.T, got, want any) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

var errBase = errors.New("base")

func TestCaptureErrorChainScopeAndScrubbing(t *testing.T) {
	f := newIngest(t)
	start(t, f, func(o *Options) { o.ScrubKeys = []string{"iban"} })
	ctx := WithScope(context.Background())
	SetUser(ctx, User{ID: "u1"})
	SetTag(ctx, "plan", "pro")
	SetContext(ctx, "order", map[string]any{"id": 7, "IBAN": "RW1", "card": map[string]any{"Card-Number": "4111"}, "odd": "x"})
	AddBreadcrumb(ctx, Breadcrumb{Message: "clicked", Data: map[string]any{"api_key": "s3cret", "fn": func() {}}})
	if id := CaptureError(ctx, fmt.Errorf("pay: %w", errBase)); len(id) != 32 {
		t.Fatalf("id %q", id)
	}
	flush(t)
	evs := f.of("event")
	if len(evs) != 1 {
		t.Fatalf("%d events", len(evs))
	}
	e := evs[0]
	want(t, dig(e, "exception", 0, "value"), "base")
	want(t, dig(e, "exception", 1, "value"), "pay: base")
	want(t, dig(e, "exception", 1, "stacktrace", "frames", -1, "function"), "TestCaptureErrorChainScopeAndScrubbing")
	want(t, dig(e, "user", "id"), "u1")
	want(t, dig(e, "tags", "plan"), "pro")
	want(t, dig(e, "release"), "1.0")
	want(t, dig(e, "contexts", "order", "id"), 7)
	want(t, dig(e, "contexts", "order", "IBAN"), filtered)
	want(t, dig(e, "contexts", "order", "card", "Card-Number"), filtered)
	want(t, dig(e, "breadcrumbs", 0, "data", "api_key"), filtered)
	if dig(e, "breadcrumbs", 0, "data", "fn") == nil {
		t.Error("an unencodable value must become text")
	}
	if global.user != nil {
		t.Error("the request scope leaked into the process scope")
	}
}

func boom() { var m map[string]int; m["x"] = 1 }

func TestMiddlewarePanicStatusAndSessions(t *testing.T) {
	f := newIngest(t)
	start(t, f, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom/{id}", func(http.ResponseWriter, *http.Request) { boom() })
	mux.HandleFunc("GET /err", func(_ http.ResponseWriter, r *http.Request) { CaptureError(r.Context(), errBase) })
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, _ *http.Request) { w.(http.Flusher).Flush() })
	h := Middleware(mux)
	call := func(path string) (panicked any) {
		defer func() { panicked = recover() }()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer s3cret")
		h.ServeHTTP(httptest.NewRecorder(), r)
		return nil
	}
	if call("/boom/7?token=s3cret&page=2") == nil {
		t.Error("the panic must go on to the server")
	}
	call("/err")
	call("/ok")
	flush(t)
	evs := f.of("event")
	if len(evs) != 2 {
		t.Fatalf("%d events", len(evs))
	}
	e := evs[0]
	want(t, e["level"], "fatal")
	want(t, e["transaction"], "GET /boom/{id}")
	want(t, dig(e, "exception", -1, "mechanism", "handled"), false)
	want(t, dig(e, "exception", -1, "stacktrace", "frames", -1, "function"), "boom")
	want(t, dig(e, "request", "headers", "Authorization"), filtered)
	if u := fmt.Sprint(dig(e, "request", "url")); strings.Contains(u, "s3cret") || !strings.Contains(u, "page=2") {
		t.Errorf("url %s", u)
	}
	var exited, errored, crashed float64
	for _, s := range f.of("sessions") {
		want(t, dig(s, "attrs", "release"), "1.0")
		for _, a := range s["aggregates"].([]any) {
			n := func(k string) float64 { v, _ := dig(a, k).(float64); return v }
			exited, errored, crashed = exited+n("exited"), errored+n("errored"), crashed+n("crashed")
		}
	}
	if exited != 1 || errored != 1 || crashed != 1 {
		t.Errorf("sessions: %v exited, %v errored, %v crashed", exited, errored, crashed)
	}
}

func TestRecoverPanicsAgain(t *testing.T) {
	f := newIngest(t)
	start(t, f, nil)
	func() {
		defer func() { want(t, recover(), "bad") }()
		defer Recover(context.Background())
		panic("bad")
	}()
	if evs := f.of("event"); len(evs) != 1 || dig(evs[0], "exception", 0, "value") != "bad" {
		t.Errorf("events %v", evs)
	}
}

func TestSlog(t *testing.T) {
	f := newIngest(t)
	start(t, f, nil)
	var out bytes.Buffer
	l := slog.New(NewSlogHandler(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelWarn}), nil))
	ctx := WithScope(context.Background())
	l.With("svc", "pay").WithGroup("db").InfoContext(ctx, "connected", "password", "s3cret", "ms", 3)
	l.DebugContext(ctx, "noise")
	l.ErrorContext(ctx, "query failed", "err", errBase)
	CaptureError(ctx, errBase)
	l.ErrorContext(ctx, "again", "err", errBase) // already reported
	l.ErrorContext(ctx, "plain")
	flush(t)
	if s := out.String(); strings.Contains(s, "connected") || !strings.Contains(s, "query failed") {
		t.Errorf("next handler got %s", s)
	}
	evs := f.of("event")
	if len(evs) != 3 {
		t.Fatalf("%d events", len(evs))
	}
	want(t, dig(evs[0], "message"), "query failed")
	want(t, dig(evs[0], "exception", 0, "value"), "base")
	want(t, dig(evs[0], "exception", 0, "stacktrace", "frames", -1, "function"), "TestSlog")
	want(t, len(evs[0]["breadcrumbs"].([]any)), 1)
	want(t, dig(evs[0], "breadcrumbs", 0, "data", "svc"), "pay")
	want(t, dig(evs[0], "breadcrumbs", 0, "data", "db.password"), filtered)
	want(t, dig(evs[2], "exception", 0, "value"), "plain")
}

func TestRetriesOutageAndShortLimit(t *testing.T) {
	f := newIngest(t)
	f.answer = func(n int, w http.ResponseWriter) bool {
		if n <= 2 {
			w.WriteHeader(502)
		}
		return n <= 2
	}
	start(t, f, nil)
	CaptureMessage(context.Background(), LevelInfo, "hello")
	flush(t)
	want(t, len(f.of("event")), 1)
}

func TestLongLimitHoldsCategoryAndReports(t *testing.T) {
	f := newIngest(t)
	f.answer = func(n int, w http.ResponseWriter) bool {
		if n == 1 {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(429)
		}
		return n == 1
	}
	start(t, f, nil)
	for range 3 {
		CaptureMessage(context.Background(), LevelInfo, "x")
	}
	flush(t)
	want(t, len(f.of("event")), 0)
	r := f.of("client_report")
	if len(r) != 1 {
		t.Fatalf("%d reports", len(r))
	}
	want(t, dig(r[0], "discarded_events", 0), "map[category:error quantity:3 reason:ratelimit_backoff]")
}

func TestRateLimitHeaderHoldsOnlyItsCategory(t *testing.T) {
	f := newIngest(t)
	f.answer = func(_ int, w http.ResponseWriter) bool {
		w.Header().Set("X-Tracova-Rate-Limits", "60:session:rate, 60:replay:quota")
		return false
	}
	c := start(t, f, nil)
	CaptureMessage(context.Background(), LevelInfo, "x")
	flush(t)
	if !c.transport.isHeld(catSession) || c.transport.isHeld(catError) {
		t.Error("only sessions must be held")
	}
}

func TestBadRequestIsNotRetried(t *testing.T) {
	f := newIngest(t)
	f.answer = func(n int, w http.ResponseWriter) bool {
		if n == 1 {
			w.WriteHeader(401)
		}
		return n == 1
	}
	start(t, f, nil)
	CaptureMessage(context.Background(), LevelInfo, "x")
	flush(t)
	want(t, len(f.of("event")), 0)
	want(t, f.requests, 2) // the refused event, then the report
}

func TestServerAwayNeverBlocks(t *testing.T) {
	f := newIngest(t)
	f.Close()
	c := start(t, f, func(o *Options) { o.QueueSize = 2 })
	begin := time.Now()
	for range 100 {
		CaptureMessage(context.Background(), LevelInfo, "x")
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("capturing took %v", d)
	}
	if Flush(20 * time.Millisecond) {
		t.Error("flush cannot succeed")
	}
	// Counts travel with each attempt and come back when it fails, so they
	// are complete only once the transport has stopped.
	c.Close(10 * time.Millisecond)
	c.transport.mu.Lock()
	n := c.transport.discarded[discardKey{"queue_overflow", catError}]
	c.transport.mu.Unlock()
	if n < 90 {
		t.Errorf("%d overflows", n)
	}
}

func TestSamplingBeforeSendAndSize(t *testing.T) {
	f := newIngest(t)
	mode := ""
	start(t, f, func(o *Options) {
		o.BeforeSend = func(e *Event) *Event {
			switch mode {
			case "drop":
				return nil
			case "panic":
				panic("bug")
			}
			e.Contexts["late"] = map[string]any{"password": "s3cret"}
			return e
		}
	})
	ctx := WithScope(context.Background())
	CaptureMessage(ctx, LevelInfo, "kept")
	mode = "drop"
	want(t, CaptureMessage(ctx, LevelInfo, "x"), "")
	mode = "panic"
	want(t, CaptureMessage(ctx, LevelInfo, "x"), "")
	mode = ""
	SetContext(ctx, "big", map[string]any{"v": strings.Repeat("a", maxEventBytes)})
	CaptureMessage(ctx, LevelInfo, "big")
	flush(t)
	evs := f.of("event")
	if len(evs) != 2 {
		t.Fatalf("%d events", len(evs))
	}
	want(t, dig(evs[0], "contexts", "late", "password"), filtered)
	want(t, evs[1]["contexts"], nil)

	zero := 0.0
	start(t, f, func(o *Options) { o.SampleRate = &zero })
	want(t, CaptureMessage(ctx, LevelInfo, "x"), "")
}

func TestDisabledAndInvalidDSN(t *testing.T) {
	t.Setenv("TRACOVA_DSN", "")
	current.Store(nil)
	want(t, CaptureError(context.Background(), errBase), "") // before Init
	if err := Init(Options{}); err != nil {
		t.Fatal(err)
	}
	want(t, CaptureError(context.Background(), errBase), "")
	want(t, Close(time.Millisecond), true)
	for _, d := range []string{"nope", "https://host/p", "https://k@host/", "ftp://k@host/p", "https://k@host/a/b"} {
		if err := Init(Options{DSN: d}); err == nil {
			t.Errorf("DSN %q accepted", d)
		}
	}
	current.Store(nil)
}

func TestBreadcrumbLimitAndConcurrency(t *testing.T) {
	f := newIngest(t)
	start(t, f, nil)
	ctx := WithScope(context.Background())
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				AddBreadcrumb(ctx, Breadcrumb{Message: "m"})
				SetTag(ctx, fmt.Sprint(i), "v")
			}
			CaptureMessage(ctx, LevelInfo, "c")
		}()
	}
	wg.Wait()
	CaptureMessage(ctx, LevelInfo, "last")
	flush(t)
	evs := f.of("event")
	want(t, len(evs), 21)
	want(t, len(evs[20]["breadcrumbs"].([]any)), maxBreadcrumbs)
}
