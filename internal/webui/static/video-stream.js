// Registers go2rtc's VideoRTC class as the <video-rtc> custom element.
// video-rtc.js only exports the class and uses a `set src(value)` setter —
// it does NOT observe the `src` HTML attribute, so `<video-rtc src="...">`
// in HTML never triggers the setter. The subclass below observes it and
// forwards attribute changes to the setter so the element connects on mount.
//
// The `muted` attribute is also honored: video-rtc.js only mutes on
// autoplay failure, so once the browser grants an origin autoplay
// permission (after any user click), grid videos start unmuted on the
// next page load. Reading `muted` in oninit and applying it to the
// internal <video> keeps the grid quiet regardless of engagement state.
//
// Two dashboard fixes live here too, because they're about the player:
//
// One connection per tile. Grid players carry mode="mse", so each asks
// go2rtc for a single MSE consumer rather than WebRTC and MSE at once.
//
// Staggered start. The grid used to open every player in the same
// instant, and each one asks go2rtc for two consumers (WebRTC and MSE),
// so a dozen cameras were dialed at once. Some lost that race and came
// back with "discovery timeout" while the same camera opened instantly
// on its own detail page. Players now connect STAGGER_MS apart.
//
// Deeper buffer on the grid. video-rtc's MSE player sets the playback
// rate to however many seconds it has buffered, so it hovers about one
// second behind live. These cameras send a large keyframe every couple
// of seconds and little in between, which runs that buffer dry over and
// over: the tile freezes, then fast-forwards. Players with a buffer="N"
// attribute aim for N seconds instead and only nudge the rate (between
// RATE_MIN and RATE_MAX) to get there. The detail page has no buffer
// attribute and keeps go2rtc's low-latency behaviour.
//
// Seeks that land in data. When a player falls more than 5s behind, it
// seeks to end - 5, and that point can be in a hole: the player waits,
// the next append does the same thing again, and the tile sits on the
// spinner. For buffered players every seek is moved into the buffered
// data, at most N seconds behind its end, so a player that fell behind
// skips forward once and carries on.
//
// Trim behind the picture. The browser can only remove data up to a
// keyframe, and it goes on to the next one. Some cameras send a keyframe
// each 4s, so a trim close to the live end removes the video that is
// about to play. See trimPoint.
//
// Skipping a hole. go2rtc drops a frame it didn't get every packet of
// (its log says "[DROP] ... INCOMPLETE"), and on Wi-Fi that is often a
// keyframe: 136 packets for one HD keyframe here, 44 of them lost. The
// frames after it can't be decoded, so the player sits on the spinner
// with seconds of video buffered behind the hole. A buffered player that
// has not moved for HOLE_MS with at least HOLE_AHEAD seconds buffered skips
// to just short of the newest data, which starts after the next good
// keyframe.
//
// Socket closed by the bridge. When the bridge replaces a stream whose
// camera went silent it closes the players' sockets so they reconnect
// to the new one; a WebRTC player (the detail page) needs a restart for
// that, an MSE one reconnects by itself.
//
// Stall restart. When go2rtc reports a failed dial to a player, video-rtc
// logs it and then waits on the socket forever (it only reconnects when
// the socket closes, and not at all while a dead RTCPeerConnection is
// still attached). A watchdog restarts a player whose picture stopped
// moving, or whose dial go2rtc reported as failed, one restart at a
// time, backing off for a camera that keeps failing (another house's,
// say) so it isn't redialed every few seconds. When each mode of the
// player failed, no dial is open and the first new one comes after
// DIAL_RETRY_MS. A player still waiting
// for its first picture with no error is left alone for up to
// DIAL_MAX_MS: a dozing V3 can take 40 seconds to answer, and
// restarting it at 20 cancelled the dial that was about to work.
//
// Decode errors. One bad frame gives MEDIA_ERR_DECODE, and a new MSE
// connection plays again. Only DECODE_MAX errors in DECODE_WINDOW_MS
// mean that the browser cannot play the stream over MSE.
//
// H.265 cameras. A player with data-hevc has an H.265 stream. A browser
// that cannot play it gives a black picture and no error, so the player
// takes the data-h264 stream instead, or shows the hint on the page. A
// browser can also say that it plays H.265 and then show no picture: the
// player does the same HEVC_WAIT_MS after the first video data.
//
// Sound that does not come. The browser plays only the time for which it
// has video and sound. When a camera announces sound and then sends none, or
// sends it with long gaps, the picture stays black or stops. When the sound
// is SOUND_LAG seconds behind the video in the first SOUND_CHECK seconds of
// a connection, the player connects again with video only.
//
// Straight picture. A player with data-curve="k0,k1" has the picture of a
// very wide lens. With the straighten attribute it draws the flat picture
// on a canvas behind the <video>, whose own picture moves out of its box:
// the controls of the browser stay in use. Without WebGL the picture stays
// curved.
//
// NOTE: docker/Dockerfile overwrites video-rtc.js with upstream go2rtc's
// vanilla copy at build time, so video-stream.js must only import VideoRTC
// from ./video-rtc.js and keep all bridge-side fixes in this subclass.
import { VideoRTC } from './video-rtc.js';

const STAGGER_MS = 400;        // gap between players starting
const STALL_MS = 20000;        // no picture movement for this long → restart
const STALL_MAX_MS = 300000;   // backoff ceiling for a camera that keeps failing
const RESTART_GAP_MS = 1500;   // at most one restart this often, page-wide
const CHECK_MS = 2000;         // how often the watchdog looks
const DIAL_RETRY_MS = 3000;    // first wait after a dial that failed in all modes
const DIAL_MAX_MS = 90000;     // longest wait for a first picture without an error
const DECODE_MAX = 3;          // this many decode errors stop MSE
const DECODE_WINDOW_MS = 60000; // ...when they come within this time
const HEVC_WAIT_MS = 15000;    // H.265 data but no picture for this long → H.264
const SOUND_LAG = 5;           // sound this many seconds behind the video...
const SOUND_CHECK = 60;        // ...this early in a connection → video only
const VIDEO_CLOCK = 90000;     // timescale of go2rtc's MP4 video track
const HOLE_MS = 750;           // stuck this long with data buffered → skip the hole
const HOLE_AHEAD = 1.0;        // ...when at least this many seconds are buffered
const HOLE_LAND = 0.5;         // land this far short of the newest data
const HOLE_CHECK_MS = 250;     // how often buffered players are checked
const TRIM_KEEP = 15;          // keep this many seconds behind the picture
const TRIM_STEP = 5;           // ...and remove at least this many at a time
const RATE_MIN = 0.8;          // slowest a buffered player plays to refill
const RATE_MAX = 1.25;         // fastest it plays to catch up (go2rtc: up to 5x)
const MSE_BUF_INIT = 2 * 1024 * 1024;
const MSE_BUF_MAX = 8 * 1024 * 1024;

const nativeRate = typeof HTMLMediaElement !== 'undefined'
    ? Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'playbackRate')
    : null;
const nativeTime = typeof HTMLMediaElement !== 'undefined'
    ? Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'currentTime')
    : null;

// rewriteHlsPlaylist rewrites go2rtc's relative media-playlist URI
// ("hls/playlist.m3u8?id=...") to an absolute URL derived from wsURL.
// Direct go2rtc endpoints end in /api/ws and serve under /api/hls/;
// wyze-bridge's reverse proxy exposes /ws and forwards /hls/<path> to
// /api/<path>, so playlists live under /hls/hls/.
export function rewriteHlsPlaylist(wsURL, playlist) {
    const wsIdx = wsURL.indexOf('/ws');
    if (wsIdx < 0) return playlist;
    const base = 'http' + wsURL.substring(2, wsIdx);
    const prefix = base.endsWith('/api') ? base + '/hls/' : base + '/hls/hls/';
    return playlist.replace(/(^|\n)hls\//g, '$1' + prefix);
}

// fallbackModeOnDecodeError drops MSE from a comma-separated mode list
// after MEDIA_ERR_DECODE (code 3), falling back to webrtc,hls,mjpeg when
// MSE was the only configured mode. hls = false leaves HLS out: Chrome
// says that it plays HLS but fails on our data: playlist, and that error
// closes the socket before WebRTC can connect.
export function fallbackModeOnDecodeError(mode, hls = true) {
    const remaining = (mode || '')
        .split(',')
        .map(m => m.trim())
        .filter(m => m && m !== 'mse' && (hls || m !== 'hls'));
    if (remaining.length) return remaining.join(',');
    return hls ? 'webrtc,hls,mjpeg' : 'webrtc,mjpeg';
}

// isSafariBrowser identifies macOS Safari and iOS/iPadOS WebKit browsers,
// whose MSE/ManagedMediaSource decoder rejects Wyze H.264/AAC fMP4 streams
// with MEDIA_ERR_DECODE (code 3).
export function isSafariBrowser(ua = '') {
    if (!/AppleWebKit/i.test(ua)) return false;
    if (/iP(hone|ad|od)/i.test(ua)) return true;
    return /Safari/i.test(ua) && !/Chrome|Chromium|Edg|OPR|Android/i.test(ua);
}

// resolveMode returns the effective VideoRTC mode string for an element.
// Non-Safari browsers keep the attribute value (or null to use VideoRTC's
// default); Safari/WebKit drops MSE so grid and detail views prefer WebRTC
// with native HLS fallback instead of looping on MEDIA_ERR_DECODE.
export function resolveMode(attrMode, ua = '') {
    if (!isSafariBrowser(ua)) return attrMode || null;
    return fallbackModeOnDecodeError(attrMode || 'webrtc,mse,hls,mjpeg');
}

const HEVC_MP4 = 'video/mp4; codecs="hvc1.1.6.L153.B0"';

// playsHEVC says whether the browser plays H.265 in one of the modes of a
// VideoRTC mode string. win and video are the window and a <video>.
export function playsHEVC(mode, win, video) {
    const modes = (mode || 'webrtc,mse,hls,mjpeg').split(',').map(m => m.trim());
    const mse = win.ManagedMediaSource || win.MediaSource;
    if (modes.includes('mse') && mse && mse.isTypeSupported(HEVC_MP4)) return true;
    const rtc = win.RTCRtpReceiver;
    const caps = modes.includes('webrtc') && rtc && rtc.getCapabilities && rtc.getCapabilities('video');
    if (caps && caps.codecs.some(c => /\/h265$/i.test(c.mimeType))) return true;
    // Chrome says "maybe" for HLS and then fails on our data.
    return modes.includes('hls') && isSafariBrowser((win.navigator || {}).userAgent) && !!video.canPlayType(HEVC_MP4);
}

// bufferRate maps the rate video-rtc asks for (seconds buffered ahead)
// to one aiming for `target` seconds instead.
export function bufferRate(ahead, target) {
    return Math.min(RATE_MAX, Math.max(RATE_MIN, ahead / target));
}

// seekTarget moves a seek to `t` into the newest buffered range [lo, hi].
// A seek to before the data (video-rtc catching up) or past the last
// `target` seconds (the live end) goes to `target` seconds behind the
// end, or the start of the data if there's less than that. Nothing
// buffered: t as is.
export function seekTarget(t, lo, hi, target) {
    if (!(hi > lo)) return t;
    const settle = Math.max(lo, hi - target);
    return t < lo ? settle : Math.min(t, settle);
}

// trimPoint says up to where the data that starts at `start` can be
// removed for a player at `t`, or `start` to leave it alone. The browser
// removes up to the next keyframe, so the margin must be longer than the
// time between two keyframes, or the picture that plays now goes too.
export function trimPoint(start, t) {
    const cut = t - TRIM_KEEP;
    return cut > start + TRIM_STEP ? cut : start;
}

// fragmentInfo gives the track number and the decode time of an MP4
// fragment from go2rtc, or null for other data. go2rtc sends one frame per
// fragment: moof(mfhd, traf(tfhd, tfdt, trun)), mdat.
export function fragmentInfo(data) {
    if (data.byteLength < 80) return null;
    const v = new DataView(data);
    if (v.getUint32(4) !== 0x6d6f6f66 || v.getUint32(64) !== 0x74666474) return null; // moof, tfdt
    return { track: v.getUint32(44), time: Number(v.getBigUint64(72)) };
}

// soundLags says whether the sound holds the picture back: the video goes
// up to videoEnd seconds and the playable data only up to end.
export function soundLags(videoEnd, end) {
    return videoEnd <= SOUND_CHECK && videoEnd - end >= SOUND_LAG;
}

// holeSkip says where a stuck player should jump: `ahead` seconds are
// buffered past currentTime in [lo, hi] and it hasn't moved for
// `stuckMs`. Returns the new time, or -1 to leave it alone.
export function holeSkip(t, lo, hi, stuckMs) {
    if (stuckMs < HOLE_MS || !(hi > lo) || hi - t < HOLE_AHEAD) return -1;
    return Math.max(lo, t, hi - HOLE_LAND);
}

// keepBuffer makes video-rtc's rate updates on this <video> aim for
// `target` seconds of buffer, and its seeks land in buffered data.
// video-rtc only ever writes playbackRate from its MSE append handler,
// (our onmse) with the seconds buffered as the value, and only seeks there (to
// end - 5) and when the element is re-attached (to the live end).
export function keepBuffer(video, target) {
    Object.defineProperty(video, 'playbackRate', {
        configurable: true,
        get() { return nativeRate.get.call(this); },
        set(ahead) { nativeRate.set.call(this, bufferRate(ahead, target)); },
    });
    Object.defineProperty(video, 'currentTime', {
        configurable: true,
        get() { return nativeTime.get.call(this); },
        set(t) {
            const b = this.buffered;
            const n = b.length;
            nativeTime.set.call(this, n ? seekTarget(t, b.start(n - 1), b.end(n - 1), target) : t);
        },
    });
}

// Straightener draws the flat picture of a <video> on its canvas. A point
// at the distance r from the center comes from r * (1 + k0*r^2 + k1*r^4);
// distances are in picture widths. internal/camera/straighten.go does the
// same for the snapshots.
const FLAT_VERTEX = `
attribute vec2 p;
varying vec2 at;
void main() { at = p; gl_Position = vec4(p * 2.0, 0.0, 1.0); }`;
const FLAT_FRAGMENT = `
precision highp float;
varying vec2 at;
uniform sampler2D picture;
uniform vec2 k;
uniform float ratio;
void main() {
    vec2 d = at * vec2(1.0, ratio);
    float r2 = dot(d, d);
    gl_FragColor = texture2D(picture, 0.5 + at * (1.0 + r2 * (k.x + r2 * k.y)));
}`;

class Straightener {
    constructor(curve) {
        this.canvas = document.createElement('canvas');
        this.canvas.className = 'flat';
        const gl = this.canvas.getContext('webgl', { alpha: false, antialias: false });
        if (!gl) throw new Error('no WebGL');
        this.gl = gl;
        const program = gl.createProgram();
        [[gl.VERTEX_SHADER, FLAT_VERTEX], [gl.FRAGMENT_SHADER, FLAT_FRAGMENT]].forEach(([type, source]) => {
            const shader = gl.createShader(type);
            gl.shaderSource(shader, source);
            gl.compileShader(shader);
            gl.attachShader(program, shader);
        });
        gl.linkProgram(program);
        if (!gl.getProgramParameter(program, gl.LINK_STATUS)) throw new Error(gl.getProgramInfoLog(program));
        gl.useProgram(program);
        gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
        gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-0.5, -0.5, 0.5, -0.5, -0.5, 0.5, 0.5, 0.5]), gl.STATIC_DRAW);
        const p = gl.getAttribLocation(program, 'p');
        gl.enableVertexAttribArray(p);
        gl.vertexAttribPointer(p, 2, gl.FLOAT, false, 0, 0);
        gl.bindTexture(gl.TEXTURE_2D, gl.createTexture());
        gl.pixelStorei(gl.UNPACK_FLIP_Y_WEBGL, true);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
        gl.uniform2f(gl.getUniformLocation(program, 'k'), curve[0], curve[1]);
        this.ratio = gl.getUniformLocation(program, 'ratio');
    }

    // draw shows the current picture of video. false is no picture.
    draw(video) {
        const gl = this.gl;
        const w = video.videoWidth;
        const h = video.videoHeight;
        if (!w || !h || video.readyState < 2 || gl.isContextLost()) return false;
        if (this.canvas.width !== w || this.canvas.height !== h) {
            this.canvas.width = w;
            this.canvas.height = h;
            gl.viewport(0, 0, w, h);
            gl.uniform1f(this.ratio, h / w);
        }
        gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGB, gl.RGB, gl.UNSIGNED_BYTE, video);
        gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
        return true;
    }

    close() {
        this.canvas.remove();
        const lose = this.gl.getExtension('WEBGL_lose_context');
        if (lose) lose.loseContext();
    }
}

let nextStart = 0;             // earliest time the next player may start
let restartQueue = [];
let restartTimer = 0;

// startSlot returns how long a player should wait before connecting so
// that players starting together are spread STAGGER_MS apart.
function startSlot() {
    const now = Date.now();
    nextStart = Math.max(nextStart, now);
    const wait = nextStart - now;
    nextStart += STAGGER_MS;
    return wait;
}

function runRestartQueue() {
    restartTimer = 0;
    const next = restartQueue.shift();
    if (next) next.el.restart(next.soft);
    if (restartQueue.length) restartTimer = setTimeout(runRestartQueue, RESTART_GAP_MS);
}

// queueRestart lines a player up for a restart. soft marks one the
// bridge asked for (it closed the socket after replacing the stream),
// which doesn't count against the player's backoff.
function queueRestart(el, soft = false) {
    if (restartQueue.some(q => q.el === el)) return;
    restartQueue.push({ el, soft });
    if (!restartTimer) restartTimer = setTimeout(runRestartQueue, 0);
}

if (typeof customElements !== 'undefined' && !customElements.get('video-rtc')) {
    customElements.define('video-rtc', class extends VideoRTC {
        static get observedAttributes() { return ['src', 'straighten']; }

        applyEffectiveMode() {
            const ua = typeof navigator !== 'undefined' ? navigator.userAgent : '';
            const resolved = resolveMode(this.getAttribute('mode'), ua);
            if (resolved) this.mode = resolved;
        }

        attributeChangedCallback(name, oldValue, newValue) {
            if (name === 'straighten') {
                this.applyStraighten();
                return;
            }
            if (name !== 'src' || !newValue || newValue === oldValue) return;
            const wait = startSlot();
            const apply = () => {
                // mode="mse" (the grid sets it) asks go2rtc for one MSE
                // consumer instead of WebRTC and MSE racing each other on
                // non-Safari browsers. Safari/WebKit drops MSE via resolveMode
                // to avoid MEDIA_ERR_DECODE loops.
                this.applyEffectiveMode();
                this.src = this.playableSrc(newValue);
                this.markProgress();
            };
            if (wait > 0) setTimeout(apply, wait); else apply();
        }

        // playableSrc returns src, or the H.264 stream for a browser that
        // does not play the camera's H.265.
        playableSrc(src) {
            if (!this.hasAttribute('data-hevc')) return src;
            if (!this.hevcFailed && playsHEVC(this.mode, window, document.createElement('video'))) return src;
            const h264 = this.getAttribute('data-h264');
            if (h264) return h264;
            const hint = document.getElementById('hevc-hint');
            if (hint) hint.hidden = false;
            return src;
        }

        // applyStraighten starts or stops the flat picture. The <video>
        // keeps its own picture until the first flat one is there.
        applyStraighten() {
            if (!this.video) return; // oninit calls again
            const curve = (this.getAttribute('data-curve') || '').split(',').map(Number);
            const on = this.hasAttribute('straighten') && curve.length === 2;
            if (on === !!this.flat) return;
            if (!on) {
                this.classList.remove('flat-on');
                this.video.removeAttribute('controlslist');
                this.flat.close();
                this.flat = null;
                return;
            }
            let flat;
            try {
                flat = new Straightener(curve);
            } catch (e) {
                console.warn('[video-rtc] the picture stays curved:', e.message);
                return;
            }
            this.flat = flat;
            // Fullscreen of the <video> has no canvas: the page has a button
            // for the whole player.
            this.video.setAttribute('controlslist', 'nofullscreen');
            this.insertBefore(flat.canvas, this.video);
            const next = this.video.requestVideoFrameCallback
                ? f => this.video.requestVideoFrameCallback(f)
                : f => requestAnimationFrame(f);
            const draw = () => {
                if (this.flat !== flat) return;
                this.classList.toggle('flat-on', flat.draw(this.video));
                next(draw);
            };
            draw();
        }

        // hevcStuck reports an H.265 player that gets video data but shows
        // no picture. The clock can still move, with the sound.
        hevcStuck(now) {
            if (this.hevcFailed || !this.mediaAt || !this.video || !this.hasAttribute('data-hevc')) return false;
            if (document.hidden || this.video.paused) {
                this.mediaAt = now;
                return false;
            }
            const q = this.video.getVideoPlaybackQuality && this.video.getVideoPlaybackQuality();
            if (q ? q.totalVideoFrames > 0 : this.played) return false;
            return now - this.mediaAt >= HEVC_WAIT_MS;
        }

        // dropHEVC changes to the H.264 stream, or shows the hint and goes
        // on with H.265.
        dropHEVC() {
            this.hevcFailed = true;
            const src = this.getAttribute('src');
            const next = this.playableSrc(src);
            if (next === src) return;
            this.src = next;
            this.reconnect();
        }

        // dropSound connects again with video only.
        dropSound() {
            console.warn('[video-rtc] no sound from the camera, video only');
            this.media = 'video';
            this.reconnect();
        }

        oninit() {
            this.applyEffectiveMode();
            super.oninit();
            this.video.addEventListener('error', () => {
                const err = this.video.error;
                if (err && err.code === 3 && this.mseCodecs) this.ondecodeerror();
            });
            if (this.hasAttribute('muted')) {
                this.video.muted = true;
            }
            const target = parseFloat(this.getAttribute('buffer'));
            if (target > 0 && this.mode.includes('mse')) {
                keepBuffer(this.video, target);
                this.buffered_ = true;
            }
            this.stallMs = STALL_MS;
            this.retryMs = DIAL_RETRY_MS;
            this.firstDialAt = 0;
            this.markProgress();
            this.applyStraighten();
        }

        // ondecodeerror: drops MSE when decode errors repeat, so the
        // reconnect does not fail the same way forever.
        ondecodeerror() {
            const now = Date.now();
            this.decodeErrors = (this.decodeErrors || []).filter(t => now - t < DECODE_WINDOW_MS);
            this.decodeErrors.push(now);
            const safari = isSafariBrowser(navigator.userAgent);
            if (!safari && this.decodeErrors.length < DECODE_MAX) return;
            if (this.hasAttribute('data-hevc') && !this.hevcFailed) {
                this.decodeErrors = [];
                this.dropHEVC();
                return;
            }
            this.mode = fallbackModeOnDecodeError(this.mode, safari);
        }

        // ondisconnect: avoids `video.src = ''`, which makes Safari/WebKit
        // resolve "" to the document URL and asynchronously emit
        // MEDIA_ERR_SRC_NOT_SUPPORTED (code 4) into the next reconnect.
        ondisconnect() {
            this.wsState = WebSocket.CLOSED;
            if (this.ws) {
                this.ws.close();
                this.ws = null;
            }
            this.pcState = WebSocket.CLOSED;
            if (this.pc) {
                this.pc.getSenders().forEach(sender => {
                    if (sender.track) sender.track.stop();
                });
                this.pc.close();
                this.pc = null;
            }
            // A mode with no video frames (mjpeg) shows its picture as the poster.
            if (this.flat) this.classList.remove('flat-on');
            if (this.video) {
                this.video.removeAttribute('src');
                this.video.srcObject = null;
                this.video.load();
            }
        }

        // onmse: guards ms.readyState and grows the MSE staging buffer up
        // to MSE_BUF_MAX instead of throwing an uncaught RangeError when a
        // 2K decode stall exceeds video-rtc.js's fixed 2 MB Uint8Array.
        onmse() {
            let ms;
            if ('ManagedMediaSource' in window) {
                const MediaSource = window.ManagedMediaSource;
                ms = new MediaSource();
                ms.addEventListener('sourceopen', () => {
                    this.send({type: 'mse', value: this.codecs(MediaSource.isTypeSupported)});
                }, {once: true});
                this.video.disableRemotePlayback = true;
                this.video.srcObject = ms;
            } else {
                ms = new MediaSource();
                ms.addEventListener('sourceopen', () => {
                    URL.revokeObjectURL(this.video.src);
                    this.send({type: 'mse', value: this.codecs(MediaSource.isTypeSupported)});
                }, {once: true});
                this.video.src = URL.createObjectURL(ms);
                this.video.srcObject = null;
            }

            this.play();
            this.mseCodecs = '';

            this.onmessage['mse'] = msg => {
                if (msg.type !== 'mse') return;
                if (ms.readyState !== 'open') return;

                this.mseCodecs = msg.value;

                const sound = /mp4a|flac|opus/i.test(msg.value);
                let videoTrack = 0; // go2rtc starts with a video keyframe
                let videoEnd = 0;

                const sb = ms.addSourceBuffer(msg.value);
                sb.mode = 'segments';
                sb.addEventListener('updateend', () => {
                    if (!sb.updating && bufLen > 0) {
                        try {
                            const data = buf.slice(0, bufLen);
                            sb.appendBuffer(data);
                            bufLen = 0;
                        } catch (e) {
                            // console.debug(e);
                        }
                    }

                    if (sound && !sb.updating && this.media.includes('audio')) {
                        const n = sb.buffered.length;
                        if (soundLags(videoEnd, n ? sb.buffered.end(n - 1) : 0)) {
                            this.dropSound();
                            return;
                        }
                    }

                    if (!sb.updating && sb.buffered && sb.buffered.length) {
                        const end = sb.buffered.end(sb.buffered.length - 1);
                        const start0 = sb.buffered.start(0);
                        ms.setLiveSeekableRange(start0, end);
                        if (this.video.currentTime < end - 5) {
                            this.video.currentTime = end - 5;
                        }
                        const cut = trimPoint(start0, this.video.currentTime);
                        if (cut > start0) sb.remove(start0, cut);
                        const gap = end - this.video.currentTime;
                        this.video.playbackRate = gap > 0.1 ? gap : 0.1;
                    }
                });

                let buf = new Uint8Array(MSE_BUF_INIT);
                let bufLen = 0;

                let header = true; // the first message has no video
                this.ondata = data => {
                    if (!header && !this.mediaAt) this.mediaAt = Date.now();
                    header = false;
                    const info = sound && fragmentInfo(data);
                    if (info) {
                        videoTrack = videoTrack || info.track;
                        if (info.track === videoTrack) videoEnd = info.time / VIDEO_CLOCK;
                    }
                    if (sb.updating || bufLen > 0) {
                        const b = new Uint8Array(data);
                        const need = bufLen + b.byteLength;
                        if (need > buf.byteLength) {
                            if (need > MSE_BUF_MAX) {
                                // Decoder fell too far behind; reset cleanly instead of throwing RangeError.
                                bufLen = 0;
                                if (this.ws) this.ws.close();
                                return;
                            }
                            const next = new Uint8Array(Math.min(MSE_BUF_MAX, Math.max(need, buf.byteLength * 2)));
                            next.set(buf.subarray(0, bufLen));
                            buf = next;
                        }
                        buf.set(b, bufLen);
                        bufLen = need;
                    } else {
                        try {
                            sb.appendBuffer(data);
                        } catch (e) {
                            // console.debug(e);
                        }
                    }
                };
            };
        }

        // onhls: rewrites relative hls/ URIs to /hls/hls/ when proxied
        // through wyze-bridge (and /api/hls/ when pointed at go2rtc directly).
        onhls() {
            this.onmessage['hls'] = msg => {
                if (msg.type !== 'hls') return;
                const playlist = rewriteHlsPlaylist(this.wsURL, msg.value);
                this.video.src = 'data:application/vnd.apple.mpegurl;base64,' + btoa(playlist);
                this.play();
            };
            this.send({type: 'hls', value: this.codecs(type => this.video.canPlayType(type))});
        }

        // markProgress records "the picture is fine as of now".
        markProgress() {
            this.lastT = this.video ? this.video.currentTime : 0;
            this.lastMove = Date.now();
        }

        // onconnect: every new socket starts a fresh dial, initial,
        // restarted or reconnected by video-rtc itself. Preserve
        // firstDialAt across automatic reconnects so repeated silent
        // drops can't starve DIAL_MAX_MS forever.
        onconnect() {
            const started = super.onconnect();
            if (started) {
                const now = Date.now();
                this.connectAt = now;
                if (!this.firstDialAt) this.firstDialAt = now;
                this.played = false;
                this.mediaAt = 0;
                this.dialErrorAt = 0;
                this.dialFailedAt = 0;
            }
            return started;
        }

        // onopen: also listen for go2rtc's error message, which is how a
        // failed dial reaches the player. Its value starts with the mode:
        // "mse: ..." or "webrtc/offer: ...".
        onopen() {
            const modes = super.onopen();
            const open = new Set(modes);
            if (this.mode.includes('mjpeg')) open.add('mjpeg'); // starts when the first mode fails
            this.onmessage['watchdog'] = msg => {
                if (msg.type !== 'error') return;
                const now = Date.now();
                if (!this.dialErrorAt) this.dialErrorAt = now;
                open.delete(String(msg.value).split(/[/:]/)[0]);
                if (!open.size && !this.dialFailedAt) this.dialFailedAt = now;
            };
            return modes;
        }

        // stalled reports a player that needs a restart: it played and
        // then its picture stopped for stallMs, or it never played and
        // the dial failed (in all modes retryMs ago, else stallMs ago), or it has waited
        // DIAL_MAX_MS since firstDialAt for a first picture. Players in
        // a background tab are left to video-rtc's own handling.
        stalled(now) {
            if (!this.video || !this.isConnected || document.hidden) {
                this.firstDialAt = 0;
                this.markProgress();
                return false;
            }
            const t = this.video.currentTime;
            if (t !== this.lastT && !this.video.paused) {
                this.lastT = t;
                this.lastMove = now;
                this.played = true;
                this.firstDialAt = 0;
                this.stallMs = STALL_MS; // healthy again: reset the backoff
                this.retryMs = DIAL_RETRY_MS;
                return false;
            }
            if (this.played) return now - this.lastMove >= this.stallMs;
            if (this.dialFailedAt) return now - this.dialFailedAt >= this.retryMs;
            if (this.dialErrorAt) return now - this.dialErrorAt >= this.stallMs;
            const dialStart = this.firstDialAt || this.connectAt;
            return !!dialStart && now - dialStart >= DIAL_MAX_MS;
        }

        // onclose: the socket closed without us asking. video-rtc
        // reconnects on its own, except while a WebRTC peer connection is
        // still attached (the detail page), where its onconnect bails out
        // and the player would sit dead. The bridge closes sockets on
        // purpose after replacing a silent stream, so restart those.
        onclose() {
            const reconnecting = super.onclose();
            if (reconnecting && this.pc) queueRestart(this, true);
            return reconnecting;
        }

        // restart drops the socket and peer connection and connects again,
        // the same thing the browser does when the page is reloaded. A
        // soft restart leaves the stall backoff where it was.
        restart(soft = false) {
            if (this.reconnectTID) {
                clearTimeout(this.reconnectTID);
                this.reconnectTID = 0;
            }
            const backoff = this.dialFailedAt ? 'retryMs' : 'stallMs';
            this.firstDialAt = 0;
            this.ondisconnect();
            this.onconnect();
            this.markProgress();
            if (!soft) this[backoff] = Math.min(this[backoff] * 2, STALL_MAX_MS);
        }

        // streamRestarted: the bridge replaced the stream. A WebRTC player
        // that plays has no socket that the bridge can close, and the
        // browser needs 5 to 7 s to see that the old connection is dead.
        streamRestarted() {
            if (this.pc && !this.ws) queueRestart(this, true);
        }

        // reconnect restarts at once with the stall backoff at its start.
        reconnect() {
            this.stallMs = STALL_MS;
            this.retryMs = DIAL_RETRY_MS;
            this.restart(true);
        }
    });

    setInterval(() => {
        const now = Date.now();
        document.querySelectorAll('video-rtc').forEach(el => {
            if (typeof el.stalled !== 'function') return;
            if (el.hevcStuck(now)) el.dropHEVC();
            else if (el.stalled(now)) queueRestart(el);
        });
    }, CHECK_MS);

    // Hole check for buffered (grid) players; see holeSkip.
    setInterval(() => {
        const now = Date.now();
        document.querySelectorAll('video-rtc').forEach(el => {
            const v = el.video;
            if (!el.buffered_ || !v || v.paused || document.hidden) return;
            const t = nativeTime.get.call(v);
            if (t !== el.holeT) {
                el.holeT = t;
                el.holeSince = now;
                return;
            }
            const b = v.buffered;
            const n = b.length;
            if (!n) return;
            const to = holeSkip(t, b.start(n - 1), b.end(n - 1), now - (el.holeSince || now));
            if (to > t) {
                nativeTime.set.call(v, to);
                el.holeSince = now;
            }
        });
    }, HOLE_CHECK_MS);
}
