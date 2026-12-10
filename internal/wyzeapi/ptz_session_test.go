package wyzeapi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// A PTZ press on a Pan camera is a hold, not a click: the camera keeps moving
// until a stop lands. These tests pin the two properties that make a stop
// reliable: the stop travels over the control connection the movement already
// opened, and the bridge arms a bounded auto-stop so no single press can drive a
// camera into its end stop indefinitely.

// fakePTZConn answers the TUTK auth handshake and records every K11002 payload, so
// a whole movement/stop pair can be driven without a camera on the network.
type fakePTZConn struct {
	name string

	mu        sync.Mutex
	closed    int
	payloads  [][]byte
	failWrite bool
}

func (f *fakePTZConn) AVClientStart(time.Duration) error { return nil }

func (f *fakePTZConn) Close() error {
	f.mu.Lock()
	f.closed++
	f.mu.Unlock()
	return nil
}

func (f *fakePTZConn) WriteAndWaitIOCtrl(payload []byte, _ func([]byte) bool, _ time.Duration) ([]byte, error) {
	if len(payload) < 16 {
		return nil, errors.New("short PTZ write")
	}
	switch binary.LittleEndian.Uint16(payload[4:6]) {
	case ptzAuthRequest:
		// Status 1 selects the fixed key, and the 16-byte body is what
		// ptzChallengeResponse runs through XXTEA; its content does not matter here.
		return encodePTZMessage(ptzAuthChallenge, append([]byte{1}, make([]byte, 16)...)), nil
	case ptzAuthResponse:
		return encodePTZMessage(ptzAuthResult, []byte{0}), nil
	case ptzMoveAction:
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failWrite {
			return nil, errors.New("connection reset by peer")
		}
		f.payloads = append(f.payloads, append([]byte(nil), payload[16:]...))
		return encodePTZMessage(ptzMoveResult, []byte{0, 0, 5}), nil
	default:
		return nil, errors.New("unexpected PTZ command")
	}
}

func (f *fakePTZConn) closeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *fakePTZConn) breakWrites() {
	f.mu.Lock()
	f.failWrite = true
	f.mu.Unlock()
}

// moves lists the K11002 payloads the camera would have seen, in order, as
// direction names so a test can assert what the camera actually received.
func (f *fakePTZConn) moves() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.payloads))
	for _, payload := range f.payloads {
		if len(payload) < 2 {
			out = append(out, "malformed")
			continue
		}
		out = append(out, ptzDirectionName(payload[0], payload[1]))
	}
	return out
}

func ptzDirectionName(horizontal, vertical byte) string {
	switch {
	case horizontal == 0 && vertical == 0:
		return "stop"
	case horizontal == 1:
		return "left"
	case horizontal == 2:
		return "right"
	case vertical == 1:
		return "up"
	case vertical == 2:
		return "down"
	default:
		return "malformed"
	}
}

// ptzDialStub hands out live connections in place of the real TUTK dialer, and
// counts dials so the cost of a stop is visible. Connections created after
// breakLater are born broken, which models a control channel that died between a
// movement and the stop that has to follow it.
type ptzDialStub struct {
	mu         sync.Mutex
	dials      int
	conns      []*fakePTZConn
	breakLater bool
}

func (s *ptzDialStub) install(t *testing.T) {
	t.Helper()
	previous := ptzDial
	ptzDial = func(cam CameraInfo, diagnosticID string) (ptzConn, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.dials++
		conn := &fakePTZConn{name: fmt.Sprintf("%s-conn-%d", cam.Name, s.dials), failWrite: s.breakLater}
		s.conns = append(s.conns, conn)
		return conn, nil
	}
	t.Cleanup(func() { ptzDial = previous })
}

func (s *ptzDialStub) dialCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dials
}

func (s *ptzDialStub) breakNewConnections() {
	s.mu.Lock()
	s.breakLater = true
	s.mu.Unlock()
}

func (s *ptzDialStub) connection(index int) *fakePTZConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if index < 0 || index >= len(s.conns) {
		return nil
	}
	return s.conns[index]
}

func ptzTestClient() *Client {
	return &Client{log: zerolog.Nop()}
}

func ptzTestCamera(name string) CameraInfo {
	return CameraInfo{
		Name:     name,
		Nickname: name,
		Model:    "HL_PAN3",
		DTLS:     true,
		MAC:      "AABBCCDDEEFF",
		LanIP:    "192.168.1.77",
		P2PID:    "p2p-test-id",
		ENR:      "0123456789abcdef",
	}
}

// TestPTZStopReusesTheLiveConnection is the regression this whole change exists
// for: a release must not open a second TUTK session, because that second session
// is the one that used to expire in P2P discovery before a single PTZ frame was
// written, leaving the camera running.
func TestPTZStopReusesTheLiveConnection(t *testing.T) {
	t.Setenv("PTZ_SESSION_HOLD", "5s")
	t.Setenv("PTZ_AUTO_STOP", "0") // exercise reuse on its own, without the dwell in the way

	c := ptzTestClient()
	stub := &ptzDialStub{}
	stub.install(t)
	cam := ptzTestCamera("Pan")

	if err := c.MovePTZAttempt(cam, "left", "attempt-left"); err != nil {
		t.Fatalf("left movement: %v", err)
	}
	if err := c.MovePTZAttempt(cam, "stop", "attempt-stop"); err != nil {
		t.Fatalf("stop: %v", err)
	}

	if got := stub.dialCount(); got != 1 {
		t.Fatalf("dials = %d, want 1: the stop must ride the connection the movement opened", got)
	}
	conn := stub.connection(0)
	if got := conn.moves(); len(got) != 2 || got[0] != "left" || got[1] != "stop" {
		t.Errorf("moves on the live connection = %v, want [left stop]", got)
	}
	if got := conn.closeCount(); got != 0 {
		t.Errorf("connection closes = %d, want 0 while the hold window is open", got)
	}

	stages := ptzTraceStages(t, cam.Name, "attempt-stop")
	for _, stage := range []string{PTZStageP2PConnection, PTZStageDTLSSession, PTZStageAuthExchange} {
		if got := stages[stage]; got != PTZDetailReused {
			t.Errorf("%s detail = %q, want %q", stage, got, PTZDetailReused)
		}
	}
}

// TestPTZAutoStopStopsAMovementOnTheLiveConnection covers the safety property the
// dwell exists for: after PTZ_AUTO_STOP the bridge sends the stop itself, over the
// same connection, with no redial and no second movement frame.
func TestPTZAutoStopStopsAMovementOnTheLiveConnection(t *testing.T) {
	dwell := 60 * time.Millisecond
	t.Setenv("PTZ_AUTO_STOP", dwell.String())
	t.Setenv("PTZ_SESSION_HOLD", "5s")

	c := ptzTestClient()
	notified := make(chan PTZAutoStop, 4)
	c.SetPTZAutoStopObserver(func(event PTZAutoStop) { notified <- event })

	stub := &ptzDialStub{}
	stub.install(t)
	cam := ptzTestCamera("Pan")

	if err := c.MovePTZAttempt(cam, "up", "attempt-up"); err != nil {
		t.Fatalf("up movement: %v", err)
	}
	conn := stub.connection(0)
	if got := conn.moves(); len(got) != 1 || got[0] != "up" {
		t.Fatalf("moves right after the press = %v, want [up]", got)
	}

	select {
	case event := <-notified:
		t.Fatalf("auto-stop reported a failure although it landed: %+v", event)
	case <-time.After(dwell + 900*time.Millisecond):
	}

	// The stop must be the only extra frame. An auto-stop that re-sent the
	// movement would be a second, unbounded push on the camera.
	want := []string{"up", "stop"}
	if got := conn.moves(); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("moves after the dwell = %v, want %v", got, want)
	}
	if got := stub.dialCount(); got != 1 {
		t.Errorf("dials = %d, want 1: the auto-stop must not need fresh hole-punching", got)
	}
	if got := conn.closeCount(); got != 0 {
		t.Errorf("connection closes = %d, want 0: arming pinned the connection until the dwell fired", got)
	}

	stages := ptzTraceStages(t, cam.Name, "attempt-up")
	if got := stages[PTZStageAutoStop]; got != PTZDetailAutoStopWarm {
		t.Errorf("%s detail = %q, want %q", PTZStageAutoStop, got, PTZDetailAutoStopWarm)
	}
}

// TestPTZAutoStopIsSilentWhenItLands keeps the observer contract narrow: consumers
// hear about auto-stops the bridge could not deliver, not about a stop the operator
// caused themselves.
func TestPTZAutoStopIsSilentWhenItLands(t *testing.T) {
	t.Setenv("PTZ_AUTO_STOP", "50ms")
	t.Setenv("PTZ_SESSION_HOLD", "5s")

	c := ptzTestClient()
	notified := make(chan PTZAutoStop, 4)
	c.SetPTZAutoStopObserver(func(event PTZAutoStop) { notified <- event })

	stub := &ptzDialStub{}
	stub.install(t)
	if err := c.MovePTZAttempt(ptzTestCamera("Quiet"), "right", "attempt-right"); err != nil {
		t.Fatalf("right movement: %v", err)
	}

	select {
	case event := <-notified:
		t.Fatalf("observer fired for a delivered auto-stop: %+v", event)
	case <-time.After(400 * time.Millisecond):
	}
	if got := stub.connection(0).moves(); len(got) != 2 || got[1] != "stop" {
		t.Errorf("moves = %v, want the dwell stop to have landed", got)
	}
}

// TestPTZAutoStopRedialsForAStaleConnection covers the fallback: if the held
// connection is no longer trusted when the dwell fires, the stop is still sent,
// after exactly one reconnect. A stop is the only action allowed that retry.
func TestPTZAutoStopRedialsForAStaleConnection(t *testing.T) {
	dwell := 60 * time.Millisecond
	t.Setenv("PTZ_AUTO_STOP", dwell.String())
	t.Setenv("PTZ_SESSION_HOLD", "5s")

	c := ptzTestClient()
	stub := &ptzDialStub{}
	stub.install(t)
	cam := ptzTestCamera("Pan")

	if err := c.MovePTZAttempt(cam, "down", "attempt-down"); err != nil {
		t.Fatalf("down movement: %v", err)
	}
	// Age the connection past ptzSessionMaxAge so live() refuses to reuse it.
	session := c.ptzSessionFor(cam.MAC)
	session.mu.Lock()
	session.created = time.Now().Add(-2 * ptzSessionMaxAge)
	session.mu.Unlock()

	deadline := time.Now().Add(dwell + 5*time.Second)
	for stub.dialCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := stub.dialCount(); got != 2 {
		t.Fatalf("dials = %d, want 2: a stale channel should force exactly one reconnect", got)
	}

	second := stub.connection(1)
	if got := second.moves(); len(got) != 1 || got[0] != "stop" {
		t.Errorf("moves on the reconnected channel = %v, want [stop]", got)
	}
	if got := stub.connection(0).moves(); len(got) != 1 || got[0] != "down" {
		t.Errorf("moves on the original channel = %v, want [down]", got)
	}

	stages := ptzTraceStages(t, cam.Name, "attempt-down")
	if got := stages[PTZStageAutoStop]; got != PTZDetailAutoStopRedial {
		t.Errorf("%s detail = %q, want %q", PTZStageAutoStop, got, PTZDetailAutoStopRedial)
	}
}

// TestPTZAutoStopReportsAnUndeliverableStop is what makes the dwell auditable: when
// neither the warm channel nor the reconnect can deliver the stop, the observer (and
// through it, MQTT) has to find out.
func TestPTZAutoStopReportsAnUndeliverableStop(t *testing.T) {
	dwell := 50 * time.Millisecond
	t.Setenv("PTZ_AUTO_STOP", dwell.String())
	t.Setenv("PTZ_SESSION_HOLD", "5s")

	c := ptzTestClient()
	notified := make(chan PTZAutoStop, 4)
	c.SetPTZAutoStopObserver(func(event PTZAutoStop) { notified <- event })

	stub := &ptzDialStub{}
	stub.install(t)
	cam := ptzTestCamera("Pan")

	if err := c.MovePTZAttempt(cam, "left", "attempt-left"); err != nil {
		t.Fatalf("left movement: %v", err)
	}
	stub.connection(0).breakWrites()
	stub.breakNewConnections()

	select {
	case event := <-notified:
		if event.CameraName != cam.Name {
			t.Errorf("event camera = %q, want %q", event.CameraName, cam.Name)
		}
		if event.Dwell != dwell {
			t.Errorf("event dwell = %s, want %s", event.Dwell, dwell)
		}
		if event.Delivery == PTZDeliveryAcknowledged {
			t.Errorf("event delivery = %s, want a non-acknowledged value", event.Delivery)
		}
		if event.Err == nil {
			t.Error("event Err = nil, want the delivery failure")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no auto-stop report: an undeliverable stop must reach the observer")
	}
	if got := stub.dialCount(); got != 2 {
		t.Errorf("dials = %d, want 2: one reconnect, no more", got)
	}
}

// TestPTZAutoStopSupersededByAnExplicitStop encodes the ordering rule: a release
// from the operator always wins over the pending dwell, and the dwell must not
// queue a second stop behind it.
func TestPTZAutoStopSupersededByAnExplicitStop(t *testing.T) {
	dwell := 120 * time.Millisecond
	t.Setenv("PTZ_AUTO_STOP", dwell.String())
	t.Setenv("PTZ_SESSION_HOLD", "5s")

	c := ptzTestClient()
	stub := &ptzDialStub{}
	stub.install(t)
	cam := ptzTestCamera("Pan")

	if err := c.MovePTZAttempt(cam, "right", "attempt-right"); err != nil {
		t.Fatalf("right movement: %v", err)
	}
	time.Sleep(dwell / 2)
	if err := c.MovePTZAttempt(cam, "stop", "attempt-stop"); err != nil {
		t.Fatalf("explicit stop: %v", err)
	}

	time.Sleep(dwell + 600*time.Millisecond)
	conn := stub.connection(0)
	if got := conn.moves(); len(got) != 2 || got[0] != "right" || got[1] != "stop" {
		t.Fatalf("moves = %v, want [right stop]: a dwell must not add a stop behind an explicit stop", got)
	}
	if got := stub.dialCount(); got != 1 {
		t.Errorf("dials = %d, want 1", got)
	}
}

// TestPTZAutoStopFiresOnceForRepeatedPresses guards the unbounded-motion case:
// repeated presses each replace the pending dwell, so the camera gets exactly one
// stop rather than a queue of them.
func TestPTZAutoStopFiresOnceForRepeatedPresses(t *testing.T) {
	dwell := 120 * time.Millisecond
	t.Setenv("PTZ_AUTO_STOP", dwell.String())
	t.Setenv("PTZ_SESSION_HOLD", "5s")

	c := ptzTestClient()
	stub := &ptzDialStub{}
	stub.install(t)
	cam := ptzTestCamera("Pan")

	for range 3 {
		if err := c.MovePTZAttempt(cam, "left", ""); err != nil {
			t.Fatalf("left movement: %v", err)
		}
	}

	time.Sleep(dwell + 800*time.Millisecond)
	got := stub.connection(0).moves()
	stops := 0
	for _, move := range got {
		if move == "stop" {
			stops++
		}
	}
	if stops != 1 {
		t.Errorf("stops = %d in %v, want exactly 1", stops, got)
	}
	if len(got) != 4 {
		t.Errorf("moves = %v, want three presses and one stop", got)
	}
	if dials := stub.dialCount(); dials != 1 {
		t.Errorf("dials = %d, want 1: presses reuse the held connection", dials)
	}
}

// TestPTZSessionIdleHoldClosesTheConnection checks the other bound: a connection is
// not held forever, because go2rtc sends no AV-level logout and the camera would
// otherwise keep a session slot until its own timeout frees it.
func TestPTZSessionIdleHoldClosesTheConnection(t *testing.T) {
	t.Setenv("PTZ_AUTO_STOP", "0")
	t.Setenv("PTZ_SESSION_HOLD", "80ms")

	c := ptzTestClient()
	stub := &ptzDialStub{}
	stub.install(t)
	cam := ptzTestCamera("Pan")

	if err := c.MovePTZAttempt(cam, "up", "attempt-up"); err != nil {
		t.Fatalf("up movement: %v", err)
	}
	conn := stub.connection(0)
	if got := conn.closeCount(); got != 0 {
		t.Fatalf("closes right after the press = %d, want 0 while pinned", got)
	}

	deadline := time.Now().Add(3 * time.Second)
	for conn.closeCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := conn.closeCount(); got != 1 {
		t.Fatalf("closes after the hold window = %d, want 1", got)
	}

	if err := c.MovePTZAttempt(cam, "stop", "attempt-stop"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if got := stub.dialCount(); got != 2 {
		t.Errorf("dials = %d, want 2: a closed connection needs a fresh channel", got)
	}
}

// TestPTZSessionHoldZeroRestoresShortSessions covers the documented escape hatch:
// PTZ_SESSION_HOLD=0 closes the channel as soon as the action is sent, which is the
// behaviour the pre-fix code had.
func TestPTZSessionHoldZeroRestoresShortSessions(t *testing.T) {
	t.Setenv("PTZ_AUTO_STOP", "0")
	t.Setenv("PTZ_SESSION_HOLD", "0")

	c := ptzTestClient()
	stub := &ptzDialStub{}
	stub.install(t)
	cam := ptzTestCamera("Pan")

	if err := c.MovePTZAttempt(cam, "up", "attempt-up"); err != nil {
		t.Fatalf("up movement: %v", err)
	}
	if got := stub.connection(0).closeCount(); got != 1 {
		t.Errorf("closes = %d, want 1: hold=0 must close as soon as the action is sent", got)
	}
	if err := c.MovePTZAttempt(cam, "stop", "attempt-stop"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if got := stub.dialCount(); got != 2 {
		t.Errorf("dials = %d, want 2: nothing may be reused with hold=0", got)
	}
}

// TestDropPTZSessionReleasesTheConnection covers the offline path: a camera that
// disappears must not keep a live channel, and must not get the stop that was
// queued for it over a reconnect.
func TestDropPTZSessionReleasesTheConnection(t *testing.T) {
	dwell := 200 * time.Millisecond
	t.Setenv("PTZ_AUTO_STOP", dwell.String())
	t.Setenv("PTZ_SESSION_HOLD", "30s")

	c := ptzTestClient()
	stub := &ptzDialStub{}
	stub.install(t)
	cam := ptzTestCamera("Pan")

	if err := c.MovePTZAttempt(cam, "up", "attempt-up"); err != nil {
		t.Fatalf("up movement: %v", err)
	}
	conn := stub.connection(0)
	if conn == nil {
		t.Fatal("no connection was opened")
	}
	c.dropPTZSession(cam.MAC)
	if got := conn.closeCount(); got != 1 {
		t.Errorf("closes after drop = %d, want 1", got)
	}

	time.Sleep(dwell + 600*time.Millisecond)
	if got := conn.moves(); len(got) != 1 || got[0] != "up" {
		t.Errorf("moves = %v, want [up] only: a dropped camera must not get the pending stop", got)
	}
	if got := stub.dialCount(); got != 1 {
		t.Errorf("dials = %d, want 1: a dropped camera must not be redialled for a cancelled stop", got)
	}
}

// TestParsePTZDurationSettings pins the documented bounds. The maximum is enforced
// rather than trusted because an over-long dwell is exactly what turns one press
// into a camera pinned against its end stop.
func TestParsePTZDurationSettings(t *testing.T) {
	c := ptzTestClient()

	tests := []struct {
		name     string
		value    string
		wantStop time.Duration
		wantHold time.Duration
	}{
		{name: "defaults", value: "", wantStop: ptzAutoStopDefault, wantHold: ptzSessionHoldDefault},
		{name: "bare seconds", value: "1.5", wantStop: 1500 * time.Millisecond, wantHold: 1500 * time.Millisecond},
		{name: "go duration", value: "750ms", wantStop: 750 * time.Millisecond, wantHold: 750 * time.Millisecond},
		{name: "off", value: "0", wantStop: 0, wantHold: 0},
		{name: "clamped at the maximum", value: "30", wantStop: ptzAutoStopMax, wantHold: ptzSessionHoldMax},
		{name: "negative falls back", value: "-5", wantStop: ptzAutoStopDefault, wantHold: ptzSessionHoldDefault},
		{name: "garbage falls back", value: "two seconds", wantStop: ptzAutoStopDefault, wantHold: ptzSessionHoldDefault},
		{name: "below the floor", value: "1ms", wantStop: 50 * time.Millisecond, wantHold: 50 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(ptzAutoStopEnv, tt.value)
			t.Setenv(ptzSessionHoldEnv, tt.value)
			if got := c.ptzAutoStop(); got != tt.wantStop {
				t.Errorf("PTZ_AUTO_STOP=%q -> %s, want %s", tt.value, got, tt.wantStop)
			}
			if got := c.ptzSessionHold(); got != tt.wantHold {
				t.Errorf("PTZ_SESSION_HOLD=%q -> %s, want %s", tt.value, got, tt.wantHold)
			}
		})
	}
}

// ptzTraceStages folds one attempt's stage records into stage -> detail, so a test
// can assert what a stage was attributed to (fresh dial, reuse, or redial) instead
// of dumping the whole history.
func ptzTraceStages(t *testing.T, camera, attempt string) map[string]string {
	t.Helper()
	stages := make(map[string]string)
	for _, rec := range PTZTraceHistory(camera, 0) {
		if rec.Attempt != attempt {
			continue
		}
		stages[rec.Stage] = rec.Detail
	}
	if len(stages) == 0 {
		t.Fatalf("no trace records for camera %q attempt %q", camera, attempt)
	}
	return stages
}
