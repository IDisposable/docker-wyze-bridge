package onvif

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

const (
	spacePosition    = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/PositionGenericSpace"
	spaceTranslation = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/TranslationGenericSpace"
	spaceVelocity    = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/VelocityGenericSpace"
	spaceSpeed       = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/GenericSpeedSpace"

	defaultMoveTimeout = 5 * time.Second
	ptzCallTimeout     = 10 * time.Second
)

// Wyze positions: horizontal 0-359 grows as the camera turns left;
// vertical 0-180 grows as it tilts down. ONVIF generic spaces are -1 to
// 1 with positive x to the right and positive y up.
const (
	wyzeHMax = 359
	wyzeVMax = 180
)

const ptzCaps = `<tptz:Capabilities EFlip="false" Reverse="false" GetCompatibleConfigurations="false"` +
	` MoveStatus="false" StatusPosition="true"/>`

func rangeXY(uri string) string {
	return `<tt:URI>` + uri + `</tt:URI>` +
		`<tt:XRange><tt:Min>-1</tt:Min><tt:Max>1</tt:Max></tt:XRange>` +
		`<tt:YRange><tt:Min>-1</tt:Min><tt:Max>1</tt:Max></tt:YRange>`
}

var ptzSpaces = `<tt:AbsolutePanTiltPositionSpace>` + rangeXY(spacePosition) + `</tt:AbsolutePanTiltPositionSpace>` +
	`<tt:RelativePanTiltTranslationSpace>` + rangeXY(spaceTranslation) + `</tt:RelativePanTiltTranslationSpace>` +
	`<tt:ContinuousPanTiltVelocitySpace>` + rangeXY(spaceVelocity) + `</tt:ContinuousPanTiltVelocitySpace>` +
	`<tt:PanTiltSpeedSpace><tt:URI>` + spaceSpeed + `</tt:URI>` +
	`<tt:XRange><tt:Min>0</tt:Min><tt:Max>1</tt:Max></tt:XRange></tt:PanTiltSpeedSpace>`

var ptzNode = `<tt:Name>PTZ</tt:Name><tt:SupportedPTZSpaces>` + ptzSpaces + `</tt:SupportedPTZSpaces>` +
	`<tt:MaximumNumberOfPresets>0</tt:MaximumNumberOfPresets><tt:HomeSupported>true</tt:HomeSupported>`

// ptzConfiguration is a tt:PTZConfiguration. The schema spells the
// absolute space element "DefaultAbsolutePantTiltPositionSpace".
func ptzConfiguration(tag string) string {
	return `<` + tag + ` token="` + ptzcToken + `"><tt:Name>PTZ</tt:Name><tt:UseCount>1</tt:UseCount>` +
		`<tt:NodeToken>` + ptzNodeToken + `</tt:NodeToken>` +
		`<tt:DefaultAbsolutePantTiltPositionSpace>` + spacePosition + `</tt:DefaultAbsolutePantTiltPositionSpace>` +
		`<tt:DefaultRelativePanTiltTranslationSpace>` + spaceTranslation + `</tt:DefaultRelativePanTiltTranslationSpace>` +
		`<tt:DefaultContinuousPanTiltVelocitySpace>` + spaceVelocity + `</tt:DefaultContinuousPanTiltVelocitySpace>` +
		`<tt:DefaultPTZSpeed><tt:PanTilt x="1" y="1" space="` + spaceSpeed + `"/></tt:DefaultPTZSpeed>` +
		`<tt:DefaultPTZTimeout>PT5S</tt:DefaultPTZTimeout>` +
		`<tt:PanTiltLimits><tt:Range>` + rangeXY(spacePosition) + `</tt:Range></tt:PanTiltLimits>` +
		`</` + tag + `>`
}

func (d *device) ptzOp(r *http.Request, op *node) (string, *soapFault) {
	name := op.name.Local
	switch name {
	case "GetServiceCapabilities":
		return `<tptz:GetServiceCapabilitiesResponse>` + ptzCaps + `</tptz:GetServiceCapabilitiesResponse>`, nil
	case "GetNodes":
		return `<tptz:GetNodesResponse><tptz:PTZNode token="` + ptzNodeToken + `" FixedHomePosition="true">` +
			ptzNode + `</tptz:PTZNode></tptz:GetNodesResponse>`, nil
	case "GetNode":
		return `<tptz:GetNodeResponse><tptz:PTZNode token="` + ptzNodeToken + `" FixedHomePosition="true">` +
			ptzNode + `</tptz:PTZNode></tptz:GetNodeResponse>`, nil
	case "GetConfigurations":
		return `<tptz:GetConfigurationsResponse>` + ptzConfiguration("tptz:PTZConfiguration") + `</tptz:GetConfigurationsResponse>`, nil
	case "GetConfiguration":
		return `<tptz:GetConfigurationResponse>` + ptzConfiguration("tptz:PTZConfiguration") + `</tptz:GetConfigurationResponse>`, nil
	case "GetConfigurationOptions":
		return `<tptz:GetConfigurationOptionsResponse><tptz:PTZConfigurationOptions><tt:Spaces>` + ptzSpaces + `</tt:Spaces>` +
			`<tt:PTZTimeout><tt:Min>PT1S</tt:Min><tt:Max>PT60S</tt:Max></tt:PTZTimeout>` +
			`</tptz:PTZConfigurationOptions></tptz:GetConfigurationOptionsResponse>`, nil
	case "GetPresets":
		return `<tptz:GetPresetsResponse/>`, nil
	}

	if f := checkProfile(op); f != nil {
		return "", f
	}
	ctl := d.srv.ptzCtl()
	if ctl == nil {
		return "", faultAction("pan/tilt control is not ready")
	}
	c := d.camera()
	cam := cmp.Or(c.PTZName, c.Name)
	ctx, cancel := context.WithTimeout(r.Context(), ptzCallTimeout)
	defer cancel()

	switch name {
	case "ContinuousMove":
		pt := op.find("Velocity").child("PanTilt")
		x, y := attrFloat(pt, "x"), attrFloat(pt, "y")
		timeout := defaultMoveTimeout
		if t := op.child("Timeout").value(); t != "" {
			if v, ok := parseDuration(t); ok && v > 0 {
				timeout = v
			}
		}
		dir, speed := velocityToAction(x, y)
		if dir == wyzectl.RotationStop {
			d.stopMove()
			return `<tptz:ContinuousMoveResponse/>`, ptzErr(ctl.RotateByAction(ctx, cam, wyzectl.RotationStop, 1))
		}
		if err := ctl.RotateByAction(ctx, cam, dir, speed); err != nil {
			return "", ptzErr(err)
		}
		d.scheduleStop(ctl, cam, timeout)
		return `<tptz:ContinuousMoveResponse/>`, nil

	case "Stop":
		// A Stop with PanTilt false stops zoom only, which the camera has not.
		if v := op.child("PanTilt").value(); v == "false" {
			return `<tptz:StopResponse/>`, nil
		}
		d.stopMove()
		if err := ctl.RotateByAction(ctx, cam, wyzectl.RotationStop, 1); err != nil {
			return "", ptzErr(err)
		}
		return `<tptz:StopResponse/>`, nil

	case "AbsoluteMove":
		pt := op.find("Position").child("PanTilt")
		if pt == nil {
			return "", faultInvalidArg("AbsoluteMove needs Position/PanTilt")
		}
		v, h := toWyze(attrFloat(pt, "x"), attrFloat(pt, "y"))
		d.stopMove()
		if err := ctl.SetPTZPosition(ctx, cam, v, h); err != nil {
			return "", ptzErr(err)
		}
		return `<tptz:AbsoluteMoveResponse/>`, nil

	case "RelativeMove":
		pt := op.find("Translation").child("PanTilt")
		if pt == nil {
			return "", faultInvalidArg("RelativeMove needs Translation/PanTilt")
		}
		pos, err := ctl.GetPTZPosition(ctx, cam)
		if err != nil {
			return "", ptzErr(err)
		}
		v, h := relativeTarget(pos, attrFloat(pt, "x"), attrFloat(pt, "y"))
		d.stopMove()
		if err := ctl.SetPTZPosition(ctx, cam, v, h); err != nil {
			return "", ptzErr(err)
		}
		return `<tptz:RelativeMoveResponse/>`, nil

	case "GotoHomePosition":
		d.stopMove()
		if err := ctl.ResetRotation(ctx, cam); err != nil {
			return "", ptzErr(err)
		}
		return `<tptz:GotoHomePositionResponse/>`, nil

	case "GetStatus":
		pos, err := ctl.GetPTZPosition(ctx, cam)
		if err != nil {
			return "", ptzErr(err)
		}
		x, y := fromWyze(pos)
		return fmt.Sprintf(`<tptz:GetStatusResponse><tptz:PTZStatus><tt:Position>`+
			`<tt:PanTilt x="%s" y="%s" space="%s"/></tt:Position>`+
			`<tt:UtcTime>%s</tt:UtcTime></tptz:PTZStatus></tptz:GetStatusResponse>`,
			fmtFloat(x), fmtFloat(y), spacePosition, time.Now().UTC().Format(time.RFC3339)), nil
	}
	return "", faultNotSupported(name)
}

// scheduleStop stops a continuous move after timeout, unless another
// move or a Stop comes first.
func (d *device) scheduleStop(ctl PTZ, cam string, timeout time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.moveTimer != nil {
		d.moveTimer.Stop()
	}
	d.moveTimer = time.AfterFunc(timeout, func() {
		defer safe.Recover(safe.Name{"onvif move stop", cam})
		ctx, cancel := context.WithTimeout(context.Background(), ptzCallTimeout)
		defer cancel()
		if err := ctl.RotateByAction(ctx, cam, wyzectl.RotationStop, 1); err != nil {
			d.srv.log.Debug().Err(err).Str("cam", cam).Msg("ONVIF move timeout: stop failed")
		}
	})
}

func (d *device) stopMove() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.moveTimer != nil {
		d.moveTimer.Stop()
		d.moveTimer = nil
	}
}

func ptzErr(err error) *soapFault {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, wyzectl.ErrCameraOffline):
		return faultAction("camera has no active stream; open the stream and try again")
	case errors.Is(err, wyzectl.ErrControlNotSupported):
		return faultAction("this go2rtc build has no Wyze control endpoints")
	}
	return faultAction(err.Error())
}

// velocityToAction maps a generic velocity to the camera's one-axis
// move: the larger component sets the direction and the speed (1-9).
func velocityToAction(x, y float64) (wyzectl.RotationDirection, uint8) {
	ax, ay := math.Abs(x), math.Abs(y)
	if ax < 0.01 && ay < 0.01 {
		return wyzectl.RotationStop, 1
	}
	var dir wyzectl.RotationDirection
	mag := ax
	switch {
	case ax >= ay && x > 0:
		dir = wyzectl.RotationRight
	case ax >= ay:
		dir = wyzectl.RotationLeft
	case y > 0:
		dir, mag = wyzectl.RotationUp, ay
	default:
		dir, mag = wyzectl.RotationDown, ay
	}
	speed := int(math.Round(math.Min(mag, 1) * 9))
	return dir, uint8(min(max(speed, 1), 9))
}

func clamp1(v float64) float64 { return math.Max(-1, math.Min(1, v)) }

// toWyze maps a generic position to the camera's vertical and
// horizontal degrees.
func toWyze(x, y float64) (uint8, uint16) {
	h := math.Round((1 - clamp1(x)) / 2 * wyzeHMax)
	v := math.Round((1 - clamp1(y)) / 2 * wyzeVMax)
	return uint8(v), uint16(h)
}

func fromWyze(p wyzectl.PTZPosition) (float64, float64) {
	x := 1 - 2*float64(p.Horizontal)/wyzeHMax
	y := 1 - 2*float64(p.Vertical)/wyzeVMax
	return clamp1(x), clamp1(y)
}

// relativeTarget adds a generic translation, where 2 is the full range
// of an axis, to the current position.
func relativeTarget(p wyzectl.PTZPosition, x, y float64) (uint8, uint16) {
	h := float64(p.Horizontal) - clamp2(x)/2*wyzeHMax
	v := float64(p.Vertical) - clamp2(y)/2*wyzeVMax
	h = math.Max(0, math.Min(wyzeHMax, math.Round(h)))
	v = math.Max(0, math.Min(wyzeVMax, math.Round(v)))
	return uint8(v), uint16(h)
}

func clamp2(v float64) float64 { return math.Max(-2, math.Min(2, v)) }

func attrFloat(n *node, name string) float64 {
	f, err := strconv.ParseFloat(n.attr(name), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func fmtFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', 4, 64)
}

var durationRe = regexp.MustCompile(`^P(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)

// parseDuration reads the xsd:duration forms PTZ clients send, such as
// PT5S, PT0.5S and PT1M30S. Years and months are not accepted.
func parseDuration(s string) (time.Duration, bool) {
	m := durationRe.FindStringSubmatch(s)
	if m == nil || s == "P" || s == "PT" {
		return 0, false
	}
	var total time.Duration
	units := []time.Duration{24 * time.Hour, time.Hour, time.Minute}
	for i, u := range units {
		if m[i+1] != "" {
			n, _ := strconv.Atoi(m[i+1])
			total += time.Duration(n) * u
		}
	}
	if m[4] != "" {
		f, _ := strconv.ParseFloat(m[4], 64)
		total += time.Duration(f * float64(time.Second))
	}
	return total, true
}
