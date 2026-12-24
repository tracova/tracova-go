package tracova

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// measured returns the data points sent, by metric name.
func measured(t *testing.T, f *fakeIngest) map[string][]map[string]any {
	t.Helper()
	out := map[string][]map[string]any{}
	for _, b := range f.of("metrics") {
		raw, _ := json.Marshal(b)
		var in struct {
			ResourceMetrics []struct {
				ScopeMetrics []struct{ Metrics []map[string]any }
			}
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		for _, m := range in.ResourceMetrics[0].ScopeMetrics[0].Metrics {
			for _, k := range []string{"sum", "gauge", "exponentialHistogram"} {
				if d, ok := m[k].(map[string]any); ok {
					for _, p := range d["dataPoints"].([]any) {
						out[m["name"].(string)] = append(out[m["name"].(string)], p.(map[string]any))
					}
				}
			}
		}
	}
	return out
}

func TestMetrics(t *testing.T) {
	f := newIngest(t)
	start(t, f, nil)
	for range 3 {
		Count("orders", 1, slog.String("method", "card"), slog.String("api_token", "hunter2"))
	}
	Count("orders", 2, slog.String("method", "cash"))
	Count("orders", -1)
	Gauge("queue", 5, "")
	Gauge("queue", 3, "")
	Gauge("queue", math.NaN(), "")
	Timing("latency", 250*time.Millisecond, slog.Group("http", slog.Int("status", 200)), slog.Bool("ok", true))
	flush(t)
	got := measured(t, f)
	if n := len(got["orders"]); n != 2 {
		t.Fatalf("%d series of orders", n)
	}
	total := got["orders"][0]["asDouble"].(float64) + got["orders"][1]["asDouble"].(float64)
	if total != 5 || len(got["queue"]) != 1 || got["queue"][0]["asDouble"] != 3.0 {
		t.Fatalf("points %v", got)
	}
	l := got["latency"][0]
	if l["count"] != "1" || l["sum"] != 0.25 || l["min"] != 0.25 {
		t.Fatalf("latency %v", l)
	}
	raw := string(f.items[0].Raw)
	for _, want := range []string{`"http.status","value":{"stringValue":"200"}`, `"ok","value":{"boolValue":true}`, `"service.version"`, filtered} {
		if !strings.Contains(raw, want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
	if strings.Contains(raw, "hunter2") {
		t.Error("a secret was sent")
	}
	flush(t)
	if n := len(f.of("metrics")); n != 1 {
		t.Errorf("%d requests: nothing new was measured", n)
	}
}

func TestMetricSeriesAreBounded(t *testing.T) {
	f := newIngest(t)
	start(t, f, nil)
	for i := range maxSeries + 7 {
		Count("bad", 1, slog.Int("user", i))
	}
	flush(t)
	if n := len(measured(t, f)["bad"]); n != maxSeries {
		t.Fatalf("%d series", n)
	}
	if r := f.of("client_report"); len(r) != 1 || !strings.Contains(toJSON(r[0]), `"quantity":7`) {
		t.Fatalf("report %v", r)
	}
}

func TestMetricsOverQuotaLeaveErrorsAlone(t *testing.T) {
	f := newIngest(t)
	f.answer = func(n int, w http.ResponseWriter) bool {
		if n > 1 {
			return false
		}
		w.Header().Set("Retry-After", "86400")
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	}
	start(t, f, nil)
	Count("a", 1)
	flush(t)
	Count("a", 1)
	CaptureMessage(context.Background(), LevelInfo, "still arrives")
	flush(t)
	if len(f.of("metrics")) != 0 || len(f.of("event")) != 1 {
		t.Fatalf("items %v", f.items)
	}
}

func TestRuntimeMetrics(t *testing.T) {
	f := newIngest(t)
	start(t, f, func(o *Options) { o.RuntimeMetrics = true })
	flush(t)
	got := measured(t, f)
	for _, n := range []string{"go.goroutine.count", "go.memory.used", "go.memory.heap", "go.gc.count"} {
		if len(got[n]) != 1 {
			t.Errorf("no %s", n)
		}
	}
	if v := got["go.memory.used"][0]["asDouble"].(float64); v < 1e5 || v > 1e12 {
		t.Errorf("memory %v", v)
	}
}

func TestHistogram(t *testing.T) {
	h := newHistogram()
	values := []float64{0, 1, 2, 2.1, 1000, 1e-9, 1e9, -4, -5}
	for _, v := range values {
		h.add(v)
	}
	o := h.otlp()
	if o.Count != "9" || o.Zero != "1" || o.Min != -5 || o.Max != 1e9 || len(o.Pos.Counts) > maxWidth {
		t.Fatalf("%+v", o)
	}
	// Every value lies in its bucket (base^i, base^(i+1)].
	base := math.Exp2(math.Exp2(-float64(o.Scale)))
	var n int
	for i, c := range o.Pos.Counts {
		want, _ := strconv.Atoi(c)
		lo, hi, in := math.Pow(base, float64(o.Pos.Offset+i)), math.Pow(base, float64(o.Pos.Offset+i+1)), 0
		for _, v := range values {
			if v > lo*(1+1e-12) && v <= hi*(1+1e-12) {
				in++
			}
		}
		if in != want {
			t.Errorf("bucket (%g, %g] holds %d, want %d", lo, hi, want, in)
		}
		n += want
	}
	if n != 6 {
		t.Errorf("%d positive values", n)
	}
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
