// Package safe stops a panic in a goroutine from ending the process.
// A recovered panic goes to the reporter with its stack. The package
// uses the standard library only, so the vendored Gwell code and
// gwell-proxy can use it.
package safe

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Name is a goroutine name in parts, such as a code site and the camera
// it serves. The parts are joined with spaces only when a panic is
// reported.
type Name []string

func (n Name) String() string { return strings.Join(n, " ") }

// Label is the type of a goroutine name: a string or a Name.
type Label interface{ string | Name }

func nameOf[L Label](l L) string {
	switch v := any(l).(type) {
	case string:
		return v
	case Name:
		return v.String()
	}
	return ""
}

// Reporter receives a recovered panic: the goroutine name, the panic
// value and the stack of the goroutine that panicked.
type Reporter func(name string, v any, stack []byte)

// Stats counts the panics recovered since the process started.
type Stats struct {
	Count  uint64    `json:"count"`
	Last   string    `json:"last,omitempty"` // goroutine name of the last one
	LastAt time.Time `json:"last_at,omitzero"`
}

var (
	reporter atomic.Pointer[Reporter]
	statsMu  sync.Mutex
	stats    Stats
	names    Names
)

// maxStack limits the stack that goes to the reporter.
const maxStack = 16 << 10

// SetReporter sets the function that receives recovered panics. The
// default writes a "panic:" line and the stack to stderr.
func SetReporter(fn Reporter) {
	if fn == nil {
		reporter.Store(nil)
		return
	}
	reporter.Store(&fn)
}

// Panics returns the number of panics recovered since start.
func Panics() uint64 { return Snapshot().Count }

// Snapshot returns the recovered panic counts.
func Snapshot() Stats {
	statsMu.Lock()
	defer statsMu.Unlock()
	return stats
}

// ByName returns the recovered panic count of each goroutine name
// (see Names for the bound).
func ByName() map[string]uint64 {
	statsMu.Lock()
	defer statsMu.Unlock()
	return names.Counts()
}

// NamesSnapshot returns a copy of the per-name counts, with the time
// of each name's last panic.
func NamesSnapshot() Names {
	statsMu.Lock()
	defer statsMu.Unlock()
	return names.Clone()
}

func report(name string, v any) { reportAs(name, name, v) }

// reportAs counts the panic under key and reports it as name.
func reportAs(key, name string, v any) {
	statsMu.Lock()
	now := time.Now().UTC()
	stats.Count++
	stats.Last, stats.LastAt = key, now
	names.Add(key, 1, now)
	statsMu.Unlock()
	stack := debug.Stack()
	if len(stack) > maxStack {
		stack = stack[:maxStack]
	}
	if fn := reporter.Load(); fn != nil {
		(*fn)(name, v, stack)
		return
	}
	fmt.Fprintf(os.Stderr, "panic: recovered in %s: %v\n%s", name, v, stack)
}

// Recover stops a panic in the calling goroutine and reports it. Call
// it with defer, as the deferred function itself. After a panic it
// calls each of then, for example to close what the goroutine owned.
func Recover[L Label](name L, then ...func()) {
	v := recover()
	if v == nil {
		return
	}
	report(nameOf(name), v)
	for _, fn := range then {
		fn()
	}
}

// OnPanic calls each of fns during a panic, then lets the panic go on.
// Call it with defer, as the deferred function itself. Use it to free
// what a recover further up would leave held, such as a lock.
func OnPanic(fns ...func()) {
	v := recover()
	if v == nil {
		return
	}
	for _, fn := range fns {
		fn()
	}
	panic(v)
}

// Go runs fn in a new goroutine. A panic in fn is reported and ends
// only that goroutine. After a panic, each of then runs, after the
// deferred calls of fn.
func Go[L Label](name L, fn func(), then ...func()) {
	go func() {
		defer Recover(name, then...)
		fn()
	}()
}

// Loop backoff after a panic.
const (
	loopMinDelay = time.Second
	loopMaxDelay = time.Minute
	loopResetRun = 5 * time.Minute
)

// Loop runs fn until it returns or ctx ends. After a panic it runs fn
// again: first after 1 s, then doubling to 1 min, and back to 1 s once
// a run lasts 5 min. Use it for a long-lived loop that can start again
// from its beginning. Loop blocks; start it with go.
func Loop[L Label](ctx context.Context, name L, fn func(context.Context)) {
	loop(ctx, name, fn, loopMinDelay)
}

func loop[L Label](ctx context.Context, name L, fn func(context.Context), minDelay time.Duration) {
	delay := minDelay
	for {
		start := time.Now()
		if !Call(name, func() { fn(ctx) }) || ctx.Err() != nil {
			return
		}
		if time.Since(start) >= loopResetRun {
			delay = minDelay
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		delay = min(delay*2, loopMaxDelay)
	}
}

// Call runs fn on the calling goroutine and reports a panic in it. It
// tells if fn panicked.
func Call[L Label](name L, fn func()) (p bool) {
	p = true
	defer Recover(name)
	fn()
	return false
}

// Handler reports a panic in h. Then it aborts the response with
// http.ErrAbortHandler, so the client sees a broken response and
// net/http does not log the panic again.
func Handler(name string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}
			// The path is the client's, so it stays out of the counts.
			reportAs(name+" "+r.Method, name+" "+r.Method+" "+r.URL.Path, v)
			panic(http.ErrAbortHandler)
		}()
		h.ServeHTTP(w, r)
	})
}
