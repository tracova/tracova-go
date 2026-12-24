package tracova

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	mrand "math/rand/v2"
	"net/http"
	"runtime"
	"sync/atomic"
	"time"
)

// maxEventBytes stays under the server's 512 KiB per item.
const maxEventBytes = 500 << 10

// Client sends to one project. Most programs use the package functions,
// which use the client made by Init.
type Client struct {
	opts      Options
	scrub     scrubber
	transport *transport // nil when disabled
	sessions  *sessions
	log       *log.Logger
	remote    remote
	profiling atomic.Bool // the runtime allows one CPU profile at a time
}

var current atomic.Pointer[Client]

// Init makes the client that the package functions use. An error means the
// options are wrong; the program can go on, and nothing is sent.
func Init(o Options) error {
	c, err := NewClient(o)
	if err != nil {
		return err
	}
	if old := current.Swap(c); old != nil {
		go old.Close(2 * time.Second)
	}
	return nil
}

// NewClient makes a client of its own, for programs that report to more than
// one project.
func NewClient(o Options) (*Client, error) {
	o, err := o.withDefaults()
	if err != nil {
		return nil, err
	}
	w := io.Discard
	if o.Debug {
		w = o.DebugWriter
	}
	c := &Client{opts: o, scrub: newScrubber(o.ScrubKeys), log: log.New(w, "[tracova] ", log.LstdFlags)}
	if o.DSN == "" {
		c.log.Print("no DSN: nothing will be sent")
		return c, nil
	}
	d, err := parseDSN(o.DSN)
	if err != nil {
		return nil, err
	}
	if !o.DisableSessions && o.Release != "" {
		c.sessions = newSessions(o.Release, o.Environment)
	}
	c.transport = newTransport(d, o, c.sessions, c.log)
	if o.ProfileEvery > 0 {
		go c.profileRegularly(o.ProfileEvery)
	}
	return c, nil
}

// CaptureError reports err with the caller's stack and returns the event id,
// or "" when nothing is sent.
func CaptureError(ctx context.Context, err error) string {
	return current.Load().CaptureError(ctx, err)
}

// CaptureMessage reports a message.
func CaptureMessage(ctx context.Context, level Level, message string) string {
	return current.Load().CaptureMessage(ctx, level, message)
}

// CapturePanic reports a value you recovered yourself. Call it from the
// deferred function, so the stack still shows where the panic happened.
func CapturePanic(ctx context.Context, v any) string { return current.Load().CapturePanic(ctx, v) }

// Recover reports a panic, waits up to two seconds for it to be sent, and
// panics again, so the program behaves as it would without it. Defer it
// directly, first thing in main and in every goroutine:
//
//	defer tracova.Recover(ctx)
func Recover(ctx context.Context) {
	if v := recover(); v != nil {
		c := current.Load()
		c.CapturePanic(ctx, v)
		c.Flush(2 * time.Second)
		panic(v)
	}
}

// Flush waits until what was captured is sent; false means it timed out.
func Flush(timeout time.Duration) bool { return current.Load().Flush(timeout) }

// Close flushes and stops the client. Defer it in main.
func Close(timeout time.Duration) bool { return current.Load().Close(timeout) }

// CaptureError is the client's form of the package function.
func (c *Client) CaptureError(ctx context.Context, err error) string {
	if err == nil || !c.enabled() {
		return ""
	}
	scopeOf(ctx).reported(err)
	return c.capture(ctx, &Event{Level: LevelError,
		Exception: exceptions(err, &Mechanism{Type: "generic", Handled: true}, c.stack())})
}

// CaptureMessage is the client's form of the package function.
func (c *Client) CaptureMessage(ctx context.Context, level Level, message string) string {
	if !c.enabled() {
		return ""
	}
	return c.capture(ctx, &Event{Level: level, Message: message})
}

// CapturePanic is the client's form of the package function.
func (c *Client) CapturePanic(ctx context.Context, v any) string {
	if v == nil || !c.enabled() {
		return ""
	}
	mech, frames := &Mechanism{Type: "panic"}, c.stack()
	ev := &Event{Level: LevelFatal}
	if err, ok := v.(error); ok {
		scopeOf(ctx).reported(err)
		ev.Exception = exceptions(err, mech, frames)
	} else {
		ev.Exception = []Exception{{Type: "panic", Value: fmt.Sprint(v), Mechanism: mech, Stacktrace: &Stacktrace{Frames: frames}}}
	}
	return c.capture(ctx, ev)
}

// Flush is the client's form of the package function.
func (c *Client) Flush(timeout time.Duration) bool { return !c.enabled() || c.transport.flush(timeout) }

// Close is the client's form of the package function.
func (c *Client) Close(timeout time.Duration) bool { return !c.enabled() || c.transport.close(timeout) }

func (c *Client) enabled() bool { return c != nil && c.transport != nil }

// capture completes, filters and queues an event. Nothing in it may break
// the caller: a panic (a BeforeSend bug, say) only loses the event.
func (c *Client) capture(ctx context.Context, e *Event) (id string) {
	defer func() {
		if v := recover(); v != nil {
			c.log.Printf("event lost: %v", v)
			id = ""
		}
	}()
	e.EventID, e.Timestamp, e.Platform = newID(), time.Now().UTC(), "go"
	e.Environment, e.Release, e.Dist, e.ServerName = c.opts.Environment, c.opts.Release, c.opts.Dist, c.opts.ServerName
	if e.Contexts == nil {
		e.Contexts = map[string]any{}
	}
	e.Contexts["runtime"] = map[string]any{"name": "go", "version": runtime.Version(),
		"goroutines": runtime.NumGoroutine(), "num_cpu": runtime.NumCPU()}
	e.Contexts["os"] = map[string]any{"name": runtime.GOOS, "arch": runtime.GOARCH}
	if tr := traceContext(ctx); tr != nil {
		e.Contexts["trace"] = tr
	}
	// Before sampling: the scope also learns that this request had an error.
	scopeOf(ctx).apply(e)
	if r := c.opts.SampleRate; r != nil && mrand.Float64() >= *r {
		c.transport.discard("sample_rate", catError, 1)
		return ""
	}
	if c.opts.BeforeSend != nil {
		if e = c.opts.BeforeSend(e); e == nil {
			c.transport.discard("before_send", catError, 1)
			return ""
		}
	}
	c.scrub.event(e)
	body, err := json.Marshal(e)
	if err == nil && len(body) > maxEventBytes {
		c.log.Printf("event of %d bytes: sent without breadcrumbs and contexts", len(body))
		trace, traced := e.Contexts["trace"]
		if e.Breadcrumbs, e.Contexts = nil, nil; traced {
			e.Contexts = map[string]any{"trace": trace}
		}
		body, err = json.Marshal(e)
	}
	if err != nil || len(body) > maxEventBytes {
		c.log.Printf("event dropped: %d bytes, %v", len(body), err)
		c.transport.discard("too_large", catError, 1)
		return ""
	}
	if !c.transport.enqueue(envelope{category: catError, eventID: e.EventID, itemType: "event", payloads: [][]byte{body},
		attachments: c.fitting(e.Attachments, len(body))}) {
		return ""
	}
	return e.EventID
}

func defaultHTTPClient() *http.Client { return &http.Client{Timeout: 15 * time.Second} }
