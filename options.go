package tracova

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"
)

// Version of the SDK, sent with every envelope.
const Version = "0.2.0"

const sdkName = "tracova.go"

// Options configure a Client. Only DSN is needed.
type Options struct {
	// DSN is the project key's address, https://<key>@<host>/<project_id>.
	// Default: $TRACOVA_DSN. Empty: the client is disabled.
	DSN string
	// Environment defaults to $TRACOVA_ENVIRONMENT, then "production".
	Environment string
	// Release defaults to $TRACOVA_RELEASE, then the VCS revision that
	// `go build` recorded. Release health needs one.
	Release string
	// Service names this program in the log explorer. It defaults to
	// $TRACOVA_SERVICE, then the name of the program file.
	Service string
	// Dist tells apart builds of one release.
	Dist string
	// ServerName defaults to the host name.
	ServerName string
	// SampleRate is the share of events to send, 0 to 1; nil means 1. The
	// project's own sample rate is applied by the server on top of it.
	SampleRate *float64
	// TracesSampleRate is the share of traces started here to record, 0 to 1;
	// nil means the project's setting in Tracova. A trace that another
	// service started keeps that service's decision; 0 turns tracing off.
	TracesSampleRate *float64
	// BeforeSend may change an event, or return nil to drop it. It runs on
	// the goroutine that captured the event. Secrets are filtered after it.
	BeforeSend func(*Event) *Event
	// ScrubKeys are extra key fragments whose values are never sent.
	ScrubKeys []string
	// InAppPrefixes are packages to mark as your own code besides the main
	// module, e.g. other modules of your organization.
	InAppPrefixes []string
	// QueueSize is how many envelopes may wait (default 100). When it is
	// full new ones are dropped and counted.
	QueueSize int
	// DisableSessions turns release health off.
	DisableSessions bool
	// ReportBots tells Tracova about requests of bots, by their user agent,
	// for its Traffic page: crawlers such as GPTBot never run a page's
	// JavaScript, so only the server sees them. Nothing is said about a
	// person's request. It needs Middleware, or that of Gin.
	ReportBots bool
	// ProfileEvery records 10 seconds of the whole process's CPU use this
	// often, e.g. every 10 minutes; at least a minute. 0 turns it off. A
	// profile costs about 1% of CPU while it runs.
	ProfileEvery time.Duration
	// RuntimeMetrics sends goroutines, memory and garbage collection every
	// minute.
	RuntimeMetrics bool
	// Debug writes the SDK's own problems to DebugWriter (default stderr).
	Debug       bool
	DebugWriter io.Writer
	// HTTPClient sends the envelopes (default: a client of its own with a
	// 15 s timeout).
	HTTPClient *http.Client
}

type dsn struct{ base, otlp, key string }

func parseDSN(raw string) (dsn, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	// The parse error would repeat the DSN, so it is not wrapped.
	if err != nil || u.User == nil || u.User.Username() == "" || u.Host == "" {
		return dsn{}, errors.New("tracova: invalid DSN, want https://<key>@<host>/<project_id>")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return dsn{}, fmt.Errorf("tracova: invalid DSN scheme %q", u.Scheme)
	}
	project := strings.Trim(u.Path, "/")
	if project == "" || strings.Contains(project, "/") {
		return dsn{}, errors.New("tracova: the DSN has no project id")
	}
	ingest := u.Scheme + "://" + u.Host + "/api/v1/ingest/"
	return dsn{base: ingest + url.PathEscape(project), otlp: ingest + "otlp", key: u.User.Username()}, nil
}

func (o Options) withDefaults() (Options, error) {
	first := func(vs ...string) string {
		for _, v := range vs {
			if v != "" {
				return v
			}
		}
		return ""
	}
	o.DSN = first(o.DSN, os.Getenv("TRACOVA_DSN"))
	o.Environment = first(o.Environment, os.Getenv("TRACOVA_ENVIRONMENT"), "production")
	o.Release = first(o.Release, os.Getenv("TRACOVA_RELEASE"), vcsRevision())
	o.Service = first(o.Service, os.Getenv("TRACOVA_SERVICE"), filepath.Base(os.Args[0]))
	if o.ServerName == "" {
		o.ServerName, _ = os.Hostname()
	}
	if o.SampleRate != nil && !(*o.SampleRate >= 0 && *o.SampleRate <= 1) {
		return o, fmt.Errorf("tracova: SampleRate %v is not between 0 and 1", *o.SampleRate)
	}
	if r := o.TracesSampleRate; r != nil && !(*r >= 0 && *r <= 1) {
		return o, fmt.Errorf("tracova: TracesSampleRate %v is not between 0 and 1", *r)
	}
	if o.ProfileEvery != 0 && o.ProfileEvery < time.Minute {
		return o, fmt.Errorf("tracova: ProfileEvery %v is under a minute", o.ProfileEvery)
	}
	if o.QueueSize <= 0 {
		o.QueueSize = 100
	}
	if o.DebugWriter == nil {
		o.DebugWriter = os.Stderr
	}
	return o, nil
}

func vcsRevision() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" {
				return s.Value
			}
		}
	}
	return ""
}
