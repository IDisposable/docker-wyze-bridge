package safe

import (
	"strconv"
	"testing"
	"time"
)

func fill(ns *Names, n int, start time.Time) {
	for i := range n {
		ns.Add("n"+strconv.Itoa(i), 1, start.Add(time.Duration(i)*time.Second))
	}
}

func TestNamesKeepsFirstAndRecent(t *testing.T) {
	var ns Names
	t0 := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	fill(&ns, MaxNames+10, t0)
	if len(ns.Names) != MaxNames {
		t.Fatalf("len = %d, want %d", len(ns.Names), MaxNames)
	}
	for i := range PinnedNames {
		if nc, ok := ns.Names["n"+strconv.Itoa(i)]; !ok || !nc.Pinned {
			t.Errorf("first name n%d lost its pinned place: %+v", i, nc)
		}
	}
	// The 10 oldest unpinned names gave up their places.
	for i := PinnedNames; i < PinnedNames+10; i++ {
		if _, ok := ns.Names["n"+strconv.Itoa(i)]; ok {
			t.Errorf("n%d still has a place", i)
		}
	}
	for i := MaxNames; i < MaxNames+10; i++ {
		if _, ok := ns.Names["n"+strconv.Itoa(i)]; !ok {
			t.Errorf("recent n%d has no place", i)
		}
	}
	if ns.Other != 10 {
		t.Errorf("Other = %d, want 10", ns.Other)
	}
}

func TestNamesRecentPanicKeepsPlace(t *testing.T) {
	var ns Names
	t0 := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	fill(&ns, MaxNames, t0)
	// The oldest unpinned name panics again, so it is now recent.
	old := "n" + strconv.Itoa(PinnedNames)
	ns.Add(old, 1, t0.Add(time.Hour))
	ns.Add("new", 1, t0.Add(2*time.Hour))
	if ns.Names[old].Count != 2 {
		t.Errorf("%s = %+v, want it kept with 2", old, ns.Names[old])
	}
	if _, ok := ns.Names["n"+strconv.Itoa(PinnedNames+1)]; ok {
		t.Error("the next oldest name kept its place")
	}
	if ns.Other != 1 {
		t.Errorf("Other = %d, want 1", ns.Other)
	}
}

func TestNamesMerge(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	var base, run Names
	base.Add("a", 2, t0)
	run.Add("a", 1, t0.Add(time.Minute))
	run.Add("b", 1, t0.Add(time.Minute))
	run.Add(OtherName, 3, time.Time{})
	all := base.Clone()
	all.Merge(run)
	got := all.Counts()
	if got["a"] != 3 || got["b"] != 1 || got[OtherName] != 3 {
		t.Fatalf("Counts() = %v", got)
	}
	if !all.Names["a"].LastAt.Equal(t0.Add(time.Minute)) {
		t.Errorf("a last at %v", all.Names["a"].LastAt)
	}
	if base.Names["b"].Count != 0 {
		t.Error("Merge into a clone changed the original")
	}
}
