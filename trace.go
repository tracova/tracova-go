package tracova

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"maps"
	mrand "math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"
)

// maxSpans is how many child spans the server takes per transaction.
const maxSpans = 1000

// Span statuses. Every other word counts as a failure.
const (
	StatusOK        = "ok"
	StatusCancelled = "cancelled"
	StatusError     = "internal_error"
)

// Span is one timed operation. A nil or unsampled span accepts every call
// and records nothing, so no check is needed. Safe for concurrent use.
type Span struct {
	tx       *transaction
	id       string
	parent   string
	op, name string
	start    time.Time

	mu     sync.Mutex
	status string
	data   map[string]any
	end    time.Time
}

// transaction is a trace's part in this process: its root span and the
// finished spans below it.
type transaction struct {
	client  *Client
	scope   *scope
	traceID string
	sampled bool
	root    *Span
	mu      sync.Mutex
	spans   []*Span
	cut     int64
	done    bool
}

type spanKey struct{}

func spanOf(ctx context.Context) *Span {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(spanKey{}).(*Span)
	return s
}

// SpanFromContext returns the span ctx is in, or nil. Integrations use it to
// add spans only where there is something to add them to.
func SpanFromContext(ctx context.Context) *Span { return spanOf(ctx) }

// StartSpan times an operation, e.g. StartSpan(ctx, "db", "SELECT … FROM
// orders"). Pass the returned context on and defer End. Within a request
// that Middleware serves, or another span, it is a child of it. Otherwise it
// starts a transaction named name: use it for background jobs.
//
// Put no secrets or personal data in name, and no ids in a transaction's:
// Tracova groups by it.
func StartSpan(ctx context.Context, op, name string) (context.Context, *Span) {
	if parent := spanOf(ctx); parent != nil {
		s := &Span{tx: parent.tx, id: newID()[:16], parent: parent.id, op: op, name: name, start: time.Now()}
		return context.WithValue(ctx, spanKey{}, s), s
	}
	return current.Load().startTransaction(WithScope(ctx), op, name, "")
}

// startTransaction continues the trace of a traceparent header, whose
// sampling decision holds for the whole trace, or starts one.
func (c *Client) startTransaction(ctx context.Context, op, name, traceparent string) (context.Context, *Span) {
	if !c.enabled() {
		return ctx, nil
	}
	tx := &transaction{client: c, scope: scopeOf(ctx)}
	root := &Span{tx: tx, id: newID()[:16], op: op, name: name, start: time.Now()}
	tx.root = root
	if id, parent, sampled, ok := parseTraceparent(traceparent); ok {
		tx.traceID, root.parent, tx.sampled = id, parent, sampled && !c.tracesOff()
	} else {
		tx.traceID, tx.sampled = newID(), mrand.Float64() < c.tracesRate()
	}
	return context.WithValue(ctx, spanKey{}, root), root
}

// SetStatus says how the operation went, e.g. StatusError. End sets
// StatusOK when nothing was set.
func (s *Span) SetStatus(status string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

// SetError marks the span as failed when err is not nil; it does not report
// err. Usual form: defer func() { span.SetError(err); span.End() }().
func (s *Span) SetError(err error) {
	if err != nil {
		s.SetStatus(StatusError)
	}
}

// SetData attaches a searchable value.
func (s *Span) SetData(key string, value any) {
	if s == nil || !s.tx.sampled {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = map[string]any{}
	}
	s.data[key] = plain(value)
}

// TraceID joins logs and errors of other tools to the trace.
func (s *Span) TraceID() string {
	if s == nil {
		return ""
	}
	return s.tx.traceID
}

// Traceparent is the W3C header value that lets another service continue the
// trace. Transport sets it by itself.
func (s *Span) Traceparent() string {
	if s == nil {
		return ""
	}
	flags := "00"
	if s.tx.sampled {
		flags = "01"
	}
	return "00-" + s.tx.traceID + "-" + s.id + "-" + flags
}

// End stops the clock; further calls do nothing. Ending a transaction sends
// it with the spans that have ended by then.
func (s *Span) End() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.end.IsZero() {
		s.mu.Unlock()
		return
	}
	s.end = time.Now()
	if s.status == "" {
		s.status = StatusOK
	}
	s.mu.Unlock()
	tx := s.tx
	if !tx.sampled {
		return
	}
	tx.mu.Lock()
	defer tx.mu.Unlock()
	switch {
	case tx.done:
	case s == tx.root:
		tx.done = true
		tx.client.sendTransaction(tx)
	case len(tx.spans) < maxSpans:
		tx.spans = append(tx.spans, s)
	default:
		tx.cut++
	}
}

func (s *Span) rename(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.name = name
}

// drop makes the transaction not worth sending, e.g. a health check.
func (t *transaction) drop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.done = true
}

type spanJSON struct {
	SpanID   string         `json:"span_id"`
	ParentID string         `json:"parent_span_id,omitempty"`
	Op       string         `json:"op"`
	Name     string         `json:"description,omitempty"`
	Start    time.Time      `json:"start_timestamp"`
	End      time.Time      `json:"timestamp"`
	Status   string         `json:"status"`
	Data     map[string]any `json:"data,omitempty"`
}

func (s *Span) json(scrub scrubber) spanJSON {
	s.mu.Lock()
	defer s.mu.Unlock()
	return spanJSON{SpanID: s.id, ParentID: s.parent, Op: s.op, Name: s.name, Start: s.start.UTC(), End: s.end.UTC(),
		Status: s.status, Data: scrub.data(s.data)}
}

// sendTransaction queues tx; the caller holds its lock.
func (c *Client) sendTransaction(tx *transaction) {
	defer func() {
		if v := recover(); v != nil {
			c.log.Printf("transaction lost: %v", v)
		}
	}()
	root := tx.root.json(c.scrub)
	spans := make([]spanJSON, len(tx.spans))
	for i, s := range tx.spans {
		spans[i] = s.json(c.scrub)
	}
	if tx.cut > 0 {
		c.log.Printf("transaction %s: %d spans over the limit of %d", root.Name, tx.cut, maxSpans)
	}
	tx.scope.mu.Lock()
	user, tags := tx.scope.user, c.scrub.stringMap(maps.Clone(tx.scope.tags))
	tx.scope.mu.Unlock()
	trace := map[string]any{"trace_id": tx.traceID, "span_id": root.SpanID, "op": root.Op, "status": root.Status}
	if root.ParentID != "" {
		trace["parent_span_id"] = root.ParentID
	}
	if len(root.Data) > 0 {
		trace["data"] = root.Data
	}
	for {
		body, err := json.Marshal(map[string]any{"event_id": newID(), "type": "transaction", "platform": "go",
			"transaction": root.Name, "start_timestamp": root.Start, "timestamp": root.End, "server_name": c.opts.ServerName,
			"environment": c.opts.Environment, "release": c.opts.Release, "user": user, "tags": tags,
			"contexts": map[string]any{"trace": trace}, "spans": spans})
		if err != nil {
			c.log.Printf("transaction dropped: %v", err)
			return
		}
		if len(body) <= maxEventBytes {
			c.transport.traces.add(body)
			return
		}
		if len(spans) == 0 {
			c.transport.discard("too_large", catTrace, 1)
			return
		}
		spans = spans[:len(spans)/2]
	}
}

// traceContext links an event to the operation it happened in.
func traceContext(ctx context.Context) map[string]any {
	s := spanOf(ctx)
	if s == nil {
		return nil
	}
	return map[string]any{"trace_id": s.tx.traceID, "span_id": s.id}
}

// parseTraceparent reads "00-<trace id>-<span id>-<flags>"; later versions
// may append fields.
func parseTraceparent(h string) (trace, span string, sampled, ok bool) {
	f := strings.Split(strings.TrimSpace(h), "-")
	if len(f) < 4 || len(f[0]) != 2 || f[0] == "ff" || (f[0] == "00" && len(f) != 4) || len(f[3]) != 2 || !hexID(f[1], 32) || !hexID(f[2], 16) {
		return "", "", false, false
	}
	flags, err := hex.DecodeString(f[3])
	return f[1], f[2], err == nil && flags[0]&1 == 1, err == nil
}

// hexID reports whether s is n lower-case hex digits, not all zero.
func hexID(s string, n int) bool {
	return len(s) == n && strings.Trim(s, "0123456789abcdef") == "" && strings.Trim(s, "0") != ""
}

// Transport times the requests of an HTTP client as spans and sends the
// trace on, so that the called service's work appears in the same trace. A
// nil next means http.DefaultTransport. Requests need the context of the
// request being served:
//
//	client := &http.Client{Transport: tracova.Transport(nil)}
//	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
//
// Outside a span it only passes requests on.
func Transport(next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	return roundTripper{next}
}

type roundTripper struct{ next http.RoundTripper }

func (t roundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	if spanOf(r.Context()) == nil {
		return t.next.RoundTrip(r)
	}
	// Without the query: it may hold secrets, and it is never the same twice.
	ctx, span := StartSpan(r.Context(), "http.client", r.Method+" "+r.URL.Scheme+"://"+r.URL.Host+r.URL.Path)
	defer span.End()
	r = r.Clone(ctx) // a RoundTripper must not change the caller's request
	if r.Header.Get("Traceparent") == "" {
		r.Header.Set("Traceparent", span.Traceparent())
	}
	span.SetData("http.request.method", r.Method)
	span.SetData("server.address", r.URL.Hostname())
	resp, err := t.next.RoundTrip(r)
	switch {
	case r.Context().Err() == context.Canceled:
		span.SetStatus(StatusCancelled)
	case err != nil:
		span.SetStatus(StatusError)
	case resp.StatusCode >= 400:
		span.SetStatus(httpStatus(resp.StatusCode))
	}
	if resp != nil {
		span.SetData("http.response.status_code", resp.StatusCode)
	}
	return resp, err
}

func httpStatus(code int) string {
	switch {
	case code >= 500:
		return StatusError
	case code == http.StatusNotFound:
		return "not_found"
	case code == http.StatusTooManyRequests:
		return "resource_exhausted"
	case code == http.StatusUnauthorized, code == http.StatusForbidden:
		return "permission_denied"
	case code >= 400:
		return "invalid_argument"
	}
	return StatusOK
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
