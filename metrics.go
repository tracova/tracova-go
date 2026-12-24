package tracova

import (
	"encoding/json"
	"log"
	"log/slog"
	"math"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// metricInterval is how long measurements are added up: each series is
	// one data point a minute, however often it is measured.
	metricInterval = time.Minute
	// maxSeries bounds what one attribute with unbounded values can cost.
	maxSeries = 2000
	// maxWidth is how many buckets a histogram may span; more spread makes
	// them wider.
	maxWidth = 160
	// startScale makes buckets 9% wide.
	startScale = 3
)

// Count adds delta to a counter, e.g. Count("orders.placed", 1,
// slog.String("payment.method", "card")). Tracova shows its rate.
//
// Every combination of attribute values is a series of its own: use values
// from a short list, never ids, addresses or personal data.
func Count(name string, delta float64, attrs ...slog.Attr) {
	current.Load().measure(kindCounter, name, "", delta, attrs)
}

// Gauge records a value that goes up and down, e.g. a queue's length; the
// latest of each minute is kept. unit is "" or a UCUM code such as "By".
func Gauge(name string, value float64, unit string, attrs ...slog.Attr) {
	current.Load().measure(kindGauge, name, unit, value, attrs)
}

// Distribution records one of many values whose spread matters, e.g. an
// order's total. Tracova shows its average and percentiles.
func Distribution(name string, value float64, unit string, attrs ...slog.Attr) {
	current.Load().measure(kindDistribution, name, unit, value, attrs)
}

// Timing is Distribution for a duration, in seconds:
//
//	defer func(start time.Time) { tracova.Timing("report.duration", time.Since(start)) }(time.Now())
func Timing(name string, d time.Duration, attrs ...slog.Attr) {
	current.Load().measure(kindDistribution, name, "s", d.Seconds(), attrs)
}

func (c *Client) measure(kind metricKind, name, unit string, v float64, attrs []slog.Attr) {
	if !c.enabled() {
		return
	}
	defer func() {
		if r := recover(); r != nil { // an attribute's LogValue, say
			c.log.Printf("measurement lost: %v", r)
		}
	}()
	flat := map[string]any{}
	for _, a := range attrs {
		collect(flat, new(error), "", a)
	}
	c.transport.metrics.add(kind, name, unit, v, c.scrub.data(flat))
}

type metricKind byte

const (
	kindCounter metricKind = iota
	kindGauge
	kindDistribution
)

type series struct {
	kind       metricKind
	name, unit string
	attrs      []otlpAttr
	value      float64
	hist       *histogram
}

// meter adds measurements up between sends.
type meter struct {
	log      *log.Logger
	resource []otlpAttr
	runtime  bool
	gcCycles uint64

	mu     sync.Mutex
	since  time.Time
	series map[string]*series
	over   int64 // measurements refused because of maxSeries
}

func newMeter(o Options, l *log.Logger) *meter {
	m := &meter{log: l, runtime: o.RuntimeMetrics, since: time.Now(), series: map[string]*series{}}
	// host.name keeps the gauges of two servers apart.
	for _, kv := range [][2]string{{"service.name", o.Service}, {"service.version", o.Release},
		{"deployment.environment.name", o.Environment}, {"host.name", o.ServerName}} {
		if kv[1] != "" {
			m.resource = append(m.resource, attrOf(kv[0], kv[1]))
		}
	}
	return m
}

func (m *meter) add(kind metricKind, name, unit string, v float64, attrs map[string]any) {
	if name == "" || math.IsNaN(v) || math.IsInf(v, 0) || (kind == kindCounter && v < 0) {
		m.log.Printf("metric %q: %v is not a value for it", name, v)
		return
	}
	list := make([]otlpAttr, 0, len(attrs))
	for k, x := range attrs {
		list = append(list, attrOf(k, x))
	}
	slices.SortFunc(list, func(a, b otlpAttr) int { return strings.Compare(a.Key, b.Key) })
	id, _ := json.Marshal([]any{kind, name, unit, list})
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.series[string(id)]
	if s == nil {
		if len(m.series) >= maxSeries {
			m.over++
			return
		}
		s = &series{kind: kind, name: name, unit: unit, attrs: list}
		if kind == kindDistribution {
			s.hist = newHistogram()
		}
		m.series[string(id)] = s
	}
	switch kind {
	case kindCounter:
		s.value += v
	case kindGauge:
		s.value = v
	case kindDistribution:
		s.hist.add(v)
	}
}

// readRuntime measures the Go runtime itself.
func (m *meter) readRuntime() {
	s := []metrics.Sample{{Name: "/sched/goroutines:goroutines"}, {Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"}, {Name: "/memory/classes/heap/objects:bytes"}, {Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(s)
	v := make([]uint64, len(s))
	for i := range s {
		if s[i].Value.Kind() == metrics.KindUint64 {
			v[i] = s[i].Value.Uint64()
		}
	}
	m.add(kindGauge, "go.goroutine.count", "{goroutine}", float64(v[0]), nil)
	m.add(kindGauge, "go.memory.used", "By", float64(v[1]-v[2]), nil)
	m.add(kindGauge, "go.memory.heap", "By", float64(v[3]), nil)
	m.add(kindCounter, "go.gc.count", "{cycle}", float64(v[4]-m.gcCycles), nil)
	m.gcCycles = v[4]
}

// take returns what was measured since the last call as one OTLP request
// and its number of data points, and how many measurements were refused.
func (m *meter) take(now time.Time) (body []byte, points, over int64) {
	if m.runtime {
		m.readRuntime()
	}
	m.mu.Lock()
	all, since := m.series, m.since
	over, m.over = m.over, 0
	m.series, m.since = map[string]*series{}, now
	m.mu.Unlock()
	if len(all) == 0 {
		return nil, 0, over
	}
	list := make([]otlpMetric, 0, len(all))
	for _, s := range all {
		list = append(list, s.otlp(nanos(since), nanos(now)))
	}
	slices.SortFunc(list, func(a, b otlpMetric) int { return strings.Compare(a.Name, b.Name) })
	body, err := json.Marshal(map[string]any{"resourceMetrics": []any{map[string]any{
		"resource":     map[string]any{"attributes": m.resource},
		"scopeMetrics": []any{map[string]any{"scope": map[string]string{"name": sdkName, "version": Version}, "metrics": list}},
	}}})
	if err != nil {
		m.log.Printf("metrics lost: %v", err)
		return nil, 0, over
	}
	return body, int64(len(list)), over
}

func (t *transport) sendMetrics() {
	now := time.Now()
	body, n, over := t.metrics.take(now)
	if over > 0 {
		t.log.Printf("metrics: over %d series a minute, %d measurements dropped; does an attribute hold ids?", maxSeries, over)
		t.discard("too_many_series", catMetric, over)
	}
	if n > 0 {
		t.deliver(envelope{category: catMetric, payloads: [][]byte{body}, count: n, queued: now})
	}
}

// The parts of OpenTelemetry's JSON format that are used. 64-bit integers
// are strings in it.
type (
	otlpAttr struct {
		Key   string         `json:"key"`
		Value map[string]any `json:"value"`
	}
	otlpMetric struct {
		Name string    `json:"name"`
		Unit string    `json:"unit,omitempty"`
		Sum  *otlpData `json:"sum,omitempty"`
		Gau  *otlpData `json:"gauge,omitempty"`
		Exp  *otlpData `json:"exponentialHistogram,omitempty"`
	}
	otlpData struct {
		Temporality int         `json:"aggregationTemporality,omitempty"`
		Monotonic   bool        `json:"isMonotonic,omitempty"`
		Points      []otlpPoint `json:"dataPoints"`
	}
	otlpPoint struct {
		Start string     `json:"startTimeUnixNano"`
		Time  string     `json:"timeUnixNano"`
		Attrs []otlpAttr `json:"attributes,omitempty"`
		Value *float64   `json:"asDouble,omitempty"`
		*otlpHistogram
	}
)

const temporalityDelta = 1

func attrOf(key string, v any) otlpAttr {
	if b, ok := v.(bool); ok {
		return otlpAttr{key, map[string]any{"boolValue": b}}
	}
	s, ok := v.(string)
	if !ok {
		b, _ := json.Marshal(v)
		s = string(b)
	}
	return otlpAttr{key, map[string]any{"stringValue": s}}
}

func nanos(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }

func (s *series) otlp(start, end string) otlpMetric {
	out, p := otlpMetric{Name: s.name, Unit: s.unit}, otlpPoint{Start: start, Time: end, Attrs: s.attrs}
	switch s.kind {
	case kindCounter:
		p.Value = &s.value
		out.Sum = &otlpData{Temporality: temporalityDelta, Monotonic: true, Points: []otlpPoint{p}}
	case kindGauge:
		p.Value = &s.value
		out.Gau = &otlpData{Points: []otlpPoint{p}}
	case kindDistribution:
		p.otlpHistogram = s.hist.otlp()
		out.Exp = &otlpData{Temporality: temporalityDelta, Points: []otlpPoint{p}}
	}
	return out
}
