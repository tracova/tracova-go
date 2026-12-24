package tracova

import (
	"context"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"
)

const maxBreadcrumbs = 100

// scope holds what is attached to events captured with its context.
type scope struct {
	mu          sync.Mutex
	user        *User
	tags        map[string]string
	contexts    map[string]any
	breadcrumbs []Breadcrumb
	attachments []Attachment
	request     *http.Request
	transaction string
	errored     bool
	uncounted   bool  // a health check: no session unless it crashes
	last        error // the last reported error, so a log line does not repeat it
}

type scopeKey struct{}

// WithScope returns a context with its own copy of the current scope: what
// is set on it does not reach other requests. The middlewares do this for
// every request; do it yourself for a background job.
func WithScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, scopeKey{}, scopeOf(ctx).clone())
}

var global = &scope{}

func scopeOf(ctx context.Context) *scope {
	if ctx != nil {
		if s, ok := ctx.Value(scopeKey{}).(*scope); ok {
			return s
		}
	}
	return global
}

func (s *scope) clone() *scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &scope{user: s.user, tags: maps.Clone(s.tags), contexts: maps.Clone(s.contexts),
		breadcrumbs: slices.Clone(s.breadcrumbs), attachments: slices.Clone(s.attachments), request: s.request, transaction: s.transaction}
}

// SetUser says who is affected; without a request scope it applies to the
// whole process.
func SetUser(ctx context.Context, u User) {
	s := scopeOf(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.user = &u
}

// SetTag adds a short searchable value.
func SetTag(ctx context.Context, key, value string) {
	s := scopeOf(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tags == nil {
		s.tags = map[string]string{}
	}
	s.tags[key] = value
}

// SetContext attaches structured data under name.
func SetContext(ctx context.Context, name string, data map[string]any) {
	data, _ = plain(data).(map[string]any)
	s := scopeOf(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.contexts == nil {
		s.contexts = map[string]any{}
	}
	s.contexts[name] = data
}

// AddBreadcrumb records a step; the latest 100 travel with the next event.
func AddBreadcrumb(ctx context.Context, b Breadcrumb) {
	if b.Timestamp.IsZero() {
		b.Timestamp = time.Now()
	}
	b.Timestamp = b.Timestamp.UTC()
	b.Data = maps.Clone(b.Data)
	s := scopeOf(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.breadcrumbs) >= maxBreadcrumbs {
		s.breadcrumbs = slices.Delete(s.breadcrumbs, 0, len(s.breadcrumbs)-maxBreadcrumbs+1)
	}
	s.breadcrumbs = append(s.breadcrumbs, b)
}

// apply fills e from the scope; what the event already has wins.
func (s *scope) apply(e *Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.User == nil && s.user != nil {
		u := *s.user
		e.User = &u
	}
	tags := maps.Clone(s.tags)
	if tags == nil {
		tags = map[string]string{}
	}
	maps.Copy(tags, e.Tags)
	e.Tags = tags
	for k, v := range s.contexts {
		if _, ok := e.Contexts[k]; !ok {
			e.Contexts[k] = v
		}
	}
	e.Breadcrumbs = slices.Clone(s.breadcrumbs)
	e.Attachments = slices.Clone(s.attachments)
	if s.request != nil {
		e.Request = requestInfo(s.request)
		if e.Transaction == "" {
			e.Transaction = s.name()
		}
	}
	if e.Level == LevelError || e.Level == LevelFatal {
		s.errored = true
	}
}

// name is the route being served. ServeMux writes its pattern onto the
// request, so it is known once the handler runs.
func (s *scope) name() string {
	if s.transaction != "" {
		return s.transaction
	}
	if s.request.Pattern != "" {
		return routeName(s.request.Method, s.request.Pattern)
	}
	return ""
}

func (s *scope) reported(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = err
}

func (s *scope) alreadyReported(err error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last != nil && reflect.TypeOf(err).Comparable() && reflect.TypeOf(s.last).Comparable() && equal(s.last, err)
}

// equal survives comparable struct types that hold uncomparable values.
func equal(a, b error) (eq bool) {
	defer func() { _ = recover() }()
	return a == b
}
