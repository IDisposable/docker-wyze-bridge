package safe

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type caught struct {
	mu    sync.Mutex
	names []string
	vals  []any
	stack []byte
}

func (c *caught) report(name string, v any, stack []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.names = append(c.names, name)
	c.vals = append(c.vals, v)
	c.stack = stack
}

func (c *caught) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.names)
}

func capture(t *testing.T) *caught {
	t.Helper()
	c := &caught{}
	SetReporter(c.report)
	t.Cleanup(func() { SetReporter(nil) })
	return c
}

func TestGoRecovers(t *testing.T) {
	c := capture(t)
	before := Panics()
	done := make(chan struct{})
	Go("worker", func() {
		defer close(done)
		panic("boom")
	})
	<-done
	deadline := time.Now().Add(time.Second)
	for c.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if c.count() != 1 || c.names[0] != "worker" || c.vals[0] != "boom" {
		t.Fatalf("got names %v vals %v", c.names, c.vals)
	}
	if !strings.Contains(string(c.stack), "TestGoRecovers") {
		t.Errorf("stack does not show the panic site:\n%s", c.stack)
	}
	if Panics() != before+1 {
		t.Errorf("Panics() = %d, want %d", Panics(), before+1)
	}
	if s := Snapshot(); s.Last != "worker" || s.LastAt.IsZero() {
		t.Errorf("Snapshot() = %+v, want last worker with a time", s)
	}
}

func TestRecoverRunsThen(t *testing.T) {
	c := capture(t)
	closed := false
	func() {
		defer Recover("session", func() { closed = true })
		panic(errors.New("bad packet"))
	}()
	if !closed || c.count() != 1 {
		t.Fatalf("closed=%v reports=%d", closed, c.count())
	}
}

func TestRecoverNoPanic(t *testing.T) {
	c := capture(t)
	called := false
	func() {
		defer Recover("quiet", func() { called = true })
	}()
	if called || c.count() != 0 {
		t.Fatalf("called=%v reports=%d", called, c.count())
	}
}

func TestOnPanicCleansUpAndPanicsOn(t *testing.T) {
	c := capture(t)
	unlocked := false
	Call("outer", func() {
		defer OnPanic(func() { unlocked = true })
		panic("held lock")
	})
	if !unlocked || c.count() != 1 || c.vals[0] != "held lock" {
		t.Fatalf("unlocked=%v reports=%d vals=%v", unlocked, c.count(), c.vals)
	}
	if !strings.Contains(string(c.stack), "TestOnPanicCleansUpAndPanicsOn") {
		t.Errorf("stack lost the panic site:\n%s", c.stack)
	}
}

func TestOnPanicNoPanic(t *testing.T) {
	called := false
	func() {
		defer OnPanic(func() { called = true })
	}()
	if called {
		t.Fatal("cleanup ran without a panic")
	}
}

func TestLoopRestartsAfterPanic(t *testing.T) {
	c := capture(t)
	runs := 0
	loop(context.Background(), "poller", func(context.Context) {
		runs++
		if runs < 3 {
			panic("again")
		}
	}, time.Millisecond)
	if runs != 3 || c.count() != 2 {
		t.Fatalf("runs=%d reports=%d", runs, c.count())
	}
}

func TestLoopStopsWithContext(t *testing.T) {
	capture(t)
	ctx, cancel := context.WithCancel(context.Background())
	runs := 0
	loop(ctx, "poller", func(context.Context) {
		runs++
		cancel()
		panic("stop")
	}, time.Millisecond)
	if runs != 1 {
		t.Fatalf("runs=%d, want 1", runs)
	}
}

func TestHandlerAborts(t *testing.T) {
	c := capture(t)
	h := Handler("api", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("handler bug")
	}))
	defer func() {
		v := recover()
		if v != http.ErrAbortHandler {
			t.Fatalf("recovered %v, want ErrAbortHandler", v)
		}
		if c.count() != 1 || c.names[0] != "api GET /x" || ByName()["api GET"] == 0 {
			t.Fatalf("reports %v", c.names)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
}

func TestHandlerPassesAbort(t *testing.T) {
	c := capture(t)
	h := Handler("api", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Fatalf("recovered %v", v)
		}
		if c.count() != 0 {
			t.Fatalf("abort was reported")
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
}

func TestLastNameSurvivesNameBound(t *testing.T) {
	capture(t)
	for i := range MaxNames + 5 {
		Call("bound "+strconv.Itoa(i), func() { panic("x") })
	}
	last := "bound " + strconv.Itoa(MaxNames+4)
	if s := Snapshot(); s.Last != last || s.LastAt.IsZero() {
		t.Fatalf("Snapshot() = %+v, want last %q", s, last)
	}
	if ByName()[last] != 1 {
		t.Fatalf("the newest name %q lost its place", last)
	}
}

func TestNameJoinedOnPanic(t *testing.T) {
	c := capture(t)
	func() {
		defer Recover(Name{"recorder log", "front"})
		panic("boom")
	}()
	if !Call(Name{"connect", "back"}, func() { panic("boom") }) {
		t.Fatal("Call did not report the panic")
	}
	ctx, cancel := context.WithCancel(context.Background())
	runs := 0
	loop(ctx, Name{"loop", "side"}, func(context.Context) {
		runs++
		if runs == 1 {
			panic("boom")
		}
		cancel()
	}, time.Millisecond)
	want := []string{"recorder log front", "connect back", "loop side"}
	if strings.Join(c.names, "|") != strings.Join(want, "|") {
		t.Fatalf("names %q, want %q", c.names, want)
	}
	if got := ByName()["connect back"]; got == 0 {
		t.Fatalf("ByName has no count for the joined name: %v", ByName())
	}
}
