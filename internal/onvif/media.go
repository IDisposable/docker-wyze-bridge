package onvif

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// One profile per device. The tokens are fixed.
const (
	profileToken = "main"
	vsToken      = "vs0"  // video source
	vscToken     = "vsc0" // video source configuration
	vecToken     = "vec0" // video encoder configuration
	ptzcToken    = "ptzc0"
	ptzNodeToken = "ptz0"
	frameRate    = 20
	bitrateKbps  = 2048
)

// resolution is what the profile reports. The bridge does not probe
// the stream, so it is the nominal size of the quality.
func (c Camera) resolution() (int, int) {
	if c.Width > 0 {
		return c.Width, c.Width * 9 / 16 &^ 1
	}
	if c.SD {
		return 640, 360
	}
	return 1920, 1080
}

func (d *device) streamURI(r *http.Request) string {
	host := d.srv.cfg.RTSPHost
	if host == "" {
		host = d.host(r)
	}
	user := ""
	if d.srv.cfg.RTSPUser != "" {
		user = url.UserPassword(d.srv.cfg.RTSPUser, d.srv.cfg.RTSPPass).String() + "@"
	}
	return "rtsp://" + user + net.JoinHostPort(host, strconv.Itoa(d.srv.cfg.RTSPPort)) + "/" + url.PathEscape(d.camera().Name)
}

func (d *device) snapshotURI(r *http.Request) string {
	if f := d.srv.cfg.SnapshotURI; f != nil {
		return f(d.host(r), d.camera().Name)
	}
	return ""
}

func checkProfile(op *node) *soapFault {
	if t := op.find("ProfileToken").value(); t != "" && t != profileToken {
		return &soapFault{http.StatusBadRequest, "s:Sender", "ter:InvalidArgVal", "no profile " + t}
	}
	return nil
}

func videoSource(c Camera, tag string) string {
	w, h := c.resolution()
	return fmt.Sprintf(`<%s token="%s"><tt:Framerate>%d</tt:Framerate>`+
		`<tt:Resolution><tt:Width>%d</tt:Width><tt:Height>%d</tt:Height></tt:Resolution></%s>`,
		tag, vsToken, frameRate, w, h, tag)
}

func videoSourceConfig(c Camera, tag string) string {
	w, h := c.resolution()
	return fmt.Sprintf(`<%s token="%s"><tt:Name>VideoSource</tt:Name><tt:UseCount>1</tt:UseCount>`+
		`<tt:SourceToken>%s</tt:SourceToken><tt:Bounds x="0" y="0" width="%d" height="%d"/></%s>`,
		tag, vscToken, vsToken, w, h, tag)
}

const multicastOff = `<tt:Multicast><tt:Address><tt:Type>IPv4</tt:Type><tt:IPv4Address>0.0.0.0</tt:IPv4Address></tt:Address>` +
	`<tt:Port>0</tt:Port><tt:TTL>0</tt:TTL><tt:AutoStart>false</tt:AutoStart></tt:Multicast>`

// videoEncoderConfig is a ver10 tt:VideoEncoderConfiguration.
func videoEncoderConfig(c Camera, tag string) string {
	w, h := c.resolution()
	return fmt.Sprintf(`<%s token="%s"><tt:Name>H264</tt:Name><tt:UseCount>1</tt:UseCount>`+
		`<tt:Encoding>H264</tt:Encoding>`+
		`<tt:Resolution><tt:Width>%d</tt:Width><tt:Height>%d</tt:Height></tt:Resolution>`+
		`<tt:Quality>5</tt:Quality>`+
		`<tt:RateControl><tt:FrameRateLimit>%d</tt:FrameRateLimit><tt:EncodingInterval>1</tt:EncodingInterval>`+
		`<tt:BitrateLimit>%d</tt:BitrateLimit></tt:RateControl>`+
		`<tt:H264><tt:GovLength>%d</tt:GovLength><tt:H264Profile>Main</tt:H264Profile></tt:H264>`+
		multicastOff+`<tt:SessionTimeout>PT60S</tt:SessionTimeout></%s>`,
		tag, vecToken, w, h, frameRate, bitrateKbps, frameRate*2, tag)
}

// videoEncoder2Config is a ver20 tt:VideoEncoder2Configuration.
func videoEncoder2Config(c Camera, tag string) string {
	w, h := c.resolution()
	return fmt.Sprintf(`<%s token="%s" GovLength="%d" Profile="Main"><tt:Name>H264</tt:Name><tt:UseCount>1</tt:UseCount>`+
		`<tt:Encoding>H264</tt:Encoding>`+
		`<tt:Resolution><tt:Width>%d</tt:Width><tt:Height>%d</tt:Height></tt:Resolution>`+
		`<tt:RateControl ConstantBitRate="false"><tt:FrameRateLimit>%d</tt:FrameRateLimit>`+
		`<tt:BitrateLimit>%d</tt:BitrateLimit></tt:RateControl>`+
		`<tt:Quality>5</tt:Quality></%s>`,
		tag, vecToken, frameRate*2, w, h, frameRate, bitrateKbps, tag)
}

func encoderOptions(c Camera) string {
	w, h := c.resolution()
	return fmt.Sprintf(`<trt:Options><tt:QualityRange><tt:Min>1</tt:Min><tt:Max>10</tt:Max></tt:QualityRange>`+
		`<tt:H264><tt:ResolutionsAvailable><tt:Width>%d</tt:Width><tt:Height>%d</tt:Height></tt:ResolutionsAvailable>`+
		`<tt:GovLengthRange><tt:Min>%d</tt:Min><tt:Max>%d</tt:Max></tt:GovLengthRange>`+
		`<tt:FrameRateRange><tt:Min>%d</tt:Min><tt:Max>%d</tt:Max></tt:FrameRateRange>`+
		`<tt:EncodingIntervalRange><tt:Min>1</tt:Min><tt:Max>1</tt:Max></tt:EncodingIntervalRange>`+
		`<tt:H264ProfilesSupported>Main</tt:H264ProfilesSupported></tt:H264></trt:Options>`,
		w, h, frameRate*2, frameRate*2, frameRate, frameRate)
}

func encoder2Options(c Camera) string {
	w, h := c.resolution()
	return fmt.Sprintf(`<tr2:Options GovLengthRange="%d %d" FrameRatesSupported="%d" ProfilesSupported="Main">`+
		`<tt:Encoding>H264</tt:Encoding><tt:QualityRange><tt:Min>1</tt:Min><tt:Max>10</tt:Max></tt:QualityRange>`+
		`<tt:ResolutionsAvailable><tt:Width>%d</tt:Width><tt:Height>%d</tt:Height></tt:ResolutionsAvailable>`+
		`<tt:BitrateRange><tt:Min>%d</tt:Min><tt:Max>%d</tt:Max></tt:BitrateRange></tr2:Options>`,
		frameRate*2, frameRate*2, frameRate, w, h, bitrateKbps, bitrateKbps)
}

// profile is a ver10 tt:Profile. The child order follows the schema.
func profile(c Camera, tag string) string {
	var b strings.Builder
	b.WriteString(`<` + tag + ` token="` + profileToken + `" fixed="true"><tt:Name>MainStream</tt:Name>`)
	b.WriteString(videoSourceConfig(c, "tt:VideoSourceConfiguration"))
	if c.Audio.on() {
		b.WriteString(audioSourceConfig("tt:AudioSourceConfiguration"))
	}
	b.WriteString(videoEncoderConfig(c, "tt:VideoEncoderConfiguration"))
	if c.Audio.on() {
		b.WriteString(audioEncoderConfig(c.Audio, "tt:AudioEncoderConfiguration"))
	}
	if c.PTZ {
		b.WriteString(ptzConfiguration("tt:PTZConfiguration"))
	}
	b.WriteString(`</` + tag + `>`)
	return b.String()
}

func profile2(c Camera) string {
	var b strings.Builder
	b.WriteString(`<tr2:Profiles token="` + profileToken + `" fixed="true"><tr2:Name>MainStream</tr2:Name><tr2:Configurations>`)
	b.WriteString(videoSourceConfig(c, "tr2:VideoSource"))
	if c.Audio.on() {
		b.WriteString(audioSourceConfig("tr2:AudioSource"))
	}
	b.WriteString(videoEncoder2Config(c, "tr2:VideoEncoder"))
	if c.Audio.on() {
		b.WriteString(audioEncoder2Config(c.Audio, "tr2:AudioEncoder"))
	}
	if c.PTZ {
		b.WriteString(ptzConfiguration("tr2:PTZ"))
	}
	b.WriteString(`</tr2:Configurations></tr2:Profiles>`)
	return b.String()
}

const mediaCaps = `<trt:Capabilities SnapshotUri="true" Rotation="false" VideoSourceMode="false" OSD="false">` +
	`<trt:ProfileCapabilities MaximumNumberOfProfiles="1"/>` +
	`<trt:StreamingCapabilities RTPMulticast="false" RTP_TCP="true" RTP_RTSP_TCP="true"` +
	` NonAggregateControl="false" NoRTSPStreaming="false"/></trt:Capabilities>`

const media2Caps = `<tr2:Capabilities SnapshotUri="true" Rotation="false" VideoSourceMode="false" OSD="false">` +
	`<tr2:ProfileCapabilities MaximumNumberOfProfiles="1" ConfigurationsSupported="VideoSource VideoEncoder AudioSource AudioEncoder PTZ"/>` +
	`<tr2:StreamingCapabilities RTSPStreaming="true" RTPMulticast="false" RTP_RTSP_TCP="true"` +
	` NonAggregateControl="false"/></tr2:Capabilities>`

func (d *device) mediaOp(r *http.Request, op *node) (string, *soapFault) {
	c := d.camera()
	name := op.name.Local
	switch name {
	case "GetServiceCapabilities":
		return `<trt:GetServiceCapabilitiesResponse>` + mediaCaps + `</trt:GetServiceCapabilitiesResponse>`, nil
	case "GetProfiles":
		return `<trt:GetProfilesResponse>` + profile(c, "trt:Profiles") + `</trt:GetProfilesResponse>`, nil
	case "GetProfile":
		if f := checkProfile(op); f != nil {
			return "", f
		}
		return `<trt:GetProfileResponse>` + profile(c, "trt:Profile") + `</trt:GetProfileResponse>`, nil
	case "GetVideoSources":
		return `<trt:GetVideoSourcesResponse>` + videoSource(c, "trt:VideoSources") + `</trt:GetVideoSourcesResponse>`, nil
	case "GetVideoSourceConfigurations", "GetCompatibleVideoSourceConfigurations":
		return `<trt:` + name + `Response>` + videoSourceConfig(c, "trt:Configurations") + `</trt:` + name + `Response>`, nil
	case "GetVideoSourceConfiguration":
		return `<trt:GetVideoSourceConfigurationResponse>` + videoSourceConfig(c, "trt:Configuration") + `</trt:GetVideoSourceConfigurationResponse>`, nil
	case "GetVideoEncoderConfigurations", "GetCompatibleVideoEncoderConfigurations":
		return `<trt:` + name + `Response>` + videoEncoderConfig(c, "trt:Configurations") + `</trt:` + name + `Response>`, nil
	case "GetVideoEncoderConfiguration":
		return `<trt:GetVideoEncoderConfigurationResponse>` + videoEncoderConfig(c, "trt:Configuration") + `</trt:GetVideoEncoderConfigurationResponse>`, nil
	case "GetVideoEncoderConfigurationOptions":
		return `<trt:GetVideoEncoderConfigurationOptionsResponse>` + encoderOptions(c) + `</trt:GetVideoEncoderConfigurationOptionsResponse>`, nil
	case "GetGuaranteedNumberOfVideoEncoderInstances":
		return `<trt:GetGuaranteedNumberOfVideoEncoderInstancesResponse><trt:TotalNumber>1</trt:TotalNumber>` +
			`<trt:H264>1</trt:H264></trt:GetGuaranteedNumberOfVideoEncoderInstancesResponse>`, nil
	case "GetStreamUri":
		if f := checkProfile(op); f != nil {
			return "", f
		}
		return `<trt:GetStreamUriResponse><trt:MediaUri><tt:Uri>` + esc(d.streamURI(r)) + `</tt:Uri>` +
			`<tt:InvalidAfterConnect>false</tt:InvalidAfterConnect><tt:InvalidAfterReboot>false</tt:InvalidAfterReboot>` +
			`<tt:Timeout>PT0S</tt:Timeout></trt:MediaUri></trt:GetStreamUriResponse>`, nil
	case "GetSnapshotUri":
		if f := checkProfile(op); f != nil {
			return "", f
		}
		return `<trt:GetSnapshotUriResponse><trt:MediaUri><tt:Uri>` + esc(d.snapshotURI(r)) + `</tt:Uri>` +
			`<tt:InvalidAfterConnect>false</tt:InvalidAfterConnect><tt:InvalidAfterReboot>false</tt:InvalidAfterReboot>` +
			`<tt:Timeout>PT0S</tt:Timeout></trt:MediaUri></trt:GetSnapshotUriResponse>`, nil
	case "GetAudioOutputs", "GetAudioOutputConfigurations", "GetMetadataConfigurations",
		"GetCompatibleMetadataConfigurations", "GetVideoAnalyticsConfigurations", "GetOSDs":
		return `<trt:` + name + `Response/>`, nil
	case "SetVideoEncoderConfiguration", "SetVideoSourceConfiguration", "SetSynchronizationPoint":
		return `<trt:` + name + `Response/>`, nil
	}
	if body, ok := mediaAudioOp(c.Audio, name); ok {
		return body, nil
	}
	return "", faultNotSupported(name)
}

func (d *device) media2Op(r *http.Request, op *node) (string, *soapFault) {
	c := d.camera()
	name := op.name.Local
	switch name {
	case "GetServiceCapabilities":
		return `<tr2:GetServiceCapabilitiesResponse>` + media2Caps + `</tr2:GetServiceCapabilitiesResponse>`, nil
	case "GetProfiles":
		if f := checkProfile(op); f != nil {
			return "", f
		}
		return `<tr2:GetProfilesResponse>` + profile2(c) + `</tr2:GetProfilesResponse>`, nil
	case "GetVideoSourceConfigurations":
		return `<tr2:GetVideoSourceConfigurationsResponse>` + videoSourceConfig(c, "tr2:Configurations") + `</tr2:GetVideoSourceConfigurationsResponse>`, nil
	case "GetVideoEncoderConfigurations":
		return `<tr2:GetVideoEncoderConfigurationsResponse>` + videoEncoder2Config(c, "tr2:Configurations") + `</tr2:GetVideoEncoderConfigurationsResponse>`, nil
	case "GetVideoEncoderConfigurationOptions":
		return `<tr2:GetVideoEncoderConfigurationOptionsResponse>` + encoder2Options(c) + `</tr2:GetVideoEncoderConfigurationOptionsResponse>`, nil
	case "GetStreamUri":
		if f := checkProfile(op); f != nil {
			return "", f
		}
		return `<tr2:GetStreamUriResponse><tr2:Uri>` + esc(d.streamURI(r)) + `</tr2:Uri></tr2:GetStreamUriResponse>`, nil
	case "GetSnapshotUri":
		if f := checkProfile(op); f != nil {
			return "", f
		}
		return `<tr2:GetSnapshotUriResponse><tr2:Uri>` + esc(d.snapshotURI(r)) + `</tr2:Uri></tr2:GetSnapshotUriResponse>`, nil
	case "GetAudioOutputConfigurations", "GetAudioDecoderConfigurations", "GetMetadataConfigurations", "GetAnalyticsConfigurations", "GetOSDs":
		return `<tr2:` + name + `Response/>`, nil
	case "SetVideoEncoderConfiguration", "SetVideoSourceConfiguration", "SetSynchronizationPoint":
		return `<tr2:` + name + `Response/>`, nil
	}
	if body, ok := media2AudioOp(c.Audio, name); ok {
		return body, nil
	}
	return "", faultNotSupported(name)
}
