# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

Docker Wyze Bridge is a Go application that bridges Wyze cameras to standard streaming protocols (WebRTC/RTSP/HLS).
Four streaming paths, picked per-camera:

- **TUTK** (most of the fleet): go2rtc connects directly via its `wyze://` source.
- **Gwell P2P** (each `GW_` code but `GW_BE1`, also one that is not registered): the `gwell-proxy` sidecar handles the
  LAN-direct UDP P2P and serves each camera as MPEG-TS on loopback HTTP, which go2rtc pulls.
  The P2P session runs only while there is a viewer.
- **WebRTC (KVS)** (`GW_BE1` Doorbell Pro, `AN_RDB1`, `HL_BC`, `LD_CFP`; also the fallback when TUTK or Gwell keeps
  failing): go2rtc's native `#format=wyze` source pulls the Wyze KVS signaling URL + ICE servers from our loopback shim
  at `/internal/wyze/webrtc/<cam>` and dials Wyze's `wyze-mars-webcsrv.wyzecam.com` itself.
  **No sidecar.**
- **Lake (Agora)** (`HL_PAN4` Pan v4, `HL_BCP` Bulb Cam Pan, `ME_WCO3` Solar Cam Pan, `ME_DB1` Battery Video Doorbell;
  not tested: `ME_BTC`, `HL_CAM4B`, `HL_BC2`): the bridge holds the Agora gateway session, and go2rtc's `#format=lake`
  source (fork only) receives the video.
  The websocket `/internal/wyze/lake/<cam>` between them stays open as long as the stream (DESIGN.md 4.5).
  **No sidecar, no FFmpeg.**

Any camera can take its video from its own RTSP server instead (`RTSP_URL_<CAM>`, `internal/camera/rtsp.go`); a TUTK
camera's commands then go over `<cam>_tutk`.

No Python, no binary SDK. FFmpeg is bundled for go2rtc (JPEG snapshots, substreams) and for bridge recording, alerts and
speak.

Canonical design doc: `DOCS/DESIGN.md`. User-facing upgrade notes: `MIGRATION.md`.
`DOCS/GWELL_RELAY_HANDOFF.md` is historical context for the GW_BE1 streaming investigation — kept for archaeological
value only.

## Build & Test

**Run tests:**
```bash
go test ./...
```

**Build binary:**
```bash
go build -o wyze-bridge ./cmd/wyze-bridge
```

**Docker build and run:**
```bash
docker compose up --build
```

**Docker build only (multi-arch):**
```bash
docker buildx build -f docker/Dockerfile -t wyze-bridge .
```

**Developer setup:** See `DEVELOPER.md` for local dev and devcontainer instructions.

## Architecture

### System Overview

```
Docker Container
├── wyze-bridge (Go binary — our code, port 5080)
├── go2rtc      (managed sidecar: ports 1984, 8554, 8889 TCP and UDP)
└── gwell-proxy (sidecar when GWELL_ENABLED; MPEG-TS on loopback
                 port 5081, P2P session only while go2rtc pulls)
```

go2rtc handles all TUTK cameras and all WebRTC (doorbell-lineage) cameras.
For OG-family Gwell cameras (LAN-direct UDP P2P), the `gwell-proxy` sidecar (vendored from
`github.com/wlatic/hacky-wyze-gwell`) handles the handshake and serves video and sound as MPEG-TS over loopback HTTP, a source
go2rtc pulls like any other. Our Go binary orchestrates: Wyze API auth, camera discovery, go2rtc config generation, the
`/internal/wyze/webrtc/<cam>` shim that feeds go2rtc's `#format=wyze` source, MQTT, WebUI, snapshots, recording config,
and state persistence.

### Entry Point

`cmd/wyze-bridge/main.go` — wires all components, handles signal-based graceful shutdown.

### Package Map

| Package | Purpose |
|---------|---------|
| `internal/config/` | Env vars, Docker secrets, YAML config, per-camera overrides |
| `internal/wyzeapi/` | Wyze API client: auth (HMAC-MD5, triple-MD5), camera discovery, commands, TOTP |
| `internal/go2rtcmgr/` | go2rtc subprocess management, YAML config generation, HTTP API client |
| `internal/gwell/` | gwell-proxy subprocess management + vendored Gwell P2P protocol for OG-family cameras (GW_GC1/GC2), plus our settings control session (`upstream/gwell/control*.go`) |
| `internal/gwellctl/` | Bridge client for gwell-proxy's `/control/<MAC>/` API: night vision on `GW_DUO` and `GW_GC1` (`ModelSpec.GwellLenses`), the camcmd Gwell route, and pan and tilt on Gwell pan cameras |
| `internal/webui/shim_kvs.go` | `/internal/wyze/webrtc/<cam>` shim — feeds go2rtc's native `#format=wyze` source with signaling URL + ICE servers minted from `/v4/camera/get_streams`. Used for `GW_BE1` / `GW_DBD` doorbells. |
| `internal/lake/` + `internal/webui/shim_lake.go` | Agora gateway session of a Lake camera, and the websocket that go2rtc's `#format=lake` source signals through |
| `internal/camera/` | Per-camera state machine (offline→discovering→connecting→streaming), filter, manager, lens streams of a stacked picture (`lens.go`), Stop across a restart and battery cameras that stay asleep (`stopped.go`) |
| `internal/mqtt/` | Paho MQTT client, pub/sub, Home Assistant discovery messages |
| `internal/webui/` | net/http server, REST API, SSE for real-time updates, embedded static assets |
| `internal/snapshot/` | Interval + sunrise/sunset snapshot capture via go2rtc API, file pruning |
| `internal/recording/` | Recording config generation for go2rtc, mp4 file pruning |
| `internal/webhooks/` | HTTP POST notifications on camera state changes |
| `internal/proc/` | Sidecar child setup: Pdeathsig, own process group, group kill (go2rtc, gwell-proxy) |
| `internal/safe/` | Panic guards (`Go`, `Loop`, `Call`, `Recover`, `OnPanic`, `Handler`). Start every goroutine with `safe.Go` (or `go safe.Loop`); `TestNoBareGoStatements` enforces it (DESIGN.md 4.2.1) |
| `internal/hacore/` | HA Core client via the Supervisor proxy (add-on only): websocket (entity registry, config entries) and REST config flows; `StreamCameras` makes a Generic Camera per camera when `HA_STREAM_CAMERAS` is on |
| `internal/onvif/` | Optional ONVIF server: one device per camera at `/onvif/<cam>/` on one port (Device, Media, Media2, PTZ), WS-Discovery |

### Key Design Patterns

- **go2rtc as sidecar**: Managed subprocess, communication via HTTP API on 127.0.0.1:1984.
  Dynamic stream add/remove without restart.
- **State machine per camera**: `StateOffline → StateDiscovering → StateConnecting → StateStreaming → StateError` with
  exponential backoff (`min(5s * 2^n, 5min)`).
- **Config precedence**: Options saved on a camera's page (`camera_options` and `qualities` in the state file) >
  environment variables > YAML config > defaults.
  Per-camera overrides via `QUALITY_{CAM_NAME}`, `AUDIO_{CAM_NAME}`, `RECORD_{CAM_NAME}`.
- **State persistence**: `$STATE_DIR/wyze-bridge.state.json` survives container restarts.
- **SSE for WebUI**: Real-time camera state updates via Server-Sent Events, no polling.
- **Non-blocking notifications**: State change callbacks fire SSE, MQTT, webhooks, and state save each in their own
  goroutine. Camera connections and snapshots fan out with `sync.WaitGroup`.

### Critical Crypto (internal/wyzeapi/auth.go)

Ported from Python `wyzecam/api.py`:
- `hashPassword()` — triple MD5 hash
- `signMsg()` — HMAC-MD5 with key = `MD5(token + secret)`
- `sortDict()` — deterministic JSON serialization with sorted keys, compact separators
- `generateTOTP()` — RFC 4226/6238 TOTP for MFA login

### Configuration

All env vars documented in `DOCS/DESIGN.md` section 5.8. Key ones:
- `WYZE_EMAIL`, `WYZE_PASSWORD`, `WYZE_API_ID`, `WYZE_API_KEY` — auth (required)
- `BRIDGE_IP` — host IP for WebRTC ICE candidates
- `MQTT_HOST` — enables MQTT (presence implies `MQTT_ENABLED=true`)
- `LOG_LEVEL` — trace/debug/info/warn/error
- `FORCE_IOTC_DETAIL` — verbose go2rtc + bridge logging
- `WEBHOOK_URLS` — comma-separated URLs for state change notifications
- `GWELL_ENABLED` — master switch for Gwell protocol proxy (default `true`)
- `GWELL_BINARY` / `GWELL_PORT` / `GWELL_DUMP_DIR`: gwell-proxy sidecar knobs (only relevant for OG-family cameras)

## Dependencies

Minimal: zerolog, paho.mqtt.golang, go-sunrise, go-isatty, yaml.v3. No web framework, no ORM.

## Docker

`docker/Dockerfile` — 3-stage Alpine build. Target image < 25MB. Multi-arch via `TARGETARCH`.

## Git

- `origin` — IDisposable/docker-wyze-bridge
- `upstream` — mrlt8/docker-wyze-bridge
