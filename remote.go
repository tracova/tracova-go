package tracova

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	// defaultTracesRate is the server's own default, used until the
	// project's setting has arrived.
	defaultTracesRate = 0.1
	remoteEvery       = 10 * time.Minute
)

// remote is what the project's settings on the server decide. It is read the
// first time it matters and then every ten minutes, never by a caller's
// goroutine.
type remote struct {
	mu   sync.Mutex
	rate float64
	next time.Time
}

func (c *Client) tracesOff() bool {
	return c.opts.TracesSampleRate != nil && *c.opts.TracesSampleRate == 0
}

// tracesRate is the option, else the project's setting.
func (c *Client) tracesRate() float64 {
	if r := c.opts.TracesSampleRate; r != nil {
		return *r
	}
	m := &c.remote
	m.mu.Lock()
	defer m.mu.Unlock()
	if now := time.Now(); now.After(m.next) {
		if m.next.IsZero() {
			m.rate = defaultTracesRate
		}
		m.next = now.Add(remoteEvery)
		go c.readRemote()
	}
	return m.rate
}

func (c *Client) readRemote() {
	t := c.transport
	ctx, cancel := context.WithTimeout(t.ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.dsn.base+"/config", nil)
	if err != nil {
		return
	}
	req.Header.Set("X-Tracova-Auth", t.auth())
	resp, err := t.http.Do(req)
	if err != nil {
		c.log.Printf("project settings: %v", err)
		return
	}
	defer resp.Body.Close()
	var in struct {
		Rate *float64 `json:"traces_sample_rate"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&in) != nil ||
		in.Rate == nil || !(*in.Rate >= 0 && *in.Rate <= 1) {
		c.log.Printf("project settings: no usable answer (%s)", resp.Status)
		return
	}
	c.remote.mu.Lock()
	defer c.remote.mu.Unlock()
	c.remote.rate = *in.Rate
}
