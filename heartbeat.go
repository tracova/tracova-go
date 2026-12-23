package tracova

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Heartbeat tells Tracova that a scheduled job ran or that a worker is
// alive. When the pings stop, the heartbeat's monitor becomes missed. It
// works without Init. Its methods are safe for concurrent use.
type Heartbeat struct {
	address string // the credential: never in an error or a log line
	http    *http.Client
	pause   func(attempt int) time.Duration
}

// NewHeartbeat takes the ping address that Tracova showed when the monitor
// was created; empty means $TRACOVA_HEARTBEAT_URL. If that is empty too, the
// heartbeat does nothing, so the same code runs in development.
func NewHeartbeat(pingURL string) (*Heartbeat, error) {
	if pingURL == "" {
		pingURL = os.Getenv("TRACOVA_HEARTBEAT_URL")
	}
	pingURL = strings.TrimSpace(pingURL)
	if pingURL != "" {
		// The parse error would repeat the address, so it is not wrapped.
		if u, err := url.Parse(pingURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, errors.New("tracova: the ping address is not an http or https address")
		}
	}
	return &Heartbeat{address: pingURL, pause: exponential, http: &http.Client{Timeout: 10 * time.Second,
		// Following would hand the address to another host (Referer).
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// String and GoString keep the address out of printed values.
func (h *Heartbeat) String() string { return "tracova.Heartbeat" }

// GoString implements fmt.GoStringer.
func (h *Heartbeat) GoString() string { return h.String() }

const pingAttempts = 3

// Ping reports one run. It tries up to three times, so give ctx a deadline
// where waiting matters.
func (h *Heartbeat) Ping(ctx context.Context) error {
	if h == nil || h.address == "" {
		return nil
	}
	for n := 0; ; n++ {
		status, err := h.once(ctx)
		switch {
		case err == nil && status/100 == 2:
			return nil
		case status == http.StatusNotFound:
			return errors.New("tracova: this ping address is not in use; it may have been rotated or deleted")
		case err == nil:
			err = fmt.Errorf("the server answered %d", status)
		}
		err = fmt.Errorf("tracova: heartbeat not sent: %w", err)
		if retry := status == 0 || status == http.StatusTooManyRequests || status >= 500; !retry || n+1 == pingAttempts {
			return err
		}
		select {
		case <-time.After(h.pause(n)):
		case <-ctx.Done():
			return err
		}
	}
}

// Do runs job and pings when it returns nil. A failed or panicking job sends
// nothing. Do returns the job's error only: a ping that does not arrive is
// what the monitor itself reports.
func (h *Heartbeat) Do(ctx context.Context, job func(context.Context) error) error {
	if err := job(ctx); err != nil {
		return err
	}
	// The job is done even if its context has just ended.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = h.Ping(ctx)
	return nil
}

// Every pings now and then at each interval until ctx ends. It shows that
// the process is alive, not that it makes progress: a worker that can get
// stuck should call Ping from its own loop.
func (h *Heartbeat) Every(ctx context.Context, interval time.Duration) {
	if h == nil || h.address == "" {
		return
	}
	t := time.NewTicker(max(interval, time.Second))
	defer t.Stop()
	for {
		_ = h.Ping(ctx)
		select {
		case <-t.C:
		case <-ctx.Done():
			return
		}
	}
}

func (h *Heartbeat) once(ctx context.Context) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.address, nil)
	if err != nil {
		return http.StatusBadRequest, errors.New("the ping address is not valid")
	}
	req.Header.Set("User-Agent", sdkName+"/"+Version)
	resp, err := h.http.Do(req)
	if err != nil {
		var ue *url.Error // its text has the address
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}
