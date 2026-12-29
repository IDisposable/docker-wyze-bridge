package onvif

import (
	"net/http"
	"strings"
	"testing"
)

func TestParseAudio(t *testing.T) {
	for codec, want := range map[string]Audio{
		"PCMU/8000/1":           {"G711", "PCMU", 8, 1},
		"PCMA/16000":            {"G711", "PCMA", 16, 1},
		"PCMU":                  {"G711", "PCMU", 8, 1},
		"MPEG4-GENERIC/16000/1": {"AAC", "MP4A-LATM", 16, 1},
		"OPUS/48000/2":          {},
		"PCML/16000/1":          {},
		"":                      {},
	} {
		if got := ParseAudio(codec); got != want {
			t.Errorf("%q = %+v, want %+v", codec, got, want)
		}
	}
	if got := ParseAudio("PCMU/16000/1").kbps(); got != 128 {
		t.Errorf("G.711 at 16 kHz is %d kbps", got)
	}
}

// Each place where a client can look for the microphone has it with the
// audio on, and none has it with the audio off.
func TestAudio(t *testing.T) {
	cams := []Camera{testCams[0], testCams[1]}
	cams[1].Audio = ParseAudio("PCMU/8000/1")
	s := newTestServer(t, cams, "", "")
	for _, tc := range []struct{ ns, op, want string }{
		{nsDevice, "GetCapabilities", "<tt:AudioSources>1</tt:AudioSources>"},
		{nsDevice, "GetScopes", "type/audio_encoder"},
		{nsMedia, "GetProfiles", "<tt:AudioSourceConfiguration "},
		{nsMedia, "GetProfiles", "<tt:Encoding>G711</tt:Encoding><tt:Bitrate>64</tt:Bitrate><tt:SampleRate>8</tt:SampleRate>"},
		{nsMedia, "GetAudioSources", "<tt:Channels>1</tt:Channels>"},
		{nsMedia, "GetAudioSourceConfigurations", "<tt:SourceToken>as0<"},
		{nsMedia, "GetAudioEncoderConfigurations", "<tt:Encoding>G711<"},
		{nsMedia, "GetAudioEncoderConfigurationOptions", "<tt:SampleRateList><tt:Items>8<"},
		{nsMedia2, "GetProfiles", "<tr2:AudioEncoder "},
		{nsMedia2, "GetAudioEncoderConfigurations", "<tt:Encoding>PCMU<"},
		{nsMedia2, "GetAudioEncoderConfigurationOptions", "<tt:Encoding>PCMU<"},
		{nsIO, "GetAudioSources", "<tmd:Token>as0<"},
	} {
		for cam, has := range map[string]bool{"garage": true, "front_door": false} {
			status, body := post(t, devURL(t, s, cam), soapReq(tc.ns, "<x:"+tc.op+"/>", ""))
			if status != http.StatusOK || strings.Contains(body, tc.want) != has {
				t.Errorf("%s %s: status %d, want %q %v in %s", cam, tc.op, status, tc.want, has, body)
			}
		}
	}
	// The order of the schema: a strict client refuses another one.
	_, body := post(t, devURL(t, s, "garage"), soapReq(nsMedia, "<x:GetProfiles/>", ""))
	last := -1
	for _, tag := range []string{"<tt:VideoSourceC", "<tt:AudioSourceC", "<tt:VideoEncoderC", "<tt:AudioEncoderC", "<tt:PTZC"} {
		at := strings.Index(body, tag)
		if at <= last {
			t.Errorf("%s is not in its place: %s", tag, body)
		}
		last = at
	}
}
