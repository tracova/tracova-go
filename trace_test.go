package tracova

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func allTraces(o *Options) {
	o.TracesSampleRate, o.Release = new(float64), "1.0"
	*o.TracesSampleRate = 1
}

const (
	callerTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	callerSpan  = "00f067aa0ba902b7"
)

func TestOneTraceAcrossServices(t *testing.T) {
	f := newIngest(t)
	start(t, f, allTraces)
	var passedOn string
	stock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		passedOn = r.Header.Get("Traceparent")
		w.WriteHeader(503)
	}))
	defer stock.Close()
	client := &http.Client{Transport: Transport(nil)}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		SetUser(ctx, User{ID: "u1"})
		SetTag(ctx, "plan", "pro")
		dbCtx, db := StartSpan(ctx, "db", "SELECT orders")
		db.SetData("db.system", "postgresql")
		db.SetData("api_key", "s3cret")
		CaptureError(dbCtx, errors.New("slow"))
		db.SetError(errors.New("timeout"))
		db.End()
		db.End()
		req, _ := http.NewRequestWithContext(ctx, "GET", stock.URL+"/stock?token=s3cret", nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		resp.Body.Close()
		if req.Header.Get("Traceparent") != "" {
			t.Error("the caller's request was changed")
		}
		w.WriteHeader(404)
	})
	r := httptest.NewRequest("GET", "/orders/7", nil)
	r.Header.Set("Traceparent", "00-"+callerTrace+"-"+callerSpan+"-01")
	Middleware(mux).ServeHTTP(httptest.NewRecorder(), r)
	flush(t)

	txs := f.of("transaction")
	if len(txs) != 1 {
		t.Fatalf("%d transactions", len(txs))
	}
	tx := txs[0]
	want(t, tx["transaction"], "GET /orders/{id}")
	want(t, dig(tx, "contexts", "trace", "trace_id"), callerTrace)
	want(t, dig(tx, "contexts", "trace", "parent_span_id"), callerSpan)
	want(t, dig(tx, "contexts", "trace", "op"), "http.server")
	want(t, dig(tx, "contexts", "trace", "status"), "ok") // a 404 is the client's failure
	want(t, dig(tx, "user", "id"), "u1")
	want(t, dig(tx, "tags", "plan"), "pro")
	want(t, tx["release"], "1.0")
	root := dig(tx, "contexts", "trace", "span_id")
	want(t, dig(tx, "spans", 0, "op"), "db")
	want(t, dig(tx, "spans", 0, "status"), StatusError)
	want(t, dig(tx, "spans", 0, "parent_span_id"), root)
	want(t, dig(tx, "spans", 0, "data", "api_key"), filtered)
	want(t, dig(tx, "spans", 1, "description"), "GET "+stock.URL+"/stock")
	want(t, dig(tx, "spans", 1, "status"), StatusError)
	want(t, len(tx["spans"].([]any)), 2)
	want(t, passedOn, "00-"+callerTrace+"-"+dig(tx, "spans", 1, "span_id").(string)+"-01")
	ev := f.of("event")[0]
	want(t, dig(ev, "contexts", "trace", "trace_id"), callerTrace)
	want(t, dig(ev, "contexts", "trace", "span_id"), dig(tx, "spans", 0, "span_id"))
}

func TestTraceDecisions(t *testing.T) {
	f := newIngest(t)
	start(t, f, allTraces)
	serve := func(path, traceparent string, h http.HandlerFunc) {
		r := httptest.NewRequest("GET", path, nil)
		if traceparent != "" {
			r.Header.Set("Traceparent", traceparent)
		}
		func() {
			defer func() { _ = recover() }()
			Middleware(h).ServeHTTP(httptest.NewRecorder(), r)
		}()
	}
	var seen string
	serve("/a/1", "00-"+callerTrace+"-"+callerSpan+"-00", func(_ http.ResponseWriter, r *http.Request) {
		seen = spanOf(r.Context()).Traceparent()
	})
	if !strings.HasPrefix(seen, "00-"+callerTrace) || !strings.HasSuffix(seen, "-00") {
		t.Errorf("the caller's decision is not passed on: %s", seen)
	}
	serve("/a/2", "", func(http.ResponseWriter, *http.Request) { panic("x") })
	serve("/health", "", HealthHandler(nil).ServeHTTP)
	for _, bad := range []string{"x", "00-" + strings.Repeat("0", 32) + "-" + callerSpan + "-01", "00-" + callerTrace + "-" + callerSpan + "-zz", "ff-" + callerTrace + "-" + callerSpan + "-01"} {
		serve("/a/3", bad, func(_ http.ResponseWriter, r *http.Request) {
			if id := spanOf(r.Context()).TraceID(); id == callerTrace || len(id) != 32 {
				t.Errorf("%q: trace %s", bad, id)
			}
		})
	}
	flush(t)
	txs := f.of("transaction")
	want(t, len(txs), 5) // the panic and the four new traces
	want(t, txs[0]["transaction"], "GET (unknown route)")
	want(t, dig(txs[0], "contexts", "trace", "status"), StatusError)
}

func TestTracesOffAndDisabled(t *testing.T) {
	f := newIngest(t)
	start(t, f, func(o *Options) { o.TracesSampleRate = new(float64) })
	ctx, span := StartSpan(context.Background(), "job", "nightly")
	if CaptureError(ctx, errors.New("x")); span.TraceID() == "" {
		t.Error("an unsampled trace still has an id")
	}
	span.End()
	flush(t)
	want(t, len(f.of("transaction")), 0)
	want(t, dig(f.of("event")[0], "contexts", "trace", "trace_id"), span.TraceID())
	want(t, f.configs, 0)

	old := current.Swap(nil)
	defer current.Store(old)
	_, none := StartSpan(context.Background(), "job", "nightly")
	none.SetData("a", 1)
	none.SetError(errors.New("x"))
	none.End()
	want(t, none.Traceparent()+none.TraceID(), "")
	if _, err := NewClient(Options{TracesSampleRate: func() *float64 { r := 2.0; return &r }()}); err == nil {
		t.Error("rate 2 accepted")
	}
}

func TestProjectDecidesTheRate(t *testing.T) {
	f := newIngest(t)
	f.config = `{"traces_sample_rate":1}`
	c := start(t, f, nil)
	want(t, f.configs, 0) // asked only when a trace starts
	want(t, c.tracesRate(), defaultTracesRate)
	for end := time.Now().Add(2 * time.Second); c.tracesRate() != 1 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	want(t, c.tracesRate(), 1.0)
	f.mu.Lock()
	defer f.mu.Unlock()
	want(t, f.configs, 1)
}

func TestSpanLimitsAndConcurrency(t *testing.T) {
	f := newIngest(t)
	start(t, f, allTraces)
	ctx, root := StartSpan(context.Background(), "job", "import")
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 60 {
				_, s := StartSpan(ctx, "db", strings.Repeat("x", 600))
				s.SetData("n", 1)
				s.End()
			}
		}()
	}
	wg.Wait()
	_, late := StartSpan(ctx, "db", "late")
	root.End()
	late.End()
	flush(t)
	txs := f.of("transaction")
	want(t, len(txs), 1)
	if n := len(txs[0]["spans"].([]any)); n != 500 { // 1000 spans are over 500 KiB
		t.Errorf("%d spans", n)
	}
}

func TestSlogSendsLines(t *testing.T) {
	f := newIngest(t)
	start(t, f, func(o *Options) { allTraces(o); o.Service = "shop" })
	var out bytes.Buffer
	l := slog.New(NewSlogHandler(slog.NewTextHandler(&out, nil), &SlogOptions{SendLevel: slog.LevelDebug})).With("region", "eu")
	ctx, span := StartSpan(context.Background(), "job", "nightly")
	SetUser(ctx, User{ID: "u1"})
	l.DebugContext(ctx, "detail", "password", "s3cret", "order", 7)
	l.Error("failed")
	slog.New(NewSlogHandler(slog.NewTextHandler(io.Discard, nil), nil)).Info("not asked for")
	flush(t)
	logs := f.of("log")
	want(t, len(logs), 1)
	want(t, logs[0]["service"], "shop")
	want(t, logs[0]["release"], "1.0")
	want(t, len(logs[0]["items"].([]any)), 2)
	line := dig(logs[0], "items", 0)
	want(t, dig(line, "body"), "detail")
	want(t, dig(line, "level"), "debug")
	want(t, dig(line, "trace_id"), span.TraceID())
	want(t, dig(line, "user", "id"), "u1")
	want(t, dig(line, "attributes", "password"), filtered)
	want(t, dig(line, "attributes", "region"), "eu")
	want(t, dig(logs[0], "items", 1, "level"), "error")
	want(t, len(f.of("event")), 1)
	if strings.Contains(out.String(), "detail") {
		t.Error("a line below the next handler's level reached it")
	}
}

func TestBatches(t *testing.T) {
	f := newIngest(t)
	start(t, f, allTraces)
	for range 200 {
		_, s := StartSpan(context.Background(), "job", "tick")
		s.End()
	}
	flush(t)
	want(t, len(f.of("transaction")), 200)
	if f.requests > 6 {
		t.Errorf("%d requests for 200 transactions", f.requests)
	}
	// While the server is away, what waits is bounded; errors have their own
	// room.
	var dropped int64
	b := &batch{category: catTrace, maxItems: 90, target: 2 << 20, kick: make(chan struct{}, 1),
		discard: func(_, _ string, n int64) { dropped += n }}
	for range 20 {
		b.add(make([]byte, 500<<10))
	}
	want(t, dropped, int64(4))
	want(t, len(b.take()), 4)
	want(t, len(b.items), 12)
}
