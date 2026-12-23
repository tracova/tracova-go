package tracova

import (
	"path"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
)

const sdkModule = "github.com/tracova/tracova-go"

// stack returns the calling goroutine's frames, oldest first, without the
// SDK's own and, during a panic, without the panic machinery.
func (c *Client) stack() []Frame {
	pcs := make([]uintptr, 128)
	it := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	var fs []runtime.Frame // newest first
	for {
		f, more := it.Next()
		if f.Function != "" {
			fs = append(fs, f)
		}
		if !more {
			break
		}
	}
	return c.frames(trim(fs))
}

// trim drops the newest frames that are not where the problem happened.
func trim(fs []runtime.Frame) []runtime.Frame {
	for i, f := range fs {
		if f.Function == "runtime.gopanic" {
			fs = fs[i+1:]
			for len(fs) > 0 && strings.HasPrefix(fs[0].Function, "runtime.") {
				fs = fs[1:]
			}
			return fs
		}
	}
	for len(fs) > 0 {
		pkg, _ := splitFunc(fs[0].Function)
		if !ownFile(fs[0].File) && pkg != "log/slog" {
			break
		}
		fs = fs[1:]
	}
	return fs
}

// sdkDir is where this package was compiled from.
var sdkDir = func() string { _, file, _, _ := runtime.Caller(0); return path.Dir(file) }()

// ownFile goes by file because the compiler names an inlined closure of the
// SDK after the package it was inlined into.
func ownFile(file string) bool {
	return path.Dir(file) == sdkDir && !strings.HasSuffix(file, "_test.go")
}

func (c *Client) frames(fs []runtime.Frame) []Frame {
	out := make([]Frame, 0, len(fs))
	for i := len(fs) - 1; i >= 0; i-- {
		f := fs[i]
		if f.Function == "runtime.goexit" || f.Function == "runtime.main" {
			continue
		}
		pkg, fn := splitFunc(f.Function)
		out = append(out, Frame{Module: pkg, Function: fn, Filename: f.File, Lineno: f.Line, InApp: !ownFile(f.File) && c.inApp(pkg)})
	}
	return out
}

var build = sync.OnceValue(func() (b struct {
	main string
	deps []string
}) {
	if bi, ok := debug.ReadBuildInfo(); ok {
		b.main = bi.Main.Path
		for _, d := range bi.Deps {
			b.deps = append(b.deps, d.Path)
		}
	}
	return b
})

// inApp: the main module and the configured prefixes; never the standard
// library or a dependency.
func (c *Client) inApp(pkg string) bool {
	for _, p := range c.opts.InAppPrefixes {
		if under(pkg, p) {
			return true
		}
	}
	b := build()
	if pkg == "main" || (b.main != "" && under(pkg, b.main) && !under(pkg, sdkModule)) {
		return true
	}
	for _, d := range b.deps {
		if under(pkg, d) {
			return false
		}
	}
	first, _, _ := strings.Cut(pkg, "/")
	return strings.Contains(first, ".") && !under(pkg, sdkModule)
}

func under(pkg, prefix string) bool {
	prefix = strings.TrimSuffix(prefix, "/")
	return prefix != "" && (pkg == prefix || strings.HasPrefix(pkg, prefix+"/"))
}

// splitFunc splits "github.com/a/b.(*T).M" into "github.com/a/b" and "(*T).M".
func splitFunc(full string) (pkg, fn string) {
	slash := strings.LastIndex(full, "/")
	dot := strings.Index(full[slash+1:], ".")
	if dot < 0 {
		return "", full
	}
	return full[:slash+1+dot], full[slash+2+dot:]
}
