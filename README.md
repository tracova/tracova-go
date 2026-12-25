# Tracova for Go

[![Latest version](https://img.shields.io/github/v/tag/tracova/tracova-go?filter=v*&sort=semver&label=version)](https://github.com/tracova/tracova-go/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/tracova/tracova-go.svg)](https://pkg.go.dev/github.com/tracova/tracova-go)
[![CI](https://github.com/tracova/tracova-go/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/tracova/tracova-go/actions/workflows/ci.yml)
[![Go version](https://img.shields.io/github/go-mod/go-version/tracova/tracova-go)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

The official Go SDK of Tracova. It reports errors, panics, traces, logs, metrics, CPU profiles, release health and uptime of a Go application.

- **No dependencies.** The standard library only; Go 1.23 or newer.
- **Never in the way.** Capturing does not block. When Tracova is unreachable, your program does not notice.
- **Careful with data.** Secrets are filtered before anything leaves the process; request bodies and query arguments are never read.

```go
if err := pay(ctx); err != nil {
	tracova.CaptureError(ctx, err) // with its stack, chain, user, request and trace
}
```

**Contents:** [Install](#install) · [Quick start](#quick-start) · [Tutorial](#tutorial-your-first-error-in-five-minutes) · [Production checklist](#production-checklist) · Guides: [Gin](#gin), [Logs](#logs), [Traces](#traces), [Database](#database-queries), [Metrics](#metrics), [CPU profiles](#cpu-profiles), [Context](#context), [Uptime](#uptime), [Bots](#bots) · [Options](#options) · [Good to know](#good-to-know) · [Troubleshooting](#troubleshooting) · [Versions](#versions)

## Install

```bash
go get github.com/tracova/tracova-go
```

| Package | Import | For |
|---|---|---|
| `tracova` | `github.com/tracova/tracova-go` | Everything below, and `net/http` |
| `tracovasql` | `github.com/tracova/tracova-go/sql` | Spans for `database/sql` queries; comes with the first |
| `tracovagin` | `github.com/tracova/tracova-go/gin` | [Gin](https://gin-gonic.com); a module of its own: `go get github.com/tracova/tracova-go/gin` |

## Quick start

Copy the DSN from your project's settings in Tracova, under **keys**:

```bash
export TRACOVA_DSN='https://<key>@<host>/<project_id>'
```

```go
package main

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/tracova/tracova-go"
)

func main() {
	if err := tracova.Init(tracova.Options{Release: "shop@1.4.0", Environment: "production"}); err != nil {
		log.Print(err) // wrong options: the program runs, nothing is sent
	}
	defer tracova.Close(2 * time.Second)
	defer tracova.Recover(context.Background())

	mux := http.NewServeMux()
	log.Print(http.ListenAndServe(":8080", tracova.Middleware(mux)))
}
```

`Middleware` reports panics, records traces and counts release health. Report the errors that you handle with `tracova.CaptureError(ctx, err)`. Without a DSN every function does nothing, so the same code runs in development and in tests.

## Tutorial: your first error in five minutes

**1. A new program.**

```bash
mkdir hello-tracova && cd hello-tracova
go mod init hello-tracova
go get github.com/tracova/tracova-go
```

**2. Save this as `main.go`.** One address fails with an error, the other panics.

```go
package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/tracova/tracova-go"
)

var errStock = errors.New("out of stock")

func reserve(sku string) error { return fmt.Errorf("reserve %s: %w", sku, errStock) }

func main() {
	if err := tracova.Init(tracova.Options{Release: "hello@1.0.0", Environment: "development", Debug: true}); err != nil {
		log.Fatal(err)
	}
	defer tracova.Close(2 * time.Second)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /buy/{sku}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		tracova.SetUser(ctx, tracova.User{ID: "42"})
		tracova.SetTag(ctx, "plan", "pro")
		if err := reserve(r.PathValue("sku")); err != nil {
			id := tracova.CaptureError(ctx, err)
			http.Error(w, "Sorry. Reference: "+id, http.StatusConflict)
		}
	})
	mux.HandleFunc("GET /crash", func(http.ResponseWriter, *http.Request) { panic("nobody expected this") })

	log.Print(http.ListenAndServe("localhost:8080", tracova.Middleware(mux)))
}
```

**3. Run it** with your project's DSN, and call both from another terminal:

```bash
TRACOVA_DSN='https://<key>@<host>/<project_id>' go run .

curl localhost:8080/buy/A-1     # Sorry. Reference: 0f8c…
curl localhost:8080/crash       # the connection closes: that is a panic
```

**4. Look at the project's issues in Tracova.** There are two. Open "out of stock": you see the whole chain of the error, the line in `reserve`, the request, user `42` and the tag `plan`. Repeat the first `curl`: it is the same issue with two events, not a new one.

**5. Next steps:** [send your logs](#logs), [time your queries](#database-queries), and read the [production checklist](#production-checklist). [`examples/server`](examples/server/main.go) shows every feature in one file.

## Production checklist

- [ ] **`TRACOVA_DSN` comes from the environment**, not from the code: each environment can then have its own project or none.
- [ ] **`Release` is set** to the version you deploy, e.g. `shop@1.4.0`. Without it there is no release health, and nobody can tell which deploy broke something. Default: the commit that `go build` recorded.
- [ ] **`Environment` is set** wherever it is not `production`.
- [ ] **`defer tracova.Close(2 * time.Second)`** in `main`, and a graceful shutdown on `SIGTERM`: what waits in memory is lost otherwise. `os.Exit` and `log.Fatal` skip deferred calls; call `tracova.Flush` before them.
- [ ] **`defer tracova.Recover(ctx)` in every goroutine you start.** A panic there ends the program, and no middleware sees it.
- [ ] **Middleware order:** `tracova.Middleware` inside whatever turns panics into answers, so that it sees them first.
- [ ] **`ScrubKeys`** has the names of your own secret fields. Look at one real event and check what it carries.
- [ ] **Outgoing traffic** to Tracova's host is allowed over HTTPS.
- [ ] **`Debug` is off.**
- [ ] The deploy tells Tracova about itself: [`tracova deploy run`](https://github.com/tracova/tracova-cli#in-a-pipeline).

In Kubernetes or Compose:

```yaml
env:
  - { name: TRACOVA_DSN, valueFrom: { secretKeyRef: { name: tracova, key: dsn } } }
  - { name: TRACOVA_ENVIRONMENT, value: production }
  - { name: TRACOVA_RELEASE, value: "shop@1.4.0" }
```

## Gin

```bash
go get github.com/tracova/tracova-go/gin
```

```go
r := gin.New()
r.Use(gin.Recovery(), tracovagin.Middleware()) // in this order
```

Pass `c.Request.Context()` to the tracova functions. Errors added with `c.Error` are reported too, except binding errors.

## Logs

```go
slog.SetDefault(slog.New(tracova.NewSlogHandler(slog.NewJSONHandler(os.Stdout, nil), nil)))
```

Your logs still go where they went. Error records also become events; info and warning records become breadcrumbs of the next event. Use `slog.ErrorContext(ctx, …)` so that they carry the request's user, trace and breadcrumbs.

To search all lines in Tracova's log explorer, say from which level. It is off by default: lines count towards your plan, and may hold what should not leave the server.

```go
tracova.NewSlogHandler(next, &tracova.SlogOptions{SendLevel: slog.LevelInfo})
```

## Traces

`Middleware` records a transaction for every sampled request and continues the trace of the browser or service that called. Add what happens inside:

```go
ctx, span := tracova.StartSpan(ctx, "db", "SELECT * FROM orders WHERE id = ?") // no values: they may be personal
defer span.End()

client := &http.Client{Transport: tracova.Transport(nil)} // times requests and sends the trace on
req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
```

- `span.SetError(err)` marks a failure without reporting it; `span.SetData("rows", n)` adds a searchable value.
- Outside a request, `StartSpan` starts a transaction of its own: use it for jobs.
- Transactions are named after the route (`GET /orders/{id}`), known for `http.ServeMux` patterns and Gin. With another router call `tracova.SetRoute`.
- **How many are recorded** is the project's setting in Tracova (10% unless changed), read once traces start; `TracesSampleRate` overrides it. A trace that began elsewhere keeps its caller's decision. Errors are linked to their trace either way.
- Health checks served by `HealthHandler` are left out.

### Database queries

`tracovasql.Open` is `sql.Open` with a span for every query of a request or job. It works with any `database/sql` driver, and with GORM and sqlx on top of it:

```go
import tracovasql "github.com/tracova/tracova-go/sql"

db, err := tracovasql.Open("pgx", os.Getenv("DATABASE_URL"))
rows, err := db.QueryContext(ctx, "SELECT * FROM orders WHERE id = $1", id) // ctx of the request
```

Arguments are never read, and text and numbers inside a query are replaced by `?`. The time is that until the first rows are there, not that of reading them. In `sql.Conn.Raw`, the driver's own connection is behind `Raw()`: `c.(interface{ Raw() driver.Conn }).Raw()`.

## Metrics

```go
tracova.Count("orders.placed", 1, slog.String("payment.method", "card"))
tracova.Gauge("queue.length", float64(len(queue)), "")
tracova.Distribution("order.total", 59.90, "EUR")
tracova.Timing("report.duration", time.Since(start))
```

They are added up here and sent once a minute, so measuring is cheap at any rate. Each combination of attribute values is a series and costs one data point a minute: **never use ids or addresses as values**. Over 2,000 series a minute are dropped and counted. `RuntimeMetrics: true` adds goroutines, memory and garbage collection.

## CPU profiles

- **All the time:** `ProfileEvery: 10 * time.Minute` records 10 seconds of the whole process each time.
- **One piece of work**, linked to its trace: `tracova.Profile(ctx, func(ctx context.Context) { buildReport(ctx) })`.

Go profiles the whole process and only once at a time. So a profile also shows what other goroutines did meanwhile, and none is recorded while `net/http/pprof` records one.

## Context

Everything set on a request's `ctx` belongs to that request only.

```go
tracova.SetUser(ctx, tracova.User{ID: "42"})
tracova.SetTag(ctx, "plan", "pro")
tracova.SetContext(ctx, "order", map[string]any{"id": 7})
tracova.AddBreadcrumb(ctx, tracova.Breadcrumb{Category: "cart", Message: "item added"})
```

A file helps with errors about data: `tracova.Attach(ctx, tracova.Attachment{Name: "import.csv", Data: head})` sends it with the later events of `ctx`, up to 640 KiB. Secret keys are filtered in JSON only.

For a background job, start with `ctx = tracova.WithScope(ctx)`. **In every goroutine, `defer tracova.Recover(ctx)`**: Go offers no way to catch a panic from outside its goroutine. `Recover` reports it and panics again.

## Uptime

**Is the service up?** Tracova has to ask from outside, so serve a health address and create an HTTP monitor for it:

```go
mux.Handle("GET /health", tracova.HealthHandler(map[string]tracova.Check{"db": db.PingContext}))
```

It answers 200, or 503 when a check fails or takes longer than 5 seconds. The answer names the checks but not their errors; log those in the check. One result serves all callers for a second, and the requests do not count for release health.

**Did the job run?** Create a heartbeat monitor and put its ping address in `TRACOVA_HEARTBEAT_URL` (or pass it to `NewHeartbeat`):

```go
beat, err := tracova.NewHeartbeat("")
if err != nil {
	log.Print(err)
}
err = beat.Do(ctx, backup)      // a scheduled job: pings when backup returns nil
go beat.Every(ctx, time.Minute) // a worker: the process is alive
err = beat.Ping(ctx)            // from a worker's own loop: it makes progress
```

The ping address is a secret: anyone who has it can keep the heartbeat alive. The SDK never prints it. Without an address nothing is sent.

## Bots

Crawlers such as GPTBot, ClaudeBot and AhrefsBot never run a page's JavaScript, so `@tracova/react` cannot see them. If your Go server answers the pages, it can:

```go
tracova.Init(tracova.Options{ReportBots: true})
http.ListenAndServe(":8080", tracova.Middleware(mux)) // or tracovagin.Middleware()
```

They appear in Tracova under Traffic, with the pages they asked for and what they were answered. The middleware looks at the `User-Agent` and sends that name, the host, the path without ids, the method and the status. A person's request is never reported.

Left out are files such as scripts and images, Tracova's health handler, and programs that are mostly your own: health checks of Kubernetes and AWS, and HTTP clients of Go and Node. A name is a claim: anybody can call themselves Googlebot, so do not give access because of it.

## Options

Only the DSN is needed. A field wins over its variable.

| Option | Variable | Default | |
|---|---|---|---|
| `DSN` | `TRACOVA_DSN` | | Empty: nothing is sent |
| `Environment` | `TRACOVA_ENVIRONMENT` | `production` | |
| `Release` | `TRACOVA_RELEASE` | the commit `go build` recorded | Needed for release health |
| `Service` | `TRACOVA_SERVICE` | the program's name | Name in the log explorer |
| `Dist` | | | Tells apart builds of one release |
| `ServerName` | | the host name | |
| `SampleRate` | | `1` | Share of events sent; the project's own rate applies after it |
| `TracesSampleRate` | | the project's | Share of traces recorded; `0` turns tracing off |
| `BeforeSend` | | | Change an event, or return `nil` to drop it |
| `ScrubKeys` | | | More key fragments whose values are never sent |
| `InAppPrefixes` | | the main module | More packages to mark as your own code |
| `QueueSize` | | `100` | Events that may wait in memory |
| `DisableSessions` | | `false` | Turns release health off |
| `ReportBots` | | `false` | The middleware reports the requests of [bots](#bots) |
| `ProfileEvery` | | off | Records 10 s of CPU use this often; at least a minute |
| `RuntimeMetrics` | | `false` | Goroutines, memory and garbage collection |
| `Debug`, `DebugWriter` | | `false`, standard error | What the SDK does |
| `HTTPClient` | | 15 s timeout | E.g. for a proxy |

`SampleRate` and `TracesSampleRate` are pointers, because 0 means something: `rate := 0.25; tracova.Options{TracesSampleRate: &rate}`. The heartbeat's address is `TRACOVA_HEARTBEAT_URL`.

## Good to know

- **It never blocks.** Up to 100 events (`QueueSize`) wait in memory, and apart from them 8 MiB each of transactions, log lines and bots, sent every 5 seconds, and a minute of metrics; more are dropped and counted. While Tracova is unreachable they are retried for up to an hour. They do not survive a restart.
- **Release health** counts each request as healthy, errored (an error was reported, or status 5xx) or crashed (a panic), once a minute. It needs a release: `Release`, `$TRACOVA_RELEASE`, or the revision `go build` records.
- **Privacy.** Values under keys such as `password`, `token`, `authorization` and `cookie` are replaced before sending; add more with `ScrubKeys`. Request bodies and query arguments are never read. Error messages are sent as they are. `BeforeSend` can change or drop any event.
- **Sampling.** `SampleRate` is applied here, then the project's own rate on the server.
- **Problems?** `Options{Debug: true}` prints what the SDK does to standard error.

## Troubleshooting

Start with `Options{Debug: true}`: it prints what the SDK does and what the server answers.

| What you see | Usually |
|---|---|
| Nothing arrives, no message | `TRACOVA_DSN` is empty in that process: the SDK is off |
| `invalid DSN` | Copy it again: `https://<key>@<host>/<project_id>`, with the project's id at the end |
| Nothing from a short program | It ended before sending: `defer tracova.Close(2 * time.Second)`, and no `os.Exit` |
| A panic is missing | It was in a goroutine without `defer tracova.Recover(ctx)`, or something inside `Middleware` recovered it |
| User or tags are missing | They were set on another `ctx`. In a job, start with `ctx = tracova.WithScope(ctx)` |
| No traces | The project records 10% unless changed; try `TracesSampleRate` 1 in development |
| Traces do not continue in the next service | The request was made without `tracova.Transport`, or without the `ctx` |
| No release health | No release is set |
| `go: … invalid version` or 404 | A proxy of your company: `GOPROXY` must reach `proxy.golang.org` |

Still stuck? [Open an issue](https://github.com/tracova/tracova-go/issues/new) with the version, `go version` and the debug output. **Remove the DSN first.**

## Versions

| `tracova-go` | Go | Gin (`tracova-go/gin`) |
|---|---|---|
| 0.1, 0.2 | 1.23 and newer | 1.10 and newer |

- The version you use: `go list -m github.com/tracova/tracova-go`. It is also `tracova.Version`, and part of every event.
- Update: `go get -u github.com/tracova/tracova-go`. If you use Gin, update both together.
- Versions follow [Semantic Versioning](https://semver.org). Below 1.0 a minor version may change the API: read the [changelog](CHANGELOG.md) first.

## Other SDKs

[React and React Native](https://github.com/tracova/tracova-js) · [Command line and CI](https://github.com/tracova/tracova-cli)

## Contributing and licence

[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [Changelog](CHANGELOG.md) · [MIT](LICENSE)
