package tracova

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Categories, as the server names them.
const (
	catError   = "error"
	catSession = "session"
	catTrace   = "trace"
	catLog     = "log"
	catMetric  = "metric"
	catProfile = "profile"
	catBot     = "bot"
)

const (
	sessionInterval = time.Minute
	// maxAge is how long an envelope is retried while the server is away.
	maxAge = time.Hour
	// maxHeldRetry: a refusal with a longer Retry-After (a spent quota) drops
	// the envelope instead of holding up the queue.
	maxHeldRetry = time.Minute
)

type envelope struct {
	category, eventID, itemType string
	payloads                    [][]byte       // one item each
	header                      map[string]any // more fields of each item's header
	attachments                 []Attachment   // of the event
	count                       int64          // what it counts as when dropped, if not its items
	queued                      time.Time
}

func (e envelope) size() int64 {
	if e.count > 0 {
		return e.count
	}
	return int64(len(e.payloads))
}

type discardKey struct{ reason, category string }

type transport struct {
	dsn      dsn
	http     *http.Client
	log      *log.Logger
	sessions *sessions
	traces   *batch
	logs     *batch
	bots     *batch
	logAttrs map[string]string // the same for every line
	metrics  *meter
	kick     chan struct{} // a batch is full
	queue    chan envelope
	flushes  chan chan struct{}
	wake     chan struct{} // ends a retry's wait early
	ctx      context.Context
	stop     context.CancelFunc
	done     chan struct{}
	backoff  func(attempt int) time.Duration

	mu        sync.Mutex
	held      map[string]time.Time // category → when it may be sent again
	discarded map[discardKey]int64
}

func newTransport(d dsn, o Options, s *sessions, l *log.Logger) *transport {
	ctx, cancel := context.WithCancel(context.Background())
	t := &transport{dsn: d, http: o.HTTPClient, log: l, sessions: s, queue: make(chan envelope, o.QueueSize),
		flushes: make(chan chan struct{}), wake: make(chan struct{}, 1), ctx: ctx, stop: cancel,
		done: make(chan struct{}), backoff: exponential, held: map[string]time.Time{}, discarded: map[discardKey]int64{}}
	t.kick = make(chan struct{}, 1)
	t.traces = &batch{category: catTrace, maxItems: 90, target: 2 << 20, kick: t.kick, discard: t.discard}
	// The server cuts a log item over 512 KiB or 1000 lines into several.
	t.logs = &batch{category: catLog, maxItems: 500, target: 400 << 10, kick: t.kick, discard: t.discard}
	t.bots = &batch{category: catBot, maxItems: 90, target: 200 << 10, kick: t.kick, discard: t.discard}
	t.metrics = newMeter(o, l)
	t.logAttrs = map[string]string{"service": o.Service, "release": o.Release, "environment": o.Environment}
	if t.http == nil {
		t.http = defaultHTTPClient()
	}
	go t.run()
	return t
}

// exponential: 1 s, 2 s, 4 s … 30 s, with jitter so that many processes do
// not come back at the same moment.
func exponential(attempt int) time.Duration {
	d := 30 * time.Second
	if attempt < 5 {
		d = time.Second << attempt
	}
	return d/2 + rand.N(d/2)
}

func (t *transport) enqueue(e envelope) bool {
	if t.ctx.Err() != nil {
		return false
	}
	e.queued = time.Now()
	select {
	case t.queue <- e:
		return true
	default:
		t.discard("queue_overflow", e.category, 1)
		return false
	}
}

func (t *transport) discard(reason, category string, n int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.discarded[discardKey{reason, category}] += n
}

func (t *transport) run() {
	defer close(t.done)
	tick := time.NewTicker(sessionInterval)
	defer tick.Stop()
	often := time.NewTicker(batchInterval)
	defer often.Stop()
	measured := time.NewTicker(metricInterval)
	defer measured.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case e := <-t.queue:
			t.deliver(e)
		case <-tick.C:
			t.sendSessions()
		case <-often.C:
			t.sendBatches()
		case <-measured.C:
			t.sendMetrics()
		case <-t.kick:
			t.sendBatches()
		case ack := <-t.flushes:
			for n := len(t.queue); n > 0; n-- {
				t.deliver(<-t.queue)
			}
			t.sendBatches()
			t.sendSessions()
			t.sendMetrics()
			t.sendReport()
			close(ack)
		}
	}
}

func (t *transport) flush(timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case t.wake <- struct{}{}:
	default:
	}
	ack := make(chan struct{})
	select {
	case t.flushes <- ack:
	case <-t.done:
		return false
	case <-timer.C:
		return false
	}
	select {
	case <-ack:
		return true
	case <-t.done:
		return false
	case <-timer.C:
		return false
	}
}

func (t *transport) close(timeout time.Duration) bool {
	ok := t.flush(timeout)
	t.stop()
	<-t.done
	return ok
}

func (t *transport) sendSessions() {
	for _, p := range t.sessions.take() {
		t.deliver(envelope{category: catSession, itemType: "sessions", payloads: [][]byte{p}, queued: time.Now()})
	}
}

// sendReport sends the counts of dropped items when no envelope carried them.
func (t *transport) sendReport() {
	t.mu.Lock()
	n := len(t.discarded)
	t.mu.Unlock()
	if n > 0 {
		t.post(envelope{})
	}
}

// deliver sends e, retrying while the server is unreachable or asks to wait.
func (t *transport) deliver(e envelope) {
	for attempt := 0; ; attempt++ {
		if t.isHeld(e.category) {
			t.discard("ratelimit_backoff", e.category, e.size())
			return
		}
		wait, reason := t.post(e)
		if reason == "" {
			return
		}
		if wait < 0 || time.Since(e.queued) > maxAge {
			t.discard(reason, e.category, e.size())
			return
		}
		if wait == 0 {
			wait = t.backoff(attempt)
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-t.wake:
		case <-t.ctx.Done():
			timer.Stop()
			return
		}
		timer.Stop()
	}
}

const giveUp = time.Duration(-1)

// post makes one attempt. reason is empty when the server took it;
// otherwise wait is how long until the next attempt (0 = back off).
func (t *transport) post(e envelope) (wait time.Duration, reason string) {
	var report map[discardKey]int64
	var body []byte
	var err error
	url, contentType := t.dsn.base+"/envelope", "application/x-tracova-envelope"
	if e.category == catMetric {
		// Metrics go in OpenTelemetry's format, to an address of its own.
		url, contentType = t.dsn.otlp+"/v1/metrics", "application/json"
		body, err = zipped(e.payloads[0])
	} else {
		report = t.takeDiscarded()
		body, err = encode(e, report)
	}
	if err != nil {
		t.log.Printf("encode: %v", err)
		return giveUp, "internal_error"
	}
	req, err := http.NewRequestWithContext(t.ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return giveUp, "internal_error"
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("X-Tracova-Auth", t.auth())
	resp, err := t.http.Do(req)
	if err != nil {
		t.restore(report)
		t.log.Printf("send: %v", err)
		return 0, "network_error"
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 == 2 {
		t.holdLimited(resp.Header.Get("X-Tracova-Rate-Limits"))
		return 0, ""
	}
	t.restore(report)
	t.log.Printf("server answered %d: %s", resp.StatusCode, answer)
	retry := retryAfter(resp.Header.Get("Retry-After"))
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		if retry > maxHeldRetry {
			t.hold(e.category, retry)
			return giveUp, "ratelimit_backoff"
		}
		return retry, "ratelimit_backoff"
	case resp.StatusCode >= 500:
		return min(retry, maxHeldRetry), "network_error"
	}
	return giveUp, "send_error"
}

func (t *transport) auth() string { return "key=" + t.dsn.key + ", sdk=" + sdkName + "/" + Version }

func (t *transport) takeDiscarded() map[discardKey]int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := t.discarded
	t.discarded = map[discardKey]int64{}
	return d
}

func (t *transport) restore(d map[discardKey]int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, n := range d {
		t.discarded[k] += n
	}
}

func (t *transport) hold(category string, d time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.held[category] = time.Now().Add(d)
}

func (t *transport) isHeld(category string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return time.Now().Before(t.held[category])
}

// holdLimited reads "<retry_after>:<category>:<reason>, …".
func (t *transport) holdLimited(h string) {
	for _, part := range strings.Split(h, ",") {
		f := strings.Split(strings.TrimSpace(part), ":")
		if len(f) < 2 {
			continue
		}
		if d := retryAfter(f[0]); d > 0 {
			t.hold(f[1], d)
		}
	}
}

func retryAfter(v string) time.Duration {
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 32)
	if err != nil || n < 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// encode writes the gzipped envelope: a header line, then a header and a
// payload line per item.
func encode(e envelope, report map[discardKey]int64) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	enc := json.NewEncoder(zw) // ends every value with a newline
	now := time.Now().UTC()
	head := map[string]any{"sent_at": now, "sdk": map[string]string{"name": sdkName, "version": Version}}
	if e.eventID != "" {
		head["event_id"] = e.eventID
	}
	if err := enc.Encode(head); err != nil {
		return nil, err
	}
	item := func(itemType string, more map[string]any, p []byte) error {
		h := map[string]any{"type": itemType, "length": len(p)}
		maps.Copy(h, more)
		if err := enc.Encode(h); err != nil {
			return err
		}
		_, _ = zw.Write(p)
		_, _ = zw.Write([]byte{'\n'})
		return nil
	}
	for _, p := range e.payloads {
		if err := item(e.itemType, e.header, p); err != nil {
			return nil, err
		}
	}
	for _, a := range e.attachments {
		if err := item("attachment", map[string]any{"filename": a.Name, "content_type": a.ContentType, "attachment_type": "attachment"}, a.Data); err != nil {
			return nil, err
		}
	}
	if len(report) > 0 {
		type count struct {
			Reason   string `json:"reason"`
			Category string `json:"category"`
			Quantity int64  `json:"quantity"`
		}
		counts := make([]count, 0, len(report))
		for k, n := range report {
			counts = append(counts, count{k.reason, k.category, n})
		}
		if err := enc.Encode(map[string]string{"type": "client_report"}); err != nil {
			return nil, err
		}
		if err := enc.Encode(map[string]any{"timestamp": now, "discarded_events": counts}); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func zipped(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(b)
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
