# Migration Guide: Python Bridge → Go Rewrite

This guide is for existing `docker-wyze-bridge` users upgrading from the Python-based bridge to the Go rewrite.

## Quick Start

1. Read [Breaking Changes](#breaking-changes) first.
   Many environment variables have new names, and the bridge ignores the old names.
   See [Env Variable Renames](#changed-env-variable-renames-40-reorg).
   At startup, the bridge logs a warning for each old name that is set.
2. Change the image. The `latest` tag is the Go bridge:

```yaml
image: idisposablegithub365/wyze-bridge:latest
```

## What Works the Same

- **Wyze credentials:** `WYZE_EMAIL`, `WYZE_PASSWORD`
- **API credentials:** `API_ID` and `API_KEY` still work (new names: `WYZE_API_ID`, `WYZE_API_KEY`)
- **MQTT:** `MQTT_HOST`, `MQTT_PORT`, `MQTT_USERNAME`, `MQTT_PASSWORD`, `MQTT_TOPIC`.
  `MQTT_DTOPIC` is now `MQTT_DISCOVERY_TOPIC`.
- **Home Assistant MQTT discovery:** the same entity types (camera, quality select, audio switch, night vision select)
- **Camera filtering:** `FILTER_NAMES`, `FILTER_MODELS`, `FILTER_MACS`, `FILTER_BLOCKS`
- **Per-camera overrides:** `QUALITY_{CAM_NAME}`, `AUDIO_{CAM_NAME}`, `RECORD_{CAM_NAME}`
- **Recording:** `RECORD_ALL`, `RECORD_PATH`, `RECORD_FILE_NAME`, `RECORD_LENGTH`, `RECORD_KEEP`
- **Snapshots:** `SNAPSHOT_CAMERAS`, `SNAPSHOT_KEEP`.
  `SNAPSHOT_INT` is now `SNAPSHOT_INTERVAL`, `IMG_DIR` is now `SNAPSHOT_PATH`, and `SNAPSHOT_FORMAT` is removed.
- **WebUI auth:** now `BRIDGE_AUTH`, `BRIDGE_USERNAME`, `BRIDGE_PASSWORD`.
  The old `WB_*` names are ignored, so the WebUI has no auth until you rename them.
- **Network:** `WB_IP` is now `BRIDGE_IP`, which WebRTC still needs.
- **Logging:** `LOG_LEVEL`
- **Docker secrets:** `/run/secrets/{VAR_NAME}`
- **HA add-on YAML:** `config.yml` with `CAM_OPTIONS`
- **Ports:** 5080 (WebUI, changed from 5000 to avoid Frigate conflict), 8554 (RTSP), 8889 TCP and UDP (WebRTC media).
  HLS is on 5080 at `/hls/<camera_name>.m3u8`

## What's New

| Feature | Details |
| --------- | --------- |
| **Port 1984** | go2rtc native UI. Optional — power users can access go2rtc directly. The bridge WebUI at port 5080 is the primary interface. |
| **Faster startup** | No pip install, no ffmpeg probe chain. Cold start ~15-20s. |
| **JSON state file** | Auth and camera data persisted to `$STATE_DIR/wyze-bridge.state.json` instead of pickle files. Survives restarts. |
| **SSE real-time updates** | WebUI updates via Server-Sent Events instead of polling. |
| **MFA/TOTP support** | Set `WYZE_TOTP_KEY` to your authenticator app's secret for 2FA login. |
| **Gwell / WebRTC support** | OG-family Gwell cameras (GW_GC1/GC2) + Doorbell lineage (GW_BE1 / GW_DBD) now work end-to-end. See [Gwell Cameras Now Supported](#new-gwell-cameras-now-supported). |
| **Record start/stop in the UI** | Every camera card has a record button. Click starts per-camera `ffmpeg -f segment`; click again stops it. Also flipped via MQTT or `POST /api/cameras/<name>/record`. |
| **Observability surfaces** | `/metrics` HTML dashboard, `/metrics.prom` Prometheus exposition, `/api/metrics` JSON, expanded `/api/health`, auto-generated `/dashboard.yaml` for Home Assistant. |
| **WebUI restyle (4.7)** | Same pages, cleaner look: light/dark (follows the OS, ◐ to override), header chips for cameras / live / no video / ignored, a filter box, 16:9 tiles with meaningful badge colours, consistent action buttons, tidier detail page. No new dependencies; everything is still embedded. |
| **Honest video status (4.7)** | A second badge on every card: `live` / `idle` / `no video`, from go2rtc's producer byte counters and its `stream=` warnings. The last go2rtc error shows on the detail page and in `/api/cameras` (`video`, `last_video`, `last_error`, `last_error_at`); a TUTK `discovery timeout` triggers an immediate LAN IP recheck. |
| **Dead streams come back by themselves (4.7)** | A camera whose dial failed, or that something has been pulling for a couple of minutes with nothing coming back, gets its stream put back automatically (backing off from 30s to 10 min while it keeps failing; a camera nobody is pulling is left alone). Failed dials count in `error_count` even when go2rtc reports them against a dashboard panel's copy of the stream or a snapshot, the `streaming` badge turns amber while no video is arriving, and `/api/cameras` carries `stream_ok`. |
| **Arrange and lock tiles (4.7)** | Drag the ⠿ handle to put the dashboard in the order you want, rotate a sideways camera's picture with ⟳, then lock it. Saved in the state file (`GET`/`PUT /api/layout`) so your phone and desktop agree. |
| **Network box on the detail page (4.7)** | Says what the Wyze cloud reported, how and when the bridge verified the camera's address (cloud address, last known, neighbor cache or LAN sweep), how many sweeps in a row missed it, and which resolver engine is running. Same data in `/api/cameras` (`lan_ip_source`, `lan_ip_verified_at`, `lan_sweep_misses`). |
| **Camera rules on a Settings page (4.7)** | Network scope (any address, or local subnets only so another house's cameras are skipped by address), extra CIDRs, and name (`*` wildcard) / MAC / model lists in block or allow mode. Saved in the state file, applied right away, excluded cameras listed with the reason. The `FILTER_*` env vars still run first. `GET`/`PUT /api/settings`, `GET /api/excluded`. |
| **Pinned LAN address (4.7)** | For a camera ARP can't reach: type its address in the detail page's Network box and Pin it. Beats the cloud and the resolver, kept by MAC in the state file, TUTK cameras only. `POST /api/cameras/{name}/pin`. |
| **Camera controls on the detail page (4.7)** | Flip horizontal / vertical, night vision auto / on / off and a reboot button, sent through the Wyze cloud like the MQTT `set` topics and mirrored to MQTT so Home Assistant agrees. `POST /api/cameras/{name}/property`, `POST /api/cameras/{name}/reboot`. |
| **Ignore list in the WebUI (4.7)** | Each camera card has a 🚫 button; ignored cameras are dropped from go2rtc, hidden, never retried, remembered by MAC in the state file, and restorable from a strip at the bottom of the dashboard. A card whose camera two LAN sweeps in a row couldn't hear shows a "Not on this LAN?" note with the same button. `GET /api/ignored`, `POST /api/cameras/{name}/ignore`, `POST /api/ignored/{mac}/restore`. |
| **MQTT metric topics** | Bridge-wide gauges at `<topic>/bridge/*` (uptime, camera counts, config errors, recordings size) + per-camera `<topic>/<cam>/recording`. All auto-created via HA discovery. See [DOCS/MQTT_SPEC.md](DOCS/MQTT_SPEC.md) for complete details |

## Breaking Changes

### Changed: MQTT Values and Discovery (5.15.0)

**Values.** Each on/off state topic now has `on` and `off`.
Change each program that reads one of these topics directly.
Home Assistant entities from MQTT discovery need no change.

| State topic | Before | Now |
|---|---|---|
| `irled`, `status_light`, `motion_detection`, `motion_tagging`, `notifications` | `1` on, `2` off | `on` / `off` |
| `hor_flip`, `ver_flip` | `2` flipped, `1` normal | `on` / `off` |
| `audio` | `true` / `false` | `on` / `off` |
| `recording`, `stream_ok` | `ON` / `OFF` | `on` / `off` |

The commands take the old and the new values.
The reply of `POST /api/cameras/{name}/property` has the new values too.

**Home Assistant 2024.11 or newer** is necessary for MQTT discovery. Update Home Assistant before the bridge.

**Discovery.** The bridge sends one discovery message for each device.
At the first start, it moves the entities: they keep their IDs, their history and your changes.

- The names have no camera name, because Home Assistant shows the device name.
- Settings are in the **Configuration** part of the device page, and health values are in **Diagnostic**. Home Assistant
  does not put these on automatic dashboards.
- For a new camera, the Bitrate, FPS, Take Photo, Wi-Fi Signal and RSSI entities are off. Turn them on in Home
  Assistant. Entities that you have now stay on.
- If the broker has an access list, the MQTT user of the bridge needs read access to `homeassistant/+/+/config` and
  `homeassistant/status`, and write access to `homeassistant/device/+/config`.

**To go back to 5.14:** stop the bridge, delete the retained topics `homeassistant/device/wyze_<MAC>/config` and
`homeassistant/device/wyze_bridge/config` (MQTT Explorer can do this), then start the old version.
Home Assistant then makes the entities again, and your changes to them can be lost.

### Changed: Remote P2P

A TUTK camera on a different network connects over the internet (5.9.0, `TUTK_REMOTE`).
There is no relay, so some routers do not permit the connection.
Gwell P2P cameras must be on the same network as the bridge.

**If the camera does not connect:** Use a VPN (Tailscale, WireGuard, OpenVPN).
Sample compose files for Tailscale and OpenVPN are provided.

### Removed: `MTX_*` Environment Variables

MediaMTX has been replaced by go2rtc. All `MTX_*` variables are silently ignored. go2rtc's streaming configuration is
managed automatically.

### Removed: `ON_DEMAND` Environment Variable

All cameras are connected eagerly at startup.
The `ON_DEMAND` env var is ignored. This is faster and more reliable — cameras are immediately available when you open a
stream.

### Removed: Unraid Template

The Unraid community app template (`unraid/wyze-bridge.xml`) is no longer maintained.
Use the standard Docker Compose setup or install manually via Unraid's Docker UI.

### Removed: FFmpeg-based Features

The bridge no longer invokes FFmpeg directly.
Features that depended on bridge-controlled FFmpeg subprocesses (custom transcoding, audio re-encoding, RTSP firmware
proxy, FFmpeg flag overrides) are not available. go2rtc handles codec negotiation natively and uses its own bundled
ffmpeg only for the JPEG snapshot endpoint (`/api/frame.jpeg`).

Ignored vars: `FFMPEG_CMD`, `FFMPEG_FLAGS`, `FFMPEG_LOGLEVEL`, `AUDIO_CODEC`, `AUDIO_FILTER`, `H264_ENC`,
`FORCE_ENCODE`.

### Changed: `STREAM_AUTH` Behavior

The Python bridge supported per-camera stream credentials:

```bash
STREAM_AUTH=user1:pass1@cam1,cam2|user2:pass2@cam3
```

The Go rewrite supports **global stream credentials only**:

```bash
STREAM_AUTH=user:pass
```

go2rtc's RTSP server uses a single username/password for all streams.
Per-camera credential scoping is not supported.
If you set a multi-user `STREAM_AUTH`, only the first user's credentials are applied globally.

When `GO2RTC_API_USERNAME` and `GO2RTC_API_PASSWORD` are not set, the first `STREAM_AUTH` user also protects the go2rtc
API on port 1984. Clients on loopback need no credentials.
A client on another host that uses port 1984, for example Frigate, must send them.

**Workaround:** Use your reverse proxy (nginx, Traefik) for per-path access control if needed.

### Changed: Camera names

The Python bridge replaced spaces in camera names with a hyphen (`-`); the Go bridge replaces them with an underscore
(`_`). So camera `Front Door` is now published at `rtsp://…/front_door` (not `front-door`).
Adjust anything that hard-codes the old URL — Frigate `cameras.*.ffmpeg.inputs.path`, Home Assistant `camera:` platform
entries, Lovelace dashboards, Node-RED nodes, and any browser bookmarks.

### Changed: Substreams

`SUBSTREAM=true` and `SUBSTREAM_<CAM>` work again, at `<cam>_sub` (not `<cam>-sub`).
For a TUTK camera the stream is its SD channel at 360p; for a WebRTC camera it is a copy of the main stream, or a 640
transcode when the main stream asks for a profile.
`SUB_QUALITY` and `SUB_RECORD` are ignored.
The old firmware check is gone: if the main stream drops to SD, turn `SUBSTREAM` off for that camera.
`SUBSTREAM_WIDTH` is new: a transcoded substream for any camera, WebRTC and Gwell too.
See the README.

### Changed: WebUI Appearance

The WebUI is a complete rewrite — dark theme, grid layout, WebRTC player via go2rtc.
The URL structure is similar, but the default port moved from 5000 to **5080** (to avoid conflicting with Frigate,
AirPlay, and Flask's dev default), and the look and feel is different.
Override with `BRIDGE_PORT` if you need 5000 back.

### Changed: Env Variable Renames (4.0 reorg)

4.0 reorganizes the env-var namespace for clarity.
Names are grouped by subsystem (Wyze / Bridge / Camera / Snapshot / Record / MQTT / Filter / Location / …) and the HA
addon schema is nested under those same groups (Configuration tab shows collapsible sections).
**No aliases** — old names are ignored; update your docker-compose / env file.
At startup, the bridge logs a warning for each old name that is set.

| Old (3.x) | New (4.0) | Notes |
| ----------- | ----------- | ------- |
| `TOTP_KEY` | `WYZE_TOTP_KEY` | grouped with Wyze creds |
| `WB_IP` | `BRIDGE_IP` | bridge HTTP server group |
| `WB_PORT` | `BRIDGE_PORT` | same |
| `WB_AUTH` | `BRIDGE_AUTH` | same |
| `WB_USERNAME` | `BRIDGE_USERNAME` | same |
| `WB_PASSWORD` | `BRIDGE_PASSWORD` | same |
| `WB_API` | `BRIDGE_API_TOKEN` | "api" was ambiguous; now clearly a bearer token |
| `IMG_DIR` | `SNAPSHOT_PATH` | parallels `RECORD_PATH` |
| `SNAPSHOT_INT` | `SNAPSHOT_INTERVAL` | "INT" was cryptic |
| `SNAPSHOT_FORMAT` | **removed** | split into `SNAPSHOT_PATH` + `SNAPSHOT_FILE_NAME` |
| `MQTT_DTOPIC` | `MQTT_DISCOVERY_TOPIC` | "DTOPIC" was opaque |

Unchanged: `WYZE_EMAIL`/`PASSWORD`/`API_ID`/`API_KEY`, `STREAM_AUTH`, `QUALITY`, `AUDIO`, all `MQTT_*` (except DTOPIC),
`FILTER_*`, all `RECORD_*`, `LATITUDE`/`LONGITUDE`, `WEBHOOK_URLS`, `LOG_LEVEL`, `FORCE_IOTC_DETAIL`, `STATE_DIR`,
`STUN_SERVER`, `GWELL_*`. Per-camera overrides (`QUALITY_<CAM>`, `AUDIO_<CAM>`, `RECORD_<CAM>`) also unchanged.

### External go2rtc Mode

Set `GO2RTC_URL=http://host:1984` (or `bridge.go2rtc_url` in the HA addon) to have the bridge feed into an existing
go2rtc instance — useful when you're already running go2rtc for Frigate, Scrypted, or another consumer and don't want
two copies fighting. When set:

- The bridge **does not spawn** its own go2rtc subprocess.
- The bridge **does not write** a `go2rtc.yaml`.
- The remote go2rtc must be a build of the bridge's go2rtc fork (`IDisposable/go2rtc`).
  The go2rtc in Frigate plays only the TUTK cameras that use DTLS.
  Older cameras fail there with `wyze: only DTLS cameras are supported`, and the camera settings do not work.
  For Frigate, the simplest way is to leave `GO2RTC_URL` empty and use the bridge's RTSP URLs as the camera inputs.
  To run the fork in Frigate instead:
  1. Copy the binary from the bridge image that you run into Frigate's `/config` folder, with the name `go2rtc`:
     `docker run --rm --entrypoint cat idisposablegithub365/wyze-bridge:latest /usr/local/bin/go2rtc > <frigate config>/go2rtc`
  2. Make it executable for all users: `chmod 755 <frigate config>/go2rtc`
  3. Restart Frigate. Its log shows that it uses the binary from `/config`.

  Do this again after each update of the bridge.
  Frigate must also be able to reach the cameras, so it needs host networking for TUTK cameras.
- Streams are registered via the remote go2rtc's `/api/streams` endpoint (same code path as embedded mode).
- **Recording (`RECORD_*`) is ignored** — the remote yaml controls recording; a warning is logged at startup if you have
  `RECORD_ALL=true` or any `RECORD_<CAM>=true` while `GO2RTC_URL` is set.
- **`STREAM_AUTH` is ignored** — same reason; configure RTSP auth on the remote.
- **OG-family Gwell cameras** (`GW_GC1`, `GW_GC2`): the bridge's gwell-proxy publishes them over RTSP to the
  `GO2RTC_URL` host on `GO2RTC_RTSP_PORT` (default `8554`).
  That port must be reachable from the bridge, and the remote must accept publishes without RTSP credentials.
- Stream name collisions: if the remote go2rtc already has a stream named `front_door`, our
  `PUT /api/streams?name=front_door` overwrites it.
  Namespace your Wyze camera names (or the remote's) if this is a concern.

The bridge probes the URL with a `ListStreams` call at startup and fails fast if unreachable, so a bad URL shows up as a
clear boot error instead of silent "no cameras."

### Changed: Default On-Disk Layout

Bare-Docker defaults collapsed to a single `/media` volume:

| | 3.x | 4.0 |
| --- | --- | --- |
| snapshots | `/img/{cam_name}.jpg` (flat, overwrites) | `/media/snapshots/{cam_name}/%Y-%m-%d/%H-%M-%S.jpg` (structured, time-lapse) |
| recordings | `/record/{cam_name}/%Y/%m/%d/%H-%M-%S.mp4` | `/media/recordings/{cam_name}/%Y/%m/%d/%H-%M-%S.mp4` |
| docker-compose volumes | `./img:/img`, `./record:/record` | `./media:/media` |
| VOLUME directive | `/config`, `/img`, `/record` | `/config`, `/media` |

Single-volume mount is the main win — one host directory holds everything.
Override any of `SNAPSHOT_PATH`, `SNAPSHOT_FILE_NAME`, `RECORD_PATH` to keep the 3.x layout if you need to.

HA addon unaffected — it continues to write under `/media/wyze_bridge/` (scoped sub-path because HA's `/media` is shared
across addons).

### Changed: Snapshot Path Layout

The single-field `SNAPSHOT_FORMAT` is gone. Two replacement fields mirror the recording side:

| Field | Purpose | Tokens | Default (bare Docker) | Default (HA add-on) |
| ------- | --------- | -------- | ----------------------- | --------------------- |
| `SNAPSHOT_PATH` | directory template | `{cam_name}`, `{CAM_NAME}`, `%Y %m %d %H %M %S %s` | `/img` | `/media/wyze_bridge/snapshots/{cam_name}/%Y/%m/%d` |
| `SNAPSHOT_FILE_NAME` | filename template; `.jpg` auto-appended | same tokens | `{cam_name}` | `%H-%M-%S` |

The bridge `MkdirAll`s the full parent chain, so nested strftime subdirs in either field Just Work.

**HA users:** snapshots now land under `/media/wyze_bridge/snapshots/<cam>/<YYYY>/<MM>/<DD>/<HH-MM-SS>.jpg` by default —
a real time-lapse instead of one overwriting file — parallel to recordings at `/media/wyze_bridge/recordings/...`.

### Changed: State Persistence

Python bridge: pickle files in `/tokens/`
Go rewrite: JSON file at `$STATE_DIR/wyze-bridge.state.json` (default: `/config/wyze-bridge.state.json`)

Old pickle files are not migrated. The bridge will re-authenticate and re-discover cameras on first run.

### New: Gwell Cameras Now Supported

The Python bridge does not support them. Each camera with a `GW_` ID (OG,
OG 3X, Window Cam, Pan Duo, Doorbell Pro, Doorbell Duo) streams over the
gwell-proxy sidecar, LAN-direct.

### New: WebRTC Cameras

Floodlight Pro (`LD_CFP`), Bulb Cam (`HL_BC`), Doorbell Pro 2 (`AN_RDB1`)
and Battery Cam Pro (`AN_RSCW`, not tested on a camera yet) stream over
WebRTC.

## Known Issues

### V4 (`HL_CAM4`) TUTK timeout on newer firmware

Some `HL_CAM4` cameras with firmware 4.52 or newer do not connect over
TUTK (`IOTC_ER_TIMEOUT`), but they still play in the Wyze app. Others,
also on 4.52.17.26, stream over TUTK.

**The bridge handles this automatically.** After
`TUTK_FALLBACK_THRESHOLD` consecutive TUTK failures (default `5`)
the bridge auto-promotes the camera to the WebRTC path (Wyze's
mars-webcsrv backend). No config
changes required. The promotion is per-camera. If the promoted
camera fails twice on WebRTC before it shows any video, the bridge
moves it back to TUTK. Once WebRTC shows video, the camera stays on
WebRTC until a restart, which re-probes TUTK from scratch so a
firmware downgrade recovers on its own. Stalls with a viewer
attached also count as TUTK failures. Watch for the
`camera/fallback/<name>` entry in `/metrics` and `webrtc (forced)`
on the camera row.

**Opt-outs and manual override.** Set `TUTK_FALLBACK_THRESHOLD=0`
to disable the auto-fallback entirely (chronic-error hint remains).
If you want to pin a specific camera to WebRTC without waiting for
the streak to hit the threshold, use
`MODEL_OVERRIDES=HL_CAM4:is_webrtc=true` (HA: **Camera Model
Registry → Model Overrides** → `model=HL_CAM4, is_webrtc=true`) —
manual overrides win over the auto-promotion. A camera that streams over
TUTK stays on the LAN.

Tracked in [#117](https://github.com/IDisposable/docker-wyze-bridge/issues/117),
[#92](https://github.com/IDisposable/docker-wyze-bridge/issues/92),
[#87](https://github.com/IDisposable/docker-wyze-bridge/issues/87).
Design + testing notes in `DOCS/TUTK_WEBRTC_FALLBACK_DESIGN.md`.

### Stale LAN IP after a DHCP change (`discovery timeout`)

The Wyze cloud's idea of a camera's LAN IP can lag a DHCP lease
change by hours. The old bridge took the cloud's word for it, so a
camera that moved kept being dialed at its old address and every
pull failed with `wyze: connect failed: discovery timeout` while the
UI still said `streaming`.

**4.7+ resolves the address on the LAN.** Before a TUTK camera is
registered with go2rtc the bridge verifies, by MAC over ARP, that
the cloud IP really is the camera; if not it finds where the MAC
is answering from (neighbor cache, then a paced ARP sweep) and uses
that. Streaming cameras are re-verified every `LAN_IP_RECHECK`
(default `2m`) and re-registered with go2rtc when they move. The
corrected address is what the WebUI, MQTT and `/api/cameras` show
(`cloud_ip` keeps the cloud's value) and each correction is a
`lan_ip` event on `/metrics`. Set `LAN_IP_RESOLVE=false` to get the
old behavior, `LAN_IP_SWEEP=false` to keep the verification but
never sweep. Needs `network_mode: host` (TUTK already does) and the
default `CAP_NET_RAW`; without raw sockets the bridge reads the
kernel's neighbor cache instead, which can trail a moved camera by
a minute or so. See README → *Cameras whose LAN IP changed*.

## Default Behavior Changes (4.0)

The rewrite is a good opportunity to pick sensible defaults. If you
rely on an earlier behavior, set the env var explicitly.

| Variable | 3.x default | 4.0 default | Reason |
| -------- | ----------- | ----------- | ------ |
| `GWELL_ENABLED` | n/a (Gwell cameras unsupported) | `true` | Zero cost when no OG camera is present; enables doorbell OGs out-of-the-box |
| `SNAPSHOT_PATH` | `/img` (flat, one overwritten JPEG per camera) | `/media/snapshots/{cam_name}/%Y-%m-%d` (time-lapse archive) | Consumers that need "latest frame" should query `/api/snapshot/<cam>` — filesystem archive is more useful for most users |
| `SNAPSHOT_FILE_NAME` | n/a (filename fixed) | `%H-%M-%S` | Time-of-day stems, date comes from the path |
| `RECORD_PATH` | `/record/{cam_name}/%Y/%m/%d` | `/media/recordings/{cam_name}/%Y/%m/%d` | Consolidated under a single `/media` volume mount |
| Recording/snapshot strftime timezone | local (container TZ) | **UTC** | DST spring-forward created a missing hour of recordings, fall-back created name clashes. UTC paths are unambiguous; browsers render JSON timestamps in local time for free via RFC3339 `Z` suffix |
| Recording mechanism | MediaMTX `record:` block in mediamtx.yml | `ffmpeg -c:v copy -c:a aac -f segment` per camera, started by the bridge on `StateStreaming` | MediaMTX is gone; go2rtc doesn't support the YAML `record:` property we'd have used. Audio is transcoded to AAC because Wyze TUTK delivers PCM s16be which mp4 rejects under `-c copy` |
| Network mode | remote P2P worked via cloud relay | LAN first, then direct over the internet for TUTK cameras (`TUTK_REMOTE`) | No relay; use a VPN when the router does not permit the connection |
| WebUI auth | `WB_AUTH=true` with auto-generated password | `BRIDGE_AUTH=false` (no gate) — pending review | Being raised for discussion; a follow-up commit may flip this |

## Environment Variable Reference

### New Variables

| Variable | Default | Description |
| ---------- | --------- | ------------- |
| `WYZE_API_ID` | — | Canonical name for API ID (alias: `API_ID`) |
| `WYZE_API_KEY` | — | Canonical name for API Key (alias: `API_KEY`) |
| `WYZE_TOTP_KEY` | — | TOTP secret for MFA login (renamed from `TOTP_KEY` in 4.0) |
| `STATE_DIR` | `/config` | Directory for state file and go2rtc config |
| `STUN_SERVER` | `stun:stun.l.google.com:19302` | STUN server for WebRTC |
| `BRIDGE_API_TOKEN` | — | Bearer token for REST API access (renamed from `WB_API` in 4.0) |
| `FORCE_IOTC_DETAIL` | `false` | Verbose TUTK/go2rtc logging |
| `LAN_IP_RESOLVE` | `true` | Verify TUTK cameras' LAN IPs by MAC (ARP) before go2rtc dials them (4.7) |
| `LAN_IP_SWEEP` | `true` | Allow the last-resort ARP sweep when a camera moved (4.7) |
| `LAN_IP_RECHECK` | `2m` | Re-verify streaming cameras' addresses this often; `0` disables (4.7) |
| `TUTK_REMOTE` | `true` | Connect to TUTK cameras on another network over the internet (5.9.0) |

### Ignored Variables (silently dropped)

`MTX_*`, `ON_DEMAND`, `CONNECT_TIMEOUT`, `OFFLINE_ERRNO`, `IGNORE_OFFLINE`, `SUB_QUALITY`, `SUB_RECORD`, `RTSP_FW`,
`LLHLS`, `SUBJECT_ALT_NAME`, `FRESH_DATA`, `SUPERVISOR_TOKEN`

`ROTATE_DOOR`, `ROTATE_CAM_<CAM>` and `ROTATE_IMG_<CAM>`: the bridge does not rotate streams or snapshots.
The ⟳ button on a dashboard tile rotates only the picture on the web page.
For an RTSP client, rotate the video there, for example with the ffmpeg filter `transpose=1`.
