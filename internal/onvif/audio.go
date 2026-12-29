package onvif

import (
	"fmt"
	"strconv"
	"strings"
)

// Tokens of the one microphone of a device.
const (
	asToken  = "as0"  // audio source
	ascToken = "asc0" // audio source configuration
	aecToken = "aec0" // audio encoder configuration
)

// Audio is the sound track of a stream. The zero value is no sound.
type Audio struct {
	Encoding string // tt:AudioEncoding, for Media: G711 or AAC
	MIME     string // the same for Media2
	KHz      int
	Channels int
}

// ParseAudio reads go2rtc's name for a codec, such as PCMU/8000/1. It gives
// no sound for a codec that ONVIF has no name for.
func ParseAudio(codec string) Audio {
	name, rest, _ := strings.Cut(codec, "/")
	rate, channels, _ := strings.Cut(rest, "/")
	hz, _ := strconv.Atoi(rate)
	ch, _ := strconv.Atoi(channels)
	a := Audio{KHz: hz / 1000, Channels: max(ch, 1)}
	switch name {
	case "PCMU", "PCMA":
		a.Encoding, a.MIME = "G711", name
		if a.KHz == 0 {
			a.KHz = 8
		}
	case "MPEG4-GENERIC":
		a.Encoding, a.MIME = "AAC", "MP4A-LATM"
		if a.KHz == 0 {
			a.KHz = 16
		}
	default:
		return Audio{}
	}
	return a
}

func (a Audio) on() bool { return a.Encoding != "" }

// kbps is exact for G.711. For AAC it is nominal.
func (a Audio) kbps() int {
	if a.Encoding == "G711" {
		return 8 * a.KHz * a.Channels
	}
	return 64
}

func audioSource(a Audio) string {
	return fmt.Sprintf(`<trt:AudioSources token="%s"><tt:Channels>%d</tt:Channels></trt:AudioSources>`, asToken, a.Channels)
}

func audioSourceConfig(tag string) string {
	return fmt.Sprintf(`<%s token="%s"><tt:Name>Microphone</tt:Name><tt:UseCount>1</tt:UseCount>`+
		`<tt:SourceToken>%s</tt:SourceToken></%s>`, tag, ascToken, asToken, tag)
}

// audioEncoderConfig is a ver10 tt:AudioEncoderConfiguration.
func audioEncoderConfig(a Audio, tag string) string {
	return fmt.Sprintf(`<%s token="%s"><tt:Name>%s</tt:Name><tt:UseCount>1</tt:UseCount>`+
		`<tt:Encoding>%s</tt:Encoding><tt:Bitrate>%d</tt:Bitrate><tt:SampleRate>%d</tt:SampleRate>`+
		multicastOff+`<tt:SessionTimeout>PT60S</tt:SessionTimeout></%s>`,
		tag, aecToken, a.Encoding, a.Encoding, a.kbps(), a.KHz, tag)
}

// audioEncoder2Config is a ver20 tt:AudioEncoder2Configuration.
func audioEncoder2Config(a Audio, tag string) string {
	return fmt.Sprintf(`<%s token="%s"><tt:Name>%s</tt:Name><tt:UseCount>1</tt:UseCount>`+
		`<tt:Encoding>%s</tt:Encoding><tt:Bitrate>%d</tt:Bitrate><tt:SampleRate>%d</tt:SampleRate></%s>`,
		tag, aecToken, a.Encoding, a.MIME, a.kbps(), a.KHz, tag)
}

func audioEncoderOptions(a Audio, encoding string) string {
	return fmt.Sprintf(`<tt:Encoding>%s</tt:Encoding><tt:BitrateList><tt:Items>%d</tt:Items></tt:BitrateList>`+
		`<tt:SampleRateList><tt:Items>%d</tt:Items></tt:SampleRateList>`, encoding, a.kbps(), a.KHz)
}

const audioSourceOptions = `<tt:InputTokensAvailable>` + asToken + `</tt:InputTokensAvailable>`

// mediaAudioOp answers the audio operations of Media. With no sound the
// lists are empty, and it does not know the operations for one item.
func mediaAudioOp(a Audio, name string) (string, bool) {
	var body string
	switch name {
	case "GetAudioSources":
		body = audioSource(a)
	case "GetAudioSourceConfigurations", "GetCompatibleAudioSourceConfigurations":
		body = audioSourceConfig("trt:Configurations")
	case "GetAudioEncoderConfigurations", "GetCompatibleAudioEncoderConfigurations":
		body = audioEncoderConfig(a, "trt:Configurations")
	case "GetAudioSourceConfiguration", "GetAudioEncoderConfiguration":
		if !a.on() {
			return "", false
		}
		body = audioSourceConfig("trt:Configuration")
		if name == "GetAudioEncoderConfiguration" {
			body = audioEncoderConfig(a, "trt:Configuration")
		}
	case "GetAudioSourceConfigurationOptions":
		body = `<trt:Options>` + audioSourceOptions + `</trt:Options>`
	case "GetAudioEncoderConfigurationOptions":
		// Options in the response has a list of Options.
		if !a.on() {
			return `<trt:` + name + `Response><trt:Options/></trt:` + name + `Response>`, true
		}
		body = `<trt:Options><tt:Options>` + audioEncoderOptions(a, a.Encoding) + `</tt:Options></trt:Options>`
	case "SetAudioSourceConfiguration", "SetAudioEncoderConfiguration":
		return `<trt:` + name + `Response/>`, a.on()
	default:
		return "", false
	}
	if !a.on() {
		body = ""
	}
	return `<trt:` + name + `Response>` + body + `</trt:` + name + `Response>`, true
}

// media2AudioOp answers the audio operations of Media2.
func media2AudioOp(a Audio, name string) (string, bool) {
	var body string
	switch name {
	case "GetAudioSourceConfigurations":
		body = audioSourceConfig("tr2:Configurations")
	case "GetAudioEncoderConfigurations":
		body = audioEncoder2Config(a, "tr2:Configurations")
	case "GetAudioSourceConfigurationOptions":
		body = `<tr2:Options>` + audioSourceOptions + `</tr2:Options>`
	case "GetAudioEncoderConfigurationOptions":
		body = `<tr2:Options>` + audioEncoderOptions(a, a.MIME) + `</tr2:Options>`
	case "SetAudioSourceConfiguration", "SetAudioEncoderConfiguration":
		return `<tr2:` + name + `Response/>`, a.on()
	default:
		return "", false
	}
	if !a.on() {
		body = ""
	}
	return `<tr2:` + name + `Response>` + body + `</tr2:` + name + `Response>`, true
}

func audioSources(c Camera) int {
	if c.Audio.on() {
		return 1
	}
	return 0
}

func deviceIOCaps(c Camera) string {
	return fmt.Sprintf(`<tmd:Capabilities VideoSources="1" VideoOutputs="0" AudioSources="%d" AudioOutputs="0"`+
		` RelayOutputs="0" SerialPorts="0" DigitalInputs="0"/>`, audioSources(c))
}

// deviceIOOp answers DeviceIO, where some clients look for the microphone.
func (d *device) deviceIOOp(op *node) (string, *soapFault) {
	c := d.camera()
	name := op.name.Local
	var body string
	switch name {
	case "GetServiceCapabilities":
		body = deviceIOCaps(c)
	case "GetVideoSources":
		body = `<tmd:Token>` + vsToken + `</tmd:Token>`
	case "GetAudioSources":
		if c.Audio.on() {
			body = `<tmd:Token>` + asToken + `</tmd:Token>`
		}
	case "GetVideoOutputs", "GetAudioOutputs", "GetRelayOutputs", "GetDigitalInputs", "GetSerialPorts":
	default:
		return "", faultNotSupported(name)
	}
	return `<tmd:` + name + `Response>` + body + `</tmd:` + name + `Response>`, nil
}
