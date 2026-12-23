// Package tracova reports errors, panics, traces, logs and release health of a Go
// application to Tracova. It depends on the standard library only.
//
//	err := tracova.Init(tracova.Options{DSN: os.Getenv("TRACOVA_DSN"), Release: "1.4.0"})
//	defer tracova.Close(2 * time.Second)
//
// Capturing never blocks: events wait in a bounded queue that a background
// goroutine sends. Without a DSN every function does nothing, so the same
// code runs in development.
//
// For uptime, HealthHandler answers Tracova's HTTP checks and Heartbeat reports
// that scheduled jobs and workers run.
package tracova
