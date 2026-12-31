package webui

import (
	"bytes"
	"encoding/binary"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
)

// silentWAV returns a mono 16-bit WAV at 16 kHz.
func silentWAV(d time.Duration) []byte {
	data := make([]byte, 2*int(16000*d.Seconds()))
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(36+len(data)))
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, struct {
		Size             uint32
		Format, Channels uint16
		Rate, Bytes      uint32
		Align, Bits      uint16
	}{16, 1, 1, 16000, 32000, 2, 16})
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(len(data)))
	b.Write(data)
	return b.Bytes()
}

func TestSpeakBusyOnlyWhilePlaying(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	srv, _ := testServer(t)
	srv.cfg.Go2RTCRTSPPort = 1 // no viewer
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"producers":[{"medias":["audio, sendonly, PCML/8000/1"]}]}`))
		}
	}))
	defer fake.Close()
	srv.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(fake.URL, zerolog.Nop()))
	injectCam(srv, "speak_busy", "WYZEC1-JZ")

	const clip = 500 * time.Millisecond
	speak := func() int {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		part, err := mw.CreateFormFile("audio", "clip.wav")
		if err != nil {
			t.Fatal(err)
		}
		part.Write(silentWAV(clip))
		mw.Close()
		req := httptest.NewRequest("POST", "/api/cameras/speak_busy/speak", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		srv.handleAPICameraAction(w, req)
		return w.Code
	}

	if code := speak(); code != http.StatusOK {
		t.Fatalf("first message: %d", code)
	}
	if code := speak(); code != http.StatusConflict {
		t.Fatalf("message during the first one: %d, want 409", code)
	}
	time.Sleep(clip + speakTail + 500*time.Millisecond)
	if code := speak(); code != http.StatusOK {
		t.Fatalf("message after the first one: %d", code)
	}
}

func TestGo2rtcAudioArg(t *testing.T) {
	for in, want := range map[string]string{"PCML/16000/1": "pcml/16000", "PCMU/8000": "pcmu/8000", "MPEG4-GENERIC/16000/1": "aac/16000", "OPUS": "opus", "": "pcml/16000"} {
		if got := go2rtcAudioArg(in); got != want {
			t.Errorf("go2rtcAudioArg(%q) = %q want %q", in, got, want)
		}
	}
}

func TestFirstStreamAuth(t *testing.T) {
	for in, want := range map[string]string{"u:p": "u:p", "u:p@cam1,cam2|v:q": "u:p", "": ""} {
		if got := firstStreamAuth(in); got != want {
			t.Errorf("firstStreamAuth(%q) = %q want %q", in, got, want)
		}
	}
}
