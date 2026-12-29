package main

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"
	"time"
)

func mediaPacket(videoUS uint64, video []byte, audioUS uint64, audio ...[]byte) []byte {
	b := append(slices.Clone(mediaMarker), 8, mediaTypeAV)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(audio)))
	b = binary.LittleEndian.AppendUint32(b, uint32(len(video)))
	b = binary.LittleEndian.AppendUint64(b, videoUS)
	b = binary.LittleEndian.AppendUint64(b, audioUS)
	for _, a := range audio {
		b = binary.LittleEndian.AppendUint16(b, uint16(len(a)))
	}
	return append(append(b, bytes.Join(audio, nil)...), video...)
}

// infoPacket is the first packet of an OG.
func infoPacket(audioCodec byte) []byte { return infoPacketSamples(audioCodec, 1024) }

func infoPacketSamples(audioCodec byte, samples uint16) []byte {
	b := append(slices.Clone(mediaMarker), 8, mediaTypeInfo, 0, 0)
	return append(b, audioCodec, 2, 0, 1, 0x80, 0x3e, 0, 0, byte(samples), byte(samples>>8), 1, 20, 0x80, 7, 0, 0, 0x38, 4, 0, 0)
}

// adtsFrame is an AAC frame of n bytes, 16 kHz mono.
func adtsFrame(n int) []byte {
	b := bytes.Repeat([]byte{0x5a}, n)
	copy(b, []byte{0xff, 0xf9, 0x60, 0x40 | byte(n>>11), byte(n >> 3), byte(n<<5) | 0x1f, 0xfc})
	return b
}

type mediaLog struct {
	infos  []streamInfo
	audios [][]byte
	videos [][]byte
	times  []uint64
}

func (l *mediaLog) info(i streamInfo) { l.infos = append(l.infos, i) }
func (l *mediaLog) audio(us uint64, f [][]byte) {
	l.times = append(l.times, us)
	for _, a := range f {
		l.audios = append(l.audios, bytes.Clone(a))
	}
}
func (l *mediaLog) video(us uint64, v []byte) {
	l.times = append(l.times, us)
	l.videos = append(l.videos, bytes.Clone(v))
}

func TestMediaReader(t *testing.T) {
	a1, a2 := adtsFrame(170), adtsFrame(171)
	v1, v2 := annexB(tSPS, tPPS, tIDR), annexB(tP)
	stream := slices.Concat(
		infoPacket(mediaAudioAAC),
		mediaPacket(1000, v1, 900, a1, a2),
		mediaPacket(0, nil, 2000, a1), // sound alone
		mediaPacket(3000, v2, 0),
	)
	for _, chunk := range []int{1, 7, 28, 100, len(stream)} {
		l := &mediaLog{}
		r := newMediaReader("T", l)
		for part := range slices.Chunk(stream, chunk) {
			_, _ = r.Write(part)
		}
		want := streamInfo{audioCodec: 4, sampleRate: 16000, samplesPerFrame: 1024, videoCodec: 1, fps: 20, width: 1920, height: 1080}
		if len(l.infos) != 1 || l.infos[0] != want {
			t.Errorf("chunk %d: info %+v", chunk, l.infos)
		}
		if !slices.EqualFunc(l.audios, [][]byte{a1, a2, a1}, bytes.Equal) || !slices.EqualFunc(l.videos, [][]byte{v1, v2}, bytes.Equal) {
			t.Errorf("chunk %d: %d audio frames, %d pictures, or wrong bytes", chunk, len(l.audios), len(l.videos))
		}
		if !slices.Equal(l.times, []uint64{900, 1000, 2000, 3000}) {
			t.Errorf("chunk %d: times %v", chunk, l.times)
		}
		if len(r.buf) != 0 {
			t.Errorf("chunk %d: %d bytes left", chunk, len(r.buf))
		}
	}
}

func TestMediaReader_FindsTheNextPacket(t *testing.T) {
	good := mediaPacket(1000, annexB(tP), 0)
	tooLong := slices.Clone(good)
	binary.LittleEndian.PutUint32(tooLong[8:], mediaMaxVideo+1)
	tooMany := slices.Clone(good)
	binary.LittleEndian.PutUint16(tooMany[6:], mediaMaxAudioFrames+1)
	badType := slices.Clone(good)
	badType[5] = 7
	for name, junk := range map[string][]byte{
		"junk": bytes.Repeat([]byte{0xff}, 1001), "too long": tooLong, "too many": tooMany, "type": badType,
	} {
		l := &mediaLog{}
		r := newMediaReader("T", l)
		for _, b := range slices.Concat(junk, good, good) {
			_, _ = r.Write([]byte{b})
		}
		if len(l.videos) != 2 || r.skipped != 0 {
			t.Errorf("%s: %d pictures, want 2", name, len(l.videos))
		}
	}
}

func TestSessionWriter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := &frameLog{}
	clock := newMediaClock(func() time.Time { return now })
	w := newSessionWriter("T", clock, l.emit)
	const ms = 1000
	_, _ = w.Write(slices.Concat(
		infoPacket(mediaAudioAAC),
		mediaPacket(500*ms, annexB(tSPS, tPPS, tIDR), 480*ms, adtsFrame(100), adtsFrame(101)),
		mediaPacket(550*ms, annexB(tP), 0),
		mediaPacket(600*ms, annexB(tP), 608*ms, adtsFrame(102), []byte("no ADTS header")),
	))
	var video, audio []frame
	for _, f := range l.frames {
		if f.audio {
			audio = append(audio, f)
		} else {
			video = append(video, f)
		}
	}
	if len(video) != 3 || len(audio) != 3 {
		t.Fatalf("%d pictures, %d audio frames", len(video), len(audio))
	}
	if !video[0].key || video[0].sound != (tsAudio{streamType: tsStreamAAC}) || video[1].pts-video[0].pts != 4500 {
		t.Errorf("pictures %+v", video)
	}
	if d := video[0].pts - audio[0].pts; d != 20*90 {
		t.Errorf("sound starts %d ticks before the picture, want 1800", d)
	}
	if audio[1].pts-audio[0].pts != 5760 || audio[2].pts-audio[1].pts != 5760 {
		t.Errorf("audio times %d %d %d", audio[0].pts, audio[1].pts, audio[2].pts)
	}

	// The next session has a camera clock that starts again.
	last := video[2].pts
	l.frames = nil
	now = now.Add(20 * time.Second)
	w = newSessionWriter("T", clock, l.emit)
	_, _ = w.Write(slices.Concat(infoPacket(0), // PCM: not supported
		mediaPacket(100*ms, annexB(tSPS, tPPS, tIDR), 100*ms, adtsFrame(100)),
		mediaPacket(150*ms, annexB(tP), 0)))
	if len(l.frames) != 2 || l.frames[0].audio || l.frames[0].sound.on() {
		t.Fatalf("frames %+v, want two pictures without sound", l.frames)
	}
	if d := l.frames[0].pts - last; d < ticks(20*time.Second) || d > ticks(21*time.Second) {
		t.Errorf("the clock moved %d ticks over a gap of 20 s", d)
	}
}

// A Doorbell Pro sends 20 ms of mu-law at 16 kHz in each audio frame.
func TestSessionWriter_G711(t *testing.T) {
	for codec, streamType := range map[byte]byte{mediaAudioPCMA: tsStreamPCMA, mediaAudioPCMU: tsStreamPCMU} {
		now := time.Unix(1000, 0)
		l := &frameLog{}
		w := newSessionWriter("T", newMediaClock(func() time.Time { return now }), l.emit)
		sound := bytes.Repeat([]byte{0x7e}, 320)
		_, _ = w.Write(slices.Concat(infoPacketSamples(codec, 320),
			mediaPacket(500000, annexB(tSPS, tPPS, tIDR), 480000, sound, sound)))
		if len(l.frames) != 3 {
			t.Fatalf("codec %d: %d frames, want 3", codec, len(l.frames))
		}
		a, b, v := l.frames[0], l.frames[1], l.frames[2]
		if !a.audio || !bytes.Equal(a.data, sound) || b.pts-a.pts != 1800 {
			t.Errorf("codec %d: audio frames of %d bytes, %d ticks apart", codec, len(a.data), b.pts-a.pts)
		}
		if want := (tsAudio{streamType: streamType, rate: 16000}); v.sound != want {
			t.Errorf("codec %d: sound %+v, want %+v", codec, v.sound, want)
		}
	}
}

func TestMediaClock(t *testing.T) {
	start := time.Unix(1000, 0)
	now := start
	c := newMediaClock(func() time.Time { return now })

	// A backlog of 1.5 s in no time, then real time.
	const us = 188_479_454
	var lastV, lastA, firstV int64
	for i := range 4000 {
		at := time.Duration(i) * 50 * time.Millisecond
		if at > 1500*time.Millisecond {
			now = start.Add(at - 1500*time.Millisecond)
		}
		v := c.video(us + uint64(at.Microseconds()))
		if i == 0 {
			firstV = v
		} else if d := v - lastV; d < 4499 || d > 4501 {
			t.Fatalf("picture %d: step %d", i, d)
		}
		lastV = v
	}
	if d := lastV - firstV - 3999*4500; d < -10 || d > 10 {
		t.Errorf("drift %d", d)
	}
	// The camera's sound times jump by up to 16 ms.
	for i := range 200 {
		now = now.Add(64 * time.Millisecond)
		at := uint64(now.Sub(start).Microseconds()) + 1_500_000
		jitter := uint64(i*7%5) * 4000
		a := c.audio(us+at+jitter, 5760, false)
		if d := a - lastA; i > 0 && (d < 5760-90 || d > 5760+90) {
			t.Fatalf("audio %d: step %d", i, d)
		}
		lastA = a
	}

	// No camera time: the real time counts.
	now = now.Add(time.Minute)
	c.resync()
	v1 := c.video(0)
	now = now.Add(40 * time.Millisecond)
	if d := c.video(0) - v1; d != 3600 {
		t.Errorf("step without a camera time: %d", d)
	}
	// A camera that was away for days.
	v2 := c.video(0)
	now = now.Add(100 * time.Hour)
	if d := c.video(us) - v2; d < ticks(99*time.Hour) || d > ticks(101*time.Hour) {
		t.Errorf("step after 100 hours: %d", d)
	}
	// Time never goes back.
	v := c.video(us)
	if c.video(us-1000) <= v {
		t.Error("a picture is not after the one before it")
	}
}
