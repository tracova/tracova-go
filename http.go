package tracova

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strings"
)

// Middleware gives every request its own scope, reports panics (and lets
// them go on, so the server behaves as before), counts release health and
// records a transaction, continuing the caller's trace.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, done := StartRequest(r)
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			v := recover()
			done(sw.status, v)
			if v != nil {
				panic(v)
			}
		}()
		next.ServeHTTP(sw, r)
	})
}

// StartRequest is for writing a middleware for another framework: it returns
// the request with its own scope, and a function to call from a deferred one
// with the response status and the recovered panic, if any.
func StartRequest(r *http.Request) (*http.Request, func(status int, recovered any)) {
	c := current.Load()
	// A span of an outer middleware must not become this request's parent.
	ctx := context.WithValue(WithScope(r.Context()), spanKey{}, (*Span)(nil))
	ctx, span := c.startTransaction(ctx, "http.server", "", r.Header.Get("Traceparent"))
	r = r.WithContext(ctx)
	s := scopeOf(ctx)
	s.request = r
	return r, func(status int, recovered any) {
		if !c.enabled() {
			return
		}
		crashed := recovered != nil && recovered != http.ErrAbortHandler
		if crashed {
			c.CapturePanic(r.Context(), recovered)
		}
		s.mu.Lock()
		user, errored := "", s.errored || status >= 500
		if s.user != nil {
			user = s.user.ID
		}
		route := s.name()
		uncounted := s.uncounted && !crashed
		s.mu.Unlock()
		if uncounted {
			span.tx.drop()
			return
		}
		if c.opts.ReportBots {
			if crashed {
				status = http.StatusInternalServerError
			}
			c.reportBot(r, status)
		}
		finishRequest(span, r, route, status, crashed)
		c.sessions.add(user, errored, crashed)
	}
}

// finishRequest ends the request's transaction. Without a known route its
// name says so: the address itself would give every id a name of its own.
func finishRequest(span *Span, r *http.Request, route string, status int, crashed bool) {
	if route == "" {
		route = r.Method + " (unknown route)"
	}
	span.rename(route)
	switch {
	case crashed:
		status = http.StatusInternalServerError
	case status == 0:
		status = http.StatusOK
	}
	// As in OpenTelemetry, a 4xx is the client's failure, not this server's.
	if status >= 500 {
		span.SetStatus(StatusError)
	}
	span.SetData("http.request.method", r.Method)
	span.SetData("http.response.status_code", status)
	span.End()
}

// SetRoute names the route being served, e.g. "/users/{id}". Middleware sets
// it by itself for http.ServeMux.
func SetRoute(ctx context.Context, method, pattern string) {
	s := scopeOf(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.transaction = routeName(method, pattern)
}

// routeName: a ServeMux pattern may begin with the method.
func routeName(method, pattern string) string {
	if _, p, ok := strings.Cut(pattern, " "); ok {
		pattern = strings.TrimSpace(p)
	}
	return method + " " + pattern
}

// requestInfo describes r without its body.
func requestInfo(r *http.Request) *Request {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	h := make(map[string]string, len(r.Header))
	for k, v := range r.Header {
		h[k] = strings.Join(v, ", ")
	}
	return &Request{Method: r.Method, URL: scheme + "://" + r.Host + r.URL.RequestURI(), Headers: h}
}

// statusWriter remembers the status and keeps the optional interfaces that
// streaming and websocket handlers look for.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}
