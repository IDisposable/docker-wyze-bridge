import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';

// Unref background watchdog intervals registered at module load so
// `node --test` exits promptly once all assertions complete.
const realSetInterval = globalThis.setInterval;
globalThis.setInterval = (...args) => {
    const id = realSetInterval(...args);
    if (id && typeof id.unref === 'function') id.unref();
    return id;
};

// Minimal DOM/browser stubs so video-rtc.js and video-stream.js can be
// imported and exercised directly in Node without a headless browser.
class FakeElement {
    constructor() {
        this._attrs = new Map();
        this._listeners = new Map();
        this.children = [];
        this.style = {};
        this.isConnected = true;
    }
    setAttribute(k, v) { this._attrs.set(k, String(v)); }
    getAttribute(k) { return this._attrs.has(k) ? this._attrs.get(k) : null; }
    hasAttribute(k) { return this._attrs.has(k); }
    removeAttribute(k) { this._attrs.delete(k); }
    appendChild(child) { this.children.push(child); return child; }
    addEventListener(type, fn) {
        const list = this._listeners.get(type) || [];
        list.push(fn);
        this._listeners.set(type, list);
    }
    dispatchEvent(type, ev = {}) {
        for (const fn of (this._listeners.get(type) || [])) fn(ev);
    }
}

class FakeVideo extends FakeElement {
    constructor() {
        super();
        this._src = null;
        this.srcAssigns = [];
        this.srcRemoved = 0;
        this.loadCalls = 0;
        this.srcObject = null;
        this.error = null;
        this.currentTime = 0;
        this.paused = false;
        this.readyState = 0;
        this.networkState = 0;
    }
    get src() { return this._src ?? ''; }
    set src(v) {
        this.srcAssigns.push(v);
        this._src = v;
        this.setAttribute('src', v);
    }
    removeAttribute(k) {
        if (k === 'src') {
            this.srcRemoved++;
            this._src = null;
        }
        super.removeAttribute(k);
    }
    load() { this.loadCalls++; }
    play() { return Promise.resolve(); }
    canPlayType() { return 'maybe'; }
}

const definedElements = new Map();
globalThis.HTMLElement = FakeElement;
globalThis.WebSocket = class FakeWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
        this.url = url;
        this.closed = false;
        this.sent = [];
        this._listeners = new Map();
    }
    addEventListener(type, fn) {
        const list = this._listeners.get(type) || [];
        list.push(fn);
        this._listeners.set(type, list);
    }
    send(v) { this.sent.push(v); }
    close() { this.closed = true; }
};
globalThis.window = {
    navigator: { userAgent: 'Mozilla/5.0 Chrome/124.0.0.0 Safari/537.36' },
};
globalThis.document = {
    hidden: false,
    createElement(tag) {
        if (tag === 'video') return new FakeVideo();
        return new FakeElement();
    },
    addEventListener() {},
    querySelectorAll() { return []; },
};
globalThis.customElements = {
    get(name) { return definedElements.get(name); },
    define(name, cls) { definedElements.set(name, cls); },
};

const {
    rewriteHlsPlaylist,
    fallbackModeOnDecodeError,
    isSafariBrowser,
    resolveMode,
    bufferRate,
    seekTarget,
    holeSkip,
    fragmentInfo,
    trimPoint,
    playsHEVC,
} = await import('./static/video-stream.js');

const StreamEl = definedElements.get('video-rtc');

test('video-stream.js only imports VideoRTC from vanilla video-rtc.js', () => {
    // docker/Dockerfile overwrites video-rtc.js with upstream go2rtc's copy
    // at build time, so video-stream.js must never depend on custom exports.
    const src = fs.readFileSync(new URL('./static/video-stream.js', import.meta.url), 'utf8');
    const imports = [...src.matchAll(/import\s+\{([^}]+)\}\s+from\s+['"]\.\/video-rtc\.js['"]/g)];
    assert.equal(imports.length, 1);
    assert.equal(imports[0][1].trim(), 'VideoRTC');
});

const mediaSource = ok => ({ isTypeSupported: () => ok });
const receiver = (...codecs) => ({ getCapabilities: () => ({ codecs: codecs.map(c => ({ mimeType: 'video/' + c })) }) });
const SAFARI = { userAgent: 'Mozilla/5.0 (Macintosh) AppleWebKit/605.1.15 Version/17.0 Safari/605.1.15' };

test('playsHEVC looks only at the modes of the player', () => {
    const video = new FakeVideo();
    const rtc = { MediaSource: mediaSource(false), RTCRtpReceiver: receiver('H264', 'H265') };
    assert.equal(playsHEVC(null, { MediaSource: mediaSource(true) }, video), true);
    assert.equal(playsHEVC(null, { ManagedMediaSource: mediaSource(true) }, video), true);
    assert.equal(playsHEVC(null, rtc, video), true);
    assert.equal(playsHEVC('mse', rtc, video), false);
    assert.equal(playsHEVC(null, { MediaSource: mediaSource(false), RTCRtpReceiver: receiver('H264') }, video), false);
    assert.equal(playsHEVC(null, {}, video), false);
    assert.equal(playsHEVC('webrtc,hls', { navigator: SAFARI }, video), true);
});

test('a browser without H.265 gets the H.264 stream or the hint', () => {
    const hint = { hidden: true };
    document.getElementById = id => (id === 'hevc-hint' ? hint : null);
    const el = new StreamEl();
    assert.equal(el.playableSrc('/ws?src=cam'), '/ws?src=cam');
    assert.equal(hint.hidden, true);
    el.setAttribute('data-hevc', '');
    assert.equal(el.playableSrc('/ws?src=cam'), '/ws?src=cam');
    assert.equal(hint.hidden, false);
    hint.hidden = true;
    el.setAttribute('data-h264', '/ws?src=cam_sub');
    assert.equal(el.playableSrc('/ws?src=cam'), '/ws?src=cam_sub');
    assert.equal(hint.hidden, true);
    window.MediaSource = mediaSource(true);
    assert.equal(el.playableSrc('/ws?src=cam'), '/ws?src=cam');
    delete window.MediaSource;
    delete document.getElementById;
});

// hevcPlayer is an H.265 player in a browser that says it plays H.265 and
// has had video data since t = 1000.
function hevcPlayer(h264) {
    const el = new StreamEl();
    el.setAttribute('data-hevc', '');
    el.setAttribute('src', 'ws://localhost/ws?src=cam');
    if (h264) el.setAttribute('data-h264', h264);
    el.oninit();
    el.src = 'ws://localhost/ws?src=cam';
    el.mediaAt = 1000;
    return el;
}

test('an H.265 player with data and no picture takes the H.264 stream', () => {
    window.MediaSource = mediaSource(true);
    try {
        const el = hevcPlayer('ws://localhost/ws?src=cam_sub');
        el.video.currentTime = 9; // the sound moves the clock
        let frames = 0;
        el.video.getVideoPlaybackQuality = () => ({ totalVideoFrames: frames });
        assert.equal(el.hevcStuck(15_999), false);
        assert.equal(el.hevcStuck(16_000), true);
        frames = 1;
        assert.equal(el.hevcStuck(16_000), false);

        el.dropHEVC();
        assert.equal(el.wsURL, 'ws://localhost/ws?src=cam_sub');
        assert.equal(el.ws.url, 'ws://localhost/ws?src=cam_sub');
        frames = 0;
        el.mediaAt = 1000;
        assert.equal(el.hevcStuck(99_000), false, 'one change only');
    } finally {
        delete window.MediaSource;
    }
});

test('an H.265 player with no H.264 stream shows the hint and keeps its stream', () => {
    const hint = { hidden: true };
    document.getElementById = () => hint;
    window.MediaSource = mediaSource(true);
    try {
        const el = hevcPlayer();
        const ws = el.ws;
        el.dropHEVC();
        assert.equal(hint.hidden, false);
        assert.equal(el.ws, ws);
    } finally {
        delete window.MediaSource;
        delete document.getElementById;
    }
});

test('a paused or hidden H.265 player, or one with no data, is not stuck', () => {
    const el = hevcPlayer('/ws?src=cam_sub');
    el.video.paused = true;
    assert.equal(el.hevcStuck(99_000), false);
    el.video.paused = false;
    assert.equal(el.hevcStuck(99_001), false, 'the wait starts again');
    el.mediaAt = 0;
    assert.equal(el.hevcStuck(999_000), false);
    const plain = new StreamEl();
    plain.oninit();
    plain.mediaAt = 1000;
    assert.equal(plain.hevcStuck(99_000), false);
});

test('rewriteHlsPlaylist handles bridge root, HTTPS, ingress subpath, and direct go2rtc', () => {
    const master = '#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nhls/playlist.m3u8?id=abc\n';

    assert.equal(
        rewriteHlsPlaylist('ws://192.168.60.13/ws?src=garage', master),
        '#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nhttp://192.168.60.13/hls/hls/playlist.m3u8?id=abc\n',
    );
    assert.equal(
        rewriteHlsPlaylist('wss://bridge.example.com/ws?src=garage', master),
        '#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nhttps://bridge.example.com/hls/hls/playlist.m3u8?id=abc\n',
    );
    assert.equal(
        rewriteHlsPlaylist('wss://ha.local/api/hassio_ingress/xyz/ws?src=garage', master),
        '#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nhttps://ha.local/api/hassio_ingress/xyz/hls/hls/playlist.m3u8?id=abc\n',
    );
    assert.equal(
        rewriteHlsPlaylist('ws://127.0.0.1:1984/api/ws?src=garage', master),
        '#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nhttp://127.0.0.1:1984/api/hls/playlist.m3u8?id=abc\n',
    );
    assert.equal(
        rewriteHlsPlaylist('ws://127.0.0.1:1984/other', master),
        master,
    );
});

test('fallbackModeOnDecodeError drops mse and falls back cleanly', () => {
    assert.equal(fallbackModeOnDecodeError('mse'), 'webrtc,hls,mjpeg');
    assert.equal(fallbackModeOnDecodeError('webrtc,mse,hls,mjpeg'), 'webrtc,hls,mjpeg');
    assert.equal(fallbackModeOnDecodeError('mse,hls'), 'hls');
    assert.equal(fallbackModeOnDecodeError(''), 'webrtc,hls,mjpeg');
    assert.equal(fallbackModeOnDecodeError('mse', false), 'webrtc,mjpeg');
    assert.equal(fallbackModeOnDecodeError('webrtc,mse,hls,mjpeg', false), 'webrtc,mjpeg');
});

test('isSafariBrowser and resolveMode detect Safari/iOS WebKit without breaking Chrome/Firefox/Edge', () => {
    const macSafari = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 14_5) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15';
    const ipadSafari = 'Mozilla/5.0 (iPad; CPU OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1';
    const iosChrome = 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/125.0.6422.80 Mobile/15E148 Safari/604.1';
    const macChrome = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Safari/537.36';
    const winEdge = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Safari/537.36 Edg/125.0.0.0';
    const firefox = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 14.5; rv:126.0) Gecko/20100101 Firefox/126.0';
    const androidChrome = 'Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Mobile Safari/537.36';

    for (const ua of [macSafari, ipadSafari, iosChrome]) {
        assert.equal(isSafariBrowser(ua), true, `expected Safari/WebKit for ${ua}`);
        assert.equal(resolveMode('mse', ua), 'webrtc,hls,mjpeg');
        assert.equal(resolveMode(null, ua), 'webrtc,hls,mjpeg');
    }
    for (const ua of [macChrome, winEdge, firefox, androidChrome]) {
        assert.equal(isSafariBrowser(ua), false, `expected non-Safari for ${ua}`);
        assert.equal(resolveMode('mse', ua), 'mse');
        assert.equal(resolveMode(null, ua), null);
    }
});

test('video-rtc subclass ondisconnect uses removeAttribute(src) + load() instead of src=""', () => {
    const el = new StreamEl();
    el.oninit();
    el.video.src = 'blob:http://localhost/123';
    el.video.srcAssigns.length = 0;

    el.ondisconnect();

    assert.deepEqual(el.video.srcAssigns, [], 'must not assign video.src = ""');
    assert.equal(el.video.srcRemoved, 1);
    assert.equal(el.video.srcObject, null);
    assert.equal(el.video.loadCalls, 1);

    // Safe when called before oninit().
    const uninit = new StreamEl();
    assert.doesNotThrow(() => uninit.ondisconnect());
});

test('video-rtc subclass onhls rewrites bridge-proxied playlists to /hls/hls/', () => {
    const el = new StreamEl();
    el.oninit();
    el.wsURL = 'ws://192.168.60.13/ws?src=garage';
    el.ws = new globalThis.WebSocket(el.wsURL);
    el.onmessage = {};

    el.onhls();
    el.onmessage['hls']({
        type: 'hls',
        value: '#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nhls/playlist.m3u8?id=abc\n',
    });

    assert.ok(el.video.src.startsWith('data:application/vnd.apple.mpegurl;base64,'));
    const decoded = atob(el.video.src.split(',')[1]);
    assert.ok(decoded.includes('http://192.168.60.13/hls/hls/playlist.m3u8?id=abc'), decoded);
});

// withUserAgent runs fn with navigator.userAgent set to ua.
function withUserAgent(ua, fn) {
    const prev = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
    Object.defineProperty(globalThis, 'navigator', { configurable: true, value: { userAgent: ua } });
    try {
        fn();
    } finally {
        if (prev) Object.defineProperty(globalThis, 'navigator', prev);
        else delete globalThis.navigator;
    }
}

const CHROME_UA = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36';
const SAFARI_UA = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 14_5) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15';

// failingPlayer returns an MSE player and a function that gives it a
// media error with this code, on a new socket each time.
function failingPlayer() {
    const el = new StreamEl();
    el.oninit();
    el.mode = 'mse';
    el.mseCodecs = 'video/mp4; codecs="avc1.640029,mp4a.40.2"';
    return [el, code => {
        el.ws = new globalThis.WebSocket('ws://localhost/ws?src=cam');
        el.video.error = { code, message: 'test' };
        el.video.dispatchEvent('error');
        assert.equal(el.ws.closed, true);
    }];
}

test('a media error that is not a decode error keeps MSE', () => withUserAgent(CHROME_UA, () => {
    const [el, fail] = failingPlayer();
    for (let i = 0; i < 5; i++) fail(2);
    assert.equal(el.mode, 'mse');
}));

test('Chrome drops MSE only when decode errors repeat, and never uses HLS', () => withUserAgent(CHROME_UA, () => {
    const realNow = Date.now;
    let now = 1_000_000;
    Date.now = () => now;
    try {
        const [el, fail] = failingPlayer();
        for (let i = 0; i < 5; i++) {
            fail(3);
            assert.equal(el.mode, 'mse', 'one error in a minute is one bad frame');
            now += 60_000;
        }
        fail(3);
        now += 15_000;
        fail(3);
        assert.equal(el.mode, 'mse');
        now += 15_000;
        fail(3);
        assert.equal(el.mode, 'webrtc,mjpeg');
    } finally {
        Date.now = realNow;
    }
}));

test('Safari drops MSE on the first decode error and keeps HLS', () => withUserAgent(SAFARI_UA, () => {
    const [el, fail] = failingPlayer();
    fail(3);
    assert.equal(el.mode, 'webrtc,hls,mjpeg');
}));

test('video-rtc subclass MSE staging buffer grows beyond 2MB and resets cleanly past 8MB cap', () => {
    const appended = [];
    let activeSB = null;
    class FakeSourceBuffer {
        constructor() {
            this.updating = false;
            this.mode = '';
            this.buffered = { length: 0 };
            this._listeners = new Map();
        }
        addEventListener(type, fn) {
            const list = this._listeners.get(type) || [];
            list.push(fn);
            this._listeners.set(type, list);
        }
        appendBuffer(data) {
            appended.push(data.byteLength);
        }
        fireUpdateEnd() {
            for (const fn of (this._listeners.get('updateend') || [])) fn();
        }
    }
    class FakeMediaSource {
        static isTypeSupported() { return true; }
        constructor() {
            this.readyState = 'open';
            this._listeners = new Map();
        }
        addEventListener(type, fn) {
            const list = this._listeners.get(type) || [];
            list.push(fn);
            this._listeners.set(type, list);
        }
        addSourceBuffer() {
            activeSB = new FakeSourceBuffer();
            return activeSB;
        }
    }

    const prevMS = globalThis.MediaSource;
    const prevURL = globalThis.URL;
    globalThis.MediaSource = FakeMediaSource;
    globalThis.URL = { createObjectURL: () => 'blob:fake', revokeObjectURL: () => {} };
    try {
        const el = new StreamEl();
        el.oninit();
        el.ws = new globalThis.WebSocket('ws://localhost/ws?src=cam');
        el.onmessage = {};
        el.onmse();
        el.onmessage['mse']({ type: 'mse', value: 'video/mp4; codecs="avc1.640029"' });

        // Simulate decoder busy while 3 MB arrives (exceeds old fixed 2 MB buffer).
        activeSB.updating = true;
        const oneMB = new Uint8Array(1024 * 1024).buffer;
        assert.doesNotThrow(() => {
            el.ondata(oneMB);
            el.ondata(oneMB);
            el.ondata(oneMB);
        });
        activeSB.updating = false;
        activeSB.fireUpdateEnd();
        assert.deepEqual(appended, [3 * 1024 * 1024]);

        // Now push >8 MB while stuck updating: must reset and close WS without throwing.
        activeSB.updating = true;
        assert.doesNotThrow(() => {
            for (let i = 0; i < 9; i++) el.ondata(oneMB);
        });
        assert.equal(el.ws.closed, true);

        // If MediaSource is already closed when the mse reply arrives, ignore safely.
        let closedAdded = false;
        class ClosedMediaSource extends FakeMediaSource {
            constructor() { super(); this.readyState = 'closed'; }
            addSourceBuffer() { closedAdded = true; return super.addSourceBuffer(); }
        }
        globalThis.MediaSource = ClosedMediaSource;
        const elClosed = new StreamEl();
        elClosed.oninit();
        elClosed.ws = new globalThis.WebSocket('ws://localhost/ws?src=cam');
        elClosed.onmessage = {};
        elClosed.onmse();
        assert.doesNotThrow(() => {
            elClosed.onmessage['mse']({ type: 'mse', value: 'video/mp4; codecs="avc1.640029"' });
        });
        assert.equal(closedAdded, false);
    } finally {
        globalThis.MediaSource = prevMS;
        globalThis.URL = prevURL;
    }
});

// fragment is the start of go2rtc's MP4 fragment for one frame.
function fragment(track, seconds, clock) {
    const v = new DataView(new ArrayBuffer(200));
    const atom = (at, size, name) => {
        v.setUint32(at, size);
        for (let i = 0; i < 4; i++) v.setUint8(at + 4 + i, name.charCodeAt(i));
    };
    atom(0, 108, 'moof');
    atom(8, 16, 'mfhd');
    atom(24, 84, 'traf');
    atom(32, 28, 'tfhd');
    v.setUint32(44, track);
    atom(60, 20, 'tfdt');
    v.setBigUint64(72, BigInt(Math.round(seconds * clock)));
    atom(80, 28, 'trun');
    return v.buffer;
}

test('fragmentInfo reads the track and the time of a fragment', () => {
    assert.deepEqual(fragmentInfo(fragment(2, 3, 16000)), { track: 2, time: 48000 });
    assert.equal(fragmentInfo(new ArrayBuffer(20)), null);
    assert.equal(fragmentInfo(new ArrayBuffer(200)), null);
});

// playMSE sends `seconds` of video at 10 frames/s, with sound up to
// soundEnd(t), to a player whose browser plays the time that both have.
// It returns the player and the time when it dropped the sound.
function playMSE(codecs, seconds, soundEnd) {
    let sb = null;
    let played = [];
    class SB {
        constructor() { this.updating = false; this._fns = []; }
        get buffered() {
            return { length: played.length, start: i => played[i][0], end: i => played[i][1] };
        }
        addEventListener(type, fn) { this._fns.push(fn); }
        appendBuffer() { this.updating = true; }
        remove() {}
        done() { this.updating = false; this._fns.forEach(fn => fn()); }
    }
    class MS {
        static isTypeSupported() { return true; }
        constructor() { this.readyState = 'open'; }
        addEventListener() {}
        addSourceBuffer() { return (sb = new SB()); }
        setLiveSeekableRange() {}
    }
    const prevMS = globalThis.MediaSource;
    const prevURL = globalThis.URL;
    const warn = console.warn;
    globalThis.MediaSource = MS;
    globalThis.URL = { createObjectURL: () => 'blob:fake', revokeObjectURL: () => {} };
    console.warn = () => {};
    try {
        const el = new StreamEl();
        el.oninit();
        el.wsURL = 'ws://localhost/ws?src=cam';
        el.onconnect();
        const ws = el.ws;
        el.onmessage = {};
        el.onmse();
        el.onmessage['mse']({ type: 'mse', value: `video/mp4; codecs="${codecs}"` });
        el.ondata(new ArrayBuffer(700));
        sb.done();
        for (let i = 0; i <= seconds * 10; i++) {
            const t = i / 10;
            const end = Math.min(t, soundEnd(t));
            played = end > 0 ? [[0, end]] : [];
            el.ondata(fragment(1, t, 90000));
            sb.done();
            if (el.ws !== ws) return { el, droppedAt: t };
            if (soundEnd(t) > 0) {
                el.ondata(fragment(2, soundEnd(t), 16000));
                sb.done();
            }
        }
        return { el, droppedAt: -1 };
    } finally {
        globalThis.MediaSource = prevMS;
        globalThis.URL = prevURL;
        console.warn = warn;
    }
}

test('sound that does not come makes the player take video only', () => {
    const silent = playMSE('hvc1.1.6.L153.B0,mp4a.40.2', 20, () => 0);
    assert.equal(silent.droppedAt, 5);
    assert.equal(silent.el.media, 'video');
    assert.equal(silent.el.codecs(() => true).includes('mp4a'), false);

    const gaps = playMSE('avc1.640029,opus', 20, t => t / 2);
    assert.equal(gaps.droppedAt, 10);
});

test('normal sound, no sound track and a small drift keep the player as it is', () => {
    for (const [codecs, sound] of [
        ['avc1.640029,mp4a.40.2', t => t],
        ['avc1.640029,mp4a.40.2', t => t - 2],
        ['avc1.640029', t => t],
        ['avc1.640029,mp4a.40.2', t => t * 0.99],
    ]) {
        const { el, droppedAt } = playMSE(codecs, 900, sound);
        assert.equal(droppedAt, -1, codecs);
        assert.equal(el.media, 'video,audio');
    }
});

test('video-stream on Safari drops MSE and skips MSE-only keepBuffer', () => {
    const StreamEl = definedElements.get('video-rtc');
    const prevNav = globalThis.navigator;
    const safariUA = 'Mozilla/5.0 (iPad; CPU OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1';
    Object.defineProperty(globalThis, 'navigator', {
        configurable: true,
        value: { userAgent: safariUA },
    });
    try {
        const el = new StreamEl();
        el.setAttribute('mode', 'mse');
        el.setAttribute('buffer', '2.5');
        el.setAttribute('muted', '');
        el.oninit();
        assert.equal(el.mode, 'webrtc,hls,mjpeg');
        assert.equal(Boolean(el.buffered_), false);
        assert.equal(el.video.muted, true);
    } finally {
        Object.defineProperty(globalThis, 'navigator', {
            configurable: true,
            value: prevNav,
        });
    }
});

test('video-stream watchdog preserves firstDialAt across auto-reconnects so DIAL_MAX_MS fires', () => {
    const StreamEl = definedElements.get('video-rtc');
    assert.ok(StreamEl, 'video-rtc custom element should be registered');

    const el = new StreamEl();
    el.oninit();
    el.wsURL = 'ws://localhost/ws?src=cam';

    const realNow = Date.now;
    let fakeNow = 1_000_000;
    Date.now = () => fakeNow;
    try {
        // Initial connect at t=0.
        assert.equal(el.onconnect(), true);
        assert.equal(el.firstDialAt, 1_000_000);

        // Simulate 5 auto-reconnects every 15s (75s total) with no frames.
        for (let i = 1; i <= 5; i++) {
            fakeNow += 15_000;
            el.ws = null;
            assert.equal(el.onconnect(), true);
            assert.equal(el.firstDialAt, 1_000_000, 'firstDialAt must not reset on auto-reconnect');
            assert.equal(el.stalled(fakeNow), false);
        }

        // At t=90s (DIAL_MAX_MS), watchdog must fire despite recent reconnects.
        fakeNow = 1_000_000 + 90_000;
        assert.equal(el.stalled(fakeNow), true);

        // Explicit restart() resets firstDialAt for the fresh attempt.
        el.restart(false);
        assert.equal(el.firstDialAt, fakeNow);
        assert.equal(el.stalled(fakeNow + 10_000), false);

        // Once video advances, firstDialAt clears and player is healthy.
        el.video.currentTime = 1.25;
        assert.equal(el.stalled(fakeNow + 15_000), false);
        assert.equal(el.firstDialAt, 0);
        assert.equal(el.played, true);

        // Backgrounded tab clears firstDialAt and never triggers stall.
        el.played = false;
        el.firstDialAt = fakeNow;
        globalThis.document.hidden = true;
        assert.equal(el.stalled(fakeNow + 200_000), false);
        assert.equal(el.firstDialAt, 0);
        globalThis.document.hidden = false;
    } finally {
        Date.now = realNow;
    }
});

test('reconnect starts the stall backoff again and dials at once', () => {
    const el = new (definedElements.get('video-rtc'))();
    el.oninit();
    el.wsURL = 'ws://localhost/ws?src=cam';
    el.onconnect();
    const base = el.stallMs;
    el.restart();
    assert.ok(el.stallMs > base);
    el.firstDialAt = 0;
    el.reconnect();
    assert.equal(el.stallMs, base);
    assert.ok(el.firstDialAt > 0);
});

test('a dial that failed in all modes is tried again soon, then less often', () => {
    const el = new (definedElements.get('video-rtc'))();
    el.oninit();
    el.wsURL = 'ws://localhost/ws?src=cam';
    const base = Object.getPrototypeOf(Object.getPrototypeOf(el));
    const open = base.onopen;
    base.onopen = function () { this.onmessage = {}; return ['mse', 'webrtc']; };
    const realNow = Date.now;
    let now = 1_000_000;
    Date.now = () => now;
    const fail = value => el.onmessage.watchdog({ type: 'error', value });
    try {
        el.mode = 'webrtc,mse,mjpeg';
        el.onconnect();
        el.onopen();
        fail('mse: streams: no packets');
        fail('webrtc/offer: streams: no packets');
        // The MJPEG request still has a dial open.
        assert.equal(el.stalled(now + 19_000), false);
        assert.equal(el.stalled(now + 20_000), true);
        fail('mjpeg: streams: codecs not matched');
        assert.equal(el.stalled(now + 2_000), false);
        assert.equal(el.stalled(now + 3_000), true);

        now += 3_000;
        const stallMs = el.stallMs;
        el.restart();
        assert.equal(el.stallMs, stallMs);
        el.mode = 'mse';
        base.onopen = function () { this.onmessage = {}; return ['mse']; };
        el.onopen();
        fail('mse: streams: no packets');
        assert.equal(el.stalled(now + 5_000), false);
        assert.equal(el.stalled(now + 6_000), true);

        el.video.currentTime = 1.25;
        assert.equal(el.stalled(now), false);
        assert.equal(el.retryMs, 3_000);
    } finally {
        base.onopen = open;
        Date.now = realNow;
    }
});

test('a replaced stream restarts only a player with no socket', async () => {
    const el = new (definedElements.get('video-rtc'))();
    el.oninit();
    let restarts = 0;
    el.restart = soft => { assert.equal(soft, true); restarts++; };
    const run = async (pc, ws) => {
        el.pc = pc;
        el.ws = ws;
        el.streamRestarted();
        await new Promise(resolve => setTimeout(resolve, 5));
    };
    el.isConnected = true;
    await run(null, null); // not connected yet
    await run(null, {}); // MSE: the bridge closes the socket
    await run({}, {}); // WebRTC, still in its dial
    assert.equal(restarts, 0);
    await run({}, null); // WebRTC that plays
    assert.equal(restarts, 1);
    el.pc = null;
});

// mjpeg shows its picture as the poster of the <video>, not on the canvas.
test('a reconnect shows the <video> until the next flat picture', () => {
    const el = new (definedElements.get('video-rtc'))();
    el.oninit();
    const removed = [];
    el.classList = { remove: name => removed.push(name) };
    el.ondisconnect();
    assert.deepEqual(removed, []);
    el.flat = {};
    el.ondisconnect();
    assert.deepEqual(removed, ['flat-on']);
});

// Plays a stream as the browser does: remove() goes on to the next
// keyframe, and the picture stops when its data is gone.
test('the trim never removes the picture that plays now', () => {
    for (const keyframe of [2, 4, 8]) {
        let start = 0;
        for (let end = 0; end < 120; end += 0.05) {
            const t = Math.max(0, end - 2.5);
            const cut = trimPoint(start, t);
            if (cut > start) start = Math.ceil(cut / keyframe) * keyframe;
            assert.ok(start <= t, `keyframes ${keyframe}s apart: removed up to ${start}, playing ${t}`);
        }
        assert.ok(start > 90, 'old data must go');
    }
});

test('video-stream buffer helpers remain intact', () => {
    assert.equal(bufferRate(2.5, 2.5), 1);
    assert.equal(seekTarget(0, 5, 10, 2.5), 7.5);
    assert.equal(holeSkip(2, 1, 5, 800), 4.5);
    assert.equal(holeSkip(2, 1, 5, 100), -1);
});
