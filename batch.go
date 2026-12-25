package tracova

import (
	"encoding/json"
	"sync"
	"time"
)

const (
	// batchInterval is how long transactions and log lines are collected, so
	// a busy server does not send a request for each.
	batchInterval = 5 * time.Second
	// maxPendingBytes bounds what waits while the server is away.
	maxPendingBytes = 8 << 20
)

// batch collects payloads of one category between sends. Errors do not wait
// here and do not share this room.
type batch struct {
	category         string
	maxItems, target int // a full batch: number of payloads, bytes
	kick             chan struct{}
	discard          func(reason, category string, n int64)

	mu    sync.Mutex
	items [][]byte
	bytes int
}

func (b *batch) add(p []byte) {
	b.mu.Lock()
	if b.bytes+len(p) > maxPendingBytes {
		b.mu.Unlock()
		b.discard("queue_overflow", b.category, 1)
		return
	}
	b.items = append(b.items, p)
	b.bytes += len(p)
	full := len(b.items) >= b.maxItems || b.bytes >= b.target
	b.mu.Unlock()
	if full {
		select {
		case b.kick <- struct{}{}:
		default:
		}
	}
}

// take removes the oldest payloads that fit one request; nil when empty.
func (b *batch) take() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, size := 0, 0
	for n < len(b.items) && n < b.maxItems && (n == 0 || size+len(b.items[n]) <= b.target) {
		size += len(b.items[n])
		n++
	}
	out := b.items[:n:n]
	b.items, b.bytes = b.items[n:], b.bytes-size
	if len(b.items) == 0 {
		b.items = nil // let the sent payloads go
	}
	return out
}

// sendBatches sends everything collected.
func (t *transport) sendBatches() {
	for p := t.bots.take(); p != nil; p = t.bots.take() {
		t.deliver(envelope{category: catBot, itemType: "bot_request", payloads: p, queued: time.Now()})
	}
	for p := t.traces.take(); p != nil; p = t.traces.take() {
		t.deliver(envelope{category: catTrace, itemType: "transaction", payloads: p, queued: time.Now()})
	}
	for p := t.logs.take(); p != nil; p = t.logs.take() {
		lines := make([]json.RawMessage, len(p))
		for i := range p {
			lines[i] = p[i]
		}
		item := map[string]any{"items": lines}
		for k, v := range t.logAttrs {
			item[k] = v
		}
		body, err := json.Marshal(item)
		if err != nil {
			t.log.Printf("log lines lost: %v", err)
			continue
		}
		t.deliver(envelope{category: catLog, itemType: "log", payloads: [][]byte{body}, count: int64(len(p)), queued: time.Now()})
	}
}
