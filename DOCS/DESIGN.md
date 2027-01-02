# wyze-bridge-go: Design Document

Pure-Go reimplementation of `IDisposable/docker-wyze-bridge`. Canonical
description of what the bridge is and how it works. User-facing
upgrade notes live in [MIGRATION.md](../MIGRATION.md).

---

## 1. Summary

The bridge is a single Go binary that discovers Wyze cameras via their
cloud API and hands them to [go2rtc](https://github.com/AlexxIT/go2rtc)
for local RTSP/WebRTC/HLS streaming. go2rtc runs as a managed
subprocess; the bridge does not link or import it.

Four streaming paths, chosen per-camera from the model ID:

| Path | Used for | How |
| ---- | -------- | --- |
| **TUTK** | Most models (V1, V2, V3, V3 Pro, V4, Doorbell v2, Pan V1/V2/V3/Pro, Floodlight v1/v2, Outdoor v1/v2) | go2rtc's built-in `wyze://` source speaks Wyze's pure-Go TUTK P2P. LAN-direct UDP; no binary SDK. |
| **Gwell P2P** | Each `GW_` code, also one that is not registered | `gwell-proxy` sidecar handles the Gwell/IoTVideo handshake and serves the video and the sound as MPEG-TS that go2rtc pulls (4.3). |
| **WebRTC (KVS)** | Doorbell Pro 2 (`AN_RDB1`), Bulb Cam (`HL_BC`), Floodlight Pro (`LD_CFP`); not tested: Battery Cam Pro (`AN_RSCW`), which the shim wakes first (`ModelSpec.WebRTCWakeup`) unless it is turned off | go2rtc's native `#format=wyze` source fetches the signaling URL + ICE servers from our loopback shim (`/internal/wyze/webrtc/<cam>`, which calls Wyze's `/v4/camera/get_streams`) and dials `wyze-mars-webcsrv.wyzecam.com` itself. No sidecar. The shim serves any camera with a MAC and a model, so a temporary go2rtc stream can try WebRTC on a TUTK camera; its errors are JSON `{"result": ...}`, because go2rtc decodes the body before the status. |
| **Lake (Agora)** | Pan v4 (`HL_PAN4`), Bulb Cam Pan (`HL_BCP`), Solar Cam Pan (`ME_WCO3`), Battery Video Doorbell (`ME_DB1`); not tested: Battery Cam Solar (`ME_BTC`), Cam v4 Lite (`HL_CAM4B`), Bulb Cam 2 (`HL_BC2`) | The bridge holds the Agora gateway session (`internal/lake`), and go2rtc's `#format=lake` source receives the video from the gateway (4.5). No sidecar. |

The bridge orchestrates: Wyze API auth, camera discovery, go2rtc
subprocess + stream registration (via API, not YAML), MQTT
state/discovery, a WebUI on port 5080, interval + sunrise/sunset
snapshots, and per-camera ffmpeg recording. FFmpeg is the only C
dependency and is used only for snapshot frame extraction and MP4
segment writing.

## 2. Design Decisions

| Decision | Choice | Why |
| -------- | ------ | --- |
| go2rtc relationship | Managed subprocess | `internal/` packages aren't importable; the HTTP API is stable |
| Stream registration | HTTP API (`PUT /api/streams`) | YAML rewrites required a restart for any camera-list change |
| Logging | [`zerolog`](https://github.com/rs/zerolog) | Zero-allocation, structured, fast; good `io.Writer` interop for piping go2rtc stdout |
| WebUI | Plain `net/http` + `html/template` + embedded static assets | No web framework; SSE for live updates instead of polling |
| Port 1984 | Exposed, not user-facing | Power users get go2rtc's native UI; the bridge's own UI stays on 5080 |
| Recording | `ffmpeg -c copy -f segment` per camera pulling from our own RTSP endpoint | go2rtc v1.9.x doesn't expose per-stream recording via YAML or API |
| P2P mode | LAN first, then direct over the internet (TUTK, `TUTK_REMOTE`) | No relay: a router that blocks the direct path needs WebRTC or a VPN; see 5.3.1 |
| gwell-proxy output | MPEG-TS over HTTP, own muxer, go2rtc pulls | It carries the camera's own timestamps, and the sound; see 4.3 |
| Gwell settings | A short control session of their own, in gwell-proxy | The server answers settings only on the account's newest session; see 4.4 |
| Repo strategy | Replaced the Python bridge in-place on branch `go-rewrite` | Preserves stars, issue history, CI setup |

## 3. Background

### 3.1 Why a rewrite

The Python bridge depended on a proprietary TUTK `.so` that Wyze
periodically broke server-side. It also linked Flask, MediaMTX, pickle
caching, and a ~200 MB dependency graph. go2rtc's [PR #2011](https://github.com/AlexxIT/go2rtc/pull/2011)
(@seydx, merged Jan 2026) added a pure-Go TUTK P2P implementation that
speaks modern Wyze firmware's DTLS 1.2 + ChaCha20-Poly1305. The
rewrite leans on that for all TUTK cameras.

Gwell-protocol cameras (OG family, doorbell lineage) don't use TUTK at
all — they use two different, unrelated protocols that we handle
separately. See the "Camera Support" section of the README for the
full model-to-path mapping.

### 3.2 go2rtc TUTK feature scope

- DTLS 1.2 with ChaCha20-Poly1305 (what modern firmware requires)
- H.264/H.265 video, AAC/PCM/PCMU/PCMA/Opus audio
- Two-way audio (intercom) via WebRTC
- Camera credential discovery via the Wyze cloud API
- P2P on the LAN; our fork also finds a DTLS camera on another network (`remote=true`)

---

## 4. Architecture

### 4.1 Overview

```goat
Docker Container
├── wyze-bridge (Go binary — our code)
│   ├── Wyze API Client      — auth, token refresh, camera discovery, commands
│   ├── go2rtc Manager       — subprocess start/stop, config gen, API client
│   ├── Camera Manager       — per-camera state machines, reconnection, go2rtc stream registration
│   ├── MQTT                 — publish state/info, subscribe to commands, HA discovery
│   ├── WebUI                — HTTP server, REST API, SSE, embedded UI (port 5080)
│   ├── Snapshot Manager     — periodic capture, sunrise/sunset, pruning
│   ├── Recording Manager    — per-camera ffmpeg supervisors, segment pruning
│   ├── ONVIF                — one ONVIF device per camera, WS-Discovery (optional)
│   └── Config               — env vars, config.yml, Docker secrets
├── go2rtc (managed subprocess)
│   ├── wyze://    source    — pure-Go TUTK P2P
│   ├── http:      source    — MPEG-TS pulled from gwell-proxy (for OG cameras)
│   ├── webrtc:    source    — native Wyze KVS handler (for doorbell lineage)
│   │                          and #format=lake, signaled by the bridge (for Lake cameras)
│   ├── RTSP       :8554     — consumer endpoint; also where recording ffmpegs pull from
│   ├── WebRTC     :8889     media, TCP and UDP
│   └── API / UI   :1984     control plane, WebRTC signaling and HLS; the only interface the bridge talks to go2rtc through
└── gwell-proxy (subprocess when GWELL_ENABLED; loopback port 5081)
    └── Gwell P2P session per viewed camera, served as MPEG-TS
```

### 4.2 Subprocess strategy

go2rtc is a separate process because its `internal/` packages aren't
importable and its HTTP API is stable. `gwell-proxy` is a separate
process to isolate crashes. The vendored Gwell code
(`internal/gwell/upstream/gwell`, from
`github.com/wlatic/hacky-wyze-gwell`) parses camera UDP packets.
Panic guards (4.2.1) recover a panic, but a Go runtime fatal error,
such as a concurrent map write or no more memory, ends the process
and no `recover` catches it. In a separate process, such a crash
restarts only gwell-proxy (4.7, sidecar processes). The bridge, MQTT,
the WebUI and go2rtc supervision continue. gwell-proxy owns the P2P
sessions and serves their video to go2rtc (4.3).

#### 4.2.1 Panic guards

Every goroutine in the bridge and in gwell-proxy starts through
`internal/safe`, so a panic does not end the process. The only `go`
statement outside that package is `go safe.Loop(...)`;
`TestNoBareGoStatements` fails on any other. A recovered panic goes
to the log at error with the goroutine name and its stack.
gwell-proxy writes it to stderr as a `panic:` line, so the bridge
relays it at error. A `name` is a string or a `safe.Name`, such as
`safe.Name{"recorder log", camName}`; its parts are joined with
spaces only when a panic is reported.

| Helper | Use | After a panic |
| ------ | --- | ------------- |
| `safe.Go(name, fn, then...)` | Every other goroutine | `then` runs after the deferred calls of `fn`, for example to close a Gwell session or to send a failed result to a waiter. The goroutine ends. |
| `safe.Loop(ctx, name, fn)` | A long-lived loop that can start from its beginning (pollers, pruners, the discovery loop, the gwell-proxy supervisor) | `fn` runs again after 1 s, doubling to 1 min, and back to 1 s once a run lasts 5 min. |
| `safe.Call(name, fn)` | One pass of a loop that must not start again from its beginning (a snapshot tick, an ONVIF sync, a queued MQTT command, a log relay) | The call returns `true` and the loop continues. |
| `defer safe.Recover(name, then...)` | The first line of a callback that a library runs on its own goroutine (paho handlers, `time.AfterFunc`) | `then` runs and the callback returns. |
| `defer safe.OnPanic(fns...)` | Code that holds a resource a recover further up would leave held (the gwell-proxy connect lock, a running child) | `fns` run, then the panic goes on. |
| `safe.Handler(name, h)` | The WebUI, ONVIF and gwell-proxy HTTP servers | The response is aborted with `http.ErrAbortHandler`. |

A log relay that stops reading blocks its child on the next write,
so the go2rtc and gwell-proxy relays read again after a panic. When
the go2rtc exit watcher panics, it still schedules the restart.

Each recovered panic is counted by goroutine name (`safe.Snapshot`,
`safe.ByName`: the first 16 names keep their place, the other 48
places go to the names that panicked most recently, and a name that
loses its place adds its count to `other`). gwell-proxy sends its
counts on its status line, and the bridge adds them up over
gwell-proxy restarts (`proc.Tracker`). The counts are on MQTT
(`bridge/panics`, the `panics` field of `bridge/gwell_proxy`), on
Prometheus (`wyze_bridge_panics_recovered_total`) and on the
`/metrics` page. A rising count means a part that fails again and
again.

A crash that no guard catches ends the bridge. Docker
(`restart: unless-stopped`) or the HA add-on watchdog starts it
again, and the next start reports the crash from
`$STATE_DIR/crash.log` (5.1.3).

Every interaction with go2rtc is through `http://127.0.0.1:1984/api/`.
The bridge writes a skeletal YAML at startup (listener ports, auth,
STUN/ICE config, no streams) and then uses `PUT /api/streams` to
register each camera once discovered. Mid-run discovery additions are
an API call, not a restart.

### 4.3 gwell-proxy streaming

go2rtc pulls each Gwell camera from gwell-proxy as MPEG-TS over HTTP:
`http://127.0.0.1:<GWELL_PORT>/stream/<MAC>`. The first reader starts
the camera's P2P session, later readers share it, and the session stops
`GWELL_LINGER` (45 s) after the last reader leaves.
`POST /stream/<MAC>/reconnect` ends the wait before the next P2P session
(10 s, doubled to 1 minute at most when the handshake fails). It always
replies 204 for a valid MAC.

go2rtc ends each viewer of a stream that it deletes (5.3), so gwell-proxy loses its reader at a Stop.
`POST /stream/<MAC>/stop` tells it that no reader comes back: the P2P session ends with the last reader, with no linger.

The end of each session, also one that gwell-proxy ends to connect again, sends a hang-up message to the camera through
the P2P server (`Session.hangUp`). It names the link, so other viewers of the camera stay connected.
Without the message, the camera sends video until its own timeout.

**Media packets (`media.go`).** The decrypted media payloads of a session are one byte stream of packets.
Each packet has a header of 28 bytes, little endian, the audio frames with their lengths, and one video picture in
Annex B:

| Offset | Size | Value |
| ------ | ---- | ----- |
| 0 | 4 | `FF FF FF 88` |
| 4 | 1 | `08` |
| 5 | 1 | 0 for media, 1 for the stream information |
| 6 | 2 | Number of audio frames |
| 8 | 4 | Length of the video, 0 for a packet with sound only |
| 12 | 8 | Time of the picture in microseconds, 0 with no video |
| 20 | 8 | Time of the first audio frame, on the same clock |

A packet with the stream information is a header alone, with the codecs, the sample rate, the frame rate and the
picture size from offset 8. An OG sends H.264 at 20 fps and AAC-LC in ADTS, 16 kHz mono, one frame each 64 ms.
A `GW_BE1` sends 15 fps and G.711 mu-law, 16 kHz mono, 320 bytes each 20 ms.
The audio codec is 1 for G.711 A-law (not seen on a camera yet), 2 for mu-law and 4 for AAC. gwell-proxy leaves the
sound of other codecs out.
MPEG-TS has no standard type for G.711. The PMT uses 0x90 (A-law) and 0x91 (mu-law), and a registration descriptor
`G711` with the sample rate as a big endian u32. Only the fork reads the descriptor and 0x91.
After bytes that are no packet, `mediaReader` looks for the next marker.

**Timestamps.** The PTS of each picture and audio frame is the camera's own time, so the sound stays in sync.
`mediaClock` holds the offset between the camera's clock and the proxy's. It sets a new offset for a new session and
after a difference of more than 5 s, and never steps back.
The times of the audio frames jitter by about 16 ms, so it follows their mean.
go2rtc stamps a raw Annex B source with its arrival time, and the OG sends in bursts (a backlog of about 27 frames at
session start, then 0 to 130 ms of jitter): MSE then plays about 2 s, stalls, and restarts in a loop.
With steady timestamps in MPEG-TS, MSE and WebRTC are stable.

**Why our own muxer.** `cmd/gwell-proxy/tsmux.go` writes one program: PAT, PMT, one PES for each access unit, with PTS,
a PCR, and the random access flag on key frames, and one PES for each audio frame. It is small and has tests.
The modules that could replace it:

| Module | What it gives | Why not |
| ------ | ------------- | ------- |
| `github.com/asticode/go-astits` | Packets, continuity counters, stuffing, PSI with CRC, PES length | Its README says it is not production ready. We still write the H.264 layer: AUD, random access, PCR, PES header. |
| `github.com/bluenviron/mediacommon` (`pkg/formats/mpegts`) | go-astits plus that H.264 layer (about 60 lines) | It depends on go-astits. It adds two modules for code that is shorter than our muxer. |
| go2rtc `pkg/mpegts` | A muxer | It is in the go2rtc module: importing it brings go2rtc and pion. |

None of them does the hard parts: grouping the NAL bytes into access
units, copying the last SPS and PPS into an IDR without them, the
timestamps, and keeping go2rtc connected until the first IDR.

**go2rtc limits the proxy must meet.** go2rtc waits 5 s for the response headers and 5 s for each read, and the P2P
handshake takes longer. go2rtc also reads the tracks from the first PMT only, and a PMT cannot tell of the sound before
the camera sends it.
gwell-proxy therefore sends the headers and a PAT at once, sends the PAT again every 500 ms, and sends the PMT with the
reader's first IDR, which must hold SPS and PPS (`h264.AVCCToCodec`).
The TS probe of go2rtc has a time limit of 5 s to find each track. In the fork the time starts with the first
packet; in upstream go2rtc it starts at the connection, and a camera that connects slowly can lose its sound.
With `?audio=false` in the source (audio off for the camera), the PMT has the video only.
A PES that fits in 16 bits carries its length, so go2rtc gives the frame out without waiting for the next one.

**AUD.** go2rtc drops access unit delimiters (`annexb.EncodeToAVCC`).
The muxer still puts one first in each access unit: H.222.0 requires
it for AVC in a transport stream, other TS readers (ffmpeg, VLC, iOS)
expect it, and it costs 6 bytes per frame.

**LAN address.** The Wyze cloud reports no LAN IP for a Gwell camera. gwell-proxy gets one from the shim (the LAN
resolver, a pin, or `GWELL_LAN_IPS`), and a second one from the camera: the reply of the P2P server (`MTP_RES`) holds
the LAN IP and port that the camera told it. gwell-proxy sends a probe there and uses the address only when the camera
answers. An OG reports 0.0.0.0, so it needs the resolver. A `GW_BE1` reports its address. The resolver does not find it
when the traffic goes through the chime of the doorbell: ARP then gives the MAC of the chime.

### 4.4 Gwell settings control

gwell-proxy writes the settings of a camera with
`ModelSpec.GwellLenses`: 2 on `GW_DUO` and `GW_DBD`, 1 on the other known `GW_`
models. `GW_DUO`, `GW_DBD`, `GW_PANOG` and `GW_GC1` are tested.
The bridge
sends `night_vision` for such a camera (MQTT `set`, the detail page) to
`PUT /control/<MAC>/nightvision` on gwell-proxy's loopback port, and
the other settings in the table below to
`PUT /control/<MAC>/setting/<name>`. It publishes the value only when
gwell-proxy replies 200.
The frame layouts and the timing come from PR #195, which proved them
on a GW_DUO. The OG layout is verified on firmware 1.1.0.123.

**Own session.** The P2P server answers settings traffic only on the
account's newest session. A video session stops getting ACKs as soon
as a newer one opens, so settings never use one. gwell-proxy opens a
control session (connect, certify, initInfo, no calling), uses it for
every camera on the account, and closes it 45 s after the last
request. A session takes no new request after 60 s or once a video
handshake starts. A request that gets no ACK runs once more on a new
session.

**Handshake spacing.** The P2P server keeps one session for the account.
For about 20 s after a handshake, it answers a second one only with the
messages of the first, which it repeats because nobody acknowledges them.
Each handshake, for video or control, waits until 23 s after the latest
one, and runs under `connectMu`. A control handshake also waits until 12 s
after the latest control session closed.

**Shared login.** A video session in those 23 s does not wait: it uses the
login of the latest video handshake (`gwell.Login`: key, session ID, device
list and message counter) and only calls its camera, over a socket of its own.
It sends a heartbeat first, because the server does not answer an address that
it does not know.
The server sends its answers to the newest caller, so one camera connects at a
time, and the next one starts 0.5 s after the stream of the one before. An
answer with the link ID of another camera is ignored. With no answer from the
server in 1.5 s or from the camera in 6 s (`ErrLoginRefused`), the session
starts again with a handshake.
A control handshake gives no login for video.
The search for the P2P server (`refreshDiscovery`) is a handshake too, and
its spacing is counted from its end. It runs only when
`gwell/token_cache.json` has no server address, or one older than 7 days.
The spacing is counted from the start of a handshake, so a slow video
handshake can still leave too little time. When the server sends no
device list, the open waits for the spacing and runs once more.

**Frames.** A 0xB7 reads the `ProWritable` data object; the 0xB8
reply is JSON, often zipped with QuickLZ 1.5.0 level 2 and split into
0x70 fragments. A 0xAE writes one number by its path; the 0xAF reply
holds an error code. Each reply carries the sqnum of its request, so
requests for different cameras run at once on one session.

| Setting | Path after `ProWritable.` | Value |
| ------- | ------------------------- | ----- |
| `night_vision` | `videoSetting.setVal.nightViewMode` | One byte per lens (byte 0 the pan lens on the Duo): 0 auto, 1 off, 2 on |
| `night_trigger` | `videoSetting.setVal.nightVisionCon` | One byte per lens: 1 dusk, 0 dark |
| `irled` | `light.setVal.iRLight` | One byte per lens: 1 on, 0 off |
| `status_light` | `light.setVal.statusLight` | 1 on, 0 off |
| `motion_tagging` | `motionDetect.setVal.motionTagging` | One bit per lens: 1 on, 0 off |
| `motion_sensitivity` | `motionDetect.setVal.sensitivity` | One byte per lens: 1 to 100 |
| `motion_level` (`GW_BE1` in place of `motion_sensitivity`) | `motionDetect.setVal.sensitivity` | 0 (level 5, the highest) to 4 (level 1) |
| `wdr` (`GW_BE1`) | `videoSetting.setVal.enableWDR` | 1 on, 0 off |
| `rotate`, `time_watermark`, `logo_watermark`, `record_sound` | `videoSetting.setVal.` `flip`, `showTimestamp`, `showLogo`, `recordSound` | 1 on, 0 off |
| `pan_cruise` (`GW_PANOG`, `GW_DUO`) | `autoCycle.setVal.enable` | 1 on, 0 off |
| `motion_tracking` (`GW_PANOG`) | `motionDetect.setVal.motionTracking` | 1 on, 0 off |
| `pan_speed` (`GW_PANOG`) | `rotateSpeed.setVal` | 1, 6 or 10 for speed 1, 2 or 3 |

A write can name only these paths (`gwell.NightViewMode`,
`gwell.Settings`). They are verified on the OG, firmware 1.1.0.123.
`pan_cruise` and `motion_tracking` work on `GW_PANOG` (#184). The settings of
`GW_BE1`, `pan_cruise` of `GW_DUO` and `pan_speed` are not tested on a camera.

**Read.** The camera page reads the settings when its panel opens, and
MQTT `<property>/get` reads them too. Both publish the values to MQTT. There
is no poll: each read can cost a handshake and can wake a battery camera. This
also opens the control session, so the first set does not wait for one.
The page starts the camera's video at the same time, and a control
handshake that comes first would delay the picture by 23 s. The read
thus waits 2 s, and then until each stream with a reader has a frame, 32 s
at most.

**Set.** gwell-proxy reads the value, writes it when it differs (no
write and a 501 when the camera's document does not have it), then
reads every 3 s for 15 s until the camera shows it: a read returns
the old value for about 10 s after a write. A set that no read
confirms replies 504 and the bridge publishes nothing. A second try
after a superseded session reads again and writes the same modes, so it
is safe. One request runs at a time for each camera.

API (loopback only):

| Request | Reply |
| ------- | ----- |
| `GET /control/<MAC>/nightvision?lenses=N` | `{"value":514,"modes":["on","on"]}` |
| `PUT /control/<MAC>/nightvision` `{"mode":"on","lenses":2}` | `{"before":0,"target":514,"value":514}`; 504 when not confirmed |
| `PUT /control/<MAC>/nightvision` `{"modes":["","on"]}` | The same reply. A mode for each lens in one write; `""` keeps the lens as it is |
| `PUT /control/<MAC>/setting/<name>` `{"value":1,"lenses":2}` | As `nightvision`; 501 when the camera does not have the setting |
| `GET /control/<MAC>/settings` | `{"night_vision":2,"irled":1}`: each setting that the camera has, from its first lens |
| `GET /control/<MAC>/prowritable` | The camera's ProWritable JSON, to find more settings |
| `POST /control/<MAC>/ptz` `{"direction":"left"}` | `{}`; 409 when the camera does not stream. `left`, `right`, `up` and `down` move until `stop` |
| `POST /control/<MAC>/ptz` `{"direction":"left","step":3}` | The same reply. One step: 1 to 5 left and right, 1 to 3 up and down |
| `POST /control/<MAC>/ptz` `{"point":2,"x":1200,"y":300}` | The same reply. Go to a waypoint: its number from 1 and its position |
| `POST /control/<MAC>/resetposition` | `{}`. A `GW_DUO` turns to its end stops and back; the reply comes before the motor is done |
| `POST /control/<MAC>/reply` `{"index":0}` | `{}`; 409 when the doorbell does not stream. A quick reply, 0 to 4, over the video session as a move |

**Pan and tilt.** A move is not a setting: it goes over the camera's video
session, as JSON on the control KCP channel (`gwell/userdata.go`), so it
needs a stream. `ptzControl` in gwell-proxy has the session of each camera
that streams. It sends a held move again every 200 ms until `stop`, and
stops it after 30 s if no `stop` comes. The bridge changes degrees to a step
size: 5, 15 and 30 degrees are 1, 3 and 5, or 1, 2 and 3 up and down. The
bridge does not know the position of these cameras.

**Waypoints and home.** Lake and Gwell cameras have their waypoints in the
same cloud list (`wyzeapi.WaypointSource`, `internal/wyzeapi/waypoint.go`). A
point is an entry of that list by its number, and home is the entry with
`is_home`. With no home waypoint, a Lake camera and a `GW_DUO` reset their
position. A `GW_PANOG` gives an error, because the bridge has no reset for it.
The `GW_DUO` reset is an action, not a setting: it goes over the control
session as a write with target type 3.

Pan, tilt and waypoints work on `GW_DUO` (#222) and `GW_PANOG` (#184), and home
on `GW_PANOG`. The `GW_DUO` home and reset are not tested on a camera.

`MODEL_OVERRIDES=<MODEL>:gwell_lenses=N` turns the control on for
another Gwell model, and `gwell_lenses=0` turns it off.

### 4.5 Lake (Agora) streaming

The go2rtc source of a Lake camera is
`webrtc:ws://127.0.0.1:<BRIDGE_PORT>/internal/wyze/lake/<cam>#format=lake#linger=15`.
The protocol is in [LAKE_RESEARCH.md](LAKE_RESEARCH.md).

1. go2rtc opens the websocket and sends its WebRTC offer.
2. The shim (`internal/webui/shim_lake.go`) gets the session from the
   Wyze cloud (`internal/wyzeapi/lake.go`), and `internal/lake` joins the
   Agora channel on a gateway server. It translates the offer to Agora's
   ORTC parameters and the reply to an SDP answer.
3. The media goes from the gateway to go2rtc. The bridge carries no
   video and runs no FFmpeg for it.

**The websocket is the life of the stream.** It stays open after the
answer. go2rtc closes it `LAKE_LINGER` (15 s) after the last viewer
leaves, and the shim ends the Agora session. go2rtc holds the linger
(`#linger=`, fork only), because the session is bound to its WebRTC
connection. A viewer that comes back in that time joins the running
session and gets a key frame. A session that ends in that time is not
opened again. When the Agora session ends, the shim closes the
websocket, and go2rtc connects again if it has a viewer. Neither side
polls the other.

**Session upkeep.** The gateway gets a ping every 3 s, the viewer command
that keeps the camera publishing every 12 s, and a new token after 40 min.

**Audio.** The SDP answer must have the SSRC of each track, so the join
waits up to 2 s for the camera's audio after its video. With no audio in
that time, or with `AUDIO` off, the audio track is `inactive` and the video
goes on. An audio change in the WebUI or MQTT starts the stream again.

**Pan and tilt.** `lake.Remote` holds the running session of each camera
and sends the commands on it as `data_stream` actions. With no session a
command returns `wyzectl.ErrCameraOffline`. A move runs until the stop
command. The camera reports no position, so a step is a move of 30 ms for
each degree, then a stop. Points and home are in 4.4 ("Waypoints and home").

**Late packets.** Repairs can arrive hundreds of packets late. The
`#format=lake` client has an SRTP replay window of 4096 packets and puts
the video packets in order before the track gets them.

**Access.** The shim answers only loopback clients and refuses a request
with an `Origin` header, which a browser sends.

**Access to all shims (`internal/webui/shim.go`).** The `/internal/wyze/` routes have no login and answer with
credentials. `requireLoopback` wants a loopback peer, a loopback `Host`, and no header of a reverse proxy, because a
proxy on the same host connects from loopback too. Other requests get 404.
The `Camera/` routes, which give gwell-proxy the camera list and a Gwell token of the account, also need a key
(`requireShimKey`). The bridge makes it at each start and gives it to gwell-proxy in `GWELL_SHIM_KEY`.
The WebRTC and Lake routes have no key: their URL is a go2rtc source, and a user can type it for a test.
A proxy that changes `Host` and adds no header reaches them, so a public proxy must block `/internal/`.

---

## 5. Component Design

### 5.1 Wyze API Client (`internal/wyzeapi/`)

#### 5.1.1 Authentication

```go
type Credentials struct {
    Email    string
    Password string   // plain or "md5:" prefixed triple-hash
    APIID    string
    APIKey   string
    TOTPKey  string   // optional
}

type AuthState struct {
    AccessToken  string    `json:"access_token"`
    RefreshToken string    `json:"refresh_token"`
    UserID       string    `json:"user_id"`
    ExpiresAt    time.Time `json:"expires_at"`
}
```

Auth endpoint: `POST https://auth-prod.api.wyze.com/api/user/login`

Requests must include an HMAC signature derived from the API Key/ID.
The exact signing scheme is documented in the existing Python `wyze_api.py` and must be ported to Go.

Token is refreshed when `ExpiresAt - 5 minutes < now`.
`AuthState` is persisted to `$STATE_DIR/auth.json` to survive container restarts without re-auth.

**Login back-off (`backoff.go`).** A failed login or refresh pauses the next one: 30 s, doubled to 15 min.
A rate limit (HTTP 429) pauses for the time Wyze gives, 24 h at most, or 15 min, and a rate-limited refresh does not go
on to a login. A request with no reply from Wyze does not count.
During the pause a call that needs a login returns `LoginPausedError` with no request.
A successful login resets it. The pause is in memory only.

**Rate limits (`ratelimit.go`).** Each request to Wyze goes through `Client.send`, so all callers share one pause.
A 429 (or a 503 with `Retry-After`) pauses its host for `Retry-After`, else until `X-RateLimit-Reset-By`, else 1 min,
doubled to 15 min when the next request gets one too.
An answer with `X-RateLimit-Remaining` at 10 or less (a tenth of `X-RateLimit-Limit`, when that is lower) is used, and
then its host and path pause until the reset.
During a pause a call returns `RateLimitError` with no request, also for a command from the user.

#### 5.1.2 Camera Discovery

```go
type CameraInfo struct {
    Name        string  // user-assigned display name
    Nickname    string  // normalized: lowercase, spaces→underscores, url-safe
    Model       string  // e.g. "WYZE_CAKP2JFUS", "WYZEDB3", "HL_CAM4"
    MAC         string  // uppercase, no separators: "AABBCCDDEEFF"
    LanIP       string  // current LAN IP
    P2PID       string  // uid: 20-char P2P identifier
    ENR         string  // encryption key (XOR-decoded from Wyze obfuscation)
    DTLS        bool    // true for modern firmware
    FWVersion   string
    Online      bool
    ProductType string
}

func (c CameraInfo) StreamURL(quality string) string {
    return fmt.Sprintf(
        "wyze://%s?uid=%s&enr=%s&mac=%s&model=%s&subtype=%s&dtls=%v",
        c.LanIP, c.P2PID, url.QueryEscape(c.ENR),
        c.MAC, c.Model, quality, c.DTLS,
    )
}
```

Device list: `POST https://api.wyzecam.com/app/v2/home_page/get_object_list`

P2P params: `POST https://api.wyzecam.com/app/v2/device/get_property_list`

The `ENR` value is stored obfuscated in the Wyze API response.
The decode logic (XOR with a key derived from the device MAC and a Wyze-internal constant) must be ported from
`wyzecam/iotc.py`. This is the most important piece of the API client to get right.

#### 5.1.3 State Persistence

```go
type StateFile struct {
    Auth      AuthState              `json:"auth"`
    Cameras   map[string]CameraInfo  `json:"cameras"`              // keyed by MAC
    Ignored   []IgnoredCamera        `json:"ignored,omitempty"`    // WebUI ignore list, by MAC (4.7)
    Layout    *Layout                `json:"layout,omitempty"`     // dashboard order / lock / rotation (4.7)
    PinnedIPs map[string]string      `json:"pinned_ips,omitempty"` // operator-pinned LAN addresses, by MAC (4.7)
    Rules     *CameraRules           `json:"rules,omitempty"`      // Settings page camera rules (4.7)
    Updated   time.Time              `json:"updated"`
}
```

Path: `$STATE_DIR/wyze-bridge.state.json`

`$STATE_DIR/crash.log` gets the Go runtime's report of a crash that
no guard can recover (4.2.1), through `debug.SetCrashOutput`. The
report also goes to stderr. On the next start the bridge moves a
non-empty `crash.log` to `crash.prev.log`, logs its first 60 lines
at error, and adds an `error` entry to the WebUI event log.

Refreshed on startup and every `REFRESH_INTERVAL` (default 30 min).
Fresh P2P params mean go2rtc can be reconfigured on restart without a cloud round-trip if cache is recent.

#### 5.1.4 Camera Commands

For MQTT-driven camera control, use the Wyze cloud API:

```go
// POST https://api.wyzecam.com/app/v2/device/set_property_list
const (
    PIDResolution  = "P2"    // "1"=HD "2"=SD
    PIDAudio       = "P1"    // "1"=on "0"=off
    PIDNightVision = "P3"    // "0"=auto "1"=on "2"=off
    PIDMotionAlert = "P1047"
)
```

**Devicemgmt models (`devicemgmt.go`).** `LD_CFP`, `AN_RSCW`, the Lake cameras and each `GW_` camera but `GW_BE1` accept
the calls above and ignore them. Their commands and state are on `devicemgmt-service-beta.wyze.com`.
`Client.SetProperty` and `Client.RunAction` send the matching command for these models, so the callers do not change; a
command that the service does not have returns `ErrNotSupported`.
The service can refuse a property inside a reply that is a success (`resultList`, code 0); `deviceMgmtRun` returns that
as an error.
`Client.SetDeviceSetting` writes night vision, its dusk or dark trigger, IR lights, status light and motion tagging
(`CameraInfo.HasCloudSetting`), which have no P-id.
`Client.GetDeviceState`, `Client.GetDeviceSettings` and `Client.GetHardwareState` read the state for the MQTT cloud poll,
each with its own request: Wyze can refuse a whole request for one property that the camera does not have.
They use `readProps`: after a refusal it reads the halves, at most 12 requests, and remembers a property that Wyze
refused by itself.
If Wyze refuses each part, the property is not the cause, and there is no split for an hour.
`deviceMgmtModels` has the capability names and ids of each model; the ids are different on each.
`extraSettings` has the settings on this service of the models whose other commands are not there: the warning sound of
`HL_BC` and `HL_CFL2`, and the chime of `WYZE_CAKP2JFUS`, `HL_CAM4` and `HL_PAN3`.
A Lake camera also takes its light, and from some firmware its siren, on the live session (`ModelSpec.LakeLight`,
`LakeSiren`): `camcmd` sends to the session first and then to the cloud, because the session gives no reply.

**Settings with a P-id (`propsettings.go`).** `HL_CAM4` has its light brightness, light at motion and warning sound in
the property list (`P1067`, `P1069`, `P1070`, `P1075` to `P1077`).
`propSettings` has the ids and values, `Client.SetDeviceSetting` writes them with `SetProperty`, and
`CameraInfo.PropSettings` reads them from the property list that the MQTT cloud poll has.

### 5.2 go2rtc Manager (`internal/go2rtcmgr/`)

#### 5.2.1 Process Management

```go
type Manager struct {
    log        zerolog.Logger
    binaryPath string
    configPath string
    apiURL     string   // "http://127.0.0.1:1984"
    cmd        *exec.Cmd
    ready      chan struct{}
    mu         sync.Mutex
}

func (m *Manager) Start(ctx context.Context) error
func (m *Manager) Stop() error
func (m *Manager) WaitReady(ctx context.Context, timeout time.Duration) error
func (m *Manager) IsHealthy(ctx context.Context) bool
```

go2rtc stdout/stderr is captured and re-emitted through zerolog:

- go2rtc `debug` → our `Trace`
- go2rtc `info` → our `Debug` (less noise by default)
- go2rtc `warn`/`error` → pass-through at same level

`WaitReady` polls `GET /api/streams` until it returns 200 or times out.
On startup this gives go2rtc up to 10 seconds to be ready before cameras are added.

**Supervision (4.7+):** go2rtc is the whole streaming plane, so an unexpected exit (a Go panic exits with status 2) no
longer leaves the bridge serving "connection refused" until someone restarts the container.
The exit watcher starts it again after 2s, doubling to a 1 min ceiling while it keeps dying and starting over once a run
lasts 5 min; a restarted go2rtc that doesn't answer its API within 15s is killed and goes round again.
A go2rtc that answered once but then fails 3 API checks in a row, 30s apart (`watchAPI`), is killed too, and the exit
watcher restarts it the same way: the process can stay up while its API is dead.
Once it answers, `OnRestart` fires and `camera.Manager.Reregister` adds every runtime stream back at once (Gwell slots
return from `go2rtc.yaml`). A crash dump has no level prefix, so the `panic:` / `fatal error:` line and the next 60
lines are logged at error instead of trace, and go2rtc's output goes through plain `os.Pipe`s read to EOF so `Wait`
can't cut the dump short. While go2rtc is down, `AddStream` fails with a dial error (`go2rtcmgr.Unreachable`); those
don't count toward the chronic-error report or the TUTK → WebRTC fallback.

**Sidecar processes (`internal/proc`):** go2rtc and gwell-proxy both start through `proc.Configure`.
On Linux the child gets SIGTERM when the bridge dies (`Pdeathsig`) and runs in its own process group.
A stop (context cancel, `proc.Stop`) sends SIGTERM to the whole group and SIGKILL 3s later, so a sidecar has time to
end its camera sessions, and its own children (go2rtc's snapshot ffmpeg) do not outlive it.
A camera whose session does not end keeps the slot until it times out, and can refuse the next connection.
`Manager.Stop` waits for the end of go2rtc.
gwell-proxy is supervised like go2rtc: after an exit it starts again after 2s, doubling to 1 min and
starting over once a run lasts 5 min; its output is read to EOF, logged at debug except a crash dump at error, and the
exit error carries the last line it printed.

**gwell-proxy status (`gwell_watch.go`):** the bridge gives gwell-proxy a pipe as fd 3 (`--status-fd 3`, not on
Windows), and gwell-proxy writes one JSON line to it every 10s:
`{"cameras":{"<id>":{"bytes":N,"last_data_at":"<RFC 3339>","active_since":"<RFC 3339>"}}}`, counted over all sessions of
the run. `active_since` is the start of the camera's session loop and is absent while no reader wants the camera.
`last_error` and `last_error_at` say why the last session gave no video, and are absent after video comes.
The bridge gives each new one to `Manager.RecordGwellError`, which shows it on the camera page (`gwell: ...`).
go2rtc sees only a stream with no video, so this reason stays in front of its error until video comes
(`Camera.shownError`). It does not change the retries or the fallback to WebRTC, which use the go2rtc error.
The bridge kills the proxy, and the normal restart follows, when no line comes for 1 min, or when every active camera
that sent data in this run has had none for 5 min (timed from its session start when that is later).
Idle cameras do not count, and one live camera keeps the proxy running: gwell-proxy reconnects each camera on its own
(deadman and stall timeouts). The deadman counts pictures alone, so a camera that goes on with the sound also gets a
new session. When no active camera sent data since the start, the cameras are offline and a new proxy
cannot help, so the bridge does not kill it.

#### 5.2.2 Config Generation

The go2rtc YAML config is generated from the current camera list and configuration. Written to `$STATE_DIR/go2rtc.yaml`.

```go
type Go2RTCConfig struct {
    Log     LogConfig             `yaml:"log"`
    API     APIConfig             `yaml:"api"`
    RTSP    RTSPConfig            `yaml:"rtsp"`
    WebRTC  WebRTCConfig          `yaml:"webrtc"`
    Streams map[string][]string   `yaml:"streams"`
    Record  *RecordGlobalConfig   `yaml:"record,omitempty"`
}
```

Example generated output:

```yaml
log:
  level: warn     # set to debug when FORCE_IOTC_DETAIL=true

api:
  listen: :1984
  origin: "*"     # needed for bridge WebUI on :5080 to use WebRTC player

rtsp:
  listen: :8554

webrtc:
  listen: :8889
  ice_servers:
    - urls: [stun:stun.l.google.com:19302]
  # BRIDGE_IP: candidates: ["192.168.1.50:8889"]

streams:
  front_door:
    - wyze://192.168.1.10?uid=XXX&enr=YYY&mac=AABBCCDDEEFF&model=WYZEDB3&subtype=hd&dtls=true
  backyard:
    - wyze://192.168.1.11?uid=XXX&enr=YYY&mac=001122334455&model=WYZE_CAKP2JFUS&subtype=hd&dtls=true
```

#### 5.2.3 go2rtc HTTP API Client

```go
type APIClient struct {
    baseURL    string
    httpClient *http.Client
    log        zerolog.Logger
}

func (c *APIClient) ListStreams(ctx context.Context) (map[string]Stream, error)
func (c *APIClient) AddStream(ctx context.Context, name, url string) error
func (c *APIClient) DeleteStream(ctx context.Context, name string) error
func (c *APIClient) GetStreamInfo(ctx context.Context, name string) (*StreamInfo, error)
func (c *APIClient) GetSnapshot(ctx context.Context, name string) ([]byte, error)  // returns JPEG
func (c *APIClient) HasActiveProducer(ctx context.Context, name string) (bool, error)
```

`StreamInfo` mirrors go2rtc's probe JSON — producers, consumers, codecs.
Used for MQTT `stream_info` messages and WebUI status display.

Dynamic stream management (add/remove without restart) uses `POST /api/streams?src={url}&name={name}` and
`DELETE /api/streams?name={name}`.

### 5.3 Camera Manager (`internal/camera/`)

#### 5.3.1 State Machine

```goat
OFFLINE ──(startup/retry timer)──► DISCOVERING
                                        │
                              (Wyze API returns P2P params)
                                        │
                                        ▼
                                   CONNECTING
                                   (add wyze:// to go2rtc)
                                        │
                            (go2rtc has active producer)
                                        │
                                        ▼
                                   STREAMING ──(drop/timeout)──► OFFLINE
                                                                     ▲
                                   Any state ──(repeated failures)──┘
                                   (backoff timer)
```

```go
type CameraState int

const (
    StateOffline     CameraState = iota
    StateDiscovering
    StateConnecting
    StateStreaming
    StateError        // max backoff, waiting
)

type Camera struct {
    Info        wyzeapi.CameraInfo
    State       CameraState
    Quality     string        // "hd" | "sd"
    AudioOn     bool
    Record      bool
    ConnectedAt time.Time
    LastSeen    time.Time
    ErrorCount  int
    mu          sync.RWMutex
}
```

**Reconnection backoff:** `min(5s * 2^errorCount, 5min)`. Resets to 0 on successful stream.

**IP refresh:** On connection failure, re-query Wyze API for current device IP before next attempt.
DHCP assigns can change.

**LAN IP resolution (`internal/lanresolve/`, 4.7+):** The cloud's IP is a hint, not the truth — it can lag a DHCP change
by hours. Before a TUTK camera's `wyze://` URL is handed to go2rtc, `Manager.resolveLanIP` asks the resolver where the
camera's MAC is actually answering: (1) probe the cloud IP and the last verified IP over ARP; (2) try addresses an
earlier sweep or the kernel's neighbor cache (netlink `RTM_GETNEIGH`) already associate with the MAC; (3) a paced ARP
sweep of the camera's `/24`, then the rest of the local subnet (capped at a `/22`, one sweep at a time LAN-wide,
per-camera backoff doubling to 1h); (4) give up and keep the address the camera already had.
ARP requests for a camera are sent unicast to its MAC (probes also send a broadcast copy, so a stranger holding the
address is still noticed): a Wi-Fi camera in power save can sleep through a broadcast, which is transmitted once without
acknowledgement, while a unicast frame is queued and retried by the access point — and a unicast sweep costs the rest of
the LAN nothing, since the switch delivers it to one port.
The periodic recheck skips cameras whose video is arriving, since bytes from the address are better proof than any ARP
reply, and runs for the first time 20s after startup (`firstLanRecheck`) because a few Wi-Fi cameras miss the startup
probe, when every camera is asked at once right after the previous bridge let go of them; a camera only the recheck ever
verified reports source `recheck`. A probe for a known MAC first sends the address a throwaway UDP datagram and then the
unicast request, so the kernel has a neighbor entry for the camera's reply to land in: the kernel resolves a new address
by broadcast only, which these cameras sleep through, and go2rtc's dial packets can't leave until the kernel knows the
MAC — the actual mechanism behind many a `discovery timeout` on a camera that was right there.
A sweep hit gets one more probe for the same reason.
A camera that answered ARP or sent video within `dozeWindow` (30 min) and then goes quiet is resolved with
`Target.NoSweep`: its own addresses and the caches only.
On Wi-Fi that silence means dozing, not moved, and a sweep is hundreds of ARP requests addressed to the camera's MAC;
aimed at a camera already struggling to keep a stream up, that airtime was enough to leave it unable to answer go2rtc's
next dial. A verified address that differs from the cloud's is stored on the `Camera` as an override that `GetInfo` /
`Snapshot` / `StreamURL` / `StatusJSON` all apply, so the stream URL, WebUI, MQTT and webhooks agree, and that survives
the 30-minute cloud refresh. The ARP engine needs `CAP_NET_RAW` (Docker default); otherwise a neighbor-cache engine
nudges the kernel with a UDP datagram and reads its cache, which trusts STALE entries and so can trail a moved camera by
about a minute. Env: `LAN_IP_RESOLVE`, `LAN_IP_SWEEP`, `LAN_IP_RECHECK`.
Every outcome is kept on the `Camera` (`LanStatus`: the rung that verified the address, when it last verified — resolve
or recheck — and `lanresolve.Result.Misses`, the camera's own sweeps in a row that didn't hear its MAC) and surfaces in
the detail page's Network box, in `/api/cameras` (`lan_ip_source`, `lan_ip_verified_at`, `lan_sweep_misses`) and in the
`camera_ip` SSE payload (`cloud_ip`, `source`, `source_label`, `verified_at`, `sweep_misses`).
`Snapshot.LanAbsent` (`lan_absent` in `/api/cameras`) turns true at `lanAbsentAfter` (2) consecutive misses for a camera
that hasn't verified or sent video at all this run (a dozing Wi-Fi camera that verified earlier can miss sweeps without
being at another house, and ARP can't hear a camera on another VLAN); `Manager.OnLanStatus` fires after every resolve so main.go can push a `camera_lan` SSE event (`absent`,
`sweep_misses`, `source`) and the dashboard can show or hide the card's "Not on this LAN?" hint, whose button is the
ordinary ignore action. An operator can also pin a TUTK camera's address (`Manager.PinLanIP`, `pin.go`; persisted as
`pinned_ips` by MAC through `OnPinChange`): a pin beats both the cloud's and the resolver's address in `GetInfo`, the
ladder is skipped for a pinned camera (one ARP probe just keeps the Verified line honest and never counts as absent),
the periodic recheck leaves it alone, and pinning or unpinning a streaming camera re-registers its go2rtc stream and
fires `OnLanIPChange` with source `pinned` / `unpinned`.

**Cameras on another network (`TUTK_REMOTE`, fork only):** `StreamURL` adds `remote=true` for a DTLS camera
(`CameraInfo.HasRemote`). go2rtc tries the LAN address first.
With no answer it asks the TUTK master server for the P2P servers, and one of these for the camera's public address.
The P2P server also tells the camera to send to go2rtc, which opens the path through the two routers. go2rtc then does
the normal discovery and DTLS handshake on the same UDP socket.
For a camera whose last session went over the internet, go2rtc tries this path first.
There is no relay. `retryIfStalled` does not skip a `LanAbsent` camera that has this path, so a camera that cannot
connect gets to the WebRTC fallback.

**LAN IP recheck:** Every `LAN_IP_RECHECK` (default 2m) `Manager.RecheckLanIPs` probes each streaming TUTK camera at its
current address (one ARP round trip). A camera that no longer answers gets the full resolver; only a *verified,
different* address triggers a go2rtc re-register (`DeleteStream` + `AddStream`), so an unreachable or sleeping camera
never flaps. go2rtc only dials when a consumer pulls, so a camera that nobody watches has no error to react to, which is
why this runs on a timer.

**Health polling:** Every 30s, `GET /api/streams` from go2rtc API.
Any camera expected to be streaming but showing no active producer transitions to reconnecting.
Gwell P2P cameras are polled like the others: their go2rtc source is gwell-proxy's URL.
`restartIfFrozen` skips them, because gwell-proxy reconnects a silent P2P session itself and ends a reader that gets no
video for 1 min.

**Video status (4.7+, `video.go`):** `StateStreaming` only means go2rtc accepted the stream; go2rtc dials lazily when a
consumer pulls.
The same 30s poll therefore also reads each producer's `remote_addr` and its receivers' byte counters (the video
receiver's alone where go2rtc tags receivers with a `codec_type`, so audio still flowing can't pass for video; the
producer total when it doesn't) and folds them into `Camera.video`: `live` (bytes arrived since the previous poll),
`idle` (no consumer, not dialed — normal), `no_video` (pulled or connected but nothing new for two polls).
A browser holding a `/ws` proxy socket for the stream counts as a consumer too (`Camera.AddPuller`, from
`handleWSProxy`), because go2rtc only lists a consumer it could feed, so a dashboard waiting on a dead camera would
otherwise read as idle; and the proxy reads go2rtc's error frames to the player
(`{"type":"error","value":"mse: streams: wyze: connect failed: discovery timeout"}`, `wssniff.go`, a TeeReader on the
go2rtc → browser direction that walks the WebSocket frames) and feeds them to `RecordStreamError`, since those dial
failures never reach the log with a stream name.
`RecordStreamError` also answers to a stream that only re-serves a camera's (a dashboard panel's ffmpeg leg,
`panel_driveway_bedb`): go2rtc reports a failed dial against whichever stream it was serving, so the health poll notes
which streams' producers pull a camera's stream (`noteCopyStreams`, a whole-word match of camera names against the
producer's url/source) and a `_<camera>` suffix covers a copy made since that poll.
A snapshot go2rtc couldn't serve is reported against the camera too, from the WebUI tile path and the snapshot timer
alike (`RecordSnapshotError`; go2rtc logs those as `[api.mjpeg]` lines with no stream name), with go2rtc's 500 body as
the reason; our own client giving up first says nothing about a camera that may just be slow to answer, and isn't
recorded. go2rtc takes a camera dial to serve a frame and can take most of a minute to give up on one that doesn't
answer, so `GetSnapshot` has no timeout of its own: the snapshot timer waits up to 90s, and the tile path
(`handleSnapshot`) answers the browser with a 503 after `snapshotWait` (10s) but lets the one request in flight per
camera (`snapshotCalls`) run to go2rtc's answer, so the verdict still lands.
A connect-class error (`ConnectError`: connect failed, login or discovery timeout, no answer) also counts in `error_count`, which
used to count only the bridge's own failed `AddStream` calls and so read 0 for a camera whose every dial timed out; it's
a separate `dialFailures` added to the state machine's `ErrorCount` for the outside, so failed dials don't stretch the
reconnect backoff or trip the chronic report, and video arriving resets it.
A pulled stream that isn't connected yet is left alone for the first few polls (go2rtc is still dialing, and retrying a
failed pull is the player's job, below).
`retryIfStalled` then puts the stream back for two shapes of dead camera: a connect-class error newer than the last
video and less than `errorFreshFor` (10 min) old, which is a camera that never answered at the address go2rtc dialed,
and consumers attached with no video track in the producer for `stuckPollsForRetry` (5) polls running.
A camera with no consumers is never restarted (go2rtc dials on demand; idle is normal), one the LAN sweeps can't hear
(`lanAbsent`) is skipped, and each restart that doesn't bring video back doubles the gap before the next,
`retryBackoffBase` (30s) up to `retryBackoffMax` (10 min); video arriving clears the streak.
`restartIfFrozen` and `retryIfStalled` share `restartStream`, so they also share the one-restart-per-gap stamp.
A TUTK stream that is connected but whose byte counters haven't moved for two polls while someone pulls it is different:
go2rtc keeps such a session open indefinitely (a V3 that drops off Wi-Fi mid-stream), and every new viewer joins the
dead producer. `restartIfFrozen` puts the stream back (a PUT, which gives the name a fresh stream) at most once per
`frozenRestartGap` (2 min), then `OnStreamRestart` → `Server.DropStreamSockets` closes that camera's `/ws` proxy sockets
so the players reconnect to the new stream; an MSE player does that by itself, and `video-stream.js` restarts a WebRTC
player (whose `onconnect` refuses while a peer connection is attached) without counting it against its backoff.
On the page side, `static/video-stream.js` starts players 400ms apart (a grid opening every player at once dialed every
camera twice in the same instant, and some lost the race), grid tiles carry `mode="mse"` so each opens one go2rtc
consumer instead of WebRTC and MSE racing, and `buffer="2.5"`, which retargets video-rtc's MSE rate control (it sets
`playbackRate` to the seconds buffered, so it sits about 1s behind live and plays up to 5x after a burst) to 2.5s ahead
with the rate held between 0.8 and 1.25, because H.264 from these cameras arrives as a large keyframe every couple of
seconds and a 1s buffer ran dry between them; go2rtc drops a frame it didn't get every packet of
(`[DROP] ... INCOMPLETE` in its log), often a whole HD keyframe on Wi-Fi, which leaves the frames after it undecodable,
so a buffered player that hasn't moved for 750ms with at least 1s buffered skips to 0.5s short of the newest data
(`holeSkip`); the same players also move every seek into the newest buffered range (video-rtc's catch-up seek to
`end - 5` lands just before the data its own keyframe-aligned trim left, so it waited, seeked again on the next append
and sat on the spinner indefinitely), and runs a watchdog that restarts a visible player whose `currentTime` hasn't
moved for 20s, one restart per 1.5s page-wide, doubling the wait for a player that keeps failing up to 5 min: go2rtc's
video-rtc.js logs a failed dial and then waits on the socket forever. When go2rtc reported an error for each mode of the
player, the first wait is 3s (`DIAL_RETRY_MS`), and it doubles in the same way.
An MSE player plays only the time for which it has video and sound. When the sound is 5 s behind the video in the first
60 s of a connection, `video-stream.js` connects again with video only. It reads the time of the video from each
fragment (`fragmentInfo`).
Consumer-side errors such as `codecs not matched` (a snapshot asking an H264 stream for JPEG) are logged but not
recorded against the camera. go2rtc's `WRN [rtsp] error="..." stream=<name>` log lines are the other signal:
`go2rtcmgr.Manager.OnWarning` → `ParseStreamError` → `Manager.RecordStreamError`, which stores the text on the camera
(`last_error`, `last_error_at`), flips the status to `no_video` at once, and — for a TUTK camera reporting
`discovery timeout` — runs the LAN IP recheck immediately (at most once a minute per camera) instead of waiting for the
next scheduled one. Exposed as `video`, `last_video`, `last_error`, `last_error_at` and `stream_ok` in `/api/cameras`,
as a second badge on the card (and the `streaming` badge turning amber, `stateClass` in `templates.go`, while
`stream_ok` is false: a camera at `StateStreaming` with `no_video` or a fresh connect error, `Camera.streamOk`), and as
`camera_video` SSE events; transitions into or out of `no_video` land in the event log with go2rtc's reason.

#### 5.3.2 Camera Filter

```go
type Filter struct {
    Names  []string  // FILTER_NAMES
    Models []string  // FILTER_MODELS
    MACs   []string  // FILTER_MACS
    Block  bool      // FILTER_BLOCKS inverts: listed cameras are EXCLUDED
}
```

Filtered-out cameras are never added to go2rtc and never appear in MQTT or WebUI.

**Runtime rules (Settings page, 4.7+, `rules.go`):** `Manager.SetRules` compiles a `wyzeapi.CameraRules` (scope, extra
CIDRs, nickname patterns with `*`, MACs, models, block/allow) and `Discover` runs `applyRules` after the env filters and
the ignore list. Scope `local` drops a camera whose cloud-reported IPv4 address sits on none of the host's subnets
(`lanresolve.LocalSubnets`, injected through `SetLocalSubnets`) nor on the extra CIDRs; a camera with no address is
kept. Lists then work like `Filter` (block drops matches, allow keeps only matches) with case-insensitive `*` globbing
on the nickname. Dropped cameras already in the registry are removed by `dropExcludedLocked` exactly as an ignore
removes them (go2rtc stream deleted, state offline, `OnCameraRemoved` with reason `excluded`) and listed by `Excluded()`
with the reason, for the dashboard strip, `/api/excluded` and the Settings page; when the rules change they come back
through the normal added path. Persisted as `rules` through `OnRulesChange`; `PUT /api/settings` kicks the same
discovery the Rediscover button runs so a save applies at once.

**Ignore list (runtime, 4.7+):** `Manager.Ignore(name)` / `Unignore(mac)` maintain a MAC-keyed set applied after the env
filters on every `Discover`. Ignoring deletes the go2rtc stream, marks the camera offline (so recording, MQTT state and
webhooks see a normal shutdown), removes it from the registry and fires `OnCameraRemoved`, which main.go uses to drop
the dashboard card (SSE `camera_removed`), stop the recorder and retract the HA entities (`RemoveDiscovery`).
The list is persisted through `OnIgnoreChange` → `StateFile.Ignored` and installed at startup with `SetIgnored` before
the first discovery, so an ignored camera never gets a stream at all.
Restoring removes the MAC and triggers the same async rediscovery as the Rediscover button; `OnCameraAdded` (SSE
`camera_added` + `PublishDiscovery`) brings the card and entities back.
Nickname/model on each entry are refreshed from discovery so the WebUI strip stays readable after a rename.

#### 5.3.2a Dashboard layout (`internal/webui/layout.go`, 4.7+)

The tile order and lock flag are server-side (`StateFile.Layout`), not a browser preference, so every device shows the
same grid. `orderCameras` renders listed cameras first in saved order and the rest by name; names in the saved order
that no longer exist are skipped. The dashboard drags tiles with pointer events from a ⠿ handle that only exists while
the grid is in arranging mode, PUTs the full order after each drop, and the lock button PUTs `locked`.
Unknown names are kept on PUT so an offline camera keeps its slot.
The layout also carries a per-camera view `rotation` (quarter turns only; 0 is dropped) that the ⟳ button sets while
arranging; it's a CSS transform on the tile and the detail player, never a change to the stream.
For a quarter turn, the player takes the turned size of its box (container query units), so a 4:3 picture also fills
the height.

The tile size (small, medium or large) is a browser preference: `wb-tiles` in `localStorage`, `data-tiles` on `<html>`.

#### 5.3.3 Per-Camera Overrides

`CAM_OPTIONS` in config.yml or env vars `RECORD_{CAM_NAME}`, `QUALITY_{CAM_NAME}`, `AUDIO_{CAM_NAME}` override global
defaults per camera. Names are normalized (uppercase, spaces→underscores) to match env var conventions.

**Saved quality (`quality.go`):** `Manager.SetQuality` (Settings page table, detail page buttons, MQTT `set/quality`,
`POST /api/cameras/{name}/quality`) stores the operator's `hd` / `sd` by MAC, persisted as `qualities` in the state file
through `OnQualityChange` and installed with `SetSavedQualities` before the first discovery; `""` deletes the entry and
the camera falls back to `CamQuality` (`QUALITY_<CAM>`, then `QUALITY`).
Only TUTK cameras take it (`ErrQualityNotTUTK` otherwise; the `subtype` in the `wyze://` URL is the only knob, and
go2rtc maps `hd` to the model's best frame size and `sd` to 360p at a low bitrate).
A change that alters the effective quality of a streaming camera replaces its streams (`replaceStream`) and fires
`OnStreamRestart` with the reason, so its viewers reconnect to the new stream.

**Replaced streams (`streams.go`):** `registerStream` is a PUT: the name gets a fresh stream, and the viewers of the old
one stay on it. `replaceStream` deletes the main stream, the substream and the lens streams first, and go2rtc (fork only)
disconnects the viewers of a deleted stream. That includes RTSP clients and a WebRTC player, which closes its websocket
when it plays, so `DropStreamSockets` cannot reach it.
The browser needs 5 to 7 s to see that such a connection is dead, so the `stream_restarted` SSE event makes the page
connect again at once (`streamRestarted` in `video-stream.js`).
An audio change, a quality change and **Restart Stream** use `replaceStream`.
A new LAN address and the automatic retries use `registerStream`.

**Linger (`STREAM_LINGER`, `LAKE_LINGER`):** `withLinger` adds `#linger=N` to the source of a camera's main stream, and
go2rtc (fork only) keeps the session N seconds after the last viewer.
A move from the dashboard to a camera page takes about 1 s; without the linger it closes the session and dials again,
which took 3 to 8 s on a V3 or a V4 and 5 s on a Doorbell Pro over WebRTC, against up to 2 s and 3 s to join a running
stream.
The default of `STREAM_LINGER` is 30 s because a V3 can fail to answer a dial that comes a few seconds after its last
session closed, and then stays without video for up to a minute. go2rtc ends the linger when no video arrives for 2 s,
so a page refresh still dials a frozen camera again, and when the bridge deletes or replaces the stream.
`_sub` and `_tutk` have no linger: each is a second session to the camera, which can take the main stream to SD.
A Gwell camera lingers in gwell-proxy (4.3).

**Stall (`#stall=20`):** `streamSourceFor` adds it to the main stream of a TUTK or RTSP camera that has no battery.
go2rtc (fork only) then connects to the camera again when a viewer waits for video and none comes for 20 s, also when
the sound goes on.
The viewers stay connected. A battery camera can stop its video to sleep, so it has no stall time.
`restartIfFrozen` stays for the WebRTC cameras and for a camera that a new connection does not repair.

**Dial error:** each producer in `/api/streams` has `error` and `error_time` (fork only) while its last dial or
reconnect failed. `noteDialError` gives a new one to `RecordStreamError` in the 30 s poll.
The log parser sees the dial of a viewer first; the poll finds the reconnects, whose log lines name no stream.
An error at or before `last_error_at` is not recorded again.

**Substreams (`SUBSTREAM_WIDTH`, `SUBSTREAM_CODEC`, `SUBSTREAM`):** `Manager.substreamSource` picks the `<cam>_sub`
source. A camera with a width (`CamSubstreamWidth`: `SUBSTREAM_WIDTH_<CAM>`, then `SUBSTREAM_WIDTH`, rounded down to
even, at most 1280) gets `ffmpeg:<cam>#video=h264/sub<W>#audio=copy`.
Else a camera with `CamFullSubstream` (`SUBSTREAM_CODEC_<CAM>`, then `SUBSTREAM_CODEC`, is `h264`) gets
`ffmpeg:<cam>#video=h264/full#audio=copy`, in the size and frame rate of the main stream; a camera's own codec also wins
over the global width. The `h264/full` preset sets no level, so x264 finds the one that fits (5.0 for 2K, 5.1 for 4K);
go2rtc's own `h264` template says 4.1. Else a TUTK camera with `CamSubstream` (`SUBSTREAM_<CAM>`, then `SUBSTREAM`) gets
its own `wyze://` URL with `subtype=sd`: a second camera session on the SD channel, with no transcode.
A WebRTC camera with `CamSubstream` never gets a second KVS session: two sessions from the same shim path break each
other (seen on `GW_BE1` over WebRTC). It gets `ffmpeg:<cam>#video=copy#audio=copy`, a copy of its main stream, when the
main stream asks for no profile. When it asks for one, it gets the `WebRTCSubstreamWidth` (640) transcode.
In external go2rtc mode, `DisableSubstreams` clears the widths and `SubstreamPresets` is false, so a WebRTC substream is
always the copy. A camera with `HasLocalLight` (`HL_CFL2`, `HL_BC`) that streams over WebRTC also gets `<cam>_tutk`
(`applyLightStreamLocked`), its TUTK URL: the spotlight command goes there with `wake=control`, and the fork dials a
commands-only session from it. go2rtc never dials it for video unless a client opens it.
A Lake camera with `CamSubstream` gets the `WebRTCSubstreamWidth` transcode, which is also H.264 where the camera sends
HEVC (the copy in external go2rtc mode).
A Gwell P2P camera, and a TUTK camera with `HasFixedResolution` (`WYZEC1`: go2rtc sends it no K10052, so its SD channel
is 1080p), gets no `SUBSTREAM` substream; `applySubstreamLocked` deletes one left from another protocol.
`HasSubstream` feeds the WebUI and MQTT `rtsp_sub_url`.
`registerStream` adds the substream after the camera's own stream.
`removeStreams` deletes all three on ignore, exclusion and rename, and marks the camera removed so a `registerStream`
still in flight puts nothing back; `stopStreams` (StopStream) deletes them, keeps the camera, and marks it stopped:
`registerStream` and `connectCamera` leave it offline (Reregister, LAN recheck, refresh `ConnectAll`) until
`StartStream` or `RestartStream` calls `startStreams`.

**Saved options (`options.go`):** `Manager.SetOption` (Bridge tab, `POST /api/cameras/{name}/option`) stores a bridge
option by MAC, persisted as `camera_options` in the state file through `OnOptionChange`.
`Config.SetSavedOptions` holds them by camera name, and `Config.override` puts them over `CamOverrides`, so each `Cam*`
reader gets the change at once. `Discover` installs them before it makes the camera.
`Config.Defaults` is a view without them; the tab uses it to name the value of each Default.
The options are `auto_wake`, `snapshot` (`CamSnapshot`: wins over `SNAPSHOT_CAMERAS`, has no environment variable),
`audio` (`SetAudio` from the page buttons and MQTT saves it too), `record`, `substream` (`h264`, `sd`, `off`; replaces
all three substream settings of the camera), `ptz_invert`, `split_lenses` and `straighten`.
A substream or lens change adds or deletes only the extra streams; the main stream and its viewers stay.
The bridge always gives the embedded go2rtc the `h264/full` and `WebRTCSubstreamWidth` presets, because go2rtc reads its
presets only at its start.

**Straight picture (`straighten.go`):** `ModelSpec.LensCurve` has the two factors of a very wide lens (`GW_BE1`).
A point at the distance r from the center of the flat picture comes from `r * (1 + k0*r^2 + k1*r^4)`, with r in picture
widths. The option `straighten` is on by default for such a camera.
`video-stream.js` draws the live picture with WebGL on a canvas behind the `<video>`, whose own picture moves out of its
box, so the browser's controls stay in use and the bridge does no work.
`Manager.StraightenJPEG` does the same for the snapshots: the files, MQTT and `/api/snapshot/<cam>`.
The streams, the recordings and the ONVIF snapshot (a direct go2rtc URL) keep the picture of the camera, because a change
needs a transcode.

**Stop and wake (`stopped.go`):** `StopStream` saves the camera's MAC (`OnStoppedChange`, `stopped` in the state file),
and `StartStream` and `RestartStream` remove it.
`PowerOffStream` (the power command) stops the stream but saves nothing, because the user can power the camera on in the
Wyze app. `SetSavedStopped` installs the list before the first Discover, so a stopped camera gets no stream after a
restart of the bridge. `Manager.AutoWake` (`AUTO_WAKE_<CAM>`, else not `ModelSpec.Battery`) says whether the bridge can
start the video with no user who asks for it.
Without it, a dashboard tile has its player in a template behind a Play button and shows `/api/snapshot/<cam>?cached=1`,
the last picture that the bridge took, which never dials the camera.
The bridge takes one picture each time the video of such a camera becomes live.
Interval snapshots skip the camera unless it is live, `SNAPSHOT_CAMERAS` names it, or its saved `snapshot` option is on.

**Viewers after a stop:** `DELETE /api/streams` in the fork ends each viewer of the stream (RTSP, WebRTC, HLS, MP4, the
websocket players), and refuses a new one that had the stream already. Upstream go2rtc keeps them, and connects to the
camera again for them. An alias of the stream, and a `PUT` with another source, keep the viewers.
For a Gwell camera, `deleteStreamsLocked` then calls `SetGwellStop`, which ends the P2P session with no linger (4.3).

**Lens streams (`lens.go`):** a camera with `ModelSpec.StackedLenses` (`GW_DUO`, `GW_DBD`) sends its two pictures one
above the other over Gwell. `Manager.Lenses` lists `<cam>_lens1` (top) and `<cam>_lens2`, and `applyLensesLocked` adds them as
`ffmpeg:<cam>#video=h264/lens<N>of2#audio=copy`.
When the two pictures do not have the same height (`ModelSpec.LensHeights`: 1200 and 1080 lines on `GW_DBD`), the preset
is `h264/lens<N>of1200x1080`.
The preset crops with ffmpeg in full size: the camera sends one slice for the full picture, so there is no cut without a
transcode. ffmpeg runs only for a viewer and pulls `<cam>`, so the camera has one session.
Over WebRTC one lens is a small picture in the other, so there are no lens streams, and `applyLensesLocked` deletes the
ones left from Gwell. `LensStream` finds the camera of a stream; the WebUI proxies and the ONVIF device list use it.
The state, the settings and the recordings belong to the camera.
Snapshots of a lens are cut from the camera's JPEG (`Lens.Crop`), and the WebUI plays `<cam>` and shows one part of it
(`.lens` in `style.css`), so neither needs a transcode.
A lens has the ID `<MAC>_lens<N>` in MQTT discovery and in the HA stream cameras.
External go2rtc mode has no presets, so it has no lens streams.

**Camera RTSP server (`rtsp.go`):** `RTSP_URL_<CAM>` wins over each other route.
`rtspSource` gives go2rtc the URL with `#backchannel=0` (the server has no speaker channel).
With audio off the camera uses its own route: a V3 sends no video to a client that sets up only the video track.
`rtsps` becomes go2rtc's `rtspx`, because the camera's certificate is self-signed.
On the V3, `/stream0` is 1080p H.264 at 15 fps with a key frame each 2 s, `/stream1` is 640x360, both with A-law audio;
quality `sd` and `SUBSTREAM` change the path to `/stream1`.
A TUTK camera keeps its commands: `lightStreamSource` adds `<cam>_tutk`, `Manager.ControlStream` names it, and
`wyzectl.Client.SetStreams` sends each command there with `wake=control`.
A read does not open a session unless the client is `Woken`.
`recordRTSPFailure` moves the camera to its own route after `TUTK_FALLBACK_THRESHOLD` failures, and `leaveRefusedRTSP`
at the first refused login, because the camera closes every connection after some of them.
`RestartStream` tries RTSP again. The URL has the camera's login: `hideSecrets` removes it from the go2rtc log lines
that the bridge relays.

**Stream ordering (`streams.go`):** each `Camera` has a `streamSet` whose mutex orders every go2rtc PUT and DELETE for
that camera (`<cam>`, `<cam>_sub`, `<cam>_tutk`).
`registerStream` builds the sources inside the lock, so when quality, audio, the LAN recheck and the health poll
overlap, the last PUT carries the camera's final state.
The set records which of `_sub` and `_tutk` the bridge put in go2rtc.
`Manager.mu` guards only the registry maps and is never held across a go2rtc call: `Discover` collects renamed and
excluded cameras under the lock and calls `removeStreams` after it releases it.
For the transcode, go2rtc runs ffmpeg only while the substream has a viewer, and feeds it the camera's stream through a
pipe, so it works with RTSP auth and the camera keeps one connection.
The `ffmpeg:` presets are in `go2rtc.yaml`, one per width in use: libx264 baseline, 15 fps, 1.2 Mbps cap,
`-vf scale=W:-2`. The width is in the preset because go2rtc's `#width=` scales to `W:-1`, which can give an odd height
that libx264 refuses.
Each preset has `sliced-threads=0`, so a picture is one slice: UniFi Protect shows only the first slice correctly (#141).
The WebUI proxies accept `<cam>_sub` for a camera with a substream; a substream viewer counts as a
puller of the camera, but its errors are not recorded on the camera, because they can be the transcode's.
`SUBSTREAM_WIDTH` is off with an external go2rtc, which has no presets; `SUBSTREAM` still works there.

### 5.4 MQTT (`internal/mqtt/`)

#### 5.4.1 Connection

```go
type Client struct {
    log        zerolog.Logger
    paho       paho.Client
    topic      string         // MQTT_TOPIC, default "wyzebridge"
    dtopic     string         // MQTT_DISCOVERY_TOPIC, default "homeassistant"
    cams       *camera.Manager
}
```

Uses `github.com/eclipse/paho.mqtt.golang`.
When the first connect fails (for example, the broker starts after the bridge), `Connect` tries again every 15s until it
connects or the bridge stops, and logs each new error.
After the first connect, paho's auto-reconnect with exponential backoff handles drops.
On connect and reconnect: re-publish all camera states, re-subscribe to command topics, re-publish bridge LWT online.
On a stop, `Disconnect` waits for the broker to confirm `offline`, because a clean disconnect sends no LWT.

`DOCS/MQTT_SPEC.md` has each topic, and `DOCS/asyncapi.yaml` has the same in the AsyncAPI format.
`internal/mqtt/asyncapi_test.go` makes that file from `camcmd.Controls` and a table of the other topics
(`go test ./internal/mqtt -run TestAsyncAPI -update`), and fails when the file is old or when the bridge publishes a
topic or a value that is not in it.

LWT: `{topic}/bridge/state` = `"offline"` on disconnect.

#### 5.4.2 Topics Published

```goat
{topic}/bridge/state                  "online" | "offline"
{topic}/bridge/version                JSON: {version, go2rtc_version, go2rtc_revision}
{topic}/bridge/go2rtc                 JSON: proc.Status
{topic}/bridge/gwell_proxy            JSON: proc.Status (only when gwell-proxy runs)
{topic}/bridge/panics                 JSON: {count, last, last_at, by_name} (4.2.1)

{topic}/{cam}/state                   "connected" | "disconnected"
{topic}/{cam}/stream_ok               "on" | "off"
{topic}/{cam}/video                   "unknown" | "idle" | "live" | "no_video"
{topic}/{cam}/video_attrs             JSON: {last_error, last_error_at, last_video}
{topic}/{cam}/net_mode                "lan"  (always in new bridge)
{topic}/{cam}/quality                 "hd" | "sd"
{topic}/{cam}/audio                   "on" | "off"
{topic}/{cam}/recording               "on" | "off"
{topic}/{cam}/<setting>               "on" | "off", a word or a number: the settings of camcmd.Controls (MQTT_SPEC.md)
{topic}/{cam}/capabilities            JSON: {model, controls}, the controls that the camera has
{topic}/{cam}/fps                     integer
{topic}/{cam}/bitrate                 integer kbps
{topic}/{cam}/camera_info             JSON: {ip, model, fw_version, mac}
{topic}/{cam}/stream_info             JSON: {rtsp_url, webrtc_url, hls_url}
{topic}/{cam}/thumbnail               JPEG bytes (latest snapshot)
{topic}/{cam}/event                   JSON: {event_type, id, time, tags}, not retained
{topic}/{cam}/ring                    the same, for a press on a doorbell
{topic}/{cam}/motion                  "on" | "off", and sound, smoke, co, person, pet, vehicle, package, doorbell
```

The events come from the Wyze event list (`internal/alerts`), which the bridge polls each `ALERTS_INTERVAL` with or
without MQTT: no camera is known to send an event over the LAN.
An event goes out one time for each label: its kind, and each tag that Wyze adds later.
An event that is older than the interval and 2 minutes is stored, and not sent.
The downloads of the pictures and clips have their own loop, so a slow clip does not delay an event.

State messages are only published on change (no spam). On reconnect, full state is republished.

The bridge status topics are retained and sent on connect and on the metrics tick.
Each sidecar topic is also sent when its `proc.Tracker` changes: the supervisor calls `Up` when the sidecar answers
(gwell-proxy: when it starts), `Down` when the go2rtc API stops answering or gwell-proxy is stuck, and `Restarting` on
an exit or a kill. A failed go2rtc version lookup keeps the last version.
HA gets a diagnostic version sensor, and per sidecar a `problem` binary_sensor and a `restarts` sensor.
The bridge device carries `sw_version`.

`stream_ok`, `video` and `video_attrs` are retained.
They are sent on each state change, video change and stream error, and on the metrics tick.
`stream_ok` is the same verdict as `/api/cameras`: streaming, video is not `no_video`, and no fresh connect error.

#### 5.4.3 Topics Subscribed (Commands)

```goat
{topic}/{cam}/set/quality             "hd" | "sd"
{topic}/{cam}/set/audio               "on" | "off"
{topic}/{cam}/set/night_vision        "auto" | "on" | "off"
{topic}/{cam}/set/irled               "on" | "off"
{topic}/{cam}/set/ir_range            "off" | "near" | "far"
{topic}/{cam}/set/night_trigger       "dusk" | "dark"
{topic}/{cam}/set/status_light        "on" | "off"
{topic}/{cam}/set/motion_detection    "on" | "off"
{topic}/{cam}/set/motion_tagging      "on" | "off"
{topic}/{cam}/set/hor_flip            "on" | "off"
{topic}/{cam}/set/ver_flip            "on" | "off"
{topic}/{cam}/set/bitrate             integer kbps
{topic}/{cam}/set/fps                 integer fps
{topic}/{cam}/set/<setting>           each other setting of camcmd.Controls (MQTT_SPEC.md)
{topic}/{cam}/state/set               "start" | "stop" (alias: on|off|1|0|true|false)
{topic}/{cam}/power/set               "on" | "off" | "restart"
{topic}/{cam}/snapshot/take           any payload → trigger snapshot
{topic}/{cam}/stream/restart          any payload → force reconnect
{topic}/{cam}/record/set              "start"|"on"|"1"|"true" → start; anything else → stop
{topic}/bridge/discover/set           any payload → re-poll Wyze API
```

Each on/off state topic has `on` and `off`, as `camcmd` publishes them.
The commands also take `true` / `false` and the `1` / `2` of the cameras (`camcmd.ParseSwitch`, `parseFlip`).

Quality changes update the `wyze://` URL `subtype` param in go2rtc (delete + re-add stream) and call the Wyze cloud API
`set_property_list`.

#### 5.4.4 Home Assistant Discovery

`PublishDiscovery` sends one retained message for each device to `{dtopic}/device/wyze_{MAC}/config`, and
`PublishBridgeDiscovery` one to `{dtopic}/device/wyze_bridge/config`. MQTT_SPEC.md lists the entities.

```json
{
  "dev": {"identifiers": ["wyze_AABBCCDDEEFF"], "name": "Front Door", "model": "WYZEDB3", "manufacturer": "Wyze"},
  "o": {"name": "docker-wyze-bridge", "sw_version": "5.15.0", "support_url": "https://github.com/IDisposable/docker-wyze-bridge"},
  "availability": [{"topic": "wyzebridge/bridge/state", "payload_available": "online", "payload_not_available": "offline"}],
  "cmps": {
    "switch_irled": {
      "p": "switch", "unique_id": "wyze_AABBCCDDEEFF_irled", "default_entity_id": "switch.wyze_aabbccddeeff_irled",
      "name": "IR", "entity_category": "config", "payload_on": "on", "payload_off": "off",
      "state_topic": "wyzebridge/front_door/irled", "command_topic": "wyzebridge/front_door/set/irled"
    },
    "switch_spotlight": {"p": "switch"}
  }
}
```

`haDevice` (`device.go`) collects the entities. `add` is for an entity that works while the bridge runs, and `addLive`
for one that also needs the stream: it follows the bridge state and `{topic}/{cam}/state` (`availability_mode: all`).
`remove` leaves only `p`, which takes the entity out of Home Assistant.
The **health entities** (`stream_ok`, `video`) use `add`, so they report while the camera is down.

**Migration** (`migrate.go`). Bridge 5.14 and older sent one message for each entity.
Home Assistant refuses an entity while another one has its `unique_id`, and removes the entity and its settings when its
message goes away. So `onConnect` does this in order, and holds all discovery messages back until then
(`holdDiscovery`):

1. Read the retained messages on `{dtopic}/+/+/config` for 2 s. Ours have a `unique_id` that starts with `wyze_` and a
   topic below `MQTT_TOPIC`.
2. Send `{"migrate_discovery": true}`, not retained, to each. Home Assistant unloads the entity and keeps its settings.
3. Wait 3 s, and send the device messages.
4. Clear the old topics.

After a stop in the middle, the old messages are still there, and the next start does it again.

**Birth message.** When Home Assistant starts, it sends `online` to `homeassistant/status`. The bridge waits for a
random time up to 10 s, then publishes the states and the discovery messages again.

### 5.5 WebUI (`internal/webui/`)

**Complete rewrite.** No Flask, no Jinja2, no Python template porting.

#### 5.5.1 Tech Stack

- Go `net/http` — HTTP server
- `embed.FS` — static assets compiled into binary
- Vanilla JS — no framework, no build step, no npm
- CSS: hand-written, minimal — dark-mode capable, grid layout
- `video-rtc.js` — from go2rtc release, embedded as static asset
- Real-time updates via Server-Sent Events (not polling)

#### 5.5.2 Routes

```goat
GET  /                           Camera grid — all cameras with status + stream links
GET  /camera/{name}              Single camera page with live player
GET  /settings                   Camera rules page (network scope, name / MAC / model lists), quality table, ONVIF devices with their ports

GET  /api/cameras                JSON: all cameras
GET  /api/cameras/{name}         JSON: one camera
POST /api/cameras/{name}/restart Force reconnect now; starts every retry wait of the camera again (not the Wyze login back-off)
POST /api/cameras/{name}/quality body: {"quality":"hd"|"sd"}
POST /api/cameras/{name}/audio   body: {"enabled":true|false}; the same as the saved option "audio"
POST /api/cameras/{name}/option  body: {"option":"auto_wake","value":"on"}; saved bridge option (5.8.3 precedence); "" = back to the configuration; 400 for an unknown option or value
POST /api/cameras/{name}/record  body: {"action":"start"|"stop"} — toggles ffmpeg recorder
POST /api/cameras/{name}/snapshot Force capture to SNAPSHOT_PATH
POST /api/cameras/{name}/property body: {"property":"hor_flip","value":"on"}; camera-side setting through internal/camcmd (local first, then cloud; same as MQTT set topics; "alarm" = "siren", 403 without SIREN_ENABLED; "garage_door" open or close, 403 without GARAGE_ENABLED); mirrored to the MQTT state topic, but not "quick_reply" and "ring_chime", which have no state
GET  /api/cameras/{name}/settings {"settings":{"hor_flip":"off","night_vision":"auto","status_light":"on","bitrate":"120",...}}; K10020 read over the live TUTK session, no wake; 409 with no session. A Gwell camera is read through gwell-proxy and a devicemgmt model from the cloud, both mirrored to MQTT; 501 for the others. `notifications` and `motion_detection` come from the cloud
POST /api/cameras/{name}/stream   body: {"action":"start"|"stop"}; the same as MQTT state/set
POST /api/cameras/{name}/power    body: {"state":"on"|"off"}; Wyze cloud power_on/power_off, then start/stop the stream; mirrored to MQTT power
POST /api/cameras/{name}/photo    Photo to the microSD card over the TUTK session (MQTT set/take_photo); 501 for non-TUTK
GET  /api/cameras/{name}/ptz      Current pan/tilt position
POST /api/cameras/{name}/ptz      body: {"action":"move"|"step"|"goto"|"home"|"cruise"|"tracking"|"point",...}; cruise/tracking take "on", point takes "point" (stored cruise point, 1-based). Lake and Gwell cameras: move, step, point, home, and cruise and tracking when the camera has the setting; no GET
POST /api/cameras/{name}/reboot   Reboot the camera itself (Wyze run_action "restart"), then re-register the stream
POST /api/cameras/{name}/pin      body: {"ip":"192.168.4.151"} — pin the LAN address (TUTK only; "" unpins); persisted by MAC
POST /api/cameras/{name}/ignore   Drop the camera + remember its MAC (persisted; see 5.3.2)
GET  /api/ignored                JSON: the ignore list
POST /api/ignored/{mac}/restore  Take a MAC off the ignore list + rediscover (async)
GET  /api/settings               Runtime camera rules: {"scope":"any"|"local","subnets":[cidr...],"names":[...],"macs":[...],"models":[...],"block":bool}
PUT  /api/settings               Replace them (POST accepted too); validated, persisted in the state file, applied by an immediate discovery
POST /api/onvif/port             body: {"device":"<cam>"|"<cam>_sub","port":8610}; port 0 is automatic. Needs ONVIF_CAMERA_PORTS; 409 for a port that is taken, that the bridge or a sidecar uses, or that ONVIF_PORT_<CAM> sets. Saved in the state file, no restart
GET  /api/excluded               Cameras the rules dropped at the last discovery, with the reason for each
GET  /api/layout                 {"order":[names...],"locked":bool,"rotation":{name:deg}} — dashboard tile arrangement
PUT  /api/layout                 Replace it (POST accepted too); persisted in the state file. rotation: 0/90/180/270, view only

POST /api/discover               Re-poll Wyze API for added/removed cameras (202 + async)
POST /api/sidecars/{name}/restart Restart go2rtc or gwell_proxy (the same as MQTT bridge/{name}/restart)

GET  /api/snapshot/{name}        Latest snapshot JPEG (proxied from go2rtc)

GET  /api/streams                Combined M3U8 playlist (all cameras)
GET  /api/streams/{name}.m3u8    Per-camera M3U8

GET  /cams.m3u8                  Backward-compat alias for /api/streams
GET  /stream/{name}.m3u8         Backward-compat alias

GET  /api/health                 {"status":"ok"|"degraded","version":..,"uptime":..,"config_errors":N,"issues":[...]}
GET  /api/version                {"version":"x.y.z","go2rtc_version":..,"go2rtc_revision":..}  (go2rtc fields from its GET /api; absent when go2rtc does not answer)
GET  /api/metrics                Full MetricsSnapshot JSON (same data backing /metrics)

GET  /metrics                    HTML dashboard — issues / cameras / API / storage / events
GET  /metrics.prom               Prometheus text exposition (unauthenticated by default)
GET  /dashboard.yaml             Auto-generated Lovelace YAML referencing MQTT entities

GET  /events                     SSE stream: camera_state, camera_added, camera_removed,
                                  snapshot_ready, bridge_status, recording_state, camera_ip, camera_video, camera_lan,
                                  stream_restarted
```

#### 5.5.3 WebRTC Player

Per-camera page embeds go2rtc's `video-rtc.js` custom element:

```html
<video-rtc src="http://BRIDGE_HOST:1984/api/webrtc?src=front_door"></video-rtc>
```

If `BRIDGE_IP` is set, the `src` attribute uses that host instead of `localhost`.
This is the only reason go2rtc port 1984 needs to be accessible to the browser — the bridge WebUI itself doesn't handle
WebRTC, it delegates to go2rtc.

End users interact only with port 5080. Port 1984 is also exposed in Docker for power users who want go2rtc's native
interface, but nothing in the normal flow requires it.

#### 5.5.4 Authentication

```go
type AuthMiddleware struct {
    enabled  bool
    username string
    passHash []byte   // bcrypt
    apiKey   string   // for Bearer token access
}
```

All routes except `/api/health` are behind auth when `BRIDGE_AUTH=true`.

When `SUPERVISOR_TOKEN` is set (Home Assistant add-on), a request that
has `X-Ingress-Path` and whose TCP peer is the Supervisor ingress gateway
`172.30.32.2` passes without credentials. The add-on uses
`host_network`, so any LAN client can send the header; the peer address
is the check.

Default password: derived from the username part of `WYZE_EMAIL` (same as current bridge behavior — backward
compatible).

#### 5.5.5 Stream Authentication (`STREAM_AUTH`)

`STREAM_AUTH=user:pass@cam1,cam2|user2:pass2` is parsed and translated into go2rtc path credentials in the generated
`go2rtc.yaml`. Our bridge WebUI still renders all cameras regardless of stream auth; the per-user restrictions apply at
the RTSP/WebRTC level.

#### 5.5.6 Server-Sent Events

```goat
GET /events → Content-Type: text/event-stream

Events:
  camera_state     data: {"name":"front_door","state":"streaming","quality":"hd"}
  camera_added     data: {"name":"backyard","model":"WYZE_CAKP2JFUS"}
  camera_removed   data: {"name":"backyard"}
  snapshot_ready   data: {"name":"front_door"}
  bridge_status    data: {"uptime":3600,"streaming":2,"total":2}
```

Browser JS subscribes to SSE and updates the grid without polling.
Heartbeat event every 30s to keep connections alive through proxies.

#### 5.5.7 M3U8 Generation

```text
#EXTM3U
#EXT-X-VERSION:3
#EXTINF:-1,Front Door
rtsp://192.168.1.50:8554/front_door
#EXTINF:-1,Backyard
rtsp://192.168.1.50:8554/backyard
```

Also generates an enhanced variant with `#EXT-X-STREAM-INF` for multi-quality (hd + sd streams if both configured).

### 5.6 Snapshot Manager (`internal/snapshot/`)

```go
type SnapshotConfig struct {
    Interval   time.Duration  // SNAPSHOT_INTERVAL seconds, 0=off
    Path       string         // dir template, default "/media/snapshots/{cam_name}/%Y/%m/%d"
    FileName   string         // filename template, default "%H-%M-%S"; .jpg appended
    Keep       time.Duration  // SNAPSHOT_KEEP, 0=never prune
    Cameras    []string       // SNAPSHOT_CAMERAS, empty=all
    Latitude   float64        // for sunrise/sunset
    Longitude  float64
    DoSunrise  bool
    DoSunset   bool
}
```

Snapshot acquisition: `GET http://127.0.0.1:1984/api/frame.jpeg?src={name}`.
The bridge never invokes FFmpeg itself, but go2rtc's JPEG endpoint uses FFmpeg internally to decode H.264 → JPEG, so the
container ships with `ffmpeg` installed.
Streaming protocols (RTSP/HLS/WebRTC) work without ffmpeg; only the snapshot endpoint depends on it.

Sunrise/sunset: `github.com/nathan-osman/go-sunrise` (pure Go, no CGO).
Compute next event, schedule one-shot timer, reschedule after firing.

Pruning goroutine runs every 5 min, removes files in `SNAPSHOT_PATH` older than `SNAPSHOT_KEEP`.
Publishes new JPEG to MQTT `{topic}/{cam}/thumbnail` after each successful snapshot.

### 5.7 Recording (`internal/recording/`)

Per-camera `ffmpeg` supervisor. Spawns one ffmpeg per recording-enabled
camera, pulling from our own loopback RTSP (`rtsp://127.0.0.1:8554/<cam>`),
running `-c copy -f segment -strftime 1` to write dated MP4 segments.

Started on the camera's `StateStreaming` transition from the state
machine callback in `wireCameraStateChanges`, stopped on any other
state. `Shutdown()` runs on bridge exit so segments close cleanly.
Each supervisor has an exponential backoff loop (2s → 60s) that
restarts ffmpeg if it exits for any reason other than our own cancel —
handles go2rtc not-yet-ready, transient I/O, camera flap.

#### 5.7.1 Configuration

```text
RECORD_ALL=true                               # or RECORD_<CAM>=true
RECORD_PATH=/media/recordings/{cam_name}/%Y/%m/%d
RECORD_FILE_NAME=%H-%M-%S                     # no extension; .mp4 appended
RECORD_LENGTH=60s                             # -segment_time
RECORD_KEEP=7d                                # retention; 0 = keep forever
```

Template variables in `RECORD_PATH` and `RECORD_FILE_NAME`:

- `{cam_name}`, `{CAM_NAME}` — normalized camera name
- `%Y`, `%m`, `%d`, `%H`, `%M`, `%S` — strftime
- `%s` — Unix epoch integer

**Constraint:** Combined path must contain either `%s` OR all six of
`%Y %m %d %H %M %S`. The builder validates this and auto-appends
`_%s` with a warning if violated.

**Timezone:** all strftime expansion is **UTC**. The bridge expands
tokens with `time.Now().UTC()` and pins ffmpeg's subprocess env to
`TZ=UTC` so its internal `-strftime 1` agrees. Two reasons: (1) no
DST spring-forward gaps or fall-back clashes in the directory tree;
(2) UTC paths compare correctly across timezone changes. UIs that
want local-time presentation get it for free — `time.Time` JSON
marshals in UTC emit the `Z` suffix and browsers `toLocaleString()`
it automatically.

#### 5.7.2 ffmpeg argv

```
ffmpeg -hide_banner -loglevel warning
       -rtsp_transport tcp
       -i rtsp://127.0.0.1:8554/<cam>
       -c:v copy -c:a aac -b:a 128k
       -f segment
       -segment_time <RECORD_LENGTH seconds>
       -reset_timestamps 1
       -strftime 1
       <expanded RECORD_PATH/RECORD_FILE_NAME>.mp4
```

Spawned with `TZ=UTC` in its environment.

- `-c:v copy` keeps video CPU near zero — no decode/re-encode.
- `-c:a aac -b:a 128k` transcodes audio. Wyze TUTK streams deliver
  PCM s16be which the mp4 muxer refuses under `-c copy`. AAC
  re-encode costs ~1% of a core per camera and leaves recordings
  playable everywhere.
- `-rtsp_transport tcp` avoids UDP-packet-loss on localhost (a real
  problem on the earlier Python pipeline).
- `-reset_timestamps 1` so each segment starts at t=0; clean seek
  tables.
- Stdout/stderr relay into zerolog at Debug as `c=record-ffmpeg`.

**Directory maintenance.** The segment muxer creates files but not
directory trees, and its own `-strftime 1` expansion happens inside
the muxer. The supervisor goroutine MkdirAlls today's AND tomorrow's
strftime-expanded directory before launching ffmpeg, then re-MkdirAlls
both every hour while ffmpeg runs (same goroutine, `select` on
`cmd.Wait()` + `time.Ticker`). Covers midnight rollovers without
dropping a segment.

#### 5.7.3 Recording pruning

Background goroutine, 15-min interval:

- Walk the `RECORD_PATH` prefix.
- Delete `.mp4` files older than `RECORD_KEEP`.
- Clean up empty directories left behind.
- Summary log (count, bytes freed) at Info.

### 5.9 Observability

The bridge exposes four cooperating surfaces for inspecting live
state. All share the same `MetricsSnapshot` struct so the numbers
match across formats.

#### 5.9.1 Issues Registry (`internal/issues/`)

Process-wide, goroutine-safe error registry. Subsystems Report
soft failures with a canonical dedup ID (`scope/camera/topic`);
repeats bump `LastSeen` + `Count` instead of piling up. Resolve(id)
clears an entry when the reporter verifies the failure went away.

Current consumers:

- `recording.Manager.RecordFileNameForCamera` — flags missing
  strftime tokens in `RECORD_PATH` / `RECORD_FILE_NAME` so bad
  templates show up on `/metrics` instead of just scrolling past in
  logs.

Future consumers plug in uniformly — any subsystem wanting visible
configuration/runtime failures holds a `*issues.Registry` and calls
Report.

#### 5.9.2 Metrics Page (`/metrics`)

One-flat-HTML dashboard, auto-refresh 10s. Sections:

- Issues panel (only shown when `Registry.Count() > 0`)
- Bridge summary: camera count, streaming count, error count,
  uptime, SSE client count
- Per-camera table: state pill, quality, audio, error count,
  recording indicator with session byte count
- Wyze cloud API call stats (`apiMetrics.EndpointStats`): per-
  endpoint count, errors, avg latency, last status
- Storage footprint: total + per-camera recording bytes, from the
  `StorageSampler` goroutine
- Recent events log: ring buffer of the last 200 state/record
  events

Same data backs `/api/metrics` (JSON).

#### 5.9.3 Prometheus Exposition (`/metrics.prom`)

Hand-rolled text format, no `client_golang` dep. All metric names
prefixed `wyze_bridge_`. Unauthenticated by default so standard
scrapers work without Basic-Auth secrets.

Key metrics:

- `wyze_bridge_uptime_seconds`
- `wyze_bridge_cameras_total` / `_streaming` / `_errored`
- `wyze_bridge_camera_error_count{camera,model,protocol,state}`
- `wyze_bridge_camera_recording{camera}`
- `wyze_bridge_camera_recording_bytes{camera}`
- `wyze_bridge_wyzeapi_calls_total{endpoint}`
- `wyze_bridge_wyzeapi_errors_total{endpoint}`
- `wyze_bridge_wyzeapi_latency_seconds{endpoint}`
- `wyze_bridge_recordings_bytes_total`
- `wyze_bridge_recordings_bytes{camera}`
- `wyze_bridge_issues_total`
- `wyze_bridge_sse_clients`
- `wyze_bridge_panics_recovered_total{process}` (`bridge`, `gwell-proxy`)
- `wyze_bridge_panics_recovered_by_goroutine_total{process,goroutine}`

#### 5.9.4 Health Endpoint (`/api/health`)

```json
{
  "status": "ok" | "degraded",
  "version": "4.7.0",
  "uptime": 3601,
  "config_errors": 0,
  "issues": []
}
```

`status` flips to `"degraded"` whenever the issues registry is
non-empty, which maps cleanly to a HA `binary_sensor` for "bridge
has problems." Always unauthenticated.

#### 5.9.5 Event Log (`internal/webui/eventlog.go`)

Fixed-size ring buffer (default 200) of `{time, kind, camera,
message}` records. In-memory only — state transitions are already
durable via MQTT `<cam>/state` topics + logs; a persisted log would
trade disk I/O for nothing users actually need.

Fed from `wireCameraStateChanges` (state flips) and
`recording.Manager.OnChange` (record start/stop). Rendered on
`/metrics` under a collapsible "Recent Events" section.

#### 5.9.6 Dashboard Generator (`/dashboard.yaml`)

Emits a ready-to-paste Home Assistant Lovelace dashboard that
references the MQTT discovery entities. One `glance` card for
bridge-wide status + one `picture-glance` per camera. Users get it
from the WebUI Settings page and paste it into a UI dashboard's raw
configuration editor. Nothing writes it to disk.

Entity IDs: in the add-on, the generator reads HA's entity registry
(`config/entity_registry/list` over `ws://supervisor/core/websocket`,
needs `homeassistant_api`) and maps each MQTT `unique_id` to its real
`entity_id`. Elsewhere, or for an entity not in the registry, it uses
`mqtt.EntityID`, the value discovery sends as `default_entity_id`.

HA stream cameras (`HA_STREAM_CAMERAS`, `internal/hacore`): an MQTT
camera has no stream source, so HA cannot play it. When a camera
enters `streaming`, the bridge runs HA's Generic Camera config flow
over the REST API (`/api/config/config_entries/flow`, user step with
`stream_source` only, then `confirmed_ok`). The flow has no unique_id,
so the MAC to entry ID map is kept in the state file
(`ha_stream_cameras`). HA names the entry and its device from the URL
host. Over the websocket API the bridge then gives them the name of
the MQTT camera's device (`wyze_<mac>`; `name_by_user`, else `name`,
else the Wyze nickname) plus ` (generic)`, and that device's area
(entity area, else device area). It renames the entity (unique_id =
entry ID) to `camera.wyze_<mac>_live` and sets no entity name, so the
entity shows the device name. For an existing entry it sets the
device name and area once per run. A device name or area that the
user set is kept. A failed flow is aborted and retried after 10
minutes. The bridge never deletes an entry. The dashboard uses the
live entity with `camera_view: live`.

### 5.8 Configuration (`internal/config/`)

#### 5.8.1 Complete Environment Variable Reference

```text
# ── Wyze Auth ────────────────────────────────────────────────────────────────
WYZE_EMAIL          string   Wyze account email
WYZE_PASSWORD       string   Wyze account password
WYZE_API_ID         string   API ID from developer.wyze.com  (REQUIRED)
WYZE_API_KEY        string   API Key from developer.wyze.com (REQUIRED)
WYZE_TOTP_KEY            string   TOTP seed for 2FA (optional)

# ── Network ──────────────────────────────────────────────────────────────────
BRIDGE_IP               string   Host IP for WebRTC ICE candidates
BRIDGE_PORT             int      WebUI port, default 5080
STUN_SERVER         string   default "stun:stun.l.google.com:19302"

# ── WebUI Auth ───────────────────────────────────────────────────────────────
BRIDGE_AUTH             bool     Enable WebUI auth, default false
BRIDGE_USERNAME         string   default "wyze"
BRIDGE_PASSWORD         string   default = username-part of WYZE_EMAIL
BRIDGE_API_TOKEN              string   Bearer token for REST API

# ── Stream Auth ──────────────────────────────────────────────────────────────
STREAM_AUTH         string   "user:pass@cam1,cam2|user2:pass2"

# ── MQTT ─────────────────────────────────────────────────────────────────────
MQTT_ENABLED        bool     default false
MQTT_HOST           string   broker hostname/IP
MQTT_PORT           int      default 1883
MQTT_USERNAME       string
MQTT_PASSWORD       string
MQTT_TOPIC          string   default "wyzebridge"
MQTT_DISCOVERY_TOPIC         string   HA discovery prefix, default "homeassistant"

# ── Camera Filtering ─────────────────────────────────────────────────────────
FILTER_NAMES        string   comma-separated camera names to include
FILTER_MODELS       string   comma-separated model strings to include
FILTER_MACS         string   comma-separated MACs to include
FILTER_BLOCKS       bool     invert: listed cameras are excluded

# ── Camera Defaults ───────────────────────────────────────────────────────────
QUALITY             string   "hd" | "sd", default "hd"
AUDIO               bool     default true; false adds audio=false to a TUTK camera's wyze:// URL and to a Gwell camera's source, and a Lake session does not subscribe to audio
SIREN_ENABLED       bool     allow the siren over REST, MQTT and the WebUI, default false
GARAGE_ENABLED      bool     allow the garage door controller (HL_CGDC) over REST, MQTT and the WebUI, default false
HA_STREAM_CAMERAS   bool     add-on only: a Generic Camera in HA per camera, with its RTSP stream, default false

# ── LAN IP resolution (TUTK cameras; see 5.3.1) ───────────────────────────────
LAN_IP_RESOLVE      bool     verify LAN IPs by MAC over ARP before go2rtc dials, default true
LAN_IP_SWEEP        bool     allow the last-resort ARP sweep of the local subnet, default true
LAN_IP_RECHECK      string   re-verify streaming cameras this often, "0" disables, default "2m"
TUTK_REMOTE         bool     connect to a TUTK camera on another network over the internet, default true

# ── Recording ────────────────────────────────────────────────────────────────
RECORD_ALL          bool     enable recording for all cameras
RECORD_PATH         string   dir template, default "/media/recordings/{cam_name}/%Y/%m/%d"
RECORD_FILE_NAME    string   filename template, default "%H-%M-%S"
RECORD_LENGTH       string   segment duration "60s"/"1h", default "60s"
RECORD_KEEP         string   auto-delete age "0s"(never)/"72h"/"7d", default "0s"
RECORD_{CAM_NAME}   bool     per-camera recording (uppercase, spaces→underscores)

# ── Snapshots ────────────────────────────────────────────────────────────────
SNAPSHOT_PATH       string   dir template, default "/media/snapshots/{cam_name}/%Y/%m/%d"
SNAPSHOT_FILE_NAME  string   filename template, default "%H-%M-%S"; .jpg auto-appended
SNAPSHOT_INTERVAL   int      interval seconds, 0=disabled
SNAPSHOT_KEEP       string   auto-delete age, default "0s"
SNAPSHOT_CAMERAS    string   comma-separated camera names, empty=all

# ── Sunrise/Sunset ───────────────────────────────────────────────────────────
LATITUDE            float    decimal degrees (for sunrise/sunset snapshots)
LONGITUDE           float    decimal degrees

# ── Camera env overrides (uppercase cam name, spaces→underscores) ─────────────
QUALITY_{CAM_NAME}  string   "hd" | "sd"
AUDIO_{CAM_NAME}    bool
RECORD_{CAM_NAME}   bool
STREAM_LINGER       duration TUTK and WebRTC (KVS) session time after the last viewer; 0 = end at once; default 30s
LAKE_LINGER         duration Lake session time after the last viewer; 0 = end at once; default 15s
GWELL_LINGER        duration Gwell P2P session time after the last viewer; 0 = end at once; default 45s
WEBRTC_PROFILE      string   KVS profile for WebRTC cameras, e.g. "2k"; "none" = no request; unset = the model's HDProfile at quality hd (HL_BC: "2k")
WEBRTC_PROFILE_{CAM_NAME}  string
RTSP_URL_{CAM_NAME}        string   rtsp:// or rtsps:// URL of the camera's own RTSP server, with the login; replaces the camera's video route while audio is on
ONVIF_PORT_{CAM_NAME}      int      a port of its own for one camera, at /onvif/device_service; {CAM_NAME}_SUB for its substream
SUBSTREAM_WIDTH     int      adds <cam>_sub, transcoded by go2rtc's ffmpeg to this width on demand; 0 = off
SUBSTREAM_WIDTH_{CAM_NAME} int      per camera; 0 = no substream for this camera
SUBSTREAM_CODEC     string   h264 adds <cam>_sub, transcoded to H.264 in full size on demand, when SUBSTREAM_WIDTH is 0; empty or none = off
SUBSTREAM_CODEC_{CAM_NAME} string   per camera; h264 wins over the global SUBSTREAM_WIDTH; none = off for this camera
SUBSTREAM           bool     adds <cam>_sub from the SD channel (TUTK) or the main stream (WebRTC: a copy, or a 640 transcode when it has a profile; Lake: a 640 transcode) when there is no width and no codec; default false
SUBSTREAM_{CAM_NAME} bool    per camera
SPLIT_LENSES        bool     adds <cam>_lens1 and <cam>_lens2 for a camera with StackedLenses; default true
SPLIT_LENSES_{CAM_NAME} bool per camera
AUTO_WAKE_{CAM_NAME} bool    the dashboard and the interval snapshots can start the camera's video; default false on a model with Battery, true on the others
PTZ_INVERT_{CAM_NAME} string "yes" | "no" | "follow" (the camera's flip settings); default follow on HL_PAN3, no on the others

# ── ONVIF (see 5.10) ─────────────────────────────────────────────────────────
ONVIF_ENABLED       bool     one ONVIF device per camera, default false
ONVIF_PORT          int      port for all cameras, at /onvif/<cam_name>/, default 8600
ONVIF_CAMERA_PORTS  bool     a port of its own above ONVIF_PORT for each device, default false
ONVIF_DISCOVERY     bool     WS-Discovery on UDP 3702, default true
ONVIF_USERNAME      string   empty = first STREAM_AUTH user, else BRIDGE_USERNAME when BRIDGE_AUTH, else no auth
ONVIF_PASSWORD      string

# ── Paths ────────────────────────────────────────────────────────────────────
STATE_DIR           string   state/config dir, default "/config"

# ── Debugging ────────────────────────────────────────────────────────────────
LOG_LEVEL           string   "trace"|"debug"|"info"|"warn"|"error", default "info"
FORCE_IOTC_DETAIL   bool     verbose TUTK tracing (sets go2rtc debug + our trace)
```

#### 5.8.2 Docker Secrets

If any credential env var is unset, the loader checks `/run/secrets/{VAR_NAME}` (case-insensitive).
Supported: `WYZE_EMAIL`, `WYZE_PASSWORD`, `WYZE_API_ID`, `WYZE_API_KEY`, `MQTT_PASSWORD`, `BRIDGE_PASSWORD`.

#### 5.8.3 config.yml (HA Add-on)

Retained for Home Assistant add-on users.
Env vars take precedence. The options and the quality saved on a camera's page take precedence over both.

```yaml
WYZE_EMAIL: user@example.com
WYZE_API_ID: "your-id"
WYZE_API_KEY: "your-key"
MQTT_HOST: core-mosquitto
MQTT_ENABLED: true
MQTT_DISCOVERY_TOPIC: homeassistant
LATITUDE: 38.6270
LONGITUDE: -90.1994
RECORD_ALL: false
SNAPSHOT_INTERVAL: 0
CAM_OPTIONS:
  - CAM_NAME: front-door
    RECORD: true
    QUALITY: hd
  - CAM_NAME: backyard
    AUDIO: false
```

### 5.10 ONVIF (`internal/onvif/`)

Off by default (`ONVIF_ENABLED`). Each camera is one ONVIF device, so a
client that takes one camera per device sees every camera. `cmd/wyze-bridge/onvif.go` wires it.

| Item | Value |
| ---- | ----- |
| Address | All cameras on `ONVIF_PORT` at `/onvif/<cam_name or MAC>/<service>`; XAddrs carry the path. `ONVIF_PORT_<CAM>` adds a port of its own at `/onvif/<service>`, for clients that ignore the path; then the XAddrs point there. `ONVIF_CAMERA_PORTS` does that for each device: the first free port above `ONVIF_PORT` (a range of 200), saved by MAC in the state file (`onvif_ports`), because an NVR keeps the address. The Settings page can change it (`Server.SetPort`). It is off by default: with Docker port mapping, an XAddr on a port that is not published does not work. A busy own port leaves the camera on the shared port. |
| Substream | A camera with a substream has a second device, `<cam>_sub`, with the same rules (`ONVIF_PORT_<CAM>_SUB`). A profile on the main device is not enough: UniFi Protect takes any profile of a device. It has its own UUID, serial number and MAC: `SubMAC` flips the locally administered bit. Pan/tilt goes to the camera, and is off when the substream is the SD channel of a TUTK camera, which does not open the main session. |
| Lens | Each lens stream is a device, `<cam>_lens1` and `<cam>_lens2`, with its own UUID, serial number and MAC (`LensMAC`). Pan/tilt goes to the camera. |
| UniFi Protect | It knows a camera by the network (ARP) MAC of its IP address and ignores the MAC of `GetNetworkInterfaces`. One bridge address is one camera there: a second device, also on another port, replaces the first. A camera adopted from its list of found cameras changes between our devices, so the docs tell users to add the camera by its port. More cameras need an IP address and a MAC each (macvlan). |
| Services | Device (ver10), Media (ver10), Media2 (ver20), DeviceIO (ver10), PTZ (ver20, pan cameras on TUTK, Lake or Gwell). Dispatch is by the namespace of the body element, so any service path works. |
| Identity | UUID v5 of the MAC; serial number and `GetNetworkInterfaces` HwAddress are the MAC. |
| Audio | With the audio on, the profile has an audio source and encoder, and DeviceIO (ver10) lists the microphone. `Camera.AudioCodec` is the sound track that the health poll saw at the last connection; before that it is G.711. `ParseAudio` gives none for Opus and PCM. Before the first connection of a Gwell camera it is AAC at 16 kHz. |
| Profile | One profile, `main`. Stream URI is go2rtc RTSP; snapshot URI is go2rtc `/api/frame.jpeg`. Resolution is nominal: 1920x1080 HD, 640x360 SD. |
| Host in URIs | The host the client dialed; in a ProbeMatch, the local address on the route to the client. Not `BRIDGE_IP`: it can be a public name for remote WebRTC viewers, and ONVIF is for the LAN |
| Stream URI user | `go2rtcmgr.RTSPCreds` gives the RTSP user (one `STREAM_AUTH` entry, no camera list). When it is also the ONVIF user, the URI carries it (`rtsp://user:pass@host`), for clients such as UniFi Protect that do not send it to RTSP. The caller already authenticated with it. Never with an external go2rtc. |
| Auth | WS-Security UsernameToken (digest or text) or HTTP Basic. The ONVIF core pre-auth operations (`GetSystemDateAndTime`, `GetCapabilities`, `GetServices`, `GetServiceCapabilities`, `GetHostname`, `GetWsdlUrl`) need none. |
| PTZ | Through `wyzectl` to go2rtc's `/api/wyze/*`. ContinuousMove takes the larger velocity axis and speed 1-9, and stops after its Timeout (default 5 s). A `mover` for each camera sends the commands one at a time and drops a move that a newer command replaces. It does not depend on the client's connection. It tries a stop up to 3 times, and sends one after a move that failed, because the camera can have started. For each client of `wyzectl`, a stop goes out 3 times in 400 ms (`motor.go`), because it is one packet with no reply; a newer motor command ends that. Directions follow the picture (`wyzectl.Swap`, `PTZ_INVERT_<CAM>`). Generic space x = -1 is full left (Wyze horizontal 359), y = 1 is full up (Wyze vertical 0). No presets. A Lake camera goes to `lake.Remote` and a Gwell camera to gwell-proxy; they report no position, so AbsoluteMove and GetStatus give a fault. RelativeMove is then one step (`PTZ.Step`) on the axis that turns more, up to about 30 degrees on Gwell and 90 on Lake. |
| WS-Discovery | UDP 3702 on 239.255.255.250. One ProbeMatch per device for an ONVIF probe, Hello when a device comes up, Bye when it goes. Needs host networking. |
| Sync | The device list follows the camera manager every 15 s. |

---

## 6. Logging

All logging uses `github.com/rs/zerolog`.

```go
// main.go: root logger initialization
output := zerolog.ConsoleWriter{Out: os.Stdout, TimeFormat: time.RFC3339}
if !isatty.IsTerminal(os.Stdout.Fd()) {
    // JSON in production (Docker, not a TTY)
    log.Logger = zerolog.New(os.Stdout).With().Timestamp().Logger()
} else {
    // Human-readable when running standalone / in dev
    log.Logger = zerolog.New(output).With().Timestamp().Logger()
}
zerolog.SetGlobalLevel(cfg.LogLevel)  // from LOG_LEVEL env var
```

Component sub-loggers:

```go
cameraLog  := log.With().Str("c", "camera").Logger()
apiLog     := log.With().Str("c", "wyzeapi").Logger()
mqttLog    := log.With().Str("c", "mqtt").Logger()
go2rtcLog  := log.With().Str("c", "go2rtc").Logger()
webuiLog   := log.With().Str("c", "webui").Logger()
```

go2rtc stdout/stderr re-emitted through `go2rtcLog`:

- `[DEBUG]` lines → `Trace()`
- `[INFO]` lines → `Debug()`
- `[WARN]` lines → `Warn()`
- `[ERROR]` lines → `Error()`

Camera-specific log lines include `Str("cam", name)` for easy filtering.

`FORCE_IOTC_DETAIL=true` sets `zerolog.GlobalLevel = TraceLevel`, sets go2rtc's log level to `debug`, and passes
`verbose=true` in the go2rtc stream URLs.
`LOG_LEVEL` alone leaves go2rtc at `warn`.

---

## 7. Module Structure

```ascii
cmd/
├── wyze-bridge/               main binary — DI wiring, signal handling, shutdown
└── gwell-proxy/               OG Gwell P2P sidecar binary

internal/
├── wyzeapi/                   Wyze cloud API: auth, discovery, commands, Mars,
│                              /v4/camera/get_streams (WebRTC bootstrap), Lake sessions
├── lake/                      Agora gateway session of a Lake camera (4.5)
├── go2rtcmgr/                 go2rtc subprocess + HTTP API client
├── camera/                    Camera state machine, discovery loop, streamSourceFor routing
├── mqtt/                      Broker connection, HA discovery, command subscription
├── webui/                     net/http server, REST API, SSE, embedded UI,
│                              /internal/wyze shims (gwell-proxy, WebRTC and Lake signaling)
├── snapshot/                  Periodic + sunrise/sunset capture, pruning
├── recording/                 Per-camera ffmpeg supervisor, segment pruning
├── webhooks/                  HTTP POST on camera state change and camera event
├── safe/                      Panic guards for goroutines and HTTP handlers (4.2.1)
├── config/                    Env / YAML / secrets → Config struct
└── gwell/
    ├── upstream/              Vendored github.com/wlatic/hacky-wyze-gwell
    │                          (separate Go module — protocol code only used
    │                          by cmd/gwell-proxy; not linked into wyze-bridge)
    └── (producer glue)

docker/Dockerfile              3-stage Alpine build, multi-arch via TARGETARCH
home_assistant/                HA add-on repo (two channels)
├── wyze_bridge/               stable add-on (from `main`, semver-tagged)
└── wyze_bridge_edge/          edge add-on (from `dev`, rolling)
repository.yaml                HA add-on store manifest
docker-compose.sample.yml
docker-compose.tailscale.yml
docker-compose.ovpn.yml
cycle.sh                       local dev loop (tests → build → run with .env.dev)

DOCS/
├── DESIGN.md                  this document
├── CAMERA_MODEL_TEST.md       user-facing camera-support test recipe
└── GWELL_RELAY_HANDOFF.md     historical — GW_BE1 investigation archive

MIGRATION.md                   user-facing 3.x → 4.x guide
README.md                      landing page
```

---

## 8. Dockerfile

Three-stage Alpine build: compile the `IDisposable/go2rtc` fork
(`GO2RTC_REF`) plus `video-rtc.js`, build our two Go binaries
(`wyze-bridge`, `gwell-proxy`), then assemble a runtime image with
ffmpeg bundled. Multi-arch (`amd64`, `arm64`): the Go stages run on the
build host's platform and cross-compile for `TARGETARCH`. Only the
runtime stage needs an emulator for a foreign platform.
`GO2RTC_REF` in `docker/Dockerfile` is the commit for release builds.
Edge and beta builds, `cycle.sh` and the devcontainer use the head of
the fork's `edge` branch. See `docker/Dockerfile` for the current
recipe.

Volumes: `/config` (state file, generated go2rtc.yaml, gwell token
cache), `/media` (snapshots + recordings). HA add-on re-roots `/media`
under `/media/wyze_bridge/` in its `run.sh`.

## 9. Go dependencies

Kept deliberately minimal:

- `github.com/rs/zerolog` — logging
- `github.com/eclipse/paho.mqtt.golang` — MQTT client
- `github.com/nathan-osman/go-sunrise` — sunrise/sunset math for snapshots
- `gopkg.in/yaml.v3` — `config.yml` parsing and go2rtc YAML generation
- `github.com/mattn/go-isatty` — TTY detection to pick log format

No web framework, no ORM. `net/http` stdlib for the WebUI. Everything
else is orchestration and I/O. The vendored Gwell protocol code in
`internal/gwell/upstream/` is a separate Go module with its own
dependency graph; nothing outside `cmd/gwell-proxy` links it.

---

## 10. Ports Summary

| Port | Protocol | Purpose | Configurable | Exposed to users? |
| ------ | ---------- | --------- | ------------ | ------------------- |
| 5080 | TCP | Bridge WebUI, REST API, HLS (`/hls/<cam>.m3u8`) | `BRIDGE_PORT` | Yes (primary) |
| 1984 | TCP | go2rtc API, native WebUI, WebRTC signaling | `GO2RTC_API_PORT` | Optional (power users) |
| 8554 | TCP | RTSP streaming | `GO2RTC_RTSP_PORT` | Yes |
| 8889 | TCP and UDP | WebRTC media | `GO2RTC_WEBRTC_PORT` | Yes (needed for in-browser player) |
| 8600 | TCP | ONVIF (`ONVIF_ENABLED`) | `ONVIF_PORT` | When enabled |
| 3702 | UDP | ONVIF WS-Discovery (`ONVIF_ENABLED`) | No | When enabled; host networking only |
| 5081 | TCP | gwell-proxy, loopback only | `GWELL_PORT` | No |

---

## 11. Known Risks

### 11.1 go2rtc API stability

Release builds use the commit in `docker/Dockerfile` (`GO2RTC_REF`).
Edge and local builds use the head of the fork's `edge` branch, so they
get a change first. When you bump the commit, test streaming plus one
TUTK control command.

### 11.2 Wyze cloud API changes

State file caches P2P params so streaming survives short cloud
outages. `ENR` decode + the `/v4/camera/get_streams` signaling
bootstrap are the most likely breakage points; both are isolated
(`internal/wyzeapi/cameras.go`, `internal/webui/shim_kvs.go`).

### 11.3 go2rtc HLS-from-TUTK stops after ~1 second

Upstream bug in `pkg/tutk/frame.go`'s `FrameHandler.handleVideo`: on
a `FrameNo` mismatch the function re-seeds state with `waitSeq=0`,
then the `PktIdx != waitSeq` check fails for any mid-frame packet and
calls `cs.reset()` which clobbers `frameNo`, returns — every
subsequent continuation packet re-enters the same doomed path. RTSP
is unaffected (frame-passthrough); only HLS's fMP4 segment assembly
falls off the cliff.

Reported upstream as [Issue #2215](https://github.com/AlexxIT/go2rtc/pull/2215);
fix [PR #2217](https://github.com/AlexxIT/go2rtc/pull/2217) submitted.

**Workaround:** the WebUI player uses WebRTC/MSE via `/ws?src=...`
(unaffected). RTSP and snapshots also work. HLS URLs are still
displayed for external-player compatibility but shouldn't be
recommended until the upstream fix lands. The `[OOO]` log spam from
the broken path is demoted to trace level by `emitLogLine` in
`internal/go2rtcmgr/manager.go` so it doesn't drown the bridge log.

---

## Appendix A: go2rtc Stream URL Reference

```text
wyze://[IP]?uid=[P2P_ID]&enr=[ENR]&mac=[MAC]&model=[MODEL]&subtype=[hd|sd]&dtls=[true|false]
```

| Param | Source | Notes |
| ------- | -------- | ------- |
| `IP` | `device.ip` from Wyze API | LAN IP only |
| `uid` | `device.p2p_id` | 20-char P2P identifier |
| `enr` | `device.enr` XOR-decoded | DTLS encryption key |
| `mac` | `device.mac` | Uppercase, no separators |
| `model` | `device.product_model` | e.g. `WYZE_CAKP2JFUS` |
| `subtype` | `hd` or `sd` | Quality selection |
| `dtls` | `device.dtls` | `false`: plain TUTK (V1, V2, Pan v1) |
| `audio` | `AUDIO`, `AUDIO_<CAM>` | Only `false` is sent: no audio track, no intercom |
| `sweep` | `ModelSpec.PortSweep` (`HL_CFL2`), `MODEL_OVERRIDES` `port_sweep` | `true`: when discovery on UDP 32761 times out, go2rtc sweeps ports 1024-65535 for the camera's own port (at most 60 s), keeps it for later dials, and waits 10 min after a sweep that finds nothing |
| `verbose` | `FORCE_IOTC_DETAIL` | `true`: go2rtc logs the TUTK handshake |

---

## Appendix B: go2rtc HTTP API Reference

All on `http://127.0.0.1:1984` (loopback; the bridge is the only
client and the Docker image doesn't expose the port publicly).

| Method | Path | Purpose |
| ------ | ---- | ------- |
| `GET`    | `/api/streams` | List streams + producer/consumer status |
| `PUT`    | `/api/streams?name={n}&src={url}` | Create or replace a stream. |
| `PATCH`  | `/api/streams?name={n}&src={url}` | Append an additional source to an existing stream |
| `DELETE` | `/api/streams?name={n}` | Remove a stream |
| `GET`    | `/api/streams?src={n}` | Probe / detail for one stream |
| `GET`    | `/api/frame.jpeg?src={n}` | Snapshot JPEG |
| `GET`    | `/api/stream.m3u8?src={n}` | HLS manifest (see §11.3 caveat for TUTK sources) |
| `GET`    | `/api/config` | Current running config (for verification) |

---
