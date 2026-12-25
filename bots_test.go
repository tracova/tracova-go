package tracova

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestIsBot(t *testing.T) {
	raw, err := os.ReadFile("testdata/user-agents.json") // as in Tracova's own test
	if err != nil {
		t.Fatal(err)
	}
	var agents struct{ Bots, People []string }
	if err := json.Unmarshal(raw, &agents); err != nil || len(agents.Bots) < 30 || len(agents.People) < 30 {
		t.Fatalf("%v: %d bots, %d people", err, len(agents.Bots), len(agents.People))
	}
	for _, ua := range agents.Bots {
		if !isBot(ua) {
			t.Errorf("not known as a bot: %s", ua)
		}
	}
	for _, ua := range agents.People {
		if isBot(ua) {
			t.Errorf("taken for a bot: %s", ua)
		}
	}
}

func TestWithoutIDs(t *testing.T) {
	// The same answers as routeOf of @tracova/core.
	for path, want := range map[string]string{
		"": "/", "/": "/", "/orders/1234": "/orders/:id", "/orders/1234/items/7/": "/orders/:id/items/:id/",
		"/u/0b7e4a52-6f0e-4c0e-9a59-0d6a4c1f3b11": "/u/:id", "/c/deadbeef1": "/c/:id", "/c/deadbeef": "/c/deadbeef",
		"/blog/how-to-bake-bread": "/blog/how-to-bake-bread", "/blog/2024-review": "/blog/2024-review", "/v2/pricing": "/v2/pricing",
		"/t/a8Kx_92-kkLmnop0": "/t/:id", "/sitemap.xml": "/sitemap.xml",
	} {
		if got := withoutIDs(path); got != want {
			t.Errorf("%q: %q, want %q", path, got, want)
		}
	}
}

func TestReportBots(t *testing.T) {
	const gpt = "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)"
	const chrome = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	mux := http.NewServeMux()
	limited := false
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGone) })
	mux.HandleFunc("GET /", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /panic", func(http.ResponseWriter, *http.Request) { panic("boom") })
	mux.Handle("GET /health", HealthHandler(nil))
	get := func(path, ua string) {
		defer func() { _ = recover() }()
		r := httptest.NewRequest("GET", "http://shop.example"+path, nil)
		r.Header.Set("User-Agent", ua)
		Middleware(mux).ServeHTTP(httptest.NewRecorder(), r)
	}
	visit := func() {
		get("/orders/77?token=s3cret", gpt)
		get("/", "")
		get("/panic", "ClaudeBot/1.0")
		get("/", chrome)
		get("/app.js", gpt)
		get("/health", "curl/8.7.1")
		get("/", "Go-http-client/1.1")
		if !Flush(5 * time.Second) {
			t.Fatal("not flushed")
		}
	}

	f := newIngest(t)
	start(t, f, nil)
	visit()
	if n := len(f.of("bot_request")); n != 0 {
		t.Fatalf("%d bots reported without the option", n)
	}

	f.answer = func(_ int, w http.ResponseWriter) bool {
		if limited {
			w.Header().Set("X-Tracova-Rate-Limits", "60:bot:rate_limit")
		}
		return false
	}
	start(t, f, func(o *Options) { o.ReportBots = true })
	visit()
	got := f.of("bot_request")
	if len(got) != 3 {
		t.Fatalf("%d bots: %v", len(got), got)
	}
	for i, want := range []map[string]any{
		{"user_agent": gpt, "page": "/orders/:id", "status": 410.0, "host": "shop.example", "method": "GET", "seen_by": "server", "release": "1.0", "environment": "test"},
		{"user_agent": "", "page": "/", "status": 200.0},
		{"user_agent": "ClaudeBot/1.0", "page": "/panic", "status": 500.0},
	} {
		for k, v := range want {
			if got[i][k] != v {
				t.Errorf("bot %d: %s is %v, want %v", i, k, got[i][k], v)
			}
		}
		if id, _ := got[i]["request_id"].(string); len(id) != 32 {
			t.Errorf("bot %d: request_id %q", i, id)
		}
	}

	limited = true
	visit() // is told to wait
	before := len(f.of("bot_request"))
	visit()
	if n := len(f.of("bot_request")); n != before {
		t.Errorf("%d bots reported although the server asked to wait", n-before)
	}
}
