package camera

import (
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

func TestSessionCard(t *testing.T) {
	cam := NewCamera(wyzeapi.CameraInfo{Name: "cam", Model: "WYZEC1-JZ"}, "hd", true, false)
	check := func(step, state string, used int) {
		t.Helper()
		info, got := cam.GetInfo(), -1
		if info.SDCardUsed != nil {
			got = *info.SDCardUsed
		}
		if info.SDCard != state || got != used {
			t.Errorf("%s: card %q, %d%%; want %q, %d%%", step, info.SDCard, got, state, used)
		}
	}
	half := wyzectl.Card{Status: 1, Capacity: 1000, Free: 500}

	if cam.SetSessionCard(wyzectl.Card{Status: 9}) {
		t.Error("a status that is not known was taken")
	}
	cam.SetSessionCard(half)
	check("login", "ready", 50)
	cam.SetSessionCard(wyzectl.Card{Status: 2})
	check("login with no card", "none", -1)
	cam.SetSessionCard(half)

	cam.SetHardware(&wyzeapi.HardwareState{Card: "ready"})
	check("cloud state keeps the space", "ready", 50)
	cam.SetHardware(&wyzeapi.HardwareState{Card: "none"})
	check("cloud says none", "none", -1)
	if cam.SetSessionCard(half) {
		t.Error("the login replaced a newer cloud state")
	}
	check("old login", "none", -1)
	cam.UpdateInfo(wyzeapi.CameraInfo{Name: "cam"})
	check("new device list", "none", -1)
}
