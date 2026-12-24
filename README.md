# tracova-go

Errors, panics, traces, logs, metrics, CPU profiles, release health and uptime of Go applications, sent to Tracova. Standard library only; Go 1.23 or newer.

## Set up

```bash
go get github.com/tracova/tracova-go
export TRACOVA_DSN='https://<key>@<host>/<project_id>'   # project settings → keys
```

```go
func main() {
	if err := tracova.Init(tracova.Options{Release: "1.4.0", Environment: "production"}); err != nil {
		log.Print(err) // wrong options: the program runs, nothing is sent
	}
	defer tracova.Close(2 * time.Second)
	defer tracova.Recover(context.Background())

	http.ListenAndServe(":8080", tracova.Middleware(mux))
}
```

Then report what you handle yourself:

```go
if err := pay(ctx); err != nil {
	tracova.CaptureError(ctx, err)
}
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

## Good to know

- **It never blocks.** Up to 100 events (`QueueSize`) wait in memory, and apart from them 8 MiB each of transactions and log lines, sent every 5 seconds, and a minute of metrics; more are dropped and counted. While Tracova is unreachable they are retried for up to an hour. They do not survive a restart.
- **Release health** counts each request as healthy, errored (an error was reported, or status 5xx) or crashed (a panic), once a minute. It needs a release: `Release`, `$TRACOVA_RELEASE`, or the revision `go build` records.
- **Privacy.** Values under keys such as `password`, `token`, `authorization` and `cookie` are replaced before sending; add more with `ScrubKeys`. Request bodies and query arguments are never read. Error messages are sent as they are. `BeforeSend` can change or drop any event.
- **Sampling.** `SampleRate` is applied here, then the project's own rate on the server.
- **Problems?** `Options{Debug: true}` prints what the SDK does to standard error.

| Variable | Default for |
|---|---|
| `TRACOVA_DSN` | `DSN` |
| `TRACOVA_ENVIRONMENT` | `Environment` (`production`) |
| `TRACOVA_RELEASE` | `Release` |
| `TRACOVA_SERVICE` | `Service` in the log explorer (the program's name) |
| `TRACOVA_HEARTBEAT_URL` | `NewHeartbeat` |

## Development

```bash
go test -race ./... ./gin/...
TRACOVA_DSN=… go run ./examples/server
```

`go.work` is committed on purpose: it joins the two modules, and keeps Go from picking up a workspace in a parent folder. To release, tag `vX.Y.Z`, then set that version in `gin/go.mod` and tag `gin/vX.Y.Z`.
