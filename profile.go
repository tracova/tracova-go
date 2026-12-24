package tracova

import (
	"bytes"
	"context"
	"math/rand/v2"
	"runtime/pprof"
	"time"
)

const (
	profileLength = 10 * time.Second
	// maxProfileBytes is the server's limit.
	maxProfileBytes = 640 << 10
)

// Profile runs f and records where its CPU time goes, as a flame graph
// linked to the transaction ctx belongs to. Use it for work of some seconds;
// at 100 samples a second a short request says little.
//
// Go profiles the whole process, so the graph also shows what other
// goroutines did meanwhile, and only one profile can run at a time: f runs
// unprofiled while another one does.
func Profile(ctx context.Context, f func(context.Context)) {
	defer current.Load().profile(ctx)()
	f(ctx)
}

// profileRegularly records profileLength every interval. The first start is
// random, so that many processes do not do it at the same moment.
func (c *Client) profileRegularly(every time.Duration) {
	wait := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
			return true
		case <-c.transport.ctx.Done():
			return false
		}
	}
	for d := rand.N(every); wait(d); d = every - profileLength {
		stop := c.profile(context.Background())
		going := wait(profileLength)
		stop()
		if !going {
			return
		}
	}
}

// profile starts a profile and returns what ends and sends it.
func (c *Client) profile(ctx context.Context) (stop func()) {
	if !c.enabled() || !c.profiling.CompareAndSwap(false, true) {
		return func() {}
	}
	var buf bytes.Buffer
	if err := pprof.StartCPUProfile(&buf); err != nil {
		c.profiling.Store(false)
		c.log.Printf("no profile: %v", err) // e.g. net/http/pprof is recording one
		return func() {}
	}
	return func() {
		pprof.StopCPUProfile()
		c.profiling.Store(false)
		if buf.Len() > maxProfileBytes {
			c.transport.discard("too_large", catProfile, 1)
			return
		}
		header := map[string]any{"format": "pprof", "platform": "go", "service": c.opts.Service, "release": c.opts.Release, "environment": c.opts.Environment}
		if s := spanOf(ctx); s != nil {
			header["trace_id"], header["span_id"] = s.tx.traceID, s.id
			header["transaction"] = s.tx.name()
		}
		c.transport.enqueue(envelope{category: catProfile, itemType: "profile", header: header, payloads: [][]byte{buf.Bytes()}})
	}
}

// name is the transaction's: a request's route, or what StartSpan was given.
func (t *transaction) name() string {
	t.scope.mu.Lock()
	route := ""
	if t.scope.request != nil {
		route = t.scope.name()
	}
	t.scope.mu.Unlock()
	if route != "" && t.root.op == "http.server" {
		return route
	}
	t.root.mu.Lock()
	defer t.root.mu.Unlock()
	return t.root.name
}
