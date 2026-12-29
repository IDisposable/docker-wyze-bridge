package main

import (
	"bytes"
	"encoding/binary"
	"io"
	"log"
	"time"
)

// A P2P session delivers one byte stream of media packets, in chunks that
// do not follow the packet limits. All numbers are little endian:
//
//	 0  marker FF FF FF 88
//	 4  0x08
//	 5  type: 0 media, 1 stream info
//	 6  u16 number of audio frames
//	 8  u32 length of the video
//	12  u64 time of the video in microseconds, 0 without video
//	20  u64 time of the first audio frame, on the same clock
//
// A media packet then has a u16 length for each audio frame, the audio
// frames, and the video: one H.264 picture in Annex B. The stream info is the
// first packet. It is a header alone, with other fields from offset 8.
const (
	mediaHeaderSize = 28

	mediaTypeAV   = 0
	mediaTypeInfo = 1

	// A header with more than this is not a header.
	mediaMaxAudioFrames = 64
	mediaMaxVideo       = 4 << 20

	mediaAudioPCMA = 1
	mediaAudioPCMU = 2
	mediaAudioAAC  = 4
)

var mediaMarker = []byte{0xff, 0xff, 0xff, 0x88}

// streamInfo is what a camera says about its stream.
type streamInfo struct {
	audioCodec      byte
	sampleRate      uint32
	samplesPerFrame uint16
	videoCodec      byte
	fps             byte
	width, height   uint32
}

// mediaSink takes the content of the packets. Times are in microseconds on
// the camera's clock. The slices are valid only during the call.
type mediaSink interface {
	info(streamInfo)
	audio(us uint64, frames [][]byte)
	video(us uint64, annexB []byte)
}

// mediaReader splits the byte stream of one P2P session into packets.
type mediaReader struct {
	id      string
	sink    mediaSink
	buf     []byte
	skipped int // bytes since the last good packet that belong to none
}

func newMediaReader(id string, sink mediaSink) *mediaReader {
	return &mediaReader{id: id, sink: sink}
}

func (r *mediaReader) Write(p []byte) (int, error) {
	r.buf = append(r.buf, p...)
	used := 0
	for {
		n := r.next(r.buf[used:])
		if n == 0 {
			break
		}
		used += n
	}
	r.buf = r.buf[:copy(r.buf, r.buf[used:])]
	return len(p), nil
}

// next handles the packet at the start of b and returns its size, or how
// many bytes to skip to the next marker, or 0 when b needs more bytes.
func (r *mediaReader) next(b []byte) int {
	if len(b) < mediaHeaderSize {
		return 0
	}
	if !bytes.HasPrefix(b, mediaMarker) {
		return r.skip(b, 0)
	}
	count := int(binary.LittleEndian.Uint16(b[6:]))
	videoLen := binary.LittleEndian.Uint32(b[8:])

	if b[5] == mediaTypeInfo {
		r.found()
		r.sink.info(parseStreamInfo(b[8:]))
		return mediaHeaderSize
	}
	if b[5] != mediaTypeAV || count > mediaMaxAudioFrames || videoLen > mediaMaxVideo {
		return r.skip(b, 1)
	}

	at := mediaHeaderSize + 2*count
	if len(b) < at {
		return 0
	}
	size := at + int(videoLen)
	for i := range count {
		size += int(binary.LittleEndian.Uint16(b[mediaHeaderSize+2*i:]))
	}
	if len(b) < size {
		return 0
	}
	r.found()
	if count > 0 {
		frames := make([][]byte, count)
		for i := range frames {
			n := int(binary.LittleEndian.Uint16(b[mediaHeaderSize+2*i:]))
			frames[i] = b[at : at+n]
			at += n
		}
		r.sink.audio(binary.LittleEndian.Uint64(b[20:]), frames)
	}
	if videoLen > 0 {
		r.sink.video(binary.LittleEndian.Uint64(b[12:]), b[at:size])
	}
	return size
}

// skip returns the number of bytes before the next marker at or after from.
func (r *mediaReader) skip(b []byte, from int) int {
	n := bytes.Index(b[from:], mediaMarker)
	if n < 0 {
		n = len(b) - from - (len(mediaMarker) - 1) // a marker can span two writes
	}
	if r.skipped == 0 {
		log.Printf("[%s] media: no packet header at %x, looking for the next one", r.id, b[:mediaHeaderSize])
	}
	r.skipped += from + n
	return from + n
}

func (r *mediaReader) found() {
	if r.skipped > 0 {
		log.Printf("[%s] media: skipped %d bytes", r.id, r.skipped)
		r.skipped = 0
	}
}

func parseStreamInfo(b []byte) streamInfo {
	return streamInfo{
		audioCodec:      b[0],
		sampleRate:      binary.LittleEndian.Uint32(b[4:]),
		samplesPerFrame: binary.LittleEndian.Uint16(b[8:]),
		videoCodec:      b[10],
		fps:             b[11],
		width:           binary.LittleEndian.Uint32(b[12:]),
		height:          binary.LittleEndian.Uint32(b[16:]),
	}
}

// frameSink makes the frames of the readers from the packets of one P2P
// session.
type frameSink struct {
	id    string
	clock *mediaClock
	emit  func(frame)

	nals *nalEscaper
	aus  *auBuilder

	sound     tsAudio
	audioStep int64 // 90 kHz ticks for each audio frame
	badAudio  bool  // a frame that is no ADTS was logged
}

// newSessionWriter returns the writer for the media bytes of one P2P
// session. The clock belongs to all sessions of a camera, so a reader that
// stays across a reconnect sees steady timestamps.
func newSessionWriter(id string, clock *mediaClock, emit func(frame)) io.Writer {
	clock.resync()
	s := &frameSink{id: id, clock: clock, emit: emit}
	s.aus = &auBuilder{emit: func(f frame) {
		f.sound = s.sound
		emit(f)
	}}
	s.nals = newNALEscaper(s.aus)
	return newMediaReader(id, s)
}

func (s *frameSink) info(i streamInfo) {
	log.Printf("[%s] stream info: video codec %d, %dx%d, %d fps; audio codec %d, %d Hz, %d samples per frame",
		s.id, i.videoCodec, i.width, i.height, i.fps, i.audioCodec, i.sampleRate, i.samplesPerFrame)
	s.sound, s.audioStep = tsAudio{}, 0
	if i.sampleRate == 0 || i.samplesPerFrame == 0 {
		return
	}
	s.audioStep = int64(i.samplesPerFrame) * 90000 / int64(i.sampleRate)
	switch i.audioCodec {
	case mediaAudioAAC:
		s.sound = tsAudio{streamType: tsStreamAAC}
	case mediaAudioPCMA:
		s.sound = tsAudio{streamType: tsStreamPCMA, rate: i.sampleRate}
	case mediaAudioPCMU:
		s.sound = tsAudio{streamType: tsStreamPCMU, rate: i.sampleRate}
	}
}

func (s *frameSink) audio(us uint64, frames [][]byte) {
	if !s.sound.on() {
		return
	}
	for i, f := range frames {
		if s.sound.streamType == tsStreamAAC && (len(f) < 7 || f[0] != 0xff || f[1]&0xf6 != 0xf0) { // no ADTS header
			if !s.badAudio {
				log.Printf("[%s] media: audio frame of %d bytes is not ADTS", s.id, len(f))
				s.badAudio = true
			}
			continue
		}
		pts := s.clock.audio(us, s.audioStep, i > 0)
		s.emit(frame{data: bytes.Clone(f), pts: pts, audio: true})
	}
}

// video takes one picture. The packet has all of it, so it goes out now and
// does not wait for the next start code.
func (s *frameSink) video(us uint64, annexB []byte) {
	s.aus.pts = s.clock.video(us)
	_, _ = s.nals.Write(annexB)
	s.nals.flush()
	if s.aus.hasSlice {
		s.aus.flush()
	}
}

// mediaClock turns camera times into one steady 90 kHz clock. It keeps the
// difference to the camera's clock until that clock jumps, as after a
// reconnect or a restart of the camera. Then it goes on by the real time that
// passed.
type mediaClock struct {
	now func() time.Time

	synced bool
	offset int64 // PTS minus camera time, in ticks
	last   int64 // the newest PTS, and when it came
	lastAt time.Time

	lastVideo, lastAudio int64
}

const (
	// clockStart leaves room for the PCR, which runs behind the PTS.
	clockStart = 90000
	// clockMaxSkew is how far the camera's clock can move away from the
	// real time between two packets. A session starts with a backlog of
	// more than a second.
	clockMaxSkew = 5 * 90000
	// audioMaxSkew is how far the sound can be away from its camera time.
	audioMaxSkew = 90000 / 10
)

func newMediaClock(now func() time.Time) *mediaClock {
	return &mediaClock{now: now, last: clockStart, lastAt: now()}
}

func ticks(d time.Duration) int64 { return d.Microseconds() * 9 / 100 }

func (c *mediaClock) resync() { c.synced = false }

func (c *mediaClock) stamp(us uint64) int64 {
	at := c.now()
	real := c.last + ticks(at.Sub(c.lastAt))
	pts := real
	if us != 0 {
		cam := int64(us * 9 / 100)
		if d := cam + c.offset - real; !c.synced || d > clockMaxSkew || d < -clockMaxSkew {
			c.synced, c.offset = true, real-cam
		}
		pts = cam + c.offset
	}
	if pts > c.last {
		c.last, c.lastAt = pts, at
	}
	return pts
}

func (c *mediaClock) video(us uint64) int64 {
	c.lastVideo = max(c.stamp(us), c.lastVideo+1)
	return c.lastVideo
}

// audio is the time of the next audio frame. The camera's times jump by a
// quarter of a frame around the true ones, so the clock steps by the length of
// a frame and follows the camera slowly. A frame that is not the first of its
// packet has no time of its own.
func (c *mediaClock) audio(us uint64, step int64, follows bool) int64 {
	next := c.lastAudio + step
	if !follows {
		pts := c.stamp(us)
		if d := pts - next; d > audioMaxSkew || d < -audioMaxSkew {
			next = pts
		} else {
			next += d / 16
		}
	}
	c.lastAudio = max(next, c.lastAudio+1)
	return c.lastAudio
}
