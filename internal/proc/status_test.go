package proc

import "testing"

func TestTracker(t *testing.T) {
	var tr Tracker
	var changes []Status
	tr.OnChange(func(s Status) { changes = append(changes, s) })

	tr.Up()
	tr.Up() // no change, no callback
	tr.Down("API not answering")
	tr.Restarting("API not answering")
	tr.Up()

	if len(changes) != 4 {
		t.Fatalf("changes = %d, want 4: %+v", len(changes), changes)
	}
	if s := changes[1]; s.Healthy || s.Problem != "API not answering" || s.Restarts != 0 {
		t.Errorf("after Down: %+v", s)
	}
	if s := changes[2]; s.Healthy || s.Restarts != 1 || s.LastRestartReason != "API not answering" || s.LastRestartAt.IsZero() {
		t.Errorf("after Restarting: %+v", s)
	}
	s := tr.Status()
	if !s.Healthy || s.Problem != "" || s.Restarts != 1 || s.LastRestartReason != "API not answering" {
		t.Errorf("final: %+v", s)
	}
}
