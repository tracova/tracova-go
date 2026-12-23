package tracova

import (
	"encoding/json"
	"sync"
	"time"
)

// maxBuckets stays under the server's 1440 per item. Over it, further users
// of the interval are counted without their id.
const maxBuckets = 1000

type bucketKey struct {
	minute time.Time
	user   string
}

type bucket struct{ exited, errored, crashed int64 }

// sessions counts served requests per minute and user: release health of a
// server. The server hashes the user id on arrival.
type sessions struct {
	release, environment string
	mu                   sync.Mutex
	buckets              map[bucketKey]*bucket
}

func newSessions(release, environment string) *sessions {
	return &sessions{release: release, environment: environment, buckets: map[bucketKey]*bucket{}}
}

func (s *sessions) add(user string, errored, crashed bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := bucketKey{time.Now().UTC().Truncate(time.Minute), user}
	b := s.buckets[k]
	if b == nil {
		if len(s.buckets) >= maxBuckets {
			k.user = ""
			b = s.buckets[k]
		}
		if b == nil {
			b = &bucket{}
			s.buckets[k] = b
		}
	}
	switch {
	case crashed:
		b.crashed++
	case errored:
		b.errored++
	default:
		b.exited++
	}
}

// take empties the counters into at most one payload.
func (s *sessions) take() [][]byte {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	buckets := s.buckets
	s.buckets = map[bucketKey]*bucket{}
	s.mu.Unlock()
	if len(buckets) == 0 {
		return nil
	}
	type agg struct {
		Started time.Time `json:"started"`
		DID     string    `json:"did,omitempty"`
		Exited  int64     `json:"exited,omitempty"`
		Errored int64     `json:"errored,omitempty"`
		Crashed int64     `json:"crashed,omitempty"`
	}
	aggs := make([]agg, 0, len(buckets))
	for k, b := range buckets {
		aggs = append(aggs, agg{k.minute, k.user, b.exited, b.errored, b.crashed})
	}
	p, err := json.Marshal(map[string]any{"aggregates": aggs,
		"attrs": map[string]string{"release": s.release, "environment": s.environment}})
	if err != nil {
		return nil
	}
	return [][]byte{p}
}
