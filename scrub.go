package tracova

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

const filtered = "[Filtered]"

// secretKeys are compared with keys reduced to lower-case letters and
// digits, as fragments: "X-Api-Key" contains "apikey". The server filters
// again with the project's own list.
var secretKeys = []string{"password", "passwd", "secret", "token", "apikey", "authorization", "cookie",
	"creditcard", "cardnumber", "cvv", "privatekey", "sessionid"}

type scrubber struct{ keys []string }

func newScrubber(extra []string) scrubber {
	s := scrubber{keys: append([]string(nil), secretKeys...)}
	for _, k := range extra {
		if k = reduceKey(k); k != "" {
			s.keys = append(s.keys, k)
		}
	}
	return s
}

func reduceKey(k string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, k)
}

func (s scrubber) secret(key string) bool {
	key = reduceKey(key)
	for _, k := range s.keys {
		if strings.Contains(key, k) {
			return true
		}
	}
	return false
}

// data returns a JSON-safe copy of m with secret values replaced. A value
// that cannot be encoded becomes its text, so one odd value never loses the
// event.
func (s scrubber) data(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if s.secret(k) {
			out[k] = filtered
			continue
		}
		out[k] = s.value(plain(v))
	}
	return out
}

func (s scrubber) value(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if s.secret(k) {
				t[k] = filtered
			} else {
				t[k] = s.value(x)
			}
		}
	case []any:
		for i, x := range t {
			t[i] = s.value(x)
		}
	}
	return v
}

// plain reduces v to what encoding/json decodes to: a private copy.
func plain(v any) (out any) {
	defer func() {
		if recover() != nil {
			out = "(unprintable)"
		}
	}()
	switch t := v.(type) {
	case nil, bool, string:
		return v
	case error:
		return t.Error()
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if dec.Decode(&out) != nil {
		return string(b)
	}
	return out
}

func (s scrubber) stringMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s.secret(k) {
			v = filtered
		}
		out[k] = v
	}
	return out
}

// url filters secret query values and drops credentials.
func (s scrubber) url(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		p, _, _ := strings.Cut(raw, "?")
		return p
	}
	u.User = nil
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			if s.secret(k) {
				q[k] = []string{filtered}
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func (s scrubber) event(e *Event) {
	e.Tags = s.stringMap(e.Tags)
	e.Contexts = s.data(e.Contexts)
	crumbs := make([]Breadcrumb, len(e.Breadcrumbs))
	for i, b := range e.Breadcrumbs {
		b.Data = s.data(b.Data)
		crumbs[i] = b
	}
	e.Breadcrumbs = crumbs
	if e.Request != nil {
		r := *e.Request
		r.URL, r.Headers = s.url(r.URL), s.stringMap(r.Headers)
		e.Request = &r
	}
}
