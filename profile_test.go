package tracova

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func burn(d time.Duration) (n int) {
	for end := time.Now().Add(d); time.Now().Before(end); n++ {
	}
	return n
}

func TestProfile(t *testing.T) {
	f := newIngest(t)
	one := 1.0
	c := start(t, f, func(o *Options) { o.TracesSampleRate = &one; o.Service = "reports" })
	ctx, span := StartSpan(context.Background(), "job", "monthly report")
	Profile(ctx, func(ctx context.Context) {
		burn(150 * time.Millisecond)
		Profile(ctx, func(context.Context) {}) // only one at a time: runs unprofiled
	})
	span.End()
	flush(t)
	var got []item
	for _, i := range f.items {
		if i.Type == "profile" {
			got = append(got, i)
		}
	}
	if len(got) != 1 {
		t.Fatalf("%d profiles", len(got))
	}
	h := got[0].Header
	if h["format"] != "pprof" || h["service"] != "reports" || h["transaction"] != "monthly report" || h["trace_id"] != span.TraceID() {
		t.Errorf("header %v", h)
	}
	if !bytes.HasPrefix(got[0].Raw, []byte{0x1f, 0x8b}) {
		t.Error("not a pprof file")
	}
	if c.profiling.Load() {
		t.Error("still profiling")
	}
}

func TestProfileSurvivesPanicAndDisabledClient(t *testing.T) {
	current.Store(nil)
	ran := false
	Profile(context.Background(), func(context.Context) { ran = true })
	if !ran {
		t.Fatal("not run")
	}
	c := start(t, newIngest(t), nil)
	func() {
		defer func() { _ = recover() }()
		Profile(context.Background(), func(context.Context) { panic("x") })
	}()
	if c.profiling.Load() {
		t.Error("a panic leaves the profile running")
	}
	if _, err := NewClient(Options{ProfileEvery: time.Second}); err == nil {
		t.Error("ProfileEvery of a second accepted")
	}
}

func TestAttachments(t *testing.T) {
	f := newIngest(t)
	start(t, f, func(o *Options) {
		o.BeforeSend = func(e *Event) *Event {
			if e.Message == "bare" {
				e.Attachments = nil
			}
			return e
		}
	})
	ctx := WithScope(context.Background())
	data := []byte("line 1\nline 2\n")
	Attach(ctx, Attachment{Name: "in.txt", Data: []byte("old")})
	Attach(ctx, Attachment{Name: "in.txt", Data: data})
	Attach(ctx, Attachment{Name: "blob", ContentType: "application/octet-stream", Data: []byte{0, 1, '\n', 255}})
	Attach(ctx, Attachment{Name: "huge", Data: make([]byte, maxAttachmentBytes+1)})
	data[0] = 'X' // copied when attached
	CaptureMessage(ctx, LevelError, "with files")
	CaptureMessage(ctx, LevelError, "bare")
	CaptureMessage(context.Background(), LevelError, "another scope")
	flush(t)
	var files []item
	for _, i := range f.items {
		if i.Type == "attachment" {
			files = append(files, i)
		}
	}
	if len(files) != 2 || len(f.of("event")) != 3 {
		t.Fatalf("%d attachments, %d events", len(files), len(f.of("event")))
	}
	if string(files[0].Raw) != "line 1\nline 2\n" || !strings.HasPrefix(files[0].Header["content_type"].(string), "text/plain") || files[0].Header["filename"] != "in.txt" {
		t.Errorf("first %v %q", files[0].Header, files[0].Raw)
	}
	if !bytes.Equal(files[1].Raw, []byte{0, 1, '\n', 255}) {
		t.Errorf("second %q", files[1].Raw)
	}
}
