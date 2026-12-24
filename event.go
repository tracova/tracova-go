package tracova

import (
	"errors"
	"reflect"
	"time"
)

// Level is an event's severity.
type Level string

// Levels, most severe first.
const (
	LevelFatal   Level = "fatal"
	LevelError   Level = "error"
	LevelWarning Level = "warning"
	LevelInfo    Level = "info"
	LevelDebug   Level = "debug"
)

// Event is what BeforeSend sees and what is sent.
type Event struct {
	EventID     string            `json:"event_id"`
	Timestamp   time.Time         `json:"timestamp"`
	Level       Level             `json:"level"`
	Platform    string            `json:"platform"`
	Logger      string            `json:"logger,omitempty"`
	Message     string            `json:"message,omitempty"`
	Environment string            `json:"environment,omitempty"`
	Release     string            `json:"release,omitempty"`
	Dist        string            `json:"dist,omitempty"`
	ServerName  string            `json:"server_name,omitempty"`
	Transaction string            `json:"transaction,omitempty"`
	Exception   []Exception       `json:"exception,omitempty"`
	User        *User             `json:"user,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	Contexts    map[string]any    `json:"contexts,omitempty"`
	Breadcrumbs []Breadcrumb      `json:"breadcrumbs,omitempty"`
	Request     *Request          `json:"request,omitempty"`
	// Fingerprint replaces the server's grouping when set.
	Fingerprint []string `json:"fingerprint,omitempty"`
	// Attachments travel beside the event.
	Attachments []Attachment `json:"-"`
}

// Exception is one error of a chain; the outermost comes last.
type Exception struct {
	Type       string      `json:"type"`
	Value      string      `json:"value"`
	Mechanism  *Mechanism  `json:"mechanism,omitempty"`
	Stacktrace *Stacktrace `json:"stacktrace,omitempty"`
}

// Mechanism says how an error was caught.
type Mechanism struct {
	Type    string `json:"type"`
	Handled bool   `json:"handled"`
}

// Stacktrace lists frames, oldest call first.
type Stacktrace struct {
	Frames []Frame `json:"frames"`
}

// Frame is one call.
type Frame struct {
	Module   string `json:"module,omitempty"`
	Function string `json:"function"`
	Filename string `json:"filename,omitempty"`
	Lineno   int    `json:"lineno,omitempty"`
	InApp    bool   `json:"in_app"`
}

// User is who was affected. Send only what your privacy rules allow.
type User struct {
	ID        string `json:"id,omitempty"`
	Email     string `json:"email,omitempty"`
	Username  string `json:"username,omitempty"`
	IPAddress string `json:"ip_address,omitempty"`
}

// Breadcrumb is something that happened before an event.
type Breadcrumb struct {
	Timestamp time.Time      `json:"timestamp"`
	Type      string         `json:"type,omitempty"`
	Category  string         `json:"category,omitempty"`
	Level     Level          `json:"level,omitempty"`
	Message   string         `json:"message,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// Request is the HTTP request being served.
type Request struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

const maxChain = 10

// exceptions turns err and what it wraps into a chain, outermost last.
// Of a joined error the first branch is followed.
func exceptions(err error, mech *Mechanism, frames []Frame) []Exception {
	var chain []Exception
	for e := err; e != nil && len(chain) < maxChain; e = unwrap(e) {
		chain = append(chain, Exception{Type: reflect.TypeOf(e).String(), Value: errorText(e)})
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	last := &chain[len(chain)-1]
	last.Mechanism = mech
	if len(frames) > 0 {
		last.Stacktrace = &Stacktrace{Frames: frames}
	}
	return chain
}

func unwrap(err error) error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range j.Unwrap() {
			if e != nil {
				return e
			}
		}
		return nil
	}
	return errors.Unwrap(err)
}

// errorText survives an Error method that panics (e.g. on a nil receiver).
func errorText(err error) (s string) {
	defer func() {
		if recover() != nil {
			s = "(Error() panicked)"
		}
	}()
	return err.Error()
}
