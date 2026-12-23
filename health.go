package tracova

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// healthTimeout is shorter than an uptime monitor's default of 10 s, so
	// a slow dependency is named instead of the request timing out.
	healthTimeout = 5 * time.Second
	// healthFresh is how long one answer serves every caller: the address is
	// usually public and must not become a way to load the database.
	healthFresh = time.Second
)

// Check says whether one dependency works, e.g. (*sql.DB).PingContext.
type Check func(context.Context) error

// HealthHandler answers an uptime monitor: 200 when every check passes, 503
// when one fails or takes longer than 5 s. The body names the checks and
// says only ok or failing; errors stay in your application, so log them in
// the check. Without checks it says that the process serves requests.
//
//	mux.Handle("GET /health", tracova.HealthHandler(map[string]tracova.Check{"db": db.PingContext}))
//
// Its requests do not count for release health.
func HealthHandler(checks map[string]Check) http.Handler {
	h := &health{timeout: healthTimeout, fresh: healthFresh}
	for name, c := range checks {
		h.checks = append(h.checks, &healthCheck{name: name, run: c})
	}
	return h
}

type healthCheck struct {
	name string
	run  Check
	busy atomic.Bool
}

type health struct {
	checks         []*healthCheck
	timeout, fresh time.Duration

	mu   sync.Mutex // held while checking: callers share one run
	at   time.Time
	ok   bool
	body []byte
}

func (h *health) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s := scopeOf(r.Context()); s != global {
		s.mu.Lock()
		s.uncounted = true
		s.mu.Unlock()
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	ok, body := h.state()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if !ok {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_, _ = w.Write(body)
}

func (h *health) state() (bool, []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.body != nil && time.Since(h.at) < h.fresh {
		return h.ok, h.body
	}
	// Not the caller's context: the answer is for everyone.
	ctx, cancel := context.WithTimeout(context.Background(), h.timeout)
	defer cancel()
	results := make([]chan bool, len(h.checks))
	for i, c := range h.checks {
		results[i] = c.start(ctx)
	}
	ok, states := true, map[string]string{}
	for i, c := range h.checks {
		passed := false
		select {
		case passed = <-results[i]:
		case <-ctx.Done():
			select { // it may have finished at the same moment
			case passed = <-results[i]:
			default:
			}
		}
		if passed {
			states[c.name] = "ok"
		} else {
			ok, states[c.name] = false, "failing"
		}
	}
	answer := struct {
		Status string            `json:"status"`
		Checks map[string]string `json:"checks,omitempty"`
	}{"ok", states}
	if !ok {
		answer.Status = "failing"
	}
	h.body, _ = json.Marshal(answer)
	h.ok, h.at = ok, time.Now()
	return h.ok, h.body
}

// start runs the check in the background. One that ignored its deadline and
// is still running fails instead of being started again.
func (c *healthCheck) start(ctx context.Context) chan bool {
	result := make(chan bool, 1)
	if !c.busy.CompareAndSwap(false, true) {
		result <- false
		return result
	}
	go func() {
		passed := false
		defer func() {
			_ = recover() // a panicking check is a failing one
			c.busy.Store(false)
			result <- passed
		}()
		passed = c.run(ctx) == nil
	}()
	return result
}
