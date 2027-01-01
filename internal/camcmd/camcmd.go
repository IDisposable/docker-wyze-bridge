// Package camcmd sends a camera setting. It tries the camera's local
// TUTK session through go2rtc first, because the Wyze cloud is slow,
// then sends the cloud command when one is known.
//
// Cloud IDs come from wyze-sdk and wyzeapy: P1 notifications, P3
// power, P5 online, P1047 and P1001 motion detection (P1029 on the
// Outdoor Cam), P1056 the spotlight or floodlight accessory, and the
// siren_on / siren_off actions. Night vision, IR LED, flip, status
// light, motion tagging, bitrate and fps have no known P-id, so Set
// sends them only through go2rtc's local TUTK session, with Sender.Wake
// so go2rtc dials a camera that has no viewer. A devicemgmt camera takes
// its settings from the cloud (CameraInfo.HasCloudSetting). A camera
// with Gwell settings (CameraInfo.HasGwellSetting) takes them through
// gwell-proxy. Controls lists what the pages and Home Assistant show.
package camcmd

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// Local is the go2rtc fork's camera control. *wyzectl.Client has it.
type Local interface {
	SetNightVision(ctx context.Context, cam string, mode wyzectl.NightVisionMode) error
	SetIRLED(ctx context.Context, cam string, on bool) error
	SetIRRange(ctx context.Context, cam string, r wyzectl.IRRange) error
	SetNightTrigger(ctx context.Context, cam string, v wyzectl.NightTrigger) error
	SetHorizontalFlip(ctx context.Context, cam string, on bool) error
	SetVerticalFlip(ctx context.Context, cam string, on bool) error
	SetSpotlight(ctx context.Context, cam string, on bool) error
	SetSiren(ctx context.Context, cam string, on bool) error
	SetStatusLight(ctx context.Context, cam string, on bool) error
	SetMotionDetection(ctx context.Context, cam string, on bool) error
	SetMotionTagging(ctx context.Context, cam string, on bool) error
	SetBitrate(ctx context.Context, cam string, kbps int) error
	SetFPS(ctx context.Context, cam string, fps int) error
	SetMotionTracking(ctx context.Context, cam string, on bool) error
	SetPanCruise(ctx context.Context, cam string, on bool) error
	SetSwitch(ctx context.Context, cam, name string, on bool) error
	SetPercent(ctx context.Context, cam, name string, v int) error
	SetLight(ctx context.Context, cam string, info wyzectl.LightInfo) error
}

// Gwell is the settings control of gwell-proxy. *gwellctl.Client has
// it. SetNightVision returns nil only when the camera shows the value.
type Gwell interface {
	SetNightVision(ctx context.Context, mac string, lenses int, mode wyzectl.NightVisionMode) error
	// SetSetting writes a setting of CameraInfo.HasGwellSetting: 1 is on
	// or dusk, 0 is off or dark; motion_sensitivity is 1 to 100,
	// motion_level 0 (highest) to 4, and pan_speed 1 to 10.
	SetSetting(ctx context.Context, mac string, lenses int, name string, value int) error
	// QuickReply says number n of CameraInfo.QuickReplies, from 0. The camera
	// must stream.
	QuickReply(ctx context.Context, mac string, n int) error
}

// Lake is the control of a Lake camera over its live session. *lake.Remote
// has it.
type Lake interface {
	SetSiren(ctx context.Context, cam string, on bool) error
	// SetLight takes the property from CameraInfo.LakeLight.
	SetLight(ctx context.Context, cam, property string, on bool) error
}

// Cloud is the Wyze cloud control. *wyzeapi.Client has it.
type Cloud interface {
	SetProperty(cam wyzeapi.CameraInfo, pid, pvalue string) error
	RunAction(cam wyzeapi.CameraInfo, action string) error
	SetDeviceSetting(cam wyzeapi.CameraInfo, name, value string) error
	MoveGarageDoor(cam wyzeapi.CameraInfo, open bool) error
}

// Target is the camera a setting goes to.
type Target struct {
	Name string
	Info wyzeapi.CameraInfo
	// TUTK says the camera streams over TUTK, so go2rtc has the
	// session that local commands use.
	TUTK bool
	// LightStream is the go2rtc stream with the camera's TUTK source,
	// for the light, the siren and the local settings of a camera that
	// streams over WebRTC.
	LightStream string
}

var (
	// ErrUnknown is a setting Set does not take.
	ErrUnknown = errors.New("unknown setting")
	// ErrInvalid is a value the setting does not take.
	ErrInvalid = errors.New("invalid value")
	// ErrNoRoute is a setting with no local or cloud command for the
	// camera.
	ErrNoRoute = errors.New("no local or cloud command for this setting on this camera")
	// ErrGarageDongle is a spotlight write refused because the camera's
	// P1056 drives a garage door controller.
	ErrGarageDongle = errors.New("camera has the garage door controller on P1056; no cloud spotlight")
)

// value is a parsed setting: on/off as 1/2, a night vision mode, a number,
// or a word that is only in publish.
type value struct {
	n       int
	publish string
}

type setting struct {
	parse func(raw string) (value, bool)
	local func(ctx context.Context, l Local, cam string, v value) error
	gwell func(ctx context.Context, g Gwell, info wyzeapi.CameraInfo, v value) error
	cloud func(c Cloud, info wyzeapi.CameraInfo, v value) error
	// cams says which cameras take the local command; nil is all.
	cams func(info wyzeapi.CameraInfo) bool
	// oneTwo publishes 1 and 2, so the cloud needs the word.
	oneTwo bool
}

var settings = map[string]setting{
	"night_vision": {
		parse: parseNightVision,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetNightVision(ctx, cam, wyzectl.NightVisionMode(v.n))
		},
		gwell: func(ctx context.Context, g Gwell, info wyzeapi.CameraInfo, v value) error {
			return g.SetNightVision(ctx, info.MAC, info.GwellLenses(), wyzectl.NightVisionMode(v.n))
		},
	},
	"irled": {
		parse:  parseSwitch,
		oneTwo: true,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetIRLED(ctx, cam, v.n == 1)
		},
		gwell: gwellSetting("irled"),
	},
	"night_trigger": {
		parse: parseNightTrigger,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetNightTrigger(ctx, cam, wyzectl.NightTrigger(v.publish))
		},
		gwell: gwellSetting("night_trigger"),
	},
	"ir_range": {
		parse: parseIRRange,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetIRRange(ctx, cam, wyzectl.IRRange(v.publish))
		},
	},
	"hor_flip": {
		parse: parseFlip,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetHorizontalFlip(ctx, cam, v.n == 2)
		},
	},
	"ver_flip": {
		parse: parseFlip,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetVerticalFlip(ctx, cam, v.n == 2)
		},
	},
	"motion_detection": {
		parse: parseSwitch,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetMotionDetection(ctx, cam, v.n == 1)
		},
		cloud: func(c Cloud, info wyzeapi.CameraInfo, v value) error {
			pv := zeroOff(v)
			// The Outdoor Cam takes P1029 alone (wyzeapy, wyze-api).
			if info.Model == "WVOD1" || info.Model == "HL_WCO2" {
				return c.SetProperty(info, "P1029", pv)
			}
			if err := c.SetProperty(info, "P1047", pv); err != nil {
				return err
			}
			return c.SetProperty(info, "P1001", pv)
		},
	},
	"spotlight": {
		parse: parseWord,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetSpotlight(ctx, cam, v.n == 1)
		},
		cloud: func(c Cloud, info wyzeapi.CameraInfo, v value) error {
			if info.Model == "HL_BC" {
				return c.RunAction(info, onOff(v, "floodlight_on", "floodlight_off"))
			}
			switch info.LightPID() {
			case "P1056":
				return c.SetProperty(info, "P1056", strconv.Itoa(v.n))
			case "":
				// P1056 is the door on a camera with the garage controller.
				return ErrGarageDongle
			}
			// The cloud shows this light and does not switch it.
			return wyzeapi.ErrNotSupported
		},
	},
	"siren": {
		parse: parseWord,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetSiren(ctx, cam, v.n == 1)
		},
		cloud: func(c Cloud, info wyzeapi.CameraInfo, v value) error {
			return c.RunAction(info, onOff(v, "siren_on", "siren_off"))
		},
	},
	"notifications": {
		parse: parseSwitch,
		cloud: func(c Cloud, info wyzeapi.CameraInfo, v value) error {
			return c.SetProperty(info, "P1", zeroOff(v))
		},
	},
	"status_light": {
		parse:  parseSwitch,
		oneTwo: true,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetStatusLight(ctx, cam, v.n == 1)
		},
		gwell: gwellSetting("status_light"),
	},
	"motion_tagging": {
		parse:  parseSwitch,
		oneTwo: true,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetMotionTagging(ctx, cam, v.n == 1)
		},
		gwell: gwellSetting("motion_tagging"),
	},
	"bitrate": {
		parse: parseNumber(1, 1000),
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetBitrate(ctx, cam, v.n)
		},
	},
	"fps": {
		parse: parseNumber(1, 30),
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetFPS(ctx, cam, v.n)
		},
	},
}

// gwellSetting writes a setting that has two values.
func gwellSetting(name string) func(context.Context, Gwell, wyzeapi.CameraInfo, value) error {
	return func(ctx context.Context, g Gwell, info wyzeapi.CameraInfo, v value) error {
		n := 0
		if v.n == 1 || v.publish == string(wyzectl.NightTriggerDusk) {
			n = 1
		}
		return g.SetSetting(ctx, info.MAC, info.GwellLenses(), name, n)
	}
}

// Known says whether Set takes property.
func Known(property string) bool {
	_, ok := settings[property]
	return ok
}

// Parse checks raw for property and returns the value to publish.
func Parse(property, raw string) (publish string, ok bool) {
	s, known := settings[property]
	if !known {
		return "", false
	}
	v, ok := s.parse(raw)
	return v.publish, ok
}

// Sender sends settings. Local, Wake and Cloud can be nil.
type Sender struct {
	Local Local
	// Wake is Local for a setting with no cloud command: it dials the
	// camera when no viewer holds a session (wyzectl.Client.Woken).
	// A setting with a cloud command uses Local, so a camera with no
	// session goes to the cloud without the wait.
	Wake Local
	// Light is Local for the light of a camera with HasLocalLight and for
	// each command on a LightStream: go2rtc
	// opens a commands-only session when no viewer holds one
	// (wyzectl.Client.ControlWoken). The cloud does not move this light.
	Light Local
	// Gwell sends Gwell settings for a camera that does not stream over
	// TUTK.
	Gwell Gwell
	// Lake sends the siren of a camera with HasLakeSiren and the light
	// of one with LakeLight, before the cloud.
	Lake  Lake
	Cloud Cloud
	Log   zerolog.Logger
}

// Set sends property=raw to t: locally first when t streams over TUTK,
// through gwell-proxy for a Gwell setting, then to the Wyze cloud when the setting has a cloud command. applied
// runs once, with the value to publish, when the first path succeeds,
// so the caller does not wait for the cloud. Set returns an error only
// when no path succeeded.
func (s *Sender) Set(ctx context.Context, t Target, property, raw string, applied func(publish string)) error {
	spec, ok := settings[property]
	if !ok {
		return ErrUnknown
	}
	v, ok := spec.parse(raw)
	if !ok {
		return fmt.Errorf("%w %q for %s", ErrInvalid, raw, property)
	}

	var errs []error
	done := false
	mark := func() {
		if !done {
			done = true
			if applied != nil {
				applied(v.publish)
			}
		}
	}
	if t.Info.HasCloudSetting(property) {
		spec.cloud = func(c Cloud, info wyzeapi.CameraInfo, v value) error {
			word := v.publish
			if spec.oneTwo {
				word = onOff(v, "on", "off")
			}
			return c.SetDeviceSetting(info, property, word)
		}
	}
	local := s.Local
	if spec.cloud == nil && s.Wake != nil {
		local = s.Wake
	}
	name, tutk := t.Name, t.TUTK
	ownLight := lightSetting(property) && t.Info.HasLocalLight()
	if ownLight && s.Light != nil {
		local = s.Light
	}
	if !tutk && t.LightStream != "" && s.Light != nil && (ownLight || property == "siren" || spec.cloud == nil) {
		local, name, tutk = s.Light, t.LightStream, true
	}
	if property == "spotlight" && t.Info.AccessoryBesideLight() {
		local = nil
	}
	tried := false
	if spec.hasLocal(t.Info) && local != nil && tutk {
		tried = true
		if err := spec.local(ctx, local, name, v); err != nil {
			errs = append(errs, fmt.Errorf("local: %w", err))
		} else {
			mark()
		}
	}
	if spec.gwell != nil && s.Gwell != nil && !tutk && t.Info.HasGwellSetting(property) {
		tried = true
		if err := spec.gwell(ctx, s.Gwell, t.Info, v); err != nil {
			errs = append(errs, fmt.Errorf("gwell: %w", err))
		} else {
			mark()
		}
	}
	if send := s.lakeCommand(t, property); send != nil {
		tried = true
		if err := send(ctx, v.n == 1); err != nil {
			errs = append(errs, fmt.Errorf("lake: %w", err))
		} else {
			mark()
		}
	}
	if spec.cloud != nil && s.Cloud != nil {
		err := spec.cloud(s.Cloud, t.Info, v)
		switch {
		case errors.Is(err, ErrGarageDongle):
			// Not a cloud path for this camera.
			if !tried {
				return err
			}
		case errors.Is(err, wyzeapi.ErrNotSupported):
		case err != nil:
			tried = true
			errs = append(errs, fmt.Errorf("cloud: %w", err))
		default:
			tried = true
			mark()
		}
	}
	switch {
	case !tried:
		return ErrNoRoute
	case !done:
		return errors.Join(errs...)
	case len(errs) > 0:
		s.Log.Warn().Err(errors.Join(errs...)).Str("cam", t.Name).Str("property", property).
			Msg("camera setting applied on one path only")
	default:
		s.Log.Debug().Str("cam", t.Name).Str("property", property).Str("value", v.publish).
			Msg("camera setting applied")
	}
	return nil
}

// lakeCommand sends property on the live Lake session of t. nil is a
// property or a camera that does not take it there.
func (s *Sender) lakeCommand(t Target, property string) func(ctx context.Context, on bool) error {
	if s.Lake == nil {
		return nil
	}
	light := t.Info.LakeLight()
	switch {
	case property == "siren" && t.Info.HasLakeSiren():
		return func(ctx context.Context, on bool) error { return s.Lake.SetSiren(ctx, t.Name, on) }
	case property == "spotlight" && light != "":
		return func(ctx context.Context, on bool) error { return s.Lake.SetLight(ctx, t.Name, light, on) }
	}
	return nil
}

func parseSwitch(raw string) (value, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "true", "1":
		return value{1, "1"}, true
	case "off", "false", "2", "0":
		return value{2, "2"}, true
	}
	return value{}, false
}

// parseFlip takes on / off and the camera's own flip values: 1 is the
// normal image and 2 is flipped, so on is 2.
func parseFlip(raw string) (value, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "true", "2":
		return value{2, "2"}, true
	case "off", "false", "1", "0":
		return value{1, "1"}, true
	}
	return value{}, false
}

// parseWord is parseSwitch that publishes on / off.
func parseWord(raw string) (value, bool) {
	v, ok := parseSwitch(raw)
	if !ok {
		return value{}, false
	}
	v.publish = onOff(v, "on", "off")
	return v, true
}

// parseDoor publishes that the door moves; the cloud state says when it is
// there.
func parseDoor(raw string) (value, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "open":
		return value{1, "opening"}, true
	case "close":
		return value{2, "closing"}, true
	}
	return value{}, false
}

func parseNightVision(raw string) (value, bool) {
	m, ok := wyzectl.ParseNightVisionMode(strings.ToLower(strings.TrimSpace(raw)))
	if !ok {
		return value{}, false
	}
	return value{int(m), m.String()}, true
}

func parseNightTrigger(raw string) (value, bool) {
	t, ok := wyzectl.ParseNightTrigger(strings.ToLower(strings.TrimSpace(raw)))
	return value{publish: string(t)}, ok
}

func parseIRRange(raw string) (value, bool) {
	r, ok := wyzectl.ParseIRRange(strings.ToLower(strings.TrimSpace(raw)))
	return value{publish: string(r)}, ok
}

func parseNumber(min, max int) func(string) (value, bool) {
	return func(raw string) (value, bool) {
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < min || n > max {
			return value{}, false
		}
		return value{n, strconv.Itoa(n)}, true
	}
}

func onOff(v value, on, off string) string {
	if v.n == 1 {
		return on
	}
	return off
}

// zeroOff is the 1 / 0 form some cloud properties take.
func zeroOff(v value) string { return onOff(v, "1", "0") }
