# tracova-go

Errors, panics, logs and release health of Go applications, sent to Tracova. Standard library only; Go 1.23 or newer.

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

Your logs still go where they went. Error records also become events; info and warning records become breadcrumbs of the next event. Use `slog.ErrorContext(ctx, …)` so that they carry the request's user and breadcrumbs. Tracova does not store ordinary log lines yet.

## Context

Everything set on a request's `ctx` belongs to that request only.

```go
tracova.SetUser(ctx, tracova.User{ID: "42"})
tracova.SetTag(ctx, "plan", "pro")
tracova.SetContext(ctx, "order", map[string]any{"id": 7})
tracova.AddBreadcrumb(ctx, tracova.Breadcrumb{Category: "cart", Message: "item added"})
```

For a background job, start with `ctx = tracova.WithScope(ctx)`. **In every goroutine, `defer tracova.Recover(ctx)`**: Go offers no way to catch a panic from outside its goroutine. `Recover` reports it and panics again.

## Good to know

- **It never blocks.** Up to 100 envelopes (`QueueSize`) wait in memory; more are dropped and counted. While Tracova is unreachable they are retried for up to an hour. They do not survive a restart.
- **Release health** counts each request as healthy, errored (an error was reported, or status 5xx) or crashed (a panic), once a minute. It needs a release: `Release`, `$TRACOVA_RELEASE`, or the revision `go build` records.
- **Privacy.** Values under keys such as `password`, `token`, `authorization` and `cookie` are replaced before sending; add more with `ScrubKeys`. Request bodies are never read. Error messages are sent as they are. `BeforeSend` can change or drop any event.
- **Sampling.** `SampleRate` is applied here, then the project's own rate on the server.
- **Problems?** `Options{Debug: true}` prints what the SDK does to standard error.

| Variable | Default for |
|---|---|
| `TRACOVA_DSN` | `DSN` |
| `TRACOVA_ENVIRONMENT` | `Environment` (`production`) |
| `TRACOVA_RELEASE` | `Release` |

## Development

```bash
go test -race ./... ./gin/...
TRACOVA_DSN=… go run ./examples/server
```

`go.work` is committed on purpose: it joins the two modules, and keeps Go from picking up a workspace in a parent folder. To release, tag `vX.Y.Z`, then set that version in `gin/go.mod` and tag `gin/vX.Y.Z`.
