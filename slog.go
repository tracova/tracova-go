package tracova

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"time"
)

// SlogOptions configure NewSlogHandler.
type SlogOptions struct {
	// ReportLevel is the lowest level sent as an event (default Error).
	ReportLevel slog.Leveler
	// BreadcrumbLevel is the lowest level kept as a breadcrumb (default Info).
	BreadcrumbLevel slog.Leveler
	// SendLevel is the lowest level sent to Tracova's log explorer, linked to
	// the trace and user of the context. Nil sends none: log lines count
	// towards your plan, and may hold what should not leave the server.
	SendLevel slog.Leveler
}

// NewSlogHandler passes every record to next, your existing handler, and
// tells Tracova: records from ReportLevel up become events, the others
// breadcrumbs of the next event. Log with a request's context
// (slog.ErrorContext) to attach its user, request and breadcrumbs.
//
//	slog.SetDefault(slog.New(tracova.NewSlogHandler(slog.NewJSONHandler(os.Stdout, nil), nil)))
//
// An error among the attributes gives the event its type and chain. One that
// CaptureError has just reported with the same context is not sent twice.
func NewSlogHandler(next slog.Handler, o *SlogOptions) slog.Handler {
	h := &slogHandler{next: next, report: slog.LevelError, crumb: slog.LevelInfo}
	if o != nil && o.ReportLevel != nil {
		h.report = o.ReportLevel
	}
	if o != nil && o.BreadcrumbLevel != nil {
		h.crumb = o.BreadcrumbLevel
	}
	if o != nil {
		h.send = o.SendLevel
	}
	return h
}

type slogHandler struct {
	next          slog.Handler
	report, crumb slog.Leveler
	send          slog.Leveler // nil: none
	attrs         []prefixed
	prefix        string
}

type prefixed struct {
	prefix string
	attr   slog.Attr
}

func (h *slogHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l) || (current.Load().enabled() && h.wants(l))
}

func (h *slogHandler) wants(l slog.Level) bool {
	return l >= min(h.report.Level(), h.crumb.Level()) || h.sends(l)
}

func (h *slogHandler) sends(l slog.Level) bool { return h.send != nil && l >= h.send.Level() }

func (h *slogHandler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	c.next, c.attrs = h.next.WithAttrs(as), slices.Clone(h.attrs)
	for _, a := range as {
		c.attrs = append(c.attrs, prefixed{h.prefix, a})
	}
	return &c
}

func (h *slogHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.next, c.prefix = h.next.WithGroup(name), h.prefix+name+"."
	return &c
}

func (h *slogHandler) Handle(ctx context.Context, r slog.Record) error {
	if c := current.Load(); c.enabled() {
		h.observe(ctx, c, r)
	}
	if !h.next.Enabled(ctx, r.Level) {
		return nil
	}
	return h.next.Handle(ctx, r)
}

func (h *slogHandler) observe(ctx context.Context, c *Client, r slog.Record) {
	report := r.Level >= h.report.Level()
	if !h.wants(r.Level) {
		return
	}
	data := map[string]any{}
	var err error
	for _, p := range h.attrs {
		collect(data, &err, p.prefix, p.attr)
	}
	r.Attrs(func(a slog.Attr) bool { collect(data, &err, h.prefix, a); return true })

	level := levelOf(r.Level)
	if report && (err == nil || !scopeOf(ctx).alreadyReported(err)) {
		e := &Event{Level: level, Logger: "slog", Message: r.Message, Contexts: map[string]any{"log": data}}
		mech, frames := &Mechanism{Type: "slog", Handled: true}, c.stack()
		if err != nil {
			e.Exception = exceptions(err, mech, frames)
			scopeOf(ctx).reported(err)
		} else {
			e.Exception = []Exception{{Type: "log", Value: r.Message, Mechanism: mech, Stacktrace: &Stacktrace{Frames: frames}}}
		}
		c.capture(ctx, e)
	}
	if h.sends(r.Level) {
		c.sendLog(ctx, r, level, data)
	}
	if !report && r.Level < h.crumb.Level() {
		return
	}
	AddBreadcrumb(ctx, Breadcrumb{Timestamp: r.Time, Type: "log", Category: "slog", Level: level, Message: r.Message,
		Data: c.scrub.data(data)})
}

// maxLogBytes keeps one line far below the size of a request.
const maxLogBytes = 64 << 10

func (c *Client) sendLog(ctx context.Context, r slog.Record, level Level, data map[string]any) {
	at := r.Time
	if at.IsZero() {
		at = time.Now()
	}
	line := map[string]any{"timestamp": at.UTC(), "level": level, "body": r.Message, "attributes": c.scrub.data(data)}
	if s := spanOf(ctx); s != nil {
		line["trace_id"], line["span_id"] = s.tx.traceID, s.id
	}
	s := scopeOf(ctx)
	s.mu.Lock()
	if s.user != nil && s.user.ID != "" {
		line["user"] = map[string]string{"id": s.user.ID}
	}
	s.mu.Unlock()
	body, err := json.Marshal(line)
	if err == nil && len(body) > maxLogBytes {
		delete(line, "attributes")
		body, err = json.Marshal(line)
	}
	if err != nil || len(body) > maxLogBytes {
		c.transport.discard("too_large", catLog, 1)
		return
	}
	c.transport.logs.add(body)
}

func collect(data map[string]any, err *error, prefix string, a slog.Attr) {
	v := a.Value.Resolve()
	if v.Kind() == slog.KindGroup {
		if a.Key != "" {
			prefix += a.Key + "."
		}
		for _, g := range v.Group() {
			collect(data, err, prefix, g)
		}
		return
	}
	if a.Key == "" {
		return
	}
	x := v.Any()
	if e, ok := x.(error); ok && e != nil {
		if *err == nil {
			*err = e
		}
		x = errorText(e)
	}
	if v.Kind() == slog.KindDuration {
		x = v.Duration().String()
	}
	data[prefix+a.Key] = x
}

func levelOf(l slog.Level) Level {
	switch {
	case l > slog.LevelError:
		return LevelFatal
	case l == slog.LevelError:
		return LevelError
	case l >= slog.LevelWarn:
		return LevelWarning
	case l >= slog.LevelInfo:
		return LevelInfo
	}
	return LevelDebug
}
