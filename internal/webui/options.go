package webui

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// bridgeOption is a setting of the bridge for one camera, on the Bridge tab
// of the settings drawer.
type bridgeOption struct {
	Name    string
	Label   string
	Hint    string
	Saved   string // "" is the default
	Reload  bool   // the page shows other controls after a change
	Choices []bridgeChoice
}

type bridgeChoice struct{ Value, Label string }

var onOff = []bridgeChoice{{"on", "On"}, {"off", "Off"}}

func onOffLabel(on bool) string {
	if on {
		return "On"
	}
	return "Off"
}

// bridgeOptions lists the options that apply to cam.
func (s *Server) bridgeOptions(cam *camera.Camera, snap camera.Snapshot) []bridgeOption {
	name := cam.Name()
	saved := s.camMgr.SavedOptions(cam)
	defaults := s.cfg.Defaults()
	protocol := protocolOf(snap)
	var out []bridgeOption
	// def names what the camera gets with no saved choice.
	add := func(def string, o bridgeOption) {
		o.Saved = saved[o.Name]
		o.Choices = append([]bridgeChoice{{"", "Default (" + def + ")"}}, o.Choices...)
		out = append(out, o)
	}

	wake, ok := defaults.CamAutoWake(name)
	if !ok {
		wake = !snap.Info.HasBattery()
	}
	add(onOffLabel(wake), bridgeOption{Name: config.OptAutoWake, Label: "Play by itself", Choices: onOff,
		Hint: "The dashboard plays the camera with no click. Set it to on for a battery camera that is on wires."})
	if s.cfg.SnapshotInterval > 0 {
		def := "as Play by itself"
		if on, ok := defaults.CamSnapshot(name); ok {
			def = onOffLabel(on)
		}
		add(def, bridgeOption{Name: config.OptSnapshot, Label: "Scheduled snapshots", Choices: onOff,
			Hint: "On wakes a battery camera for each snapshot. Off also leaves the camera out at sunrise and sunset."})
	}
	if protocol != "webrtc" {
		add(onOffLabel(defaults.CamAudio(name)), bridgeOption{Name: config.OptAudio, Label: "Audio", Choices: onOff,
			Hint: "Off removes the audio track from the stream and the recordings, and turns off the intercom."})
	}
	// The recordings, substreams and lens streams of an external go2rtc are
	// not the bridge's.
	if s.cfg.Go2RTCURL == "" {
		add(onOffLabel(defaults.CamRecord(name)), bridgeOption{Name: config.OptRecord, Label: "Record all the time", Choices: onOff,
			Hint: "Record while the camera is connected. This keeps a battery camera awake."})

		sub := bridgeOption{Name: config.OptSubstream, Label: "Substream", Reload: true,
			Hint:    "A second stream, " + name + "_sub. H.264 has the full size and uses much CPU while watched.",
			Choices: []bridgeChoice{{"off", "Off"}}}
		sd := protocol != "gwell" && !snap.Info.HasFixedResolution()
		if sd {
			sub.Choices = append(sub.Choices, bridgeChoice{"sd", "SD"})
		}
		sub.Choices = append(sub.Choices, bridgeChoice{"h264", "H.264"})
		def := "Off"
		switch width := defaults.CamSubstreamWidth(name); {
		case width > 0:
			def = strconv.Itoa(width) + " wide"
		case defaults.CamFullSubstream(name):
			def = "H.264"
		case sd && defaults.CamSubstream(name):
			def = "SD"
		}
		add(def, sub)

		if snap.Info.StackedLenses() > 0 {
			add(onOffLabel(defaults.CamSplitLenses(name)), bridgeOption{Name: config.OptSplitLenses, Label: "A camera for each lens", Reload: true, Choices: onOff,
				Hint: "The stream of a lens uses CPU while watched outside this page."})
		}
	}
	if snap.Info.IsPanCam() && protocolFor(snap.Info, snap.ForceWebRTC) == "tutk" {
		mode := defaults.CamPTZInvert(name)
		if mode == "" && wyzeapi.ModelSpecFor(snap.Info.Model).PTZUpsideDown {
			mode = config.PTZInvertFollow
		}
		def := map[string]string{config.PTZInvertYes: "Yes", config.PTZInvertFollow: "Follow"}[mode]
		if def == "" {
			def = "No"
		}
		add(def, bridgeOption{Name: config.OptPTZInvert, Label: "Invert pan and tilt",
			Hint:    "Follow uses the camera's Rotate 180 setting.",
			Choices: []bridgeChoice{{"no", "No"}, {"yes", "Yes"}, {"follow", "Follow"}}})
	}
	return out
}

// audioMarks is the state of the page's two audio controls: the button below
// the video and the option on the Bridge tab.
func (s *Server) audioMarks(cam *camera.Camera) map[string]string {
	audio := "off"
	if cam.GetAudioOn() {
		audio = "on"
	}
	return map[string]string{"audio": audio, "option_" + config.OptAudio: s.camMgr.SavedOptions(cam)[config.OptAudio]}
}

// handleOption saves a bridge option of a camera:
// {"option":"auto_wake","value":"on"}. An empty value goes back to the
// configuration.
func (s *Server) handleOption(w http.ResponseWriter, r *http.Request, cam *camera.Camera) {
	var body struct {
		Option string `json:"option"`
		Value  string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	// rootCtx: a page that closes must not stop the change halfway.
	if err := s.camMgr.SetOption(s.rootCtx, cam.Name(), body.Option, body.Value); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, camera.ErrBadOption) {
			status = http.StatusBadRequest
		}
		writeJSONError(w, status, err.Error())
		return
	}
	value := body.Value
	if value == "" {
		value = "default"
	}
	s.recordCommand(cam.Name(), "bridge option "+body.Option+" = "+value)
	reply := map[string]any{"status": "ok", "options": s.camMgr.SavedOptions(cam)}
	if body.Option == config.OptStraighten {
		s.RefreshSnapshot(cam.Name())
	}
	if body.Option == config.OptAudio {
		reply["settings"] = s.audioMarks(cam)
	}
	writeJSON(w, reply)
}
