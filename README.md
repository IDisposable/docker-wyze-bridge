# Docker Wyze Bridge

[![GitHub release (latest by date)](https://img.shields.io/github/v/release/idisposable/docker-wyze-bridge?logo=github)](https://github.com/idisposable/docker-wyze-bridge/releases/latest)
[![GHCR Package](https://img.shields.io/badge/ghcr-package-blue?logo=github)](https://ghcr.io/idisposable/docker-wyze-bridge)
[![Docker](https://github.com/IDisposable/docker-wyze-bridge/actions/workflows/docker-image.yml/badge.svg)](https://github.com/IDisposable/docker-wyze-bridge/actions/workflows/docker-image.yml)
[![Home Assistant Add-on](https://img.shields.io/badge/home_assistant-add--on-blue.svg?logo=homeassistant&logoColor=white)](./docs/user_guide/install_ha.md)

Local WebRTC / RTSP / HLS bridge for Wyze cameras. No modifications, no
special firmware, no cloud dependency for the video of most cameras
(TUTK and Gwell cameras stay on your LAN; the WebRTC cameras use Wyze's own
signaling, but the media still flows directly to you).

Built in **pure Go** on top of [go2rtc](https://github.com/IDisposable/go2rtc) (our fork of AlexxIT/go2rtc).
No Python, no binary SDKs, no C code beyond the `ffmpeg` used for
snapshot extraction and MP4 recording. Docker image ~65 MB.

![Supports amd64](https://img.shields.io/badge/amd64-yes-success.svg)
![Supports arm64v8](https://img.shields.io/badge/arm64v8-yes-success.svg)
![Apple Silicon](https://img.shields.io/badge/apple_silicon-yes-success.svg)
![Home Assistant Add-on](https://img.shields.io/badge/home_assistant-add--on-blue.svg?logo=homeassistant&logoColor=white)

> [!IMPORTANT]
> You need a Wyze Developer API ID **and** Key, not just your account
> password. Get them from the [Wyze Developer Console](https://developer-api-console.wyze.com/#/apikey/view).

> [!WARNING]
> Do **not** forward the bridge's ports on your public router/firewall
> or enable DMZ access. The WebUI and RTSP endpoints are designed for
> local use. For remote access, use a VPN (Tailscale, Wireguard, OpenVPN)
> or put a reverse proxy with authentication in front.

> **Upgrading from the Python bridge (mrlt8 v2.x / earlier 3.x)?** See
> [MIGRATION.md](MIGRATION.md) for the env-var rename table, breaking
> changes, and dropped features.

## Screenshots

Click any thumbnail for the full-size image. Tall screenshots are
cropped to the camera-row height — click through to see the
complete page. Metrics are also exposed as JSON at `/api/metrics`.

<table>
  <tr>
    <td align="center" width="50%">
      <a href="DOCS/screenshots/01-All%20Cameras.png"><img src="DOCS/screenshots/01-All%20Cameras.png" alt="All Cameras" width="420"></a>
      <br><sub><b>All Cameras</b></sub>
    </td>
    <td align="center" width="50%">
      <a href="DOCS/screenshots/02-One%20Camera.png"><img src="DOCS/screenshots/02-One%20Camera.png" alt="One Camera" width="420"></a>
      <br><sub><b>Single Camera</b></sub>
    </td>
  </tr>
  <tr>
    <td align="center">
      <a href="DOCS/screenshots/03-Metrics%20%281%29.png"><img src="DOCS/screenshots/03-Metrics%20%281%29.png" alt="Metrics (top)" width="420" height="260" style="object-fit: cover; object-position: top;"></a>
      <br><sub><b>Metrics — top</b></sub>
    </td>
    <td align="center">
      <a href="DOCS/screenshots/04-Metrics%20%282%29.png"><img src="DOCS/screenshots/04-Metrics%20%282%29.png" alt="Metrics (bottom)" width="420" height="260" style="object-fit: cover; object-position: top;"></a>
      <br><sub><b>Metrics — bottom</b></sub>
    </td>
  </tr>
  <tr>
    <td align="center" colspan="2">
      <a href="DOCS/screenshots/05-Prometheus.png"><img src="DOCS/screenshots/05-Prometheus.png" alt="Prometheus export" width="840" height="260" style="object-fit: cover; object-position: top;"></a>
      <br><sub><b>Prometheus export at <code>/metrics.prom</code></b></sub>
    </td>
  </tr>
</table>

## Camera Support

Four streaming paths, picked automatically per camera — you don't
configure the path, the bridge routes based on the model.

- **TUTK** — go2rtc's built-in `wyze://` source. Direct LAN P2P for most of
  the fleet. See [Cameras on another network](#cameras-on-another-network)
  for a camera that is not on the bridge's LAN.
- **Gwell P2P** — `gwell-proxy` sidecar handles Wyze's newer
  Gwell/IoTVideo LAN-direct UDP protocol. Used by each camera with a
  `GW_` ID, also when its ID is not in the table. If a camera fails here
  again and again and Wyze has WebRTC for it, the bridge moves it to WebRTC. Enabled by default; with
  `GWELL_ENABLED=false` these cameras use WebRTC, and the OG is
  skipped. go2rtc pulls each camera from
  gwell-proxy as MPEG-TS on loopback port 5081 (`GWELL_PORT`). The
  camera session starts with the first viewer and stops 45 s after
  the last one leaves (`GWELL_LINGER`), so the first picture takes some
  seconds. The
  Wyze cloud does not report their LAN IP. The bridge finds it by MAC
  with the LAN resolver, and some cameras, such as the Doorbell Pro, give
  it themselves when the session starts. Without a LAN IP, gwell-proxy falls
  back to the cloud relay, which does not keep a stream up. For a
  camera that it cannot find, pin the address in the WebUI or set
  `GWELL_LAN_IPS=ID=IP,ID=IP`. ID is the full device id
  (`GW_GC1_80482C8E1563`) or the bare 12-hex MAC (`80482C8E1563`).
- **WebRTC (KVS)** — go2rtc's native `#format=wyze` handler dials
  Wyze's `wyze-mars-webcsrv.wyzecam.com` signaling server itself and
  speaks AWS-KVS WebRTC. Used by the Doorbell Pro 2, the Bulb Cam, the
  Floodlight Pro and the Battery Cam Pro. The bridge wakes the Battery
  Cam Pro first, but not while it is turned off.
- **Lake (Agora)**: the bridge does the Agora signaling, and go2rtc's
  `#format=lake` handler receives the video from the Agora gateway. Used
  by the Pan v4, the Bulb Cam Pan, the Solar Cam Pan and the Battery
  Video Doorbell (see
  [Lake cameras](#lake-cameras-hl_pan4-hl_bcp-me_wco3)).

| Camera | Wyze ID | Path | Status |
| ------ | ------- | ---- | ------ |
| Wyze Cam V1 (HD only) | `WYZEC1` | TUTK (no DTLS) | Confirmed ([#188](https://github.com/IDisposable/docker-wyze-bridge/issues/188)) |
| Wyze Cam V2 | `WYZEC1-JZ` | TUTK | Confirmed on firmware 4.9.9.3006 ([#235](https://github.com/IDisposable/docker-wyze-bridge/issues/235)), and without DTLS on 4.28.4.49 ([#203](https://github.com/IDisposable/docker-wyze-bridge/issues/203)) |
| Wyze Cam V3 | `WYZE_CAKP2JFUS` | TUTK | Confirmed |
| Wyze Cam V3 Pro (2K) | `HL_CAM3P` | TUTK | Confirmed on firmware 4.58.16.5654 ([#179](https://github.com/IDisposable/docker-wyze-bridge/issues/179)) |
| Wyze Cam V4 (2K) | `HL_CAM4` | TUTK / WebRTC | Confirmed over TUTK on firmware 4.52.17.26, and over WebRTC. If TUTK does not connect, the bridge moves the camera to WebRTC ([see below](#v4-hl_cam4-on-new-firmware)) |
| Wyze Cam Floodlight | `WYZE_CAKP2JFUS` | TUTK | Should work |
| Wyze Cam Floodlight V2 (2K) | `HL_CFL2` | TUTK / WebRTC | Confirmed over TUTK on firmware 4.53.13.7771 ([#144](https://github.com/IDisposable/docker-wyze-bridge/issues/144)), and over WebRTC. TUTK finds the camera's port by a sweep (see [Floodlight V2](#floodlight-v2-hl_cfl2)) |
| Wyze Bulb Cam | `HL_BC` | WebRTC | Confirmed on FW 21.1.7.1256, 2K at quality `hd` (see [Bulb Cam](#bulb-cam-hl_bc)) |
| Wyze Cam Pan | `WYZECP1_JEF` | TUTK (no DTLS) | Confirmed, also with TUTK SDK 3.1.10 firmware ([#203](https://github.com/IDisposable/docker-wyze-bridge/issues/203)) |
| Wyze Cam Pan V2 | `HL_PAN2` | TUTK / WebRTC | Confirmed over TUTK with pan and tilt, from another network ([#216](https://github.com/IDisposable/docker-wyze-bridge/issues/216)) |
| Wyze Cam Pan V3 | `HL_PAN3` | TUTK | Confirmed on firmware 4.50.17.44, with pan and tilt ([#223](https://github.com/IDisposable/docker-wyze-bridge/issues/223)) |
| Wyze Cam Pan Pro (2K) | `HL_PANP` | TUTK | Should work |
| Wyze Cam Pan v4 | `HL_PAN4` | Lake (Agora) | Confirmed, 4K HEVC ([#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161), see [Lake cameras](#lake-cameras-hl_pan4-hl_bcp-me_wco3)) |
| Wyze Bulb Cam Pan | `HL_BCP` | Lake (Agora) | Confirmed, 2K HEVC ([#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161)) |
| Wyze Solar Cam Pan | `ME_WCO3` | Lake (Agora) | Confirmed ([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)) |
| Wyze Cam Pan Duo | `GW_DUO` | Gwell P2P / WebRTC | Confirmed ([#177](https://github.com/IDisposable/docker-wyze-bridge/issues/177)): both lenses in one 2304x2592 picture, and a [stream for each lens](#cameras-with-two-lenses). `MODEL_OVERRIDES=GW_DUO:is_webrtc=true` selects WebRTC. Pan and tilt over Gwell confirmed on firmware 1.0.0.167 ([#222](https://github.com/IDisposable/docker-wyze-bridge/issues/222)) |
| Wyze Cam Pan Lite | `GW_PANOG` | Gwell P2P | Confirmed on firmware 2.1.0.99 ([#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184)), with pan and tilt, home and waypoints |
| Wyze Cam Outdoor | `WVOD1` | TUTK via base station (`WVODB1`) | Should work |
| Wyze Cam Outdoor V2 | `HL_WCO2` | TUTK | Should work |
| Wyze Cam Doorbell V1 | `WYZEDB3` | TUTK | Confirmed, 1728x1296 at quality `hd` ([#101](https://github.com/IDisposable/docker-wyze-bridge/issues/101)) |
| Wyze Cam Doorbell V2 (2K) | `HL_DB2` | TUTK | Confirmed |
| Wyze Video Doorbell Pro | `GW_BE1` | Gwell P2P / WebRTC | Confirmed on firmware 1.0.77, on wires with its chime. `MODEL_OVERRIDES=GW_BE1:is_webrtc=true` selects WebRTC, see [Doorbell Pro](#doorbell-pro-gw_be1) |
| Wyze Video Doorbell Pro 2 | `AN_RDB1` | WebRTC | Should work |
| Wyze Video Doorbell Duo | `GW_DBD` | Gwell P2P | Confirmed on firmware 1.0.24.21 ([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170)): both lenses in one 1600x2280 picture, and a [stream for each lens](#cameras-with-two-lenses). WebRTC connects but gives no video |
| Wyze Battery Video Doorbell | `ME_DB1` | Lake (Agora) | Confirmed on firmware 1.0.0.1689 ([#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80)) and 1.0.1.2388 ([#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162)), H.264 with sound |
| Wyze Battery Cam Solar | `ME_BTC` | Lake (Agora) | Not tested yet |
| Wyze Cam v4 Lite | `HL_CAM4B` | Lake (Agora) | Not tested yet |
| Wyze Bulb Cam 2 | `HL_BC2` | Lake (Agora) | Not tested yet |
| Wyze Cam OG | `GW_GC1` | Gwell P2P | Confirmed (FW 1.1.0.123) |
| Wyze Cam OG Telephoto 3X | `GW_GC2` | Gwell P2P | Not tested yet |
| Wyze Cam OG v2 | `GW_OG2` | Gwell P2P | Streams on a beta unit ([#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80)) |
| Wyze Cam OG Light, Window Bird Cam | `GW_GC1B`, `GW_WBDC` | Gwell P2P | Not tested yet |
| Wyze Window Cam | `GW_WC` | Gwell P2P | Confirmed on firmware 1.3.0.63 ([#190](https://github.com/IDisposable/docker-wyze-bridge/issues/190)) |
| Wyze Battery Cam Pro | `AN_RSCW` | WebRTC | Not tested yet |
| Wyze Cam Floodlight Pro (2K) | `LD_CFP` | WebRTC | Confirmed |

"Confirmed" means that we or a user saw video from this model. "Should
work" means that a similar camera works on the same path. "Not tested
yet" means that the path is built from what is known about the model.
Reports are welcome.

### V4 (`HL_CAM4`) on new firmware

Some V4 cameras with firmware 4.52 or newer do not connect over TUTK
(`IOTC_ER_TIMEOUT`, or `discovery timeout` in the go2rtc log), but they
still play in the Wyze app. Others, also on 4.52.17.26, stream over TUTK.
Make sure first that the bridge uses `network_mode: host`. The stream is
also available via Wyze's WebRTC backend (the one the Bulb Cam uses).

**The bridge recovers these cameras automatically.** After
`TUTK_FALLBACK_THRESHOLD` (default `5`) consecutive TUTK failures the
bridge promotes the camera to the WebRTC path for the rest of the
process lifetime. No config change needed. Watch `/metrics` for the
`camera/fallback/<name>` issue and the `webrtc (forced)` label on
the camera row. The V3 (`WYZE_CAKP2JFUS`) has no WebRTC route, so it
stays on TUTK. `MODEL_OVERRIDES=<MODEL>:no_webrtc=true` keeps another
model on TUTK, `WYZE_CAKP2JFUS:no_webrtc=false` lets the V3 move.

To pin a camera to WebRTC immediately (skipping the streak), set
`MODEL_OVERRIDES=HL_CAM4:is_webrtc=true` (HA add-on: **Camera Model
Registry → Model Overrides** → `model=HL_CAM4, is_webrtc=true`). To
disable the auto-fallback entirely, set `TUTK_FALLBACK_THRESHOLD=0` —
the chronic-error hint still points at the manual override.

To try WebRTC on one camera and keep its stream as it is, add a
temporary stream in go2rtc (port 1984, **add**, **Temporary
stream**) with the source
`webrtc:http://127.0.0.1:5080/internal/wyze/webrtc/<cam>#format=wyze`.
Add `#profile=2k` to ask for a profile. Delete the stream when you are
done.

### Floodlight V2 (`HL_CFL2`)

The Floodlight V2 does not answer TUTK discovery on UDP 32761, only
on its own UDP port, which changes when the camera reboots. The
bridge adds `sweep=true` to its `wyze://` URL: when discovery on
32761 times out, go2rtc sends discovery to ports 1024-65535 for at
most 60 s and uses the port that answers. The port is kept for later
dials. After a sweep that finds nothing, go2rtc waits 10 minutes
before the next one, and the bridge changes the camera to WebRTC at
once, without the count of `TUTK_FALLBACK_THRESHOLD`. The light needs
TUTK.

`MODEL_OVERRIDES=<MODEL>:port_sweep=true` turns the sweep on for
another model, `HL_CFL2:port_sweep=false` turns it off.

### RTSP server of the camera (V3, Pan v3, V4)

Wyze added an RTSP server to the normal firmware of the
[Cam v3 and Pan v3](https://forums.wyze.com/t/wyze-firmware-updates-2-2-2026/340669)
(4.36.16 and 4.50.16) and to a
[Cam v4 beta](https://forums.wyze.com/t/wyze-cam-v4-firmware-beta-test-7-27-2026/344026)
(4.52.17). The bridge can take the video from it, in place of TUTK:

1. In the Wyze app, turn on RTSP in the camera's Advanced Settings.
2. Give the camera a fixed IP address in your router.
3. Set the address that the app shows, with the login in front:

```bash
RTSP_URL_COOP=rtsp://user:password@192.168.1.20:554/stream0
```

In the HA add-on, it is `rtsp_url` in `camera.options`.

- An `rtsps://` address (port 322) also works. The bridge does not check the
  camera's certificate, because it is self-signed.
- You can type the `@` of a password as it is. Type a `%` as `%25`.
- A V3 sends H.264 1080p at 15 fps, and 640x360 on `/stream1`. Quality `sd`
  and `SUBSTREAM` use `/stream1`.
- With audio off, the camera uses TUTK. Its RTSP server does not send video
  without audio.
- The camera controls, pan and tilt, and voice messages still use TUTK.
- After `TUTK_FALLBACK_THRESHOLD` failures, or one refused login, the camera
  goes back to TUTK. **Reconnect** on the camera page tries RTSP again. After
  some refused logins the camera refuses all RTSP connections for a minute
  or more.
- The URL also works for another RTSP server of the camera, such as the old
  RTSP firmware.

### Doorbell Pro (`GW_BE1`)

The Doorbell Pro streams over Gwell P2P, on your LAN. The two paths differ:

| | Gwell P2P (default) | WebRTC |
| --- | --- | --- |
| Picture | 1440x1440, all of it | 1440x800, cut at the top and the bottom |
| Sound | G.711, 16 kHz | G.711, 8 kHz |
| First picture | About 7 s. Up to about 35 s on the first start of the bridge, or when another Gwell camera has just connected | About 7 s |

To go back to WebRTC, set `MODEL_OVERRIDES=GW_BE1:is_webrtc=true` (add-on: **Model Overrides**). The bridge also
moves the doorbell to WebRTC by itself when Gwell fails again and again. Tested on a doorbell on wires; one that runs
only on its battery is not tested, and one with no chime is not tested.

The wide lens of the doorbell bends the picture. The camera page, the dashboard and the snapshots show it flat; the
**Straighten** button on the camera page turns this off and on, and **Full screen** shows the picture on the full
screen. The flat picture loses its edges, and with them the date and time.
The streams, the recordings and the ONVIF snapshot stay as the camera sends them.

### Bulb Cam (`HL_BC`)

The Bulb Cam streams over WebRTC. TUTK
discovery times out on current firmware. Over WebRTC the camera sends
only 640x360 until a viewer asks for a higher profile. At quality
`hd` (the default) go2rtc asks it for the `2k` profile, 2304x1296; at
`sd` it asks for nothing. `WEBRTC_PROFILE`, or
`WEBRTC_PROFILE_<CAM>` for one camera (HA add-on:
`camera.webrtc_profile`, or `webrtc_profile` in `camera.options`),
sets the profile for any quality; `none` asks for nothing.

### Lake cameras (`HL_PAN4`, `HL_BCP`, `ME_WCO3`)

The video comes through Wyze's Agora service on the internet, not over
the LAN. The bridge holds a session with the camera while the stream
has a viewer, and for 15 s after the last one leaves (`LAKE_LINGER`, `0`
ends it at once). A battery camera must wake up first, so its first
picture can take 20 s or more.

- **HEVC.** The Battery Video Doorbell sends H.264. The other cameras send
  H.265: up to 3840x2160 on the Pan v4 and 2560x1440 on the Bulb Cam Pan.
  Not all browsers play it. For an H.264
  stream, use `<cam>_sub`: set `SUBSTREAM_CODEC_<CAM>=h264` for the full
  size, or `SUBSTREAM=true` or `SUBSTREAM_WIDTH` for a small one. The
  WebUI plays `<cam>_sub` in a browser that does not play H.265, or that
  shows no picture 15 seconds after the first video data.
- **Bundled go2rtc only.** An external go2rtc (`GO2RTC_URL`) must be the
  [IDisposable/go2rtc](https://github.com/IDisposable/go2rtc) fork on the
  same host.
- **Audio.** The camera's sound is in the stream. `AUDIO=false` or
  `AUDIO_<CAM>=false` leaves it out. There is no talk-back on this path.
- **Pan and tilt while the stream runs.** The commands go through the
  live session, so open the live view first. The camera does not report
  its position: a step is a short turn, and the cruise points are the
  waypoints saved in the Wyze app. **Home** goes to the home waypoint. If
  none is saved, the camera resets its position. Home is confirmed on the
  Solar Cam Pan only.
- **4K packet loss.** If a 4K stream breaks up, make the UDP receive
  buffer of the Docker host larger:
  `sysctl -w net.core.rmem_default=2097152 net.core.rmem_max=2097152`.

`MODEL_OVERRIDES=<MODEL>:is_lake=true` streams another model over Lake.
Four more flags tune it: `lake_resolution` (the top resolution value of
the camera, `2k` when not set), `lake_codec=h264` for a camera that does
not send H.265, `lake_wakeup=true` for a battery camera, and
`lake_sealed=true` for a camera that ignores plain commands and gives no
video.

`MODEL_OVERRIDES=<MODEL>:is_battery=true` treats a model that the bridge does
not know as a battery camera: it adds the battery level sensor, and the
rules below apply.

### Battery cameras

Video empties the battery, so the bridge does not start it by itself on a
battery camera (`WVOD1`, `HL_WCO2`, `AN_RSCW`, `ME_WCO3`, `ME_DB1`,
`ME_BTC`, `GW_BE1`, `GW_DBD`):

- The dashboard shows the last picture that the bridge took, and a
  **Play** button.
- Interval snapshots leave the camera out, but not while someone watches
  it, and not when `SNAPSHOT_CAMERAS` names it. Sunrise and sunset
  snapshots include it. **Scheduled snapshots** on the camera's **Bridge**
  tab changes this for one camera.

For a camera that is on wires, such as a wired doorbell, set **Play by
itself** to **On** in **Camera settings**, **Bridge**. The bridge then
treats it as the other cameras. **Off** does the opposite for any camera.
`AUTO_WAKE_<CAM>=true` or `false` (add-on: `auto_wake` in
`camera.options`) does the same. The setting has no effect on recordings, an
NVR, Home Assistant or another client: each one that opens the stream wakes
the camera.

**Stop** on the camera's page (also MQTT and the API) takes a camera
offline until **Start** or **Restart**, also after a restart of the bridge.
It also ends the video that plays in the WebUI, and each viewer of a Gwell or
a Lake camera. For the other cameras, a client that already plays the RTSP or
go2rtc stream itself keeps the camera awake until it disconnects.

### Cameras whose LAN IP changed (`discovery timeout`)

The Wyze cloud reports each camera's LAN IP, but only as of the last
time the camera phoned home. After a DHCP lease change the cloud can
lag for hours, and go2rtc keeps dialing the old address: the camera
shows `streaming` in the UI while every pull ends in
`wyze: connect failed: discovery timeout`.

**4.7+ checks the LAN itself.** Before a TUTK camera is handed to
go2rtc, and every `LAN_IP_RECHECK` (default `2m`) while it streams,
the bridge asks the LAN which address the camera's MAC is answering
from: first the cloud IP (one ARP round trip, a few milliseconds),
then any address the kernel's neighbor cache or an earlier sweep
already associates with that MAC, and as a last resort an ARP sweep
of the camera's `/24` and the rest of the local subnet. The requests
are addressed to the camera's own MAC rather than broadcast, because
a Wi-Fi camera dozing in power save can sleep through a broadcast but
gets a unicast frame delivered and retried by the access point (and a
sweep addressed to one station costs the rest of the LAN nothing). A
first recheck runs twenty seconds after startup, since a camera or
two usually miss the startup probe, when all of them are asked at
once. The same probe also teaches the NAS's own kernel where the
camera is, which matters: Linux only looks a new address up by
broadcast, so until something did this go2rtc's dial couldn't even
leave the box for a camera that sleeps through broadcasts. The verified
address goes into the stream URL, the dashboard, MQTT and
`/api/cameras` (`cloud_ip` keeps the cloud's value), and shows up as
a `lan_ip` event on `/metrics`. A camera the bridge can't find keeps
whatever address it had, so nothing is ever worse than before.

Requirements: `network_mode: host` (TUTK needs it anyway) and
`CAP_NET_RAW`, which Docker grants by default. Without raw sockets
the bridge falls back to reading the kernel's neighbor cache, which
can trail a moved camera by a minute or so. The startup log says
which engine is active (`LAN IP resolver ready engine=arp`).

To see the resolver at work, open a camera's detail page: the
**Network** box shows the address the cloud reported, when the bridge
last verified the camera and by which route (cloud address, last
known address, neighbor cache, LAN sweep), how many sweeps in a row
missed it, and which engine is running. The same fields are in
`/api/cameras` as `lan_ip_source`, `lan_ip_verified_at` and
`lan_sweep_misses`.

For the odd camera ARP can't reach (on a VLAN the container doesn't sit
on, say) the same box has a **Pinned** field: type the address, click
**Pin**, and the bridge uses it no matter what the cloud or the
resolver say, across restarts, until you **Clear** it. Pins are kept by
MAC in the state file and only make sense for cameras dialed on the
LAN (TUTK, Gwell P2P); WebRTC cameras are refused. A Gwell P2P camera
uses a new pin when gwell-proxy next connects to it. REST: `POST
/api/cameras/{name}/pin` with `{"ip":"192.168.4.151"}`, empty to unpin.

| Variable | Default | Description |
| -------- | ------- | ----------- |
| `LAN_IP_RESOLVE` | `true` | Verify TUTK cameras' LAN addresses by MAC before go2rtc dials them |
| `LAN_IP_SWEEP` | `true` | Allow the last-resort ARP sweep (paced, capped at a `/22`, throttled so an absent camera can't flood the LAN) |
| `LAN_IP_RECHECK` | `2m` | How often streaming cameras are re-verified; `0` disables |

### Cameras on another network

When a TUTK camera does not answer on the LAN, go2rtc asks the TUTK
servers for its address and connects to it over the internet. Video and
controls work as on the LAN. No port forwarding is necessary. The first
picture takes about 10 seconds.

- The camera must use DTLS. Current firmware does.
- Video and commands go between the bridge and the camera with DTLS
  encryption. The TUTK servers get the camera's ID and a hash of its key, not
  the video.
- Some routers do not permit a direct connection. The bridge then moves the
  camera to WebRTC after `TUTK_FALLBACK_THRESHOLD` failures, if Wyze serves
  the model over WebRTC. For a V3, use a VPN.
- With `GO2RTC_URL`, the external go2rtc must be our fork. AlexxIT's go2rtc
  ignores the option.

| Variable | Default | Description |
| -------- | ------- | ----------- |
| `TUTK_REMOTE` | `true` | Connect to TUTK cameras on another network; `false` keeps TUTK on the LAN |

### Dashboard

The dashboard follows your OS light/dark setting; the ◐ button in
the header overrides it (remembered per browser). The chips count
cameras, live streams, streams with no video and ignored cameras,
and the filter box narrows the grid by name, model or IP.

### Arranging the dashboard

Click **🔓 Arrange** in the header, drag tiles by the ⠿ handle into
the order you want, then click **🔒 Locked**. A locked grid has no
handles, so a stray touch on a phone can't shuffle it. The order is
saved in the bridge's state file, not the browser, so every device
sees the same grid; new cameras land at the end in name order.

While arranging, the ⟳ button on a tile turns its picture a quarter
turn per click, for cameras mounted sideways or upside down. That's a
view rotation: it applies to the tile and the detail page and is saved
with the layout, but the stream the camera sends (RTSP, HLS, Home
Assistant) is untouched. To flip the stream itself use the camera's
own flip settings (see the detail page).

The **▦** button in the header sets the size of the tiles: small, medium or large.
Each browser keeps its own size, so a laptop and a phone can be different.

### Camera controls

The bar below the video has the stream and recording buttons.
**⚙ Camera settings** opens a panel with the settings of the camera, on
tabs. The video stays in view, and the browser remembers the panel and its
tab. Esc closes it.

The **Bridge** tab has the settings of the bridge for this camera. The
bridge saves a change at once and does not restart:

| Setting | Shows for | Same as |
|---|---|---|
| Play by itself | All cameras | `AUTO_WAKE_<CAM>` |
| Scheduled snapshots | All cameras, when `SNAPSHOT_INTERVAL` is set | A name in `SNAPSHOT_CAMERAS`, but for one camera |
| Audio | All cameras but the WebRTC ones | `AUDIO_<CAM>` |
| Record all the time | All cameras | `RECORD_<CAM>` |
| Substream (off, SD, H.264) | All cameras. No SD for Gwell P2P cameras and the V1 | `SUBSTREAM_<CAM>`, `SUBSTREAM_CODEC_<CAM>` |
| A camera for each lens | Cam Pan Duo, Video Doorbell Duo | `SPLIT_LENSES_<CAM>` |
| Invert pan and tilt | TUTK pan cameras | `PTZ_INVERT_<CAM>` |

A choice on this tab wins over the environment variable or the add-on option.
**Default** goes back to it, and its label shows the value that it gives.
The Audio buttons below the video and the MQTT `audio` switch save the same choice.
The choices stay with the camera when its name changes.
With an external go2rtc, the tab does not have the recording, substream and lens settings.

There is a control on the other tabs for each MQTT command. A control shows only for a
camera that can take it, with the same rules as the MQTT discovery
entities:

| Control | Shows for | Sent through |
|---|---|---|
| Stop / Start (stream), Restart Stream | All cameras | go2rtc |
| Full screen | All cameras. An iPhone has it in the video controls only | your browser |
| HD / SD | TUTK cameras. The others set their own quality | go2rtc |
| Straighten | The Doorbell Pro. See [Doorbell Pro](#doorbell-pro-gw_be1) | your browser, and the bridge for the snapshots |
| Audio on / off | All cameras | go2rtc |
| Flip horizontal, flip vertical, bitrate, FPS, Take photo | TUTK cameras | the camera's TUTK session |
| Status light, IR LED, motion tagging | TUTK cameras, the devicemgmt models. No IR LED on Floodlight Pro | the camera's TUTK session, the Wyze cloud for a devicemgmt model, or a Gwell control session |
| Auto night vision turns on at dusk / dark | A TUTK camera that reports the setting (V3, V4), when the live view is open. Also the Pan v4, Bulb Cam Pan, Solar Cam Pan, Bulb Cam 2, V4 Lite, and the `GW_` cameras but the Doorbell Pro | the camera's TUTK session, the Wyze cloud, or a Gwell control session |
| IR range (far / near / off) | A TUTK camera that reports far and near IR LEDs, when the live view is open | the camera's TUTK session |
| Night vision (auto / on / off) | TUTK cameras, the devicemgmt models and the Doorbell Pro | TUTK, the Wyze cloud for a devicemgmt model with no `GW_` code, or a Gwell control session (some seconds, up to about a minute) |
| Date and time, logo, record sound, motion sensitivity | The same cameras as the status light, and the Doorbell Pro (sensitivity 1 to 5). No motion sensitivity on the V1, Outdoor Cam, Outdoor Cam v2 and Doorbell V1 | the camera's TUTK session, the Wyze cloud, or a Gwell control session |
| Wide dynamic range | The Doorbell Pro, Solar Cam Pan, Battery Video Doorbell, Bulb Cam 2, OG v2, Window Bird Cam and Battery Cam Pro | the Wyze cloud, or a Gwell control session |
| Sound detection, sound sensitivity | TUTK cameras but the V1, Outdoor Cam, Outdoor Cam v2 and Doorbell V1. Also the Pan v4 and Solar Cam Pan, and the Bulb Cam Pan, OG v2 and Window Bird Cam with only the sensitivity | the camera's TUTK session, or the Wyze cloud |
| Warning sound at motion, its type (voice or tone) and interval | V4, Bulb Cam, Floodlight v2 from firmware 4.53.6.0736, Lake cameras, Floodlight Pro, OG, OG 3X, OG v2, Window Bird Cam and Cam Pan Lite. The Cam Pan Duo and Doorbell Duo with only the switch | Wyze cloud |
| Rotate 180 degrees | Lake cameras but the Battery Video Doorbell, the Floodlight Pro, and the `GW_` cameras but the Doorbell Pro | the Wyze cloud or a Gwell control session |
| Motion detection | TUTK cameras, and all cameras through the cloud | TUTK first, then the Wyze cloud |
| Notifications | All cameras | Wyze cloud |
| Spotlight | A camera with its own light or a light accessory, not the garage door controller | TUTK or the Lake session first, then the Wyze cloud |
| Spotlight brightness | The V4, Floodlight v2, Floodlight Pro, Bulb Cam, Battery Cam Pro, OG v2, a V3 with the Floodlight accessory, and the Lake cameras with a light. On the V4, a change also turns the light on | TUTK, or the Wyze cloud |
| Flash with the siren | Floodlight v2, Bulb Cam, Floodlight Pro, OG v2, and the Lake cameras with a light | TUTK, or the Wyze cloud |
| Light on at motion, and how long (15 seconds to 5 minutes) | V4, Pan v4, Bulb Cam Pan, Solar Cam Pan, Battery Cam Solar, Floodlight Pro and OG v2. The Battery Cam Pro has no time, and the V4 Lite has only the time | Wyze cloud |
| Light on for a number of seconds | Pan v4, Solar Cam Pan, Battery Cam Pro | Wyze cloud |
| Ambient light, and its brightness | Floodlight Pro and Solar Cam Pan. It is not known if each Solar Cam Pan has it | Wyze cloud |
| Bulb, with brightness, white and color | Bulb Cam Pan and Bulb Cam 2 | Wyze cloud |
| Speaker volume | Battery Video Doorbell, Bulb Cam 2, Window Bird Cam | Wyze cloud |
| Power saving | Battery Video Doorbell, Video Doorbell Duo, Solar Cam Pan, Battery Cam Pro, Battery Cam Solar | Wyze cloud |
| Quick reply: the doorbell says a sentence | Doorbell V1 and V2, Battery Video Doorbell, Video Doorbell Duo (with two more replies), and the Doorbell Pro from firmware 1.0.64. The last two only while the stream runs | the Wyze cloud, or the Gwell video session |
| Ring as a chime, with the volume | V3, V4, Pan v3, Pan v4, Bulb Cam Pan, V4 Lite, Battery Video Doorbell, Battery Cam Solar, and the `GW_` cameras but the Cam Pan Duo and the doorbells | Wyze cloud |
| House chime (none, digital, mechanical), and how long a digital one sounds | Battery Video Doorbell | Wyze cloud |
| Siren | TUTK cameras, and the devicemgmt models with a siren, with `SIREN_ENABLED=true`. The Bulb Cam Pan, V4 Lite, Bulb Cam 2 and Battery Cam Solar only while the stream runs | TUTK or the Lake session first, then the Wyze cloud |
| Garage door (open / close) | A V3, V3 Pro or V4 with the garage door controller, with `GARAGE_ENABLED=true` | Wyze cloud |
| Power on / off | All cameras | Wyze cloud |
| **⟲ Reboot camera** | All cameras | Wyze cloud |
| Pan cruise | Pan cameras over TUTK, Pan v4, Bulb Cam Pan, Solar Cam Pan, Cam Pan Lite, Cam Pan Duo | the camera's TUTK session, the Wyze cloud, or a Gwell control session |
| Motor speed (1 to 3) | Pan v4, Bulb Cam Pan, Solar Cam Pan, Cam Pan Lite | the Wyze cloud, or a Gwell control session |
| Motion tracking | Pan cameras over TUTK, Pan v4, Bulb Cam Pan, Solar Cam Pan, Cam Pan Lite | the camera's TUTK session, the Wyze cloud, or a Gwell control session |
| Cruise point 1 to 4 | Pan cameras over TUTK, Lake and Gwell pan cameras | the camera's TUTK, Lake or Gwell session |

The devicemgmt models are the newer cameras that take their cloud
commands from another Wyze service: the Lake cameras, Battery Cam Pro,
Floodlight Pro, and each `GW_` camera but the Doorbell Pro. A camera that
does not have a setting gives an error for it. Most of the commands for these
models are not tested on a camera yet; reports are welcome.

Wyze has one garage door command, which moves the door either way.
The bridge reads the state of the door first, and does not move it when the
state is not known or in the 30 seconds after the last command. It cannot see
if something is in the way of the door. Without `GARAGE_ENABLED=true`
(**camera**, **Allow Garage Door** in the add-on), MQTT and Home Assistant
have only the state. This is not tested on a door yet.

The V3, the V4 and the OG are tested. A setting on the OG takes about 10
seconds, and longer when the bridge has just connected to a Gwell camera.

A change made here goes to the camera's MQTT state topic, so Home
Assistant stays in step. Green means the camera took the command, red
means it did not (the button's tooltip shows the error). The panel
reads the settings when it opens and marks the current values: over the
live stream's session on a TUTK camera, else from the Wyze cloud. A value
that the bridge cannot read stays unmarked. Siren on,
power off and reboot ask first. Power off stops the stream; power on
starts it. Reboot restarts the camera (the stream drops for about a
minute) and re-registers the go2rtc stream. Restart Stream only
re-registers the stream, and starts the retry waits of the camera from
the beginning. On the dashboard, a tile with no video has a **Reconnect**
button that does the same. A cruise point is one stored in the Wyze app.

The metrics page has a **Restart** button for go2rtc and, when it
runs, gwell-proxy (MQTT `bridge/<sidecar>/restart`). A go2rtc restart
drops every stream for some seconds.

REST, all `POST /api/cameras/{name}/...`:

| Path | Body |
|---|---|
| `property` | `{"property":"hor_flip","value":"on"}`, any name from the MQTT set table (`alarm` or `siren`) |
| `stream` | `{"action":"start"}` or `{"action":"stop"}` |
| `power` | `{"state":"on"}` or `{"state":"off"}` |
| `audio` | `{"enabled":true}` |
| `photo` | none |
| `ptz` | `{"action":"cruise","on":true}`, `{"action":"tracking","on":false}`, `{"action":"point","point":2}`, and the pan/tilt actions. A Lake or Gwell camera takes `move`, `step`, `point` and `home`, and `cruise` and `tracking` when it has them |
| `reboot` | none |
| `option` | `{"option":"auto_wake","value":"on"}`: `auto_wake`, `snapshot`, `audio`, `record`, `split_lenses` and `straighten` take `on` or `off`, `substream` takes `h264`, `sd` or `off`, `ptz_invert` takes `yes`, `no` or `follow`. An empty value is the default |

`GET /api/cameras/{name}/settings` reads the TUTK settings (live
session only, no wake), or the cloud settings of a devicemgmt model. `POST /api/sidecars/{go2rtc|gwell_proxy}/restart`
restarts a sidecar.

### What the badges mean

On the dashboard, a tile that is `streaming` with `live` video hides
its badges until you hover over it. Any other state shows them.

The green `streaming` badge means go2rtc accepted the stream; it says
nothing about video, because go2rtc only dials a camera when something
pulls the stream and never reports a failed dial. The second badge is
the honest one: `live` means bytes arrived in the last 30 seconds,
`idle` means nobody is pulling (normal), `no video` means something
is pulling but nothing is coming back, or go2rtc reported an error for
that stream — hover for the reason. When that happens the `streaming`
badge turns amber too, so a dead camera is never green, and
`/api/cameras` says the same thing as `stream_ok`. The dashboard's own players count
as pulling, and the error go2rtc sends a player when a dial fails is
read off on the way through, so a card you're looking at tells the
truth within a minute even when nothing else pulls that camera. If a
camera's connection is up but has gone silent while something is
pulling it (a V3 that drops off Wi-Fi mid-stream leaves go2rtc holding
a dead session, and every new viewer joins it), the bridge restarts
the stream on its own, at most once every two minutes, and sends the
dashboard's players to reconnect. The Restart Stream button does the
same by hand, and also disconnects every other viewer, such as an RTSP
client. The same goes for a camera whose dial failed and
has sent no video since, and for one that something has been pulling
for a couple of minutes with nothing coming back: the bridge puts the
stream back, waiting twice as long after each try that doesn't help
(30 seconds up to 10 minutes) and not at all for a camera the LAN
sweeps can't hear. A camera nobody is pulling is left alone, since
go2rtc only dials on demand and idle is normal. The dashboard's
players also start a moment apart instead of all at once, and any
player whose picture stops moving for 20 seconds reconnects by itself
(backing off for a camera that keeps failing), and each tile asks for
a single MSE stream rather than WebRTC and MSE at once. go2rtc's player waits
forever after a failed dial, which is why a card could spin while the
same camera opened instantly on its detail page. A `discovery timeout` on a TUTK
camera also triggers an immediate LAN IP recheck (see above). The
detail page shows when video last flowed and the last error; the
`/metrics` event log records every drop and recovery.

For scripts, read the health from these fields, not from `state`:

| Field (`/api/cameras`) | MQTT topic | Meaning |
| ---------------------- | ---------- | ------- |
| `state` | `<cam>/state` (`connected` / `disconnected`) | go2rtc accepted the stream. Says nothing about video |
| `stream_ok` | `<cam>/stream_ok` (`on` / `off`) | Streaming, video is not `no_video`, and no fresh connect error |
| `video` | `<cam>/video` | `live`, `idle`, `no_video` or `unknown` |
| `last_error`, `last_error_at`, `last_video` | `<cam>/video_attrs` (JSON) | The last go2rtc error for the camera and when video last flowed |
| `error_count` | | Failed connects plus failed dials |

`video` changes to `no_video` immediately on a go2rtc error, and 30 to 90
seconds after a stream goes silent. It changes back to `live` within 30
seconds after video starts again. A camera with no viewer is `idle`,
which is not a fault.

To reconnect a camera, send any payload to `<cam>/stream/restart`, or
press its Reconnect button entity in Home Assistant. The bridge
reconnects by itself too, with waits that become longer. This automation
does not wait for that. Use the entity IDs that Home Assistant shows for
your camera:

```yaml
alias: Reconnect the driveway camera
triggers:
  - trigger: state
    entity_id: sensor.wyze_<mac>_video
    to: "no_video"
    for: "00:03:00"
actions:
  - action: button.press
    target:
      entity_id: button.wyze_<mac>_reconnect
```

## Quick Start

```bash
docker run --restart unless-stopped \
  -p 5080:5080 -p 8554:8554 -p 8889:8889 -p 8889:8889/udp \
  -e WYZE_EMAIL=you@example.com \
  -e WYZE_PASSWORD=yourpass \
  -e WYZE_API_ID=your-api-id \
  -e WYZE_API_KEY=your-api-key \
  -v "$PWD/config:/config" \
  idisposablegithub365/wyze-bridge:latest
```

Then open `http://localhost:5080` for the WebUI. Keep the `/config`
mount: the state file there holds the Wyze login and everything you
set in the WebUI (ignore list, Settings rules, pinned addresses,
video quality, tile layout), and without it all of that is lost each
time the container is recreated.

Keep `--restart unless-stopped` (`restart: unless-stopped` in
compose). If the bridge crashes, Docker starts it again; without a
restart policy the container stays stopped. The bridge writes the
crash report to `crash.log` in `/config`, and the next start logs it
and keeps it as `crash.prev.log`. The HA add-on has a watchdog that
restarts it.

> [!TIP]
> **TUTK / older doorbell users:** if streams fail with `discovery
> timeout` and a packet capture shows ICMP `port unreachable` on the
> return path, Docker's bridge NAT is dropping the camera's UDP
> dial-back. Add `--network=host` (or `network_mode: host` in
> compose) — the bridge then binds directly to the host network and
> NAT is out of the way. The HA add-on already runs host-networked
> for the same reason.
>
> Still `discovery timeout` with host networking? Check the host's
> firewall. go2rtc sends discovery to the camera's UDP port 32761,
> but the camera can answer from a different port, so a stateful
> firewall such as UFW (default: deny incoming) doesn't treat the
> answer as a reply and drops it. UFW logs these as `[UFW BLOCK]`
> lines with `SRC=<camera IP>` and `PROTO=UDP`. Allow UDP from the
> camera's IP, e.g. `sudo ufw allow proto udp from 192.168.1.60`
> (one rule per camera; a DHCP reservation keeps the address fixed).

## Docker image tags

Published to both Docker Hub (`idisposablegithub365/wyze-bridge`) and
GHCR (`ghcr.io/idisposable/docker-wyze-bridge`). Both registries carry
the same image under the same tags.

| Tag | What it is | When to use |
| --- | ---------- | ----------- |
| `latest` | Newest released stable version. Auto-advanced by CI when a new `v*.*.*` tag is pushed. | Default for most users. |
| `4`, `4.5`, `4.5.0` | Semver-narrowed pins for the same release. `4.5` follows the newest 4.5.x patch, `4` follows the newest 4.x.y. | Pin the compatibility window you want. |
| `main` | HEAD of the `main` branch. **May advance between tagged releases** because CI commits `[skip ci]` version-bumps to the edge add-on config on `main`. The bridge code itself matches `latest`; the extra commits are add-on metadata. | Only if you need something merged to `main` between tags. |
| `edge` | HEAD of the `dev` branch. Bleeding-edge, may be unstable, refreshed by every dev push. Built with the [IDisposable/go2rtc](https://github.com/IDisposable/go2rtc/tree/edge) fork's `edge` head; release tags ship a pinned commit of that branch. Also published as `X.Y.Z-edgeYYYYMMDDHHMM` per build. | Testing unreleased fixes; HA add-on's "Wyze Bridge (Edge)" pins to this. |
| `sha-<40-char>` | Immutable per-commit pin. | Rollbacks, reproducible deployments. |

## Docker Compose

**Option A — pull the prebuilt image** (recommended):

```yaml
services:
  wyze-bridge:
    image: idisposablegithub365/wyze-bridge:latest
    restart: unless-stopped
    # network_mode: host      # Uncomment for TUTK / doorbell users
                              #  hit by Docker bridge NAT dropping the
                              #  camera's UDP return path. When host
                              #  mode is on, omit the `ports:` block
                              #  below — host networking exposes them.
    ports:
      - 5080:5080            # WebUI + REST API
      - 8554:8554            # RTSP
      - 8889:8889            # WebRTC media (TCP)
      - 8889:8889/udp        # WebRTC media (UDP)
      # - 1984:1984          # go2rtc API and UI, ONVIF snapshot URL
      # - 8600:8600          # ONVIF (ONVIF_ENABLED=true)
    volumes:
      - ./config:/config                   # state, go2rtc.yaml
      - ./media:/media                     # snapshots + recordings land here
    environment:
      - WYZE_EMAIL=you@example.com
      - WYZE_PASSWORD=yourpass
      - WYZE_API_ID=your-api-id
      - WYZE_API_KEY=your-api-key
      # - BRIDGE_IP=192.168.1.50           # Required for WebRTC in-browser playback
      # - STREAM_AUTH=viewer:secret        # See Authentication section
      # - RECORD_ALL=true
      # - MQTT_HOST=homeassistant.local    # Enables MQTT auto-discovery
      # - ONVIF_ENABLED=true               # Also publish 8600 and 1984
```

Then `docker compose pull && docker compose up -d`.

The image has a `HEALTHCHECK` on `/api/health` (every 30s, after a 60s
start period). `docker ps` shows `unhealthy` when the WebUI stops
answering. A tool such as autoheal can then restart the container.

**Option B — build from source**. Clone the repo and use the shipped
[`docker-compose.yml`](docker-compose.yml) — it's already wired to
build the image locally from the current `docker/Dockerfile`:

```bash
git clone https://github.com/IDisposable/docker-wyze-bridge.git
cd docker-wyze-bridge
# Fill in credentials in docker-compose.yml (or a .env file)
docker compose up -d --build
```

Same environment / volumes / ports as Option A, just built from
whatever revision you have checked out. Useful for testing unmerged
branch changes.

**Architectures.** We publish `linux/amd64` and `linux/arm64` only.
32-bit ARM (`linux/arm/v7`, RPi 3 / RPi Zero 2 32-bit) isn't shipped
— the CI build failed on a go2rtc-fetch / base-image incompatibility
and hasn't been re-attempted. A native local build on an armv7 host
may work, but is unsupported.

## Stream URLs

Each camera is available at:

| Protocol | URL |
| -------- | --- |
| RTSP | `rtsp://HOST:8554/<camera_name>` |
| HLS | `http://HOST:5080/hls/<camera_name>.m3u8` |
| WebRTC (browser) | `http://HOST:5080/camera/<camera_name>` |
| Snapshot (JPEG) | `http://HOST:5080/api/snapshot/<camera_name>` |

Camera names are normalized: lowercase, spaces replaced with underscores
(`Front Door` → `front_door`).

### ONVIF

The bridge can serve each camera as its own ONVIF device, with one stream.
You add each camera to your NVR as a separate device.

Turn it on in one of these places:

- **Docker:** `ONVIF_ENABLED=true` in the `environment` section of
  `docker-compose.yml`. With port mapping, also publish 8600 (ONVIF), 8554
  (RTSP) and 1984 (snapshots).
- **Home Assistant add-on:** **Configuration** tab, section **onvif**,
  **Enable ONVIF**. The add-on uses the option names in the table.

A camera with a substream (`SUBSTREAM`, `SUBSTREAM_WIDTH`, `SUBSTREAM_CODEC`) is two devices:
`<camera_name>` and `<camera_name>_sub`. A camera with two lenses also has
`<camera_name>_lens1` and `<camera_name>_lens2`.

How to add a camera depends on what your NVR accepts:

| The NVR | What to do |
| ------- | ---------- |
| Finds ONVIF devices on the network | Nothing more. Discovery needs host networking, and the NVR on the same network as the bridge |
| Takes a full URL | Use `http://HOST:8600/onvif/<camera_name>/device_service`. All cameras share the port |
| Takes only a host and a port, such as UniFi Protect and the ONVIF integration of Home Assistant | Set `ONVIF_CAMERA_PORTS=true`. Each device then has a port of its own: use `HOST:8601`, `HOST:8602` and so on |

The WebUI's Settings page lists all the ONVIF devices with their ports, and a
camera's page shows its own. The startup log has them too (`ONVIF device up`).

`ONVIF_CAMERA_PORTS` uses the free ports from `ONVIF_PORT` + 1 up: 8601 with
the default 8600. The bridge saves them, so a camera keeps its port when you
add or remove another camera. To use another port, change it on the Settings
page; it works without a restart. The bridge refuses a port that it uses itself
(WebUI, RTSP, WebRTC and so on). A port that `ONVIF_PORT_<CAM>` sets can only
be changed in the configuration. With Docker port mapping, publish a range,
such as `8601-8620:8601-8620`.

| Environment variable | Add-on option | Default | Purpose |
| -------------------- | ------------- | ------- | ------- |
| `ONVIF_ENABLED` | `onvif.enabled` | `false` | Turn the ONVIF devices on |
| `ONVIF_CAMERA_PORTS` | `onvif.camera_ports` | `false` | Give each device a port of its own, at `/onvif/device_service` |
| `ONVIF_PORT` | `onvif.port` | `8600` | Port for all cameras |
| `ONVIF_PORT_<CAM>` | `onvif_port` in `camera.options` | | Set the port of one device yourself. For a substream, `<CAM>` ends in `_SUB` |
| `ONVIF_DISCOVERY` | `onvif.discovery` | `true` | Answer WS-Discovery on UDP 3702 and announce each device |
| `ONVIF_USERNAME`, `ONVIF_PASSWORD` | `onvif.username`, `onvif.password` | | ONVIF user. Empty uses the first `STREAM_AUTH` user, else the WebUI user when `BRIDGE_AUTH` is on, else no auth |

Each device has:

- the Device, Media, Media2 and PTZ services under its path. The
  camera MAC works in place of the name,
- a stable UUID made from the camera MAC, and the MAC as serial number
  and network interface address,
- one profile with the stream URI `rtsp://HOST:8554/<camera_name>` and
  the snapshot URI `http://HOST:1984/api/frame.jpeg?src=<camera_name>`,
- PTZ for pan cameras on TUTK: continuous, absolute and relative moves,
  stop, home and status. Pan/tilt needs an open stream. Lake and Gwell
  cameras have continuous moves, stop and home only.

Auth is WS-Security UsernameToken (digest or text) or HTTP Basic.
PasswordDigest tokens must have a `Created` timestamp within five
minutes of the bridge clock and a unique nonce (16–64 decoded bytes);
the same nonce cannot be reused while its timestamp is valid.
Clients use the same user for RTSP and the snapshot, so keep it the
same as the `STREAM_AUTH` user. When the ONVIF user is the RTSP user
(`STREAM_AUTH` with one user and no camera list), the stream URI
carries it, `rtsp://user:pass@HOST:8554/<camera_name>`, for clients
such as UniFi Protect that do not send it to RTSP on their own.

#### UniFi Protect

**Protect takes one camera from each IP address.** It knows a camera by the network MAC address of its IP address, not
by the MAC or serial number that the ONVIF device gives.
A second device on the bridge's address, also on another port, replaces the first one in Protect.
We [reported this to
Ubiquiti](https://community.ui.com/questions/Protect-treats-all-ONVIF-cameras-at-one-IP-address-as-one-camera-and-overwrites-the-adopted-one/71677934-e655-4907-a34e-eab0e2e2c9e0).

**Do not adopt a camera from Protect's list of found cameras.** All the devices
of the bridge have one address there, and Protect then changes between them:
the name, the picture and the thumbnail are of different cameras. Add the
camera by its port, as below. `ONVIF_DISCOVERY` can stay on for other NVRs. If
Protect still changes between cameras, turn it off.

To add one camera:

1. In the bridge, turn on `ONVIF_ENABLED` and `ONVIF_CAMERA_PORTS`. Protect
   asks for a user: set `ONVIF_USERNAME` and `ONVIF_PASSWORD`, or leave them
   empty if you use `STREAM_AUTH`. Restart the bridge.
2. For a camera that sends H.265, such as a Lake camera, also set
   `SUBSTREAM_CODEC_<CAM>=h264` (add-on: `substream_codec` in
   `camera.options`). Its `_sub` device is then H.264 in the full size of the
   camera. On a small host, use `SUBSTREAM_WIDTH_<CAM>=1280`
   (`substream_width`) instead: H.264, 1280 wide.
3. Open **Settings** in the WebUI and find the camera under **ONVIF
   devices**. Note its host and port. Use the substream for an H.265 camera.
4. In Protect, turn on **Settings > General > Discover 3rd-Party Cameras**.
5. If you adopted a camera of the bridge from the list, remove it.
6. On Protect's **UniFi Devices** page, use the help icon (question mark),
   then **try advanced adoption**, with the host and port from step 3 and the
   ONVIF user.

Protect shows "Invalid credentials" for port 8600 also when the user is
correct: that port needs the camera's path, which Protect does not take.
Do not add port 1984: that is go2rtc's ONVIF server, which gives all streams in
one device, and Protect then changes between the streams. Confirmed with
Protect 7.4 and a Cam V3, on the main stream and on the substream, and with a
Solar Cam Pan on its H.264 substream, with sound.

Protect reads the ONVIF settings of a camera only when it adopts it. After you
turn on the sound of a camera, or update from a version before 5.13.0, remove
the camera from Protect and add it again.

For more cameras, each one needs an IP address with a MAC address of its own.
With Docker, that is one bridge container for each camera on a `macvlan`
network, with a fixed `mac_address` and `FILTER_NAMES` set to that camera. We
have not tested this. The Home Assistant add-on has one address, so it can give
Protect one camera.

#### Limits

WS-Discovery needs host networking (`network_mode: host`). The profile
reports the nominal size of the quality (1920x1080 for HD, 640x360 for
SD); the bridge does not probe the stream. A camera with its audio on
announces its microphone. The codec is that of the last connection to the
camera, and G.711 before the first one. ONVIF has no name for Opus and PCM, so
a camera with one of these announces no microphone. There are no presets and no
events yet. A camera renamed in the Wyze app gets a new path; its UUID
stays the same.

go2rtc also has an ONVIF server, at
`http://HOST:1984/onvif/device_service`. It is one device with every camera's
stream as a profile, no WS-Discovery and no PTZ. Its user is the
single `STREAM_AUTH` user with no camera list, else
`GO2RTC_API_USERNAME`, else the first `STREAM_AUTH` user.

## Home Assistant

[![Open your Home Assistant instance and show the add add-on repository dialog with a specific repository URL pre-filled.](https://my.home-assistant.io/badges/supervisor_add_addon_repository.svg)](https://my.home-assistant.io/redirect/supervisor_add_addon_repository/?repository_url=https%3A%2F%2Fgithub.com%2FIDisposable%2Fdocker-wyze-bridge)

Click the badge (on a machine that can reach your HA instance) to
open the add-on store with this repo pre-filled. Then pick a channel:
**Wyze Bridge** (stable, tracks `main`) or **Wyze Bridge (Edge)**
(experimental, tracks `dev`). Setup docs live next to each add-on:
[stable](home_assistant/wyze_bridge/DOCS.md) /
[edge](home_assistant/wyze_bridge_edge/DOCS.md). If you also have
the Mosquitto broker add-on, cameras appear automatically via MQTT
discovery.

MQTT discovery needs Home Assistant 2024.11 or newer. The
[MQTT specification](DOCS/MQTT_SPEC.md) lists each topic and entity,
and [asyncapi.yaml](DOCS/asyncapi.yaml) has the topics in the AsyncAPI
format. For another program, `<cam>/capabilities` lists the controls
of a camera.

Auto-created entities per camera. `<mac>` is the camera MAC,
lowercased. HA gives these IDs to new entities. Entities that HA
already has keep their IDs, which HA made from the names.

- `camera.wyze_<mac>`: live stream + snapshot
- `select.wyze_<mac>_quality` (HD / SD, saved like the Settings page
  choice and kept in step with it), `switch.wyze_<mac>_audio`: runtime
  controls
- `switch.wyze_<mac>_stream`: starts and stops the stream
- `switch.wyze_<mac>_recording`: starts and stops recording, and
  flips with the record button
- `button.wyze_<mac>_step_left`, `_step_right`, `_step_up` and
  `_step_down`: turn a pan camera by one step of about 15 degrees while
  its stream runs
- The settings of the camera. On a camera that does not use TUTK they
  work with no stream. Home Assistant shows `unknown` for a Gwell setting
  until the bridge reads it: open the page of the camera, or publish to
  `wyzebridge/<cam>/param_info/get`
- `binary_sensor.wyze_<mac>_stream_ok` (Stream OK) and
  `sensor.wyze_<mac>_video` (Video: `unknown`, `idle`, `live`,
  `no_video`, with `last_error`, `last_error_at` and `last_video` as
  attributes). These stay available when the camera is down, so
  automations can trigger on them. See
  [What the badges mean](#what-the-badges-mean)

Bridge-wide entities:

- `sensor.wyze_bridge_cam_count` / `sensor.wyze_bridge_streaming` /
  `sensor.wyze_bridge_err_count`: counts
- `sensor.wyze_bridge_uptime`: seconds since start
- `sensor.wyze_bridge_rec_bytes`: total MP4 bytes
- `sensor.wyze_bridge_cfg_err`: non-zero = check the `/metrics` page
- `sensor.wyze_bridge_version` (diagnostic): the bridge version, with
  the go2rtc version and revision as attributes
- `binary_sensor.wyze_bridge_go2rtc_problem` and
  `sensor.wyze_bridge_go2rtc_restarts` (diagnostic): on when go2rtc
  does not answer, and the count of restarts since the bridge started.
  The attributes give the last restart reason and time. Not created
  with an external `GO2RTC_URL`
- `binary_sensor.wyze_bridge_gwell_proxy_problem` and
  `sensor.wyze_bridge_gwell_proxy_restarts`: the same for gwell-proxy,
  only when it runs
- `sensor.wyze_bridge_panics` and `sensor.wyze_bridge_gwell_proxy_panics`
  (diagnostic): the panics the bridge and gwell-proxy recovered from
  since the bridge started. A rising count means a part of the bridge
  fails again and again but no longer stops the bridge. The bridge
  sensor attributes give the last goroutine name, the time and the count
  of each name; the log has the stack

**Snapshot on a dashboard.** The `camera` entity shows the last
snapshot, so it has no image until one is taken. Set
`SNAPSHOT_INTERVAL` (for example `60`) or press the camera's Snapshot
button, then use a Picture Entity or Picture Glance card. For a fresh
frame on each refresh, use the Generic Camera integration with the
still image URL `http://HOST:5080/api/snapshot/<camera_name>` and the
bridge user, if auth is on.

**Ready-made dashboard.** `GET /dashboard.yaml` returns a full
Lovelace dashboard: a bridge status card and a picture-glance card for
each camera. To add it in HA:

1. On the WebUI's Settings page, click **Download dashboard.yaml**
   (or open `http://HOST:5080/dashboard.yaml`). Copy all of the text.
   The link shows only when MQTT is on.
2. Go to Settings > Dashboards > Add dashboard > New dashboard from
   scratch, and open the new dashboard.
3. Click the pencil, then the three-dot menu > Raw configuration
   editor. Replace all of the text with the copied text and save.

In the HA add-on, the entity IDs come from HA's entity registry, so
they match your entities. Elsewhere they are the IDs listed above; if
HA gave yours other IDs, change them in the text before you save.

This is a copy. After you add or rename a camera, do it again.

**Live video in HA (add-on only).** The MQTT camera has snapshots
only; MQTT cannot carry a stream. With `HA_STREAM_CAMERAS=true`
(add-on option `camera.ha_stream_cameras`), the bridge adds a Generic
Camera in HA for each camera when it starts to stream:
`camera.wyze_<mac>_live`, stream `rtsp://127.0.0.1:8554/<cam_name>`.
It has the name of the MQTT camera's device with ` (generic)` after
it, and the same area. HA plays it with its own go2rtc, and the ready-made dashboard uses it.
The bridge never deletes these; turning the option off leaves them in
HA.

## Configuration

Everything is controlled by environment variables. See
[MIGRATION.md](MIGRATION.md) for the full reference; the common ones:

| Variable | Required? | Description |
| -------- | --------- | ----------- |
| `WYZE_EMAIL` | yes | Wyze account email |
| `WYZE_PASSWORD` | yes | Wyze account password |
| `WYZE_API_ID` | yes | API ID from Wyze Developer Console |
| `WYZE_API_KEY` | yes | API Key from Wyze Developer Console |
| `WYZE_TOTP_KEY` | optional | TOTP secret for accounts with 2FA enabled |
| `BRIDGE_IP` | for WebRTC | Host IP that browsers reach the bridge at; injected as a WebRTC ICE candidate |
| `STREAM_LINGER` | no | Time that the session of a TUTK or WebRTC camera stays open after the last viewer leaves (default `30s`), so a move from the dashboard to the camera's page does not connect again. `0` ends it at once |
| `LAKE_LINGER` | no | Time that a Lake camera's session stays open after the last viewer leaves (default `15s`). A new viewer in that time gets the picture at once. `0` ends it at once |
| `GWELL_LINGER` | no | The same for an OG or a Window Cam (default `45s`) |
| `WEBRTC_PROFILE` | no | Profile go2rtc asks a WebRTC camera for, for example `2k`; `none` asks for nothing. Not set: the Bulb Cam asks for `2k` at quality `hd` (see [Bulb Cam](#bulb-cam-hl_bc)). Per camera: `WEBRTC_PROFILE_<CAM>` |
| `MQTT_HOST` | for MQTT | MQTT broker hostname (enables MQTT) |
| `LOG_LEVEL` | no | `trace` / `debug` / `info` / `warn` / `error` (default `info`). The bridge's own log only: go2rtc logs at `warn` |
| `FORCE_IOTC_DETAIL` | no | `true`: the bridge logs at `trace`, go2rtc at `debug`, and each `wyze://` source logs its TUTK handshake (`verbose=true`). Use it for stream problems |

### Per-Camera Overrides

An override changes one setting for one camera. You can make it in three
places. The first place in this list that has a value wins:

1. **The WebUI**: **Camera settings**, **Bridge** on the camera's page, and
   the quality, audio and ONVIF port controls. The change works at once and
   stays after a restart. The bridge saves it in the state file by the MAC
   address of the camera, so it also stays when you rename the camera. In
   Docker, `STATE_DIR` must be on a volume.
2. **A variable for the camera** (`AUDIO_<CAM>`), or its entry in **Per-Camera
   Overrides** (`camera.options`) in the add-on. The change needs a restart.
3. **The setting for all cameras** (`AUDIO`), then the default.

The one exception is the ONVIF port: `ONVIF_PORT_<CAM>` wins over the port on
the Settings page.

#### The camera name

`<CAM>` is the name of the camera in the Wyze app, in uppercase, with `_`
for each space. Letters without accents, digits, `_` and `-` stay. All other
characters go. The add-on's **Camera Name** is the same name in lowercase, as
in the stream URL.

| Name in the Wyze app | Stream and add-on | Variable |
|---|---|---|
| Front Door | `front_door` | `AUDIO_FRONT_DOOR` |
| Bob's Cam #2 | `bobs_cam_2` | `AUDIO_BOBS_CAM_2` |

If you rename a camera in the Wyze app, also change its variables or its
add-on entry.

#### All per-camera settings

| Variable | Add-on option | In the WebUI | Values | Not set |
|---|---|---|---|---|
| `QUALITY_<CAM>` | `quality` | HD / SD buttons, Settings page | `hd`, `sd`. TUTK cameras only | `QUALITY`, `hd` |
| `AUDIO_<CAM>` | `audio` | Audio buttons, Bridge tab | `true`, `false` | `AUDIO`, on |
| `RECORD_<CAM>` | `record` | Bridge tab | `true`, `false` | `RECORD_ALL`, off |
| `RECORD_CMD_<CAM>` | `record_cmd` | No | An [ffmpeg command](#custom-ffmpeg-command-record_cmd--record_cmd_cam) | `RECORD_CMD`, the built-in command |
| `AUTO_WAKE_<CAM>` | `auto_wake` | Bridge tab, **Play by itself** | `true`, `false` | Off for a [battery camera](#battery-cameras), on for the others |
| No | No | Bridge tab, **Scheduled snapshots** | On, Off | `SNAPSHOT_CAMERAS`, then the same as `AUTO_WAKE_<CAM>` |
| `SUBSTREAM_<CAM>` | `substream` | Bridge tab, **Substream**, SD | `true`, `false` | `SUBSTREAM`, off |
| `SUBSTREAM_CODEC_<CAM>` | `substream_codec` | Bridge tab, **Substream**, H.264 | `h264`, `none` | `SUBSTREAM_CODEC`, off |
| `SUBSTREAM_WIDTH_<CAM>` | `substream_width` | No | Pixels, at most 1280; `0` is off | `SUBSTREAM_WIDTH`, off |
| `SPLIT_LENSES_<CAM>` | `split_lenses` | Bridge tab, **A camera for each lens** | `true`, `false`. See [Cameras with two lenses](#cameras-with-two-lenses) | `SPLIT_LENSES`, on |
| No | No | **Straighten** button | On, Off. Doorbell Pro only | On |
| `PTZ_INVERT_<CAM>` | `ptz_invert` | Bridge tab, **Invert pan and tilt** | `yes`, `no`, `follow` | `follow` for the Pan v3, `no` for the others |
| `RTSP_URL_<CAM>` | `rtsp_url` | No, it has a login | The address of the camera's [own RTSP server](#rtsp-server-of-the-camera-v3-pan-v3-v4) | The normal connection |
| `WEBRTC_PROFILE_<CAM>` | `webrtc_profile` | No | For example `2k`; `none` asks for nothing. WebRTC cameras only | `WEBRTC_PROFILE` |
| `ONVIF_PORT_<CAM>` | `onvif_port` | Settings page | A free port. See [ONVIF](#onvif) | The shared port, or an automatic one |

The three substream settings are explained in
[go2rtc customization](#go2rtc-customization). A choice for **Substream** on
the Bridge tab replaces all three for the camera.

In Docker:

```yaml
environment:
  AUDIO: "true"
  AUDIO_BACKYARD: "false"           # no audio track for this camera
  AUTO_WAKE_FRONT_DOOR: "true"      # a doorbell on wires plays by itself
  SUBSTREAM_CODEC_PAN_V4: h264      # full-size H.264 for an H.265 camera
  RTSP_URL_COOP: rtsp://user:password@192.168.1.20:554/stream0
```

The same in the add-on, in the YAML view of the Configuration tab:

```yaml
camera:
  audio: true
  options:
    - cam_name: backyard
      audio: false
    - cam_name: front_door
      auto_wake: true
    - cam_name: pan_v4
      substream_codec: h264
    - cam_name: coop
      rtsp_url: rtsp://user:password@192.168.1.20:554/stream0
```

If an override has no effect, look at the Bridge tab: a choice there wins.
**Default** goes back to the variable or the add-on option, and shows its
value. For quality, choose the default in the **Video quality** table on the
Settings page.

#### Notes on some settings

`PTZ_INVERT_<CAM>` (add-on: `ptz_invert` in `camera.options`) is for a
pan camera that turns the wrong way. `yes` changes left with right and
up with down, `no` does not, and `follow` uses the flip settings of the
camera (Rotate 180 in the Wyze app). The default is `follow` for the Pan
v3 and `no` for the other models. It applies to the WebUI arrows, the
MQTT words `left`, `right`, `up` and `down`, and ONVIF. Positions in
degrees (`ptz_position`, `goto`, the cruise points) stay the camera's own.

With audio off, the stream of a TUTK, Gwell or Lake camera has no audio track,
and a TUTK or Lake camera has no intercom. The audio switch (WebUI, MQTT)
restarts the camera's stream if it runs. The bridge saves the choice, and it
wins over `AUDIO_<CAM>` and `AUDIO`.

Quality can also be set per camera at runtime: the **Video quality**
table on the Settings page, the HD / SD buttons on a camera's page,
the MQTT `quality` select, or `POST /api/cameras/{name}/quality` with
`{"quality":"sd"}` (`""` goes back to the default). The choice is
saved in the state file by MAC and beats `QUALITY_<CAM>` and
`QUALITY`; changing it restarts that camera's stream once. HD is the
camera's best (1080p on a V3, 2K on the 2K models), SD is 360p at a
much lower bitrate, which helps a camera on weak Wi-Fi. There's one
stream per camera, so the dashboard, Home Assistant, RTSP clients and
recordings all get the same one. Doorbells and Gwell cameras pick
their own and aren't listed.

### Per-Model Overrides

`MODEL_OVERRIDES` changes how the bridge treats a camera model. Use it for a
new model that the bridge does not know, or when a camera needs another
connection. It applies to all cameras of the model. The camera's page shows
the model code.

```bash
MODEL_OVERRIDES="HL_CAM4:is_webrtc=true;ME_BTC:lake_codec=h264"
```

An entry is `MODEL:flag=value,flag=value`, and `;` separates the entries. A
flag that you do not give keeps its built-in value. The change needs a
restart.

| Flag | What it does |
|---|---|
| `name` | The name of the model in the WebUI |
| `is_webrtc` | Streams over Wyze WebRTC |
| `no_webrtc` | Keeps the camera on TUTK when TUTK fails |
| `port_sweep` | Searches for the port of a TUTK camera that does not answer. See [Floodlight V2](#floodlight-v2-hl_cfl2) |
| `is_gwell`, `is_gwell_p2p` | Streams over Gwell on the LAN. Set the two flags |
| `gwell_lenses` | The number of lenses for the Gwell settings, such as night vision, 0 to 2. 0 turns them off. The known `GW_` cameras have it on |
| `stacked_lenses` | `2`: the picture has two lenses, one above the other. See [Cameras with two lenses](#cameras-with-two-lenses) |
| `is_lake` | Streams over Lake (Agora), and wins over the other connections. See [Lake cameras](#lake-cameras-hl_pan4-hl_bcp-me_wco3) |
| `lake_resolution`, `lake_codec`, `lake_sealed`, `lake_wakeup` | Settings of the Lake connection. Try `lake_codec=h264` when a Lake camera connects but gives no picture |
| `is_battery` | Adds the battery level, and leaves the camera asleep until you play it |
| `is_doorbell` | Adds the doorbell sensor and the ring event |
| `is_pan` | Shows the pan and tilt controls on a TUTK, Lake or Gwell camera |

In the add-on, use **Camera Model Registry**, **Model Overrides**. An entry
there works differently: it sets `is_gwell`, `is_gwell_p2p`, `is_webrtc` and
`is_pan` to off when you do not turn them on. Turn on each
one that the model needs. For example, a new Gwell pan camera needs
`is_gwell`, `is_gwell_p2p` and `is_pan`.

If an override makes a camera work, open an issue with the model code and the
flags, so that it becomes the built-in value.

### Camera Filtering

```bash
FILTER_NAMES=Front Door,Backyard    # Include these cameras only
FILTER_BLOCKS=true                  # Or exclude the listed ones
FILTER_MODELS=WYZECP1_JEF           # By model code (comma-separated)
FILTER_MACS=AA:BB:CC:DD:EE:FF       # By MAC
```

**Ignore list (4.7+).** Every camera card on the dashboard has a 🚫
button. Ignoring a camera drops it from go2rtc, hides it, stops the
reconnect attempts and LAN sweeps for it, and remembers its MAC in
the state file so it stays gone across restarts — handy for cameras
on your Wyze account that aren't on this LAN (a relative's house, a
shared camera). Ignored cameras are listed at the bottom of the
dashboard with a **Restore** button; restoring rediscovers right
away. The env filters above still apply first. REST: `GET
/api/ignored`, `POST /api/cameras/{name}/ignore`, `POST
/api/ignored/{mac}/restore`.

You usually don't have to go looking for them: once two LAN sweeps in
a row have failed to hear a camera's MAC, and it hasn't verified on
the LAN at all since the bridge started, its card grows a "Not on
this LAN?" note with an **Ignore it** button that does the same thing.
The note goes away for good the moment the camera verifies or sends
video, so a camera that was just rebooting doesn't get flagged for
long. `/api/cameras` reports the verdict as `lan_absent`.

**Camera rules (Settings page, 4.7+).** For the account-wide version of
the same problem, open **Settings** in the header. The **network
scope** switch has two positions: *any address* (the default, every
camera the cloud lists) and *local subnets only*, which skips cameras
whose address isn't on one of the bridge's own subnets, i.e. what
another house's cameras look like. There's a box for extra CIDRs that
should count as local (a camera VLAN the container doesn't sit on) and
the page shows the subnets it detected. Below that are lists by
nickname (one per line, `*` matches anything, case doesn't matter),
MAC and model, with a block-or-allow switch exactly like
`FILTER_BLOCKS`. Rules are saved in the state file and applied on the
spot: a camera they drop leaves go2rtc and the dashboard like an
ignored one (and comes back as soon as the rules let it), and the
**Excluded by rules** strip at the bottom of the dashboard lists each
one with the reason. The `FILTER_*` env vars still run first, and the
🚫 ignore list still applies on top. A camera the cloud has no address
for can't fail the scope check, so a camera that's merely unplugged
stays on the dashboard, and if the bridge can't tell what's local at
all (no LAN interface and no CIDRs listed) the scope excludes nothing
and the log says so. Note that two houses on the same brand of router
usually get the same default subnet, so the other household's cameras
can look local by address and need a name rule or the 🚫 instead.
REST: `GET`/`PUT /api/settings`, `GET /api/excluded`.

### go2rtc customization

The bridge manages go2rtc as a subprocess. Its listeners, API auth,
and stream set are all configurable without editing `go2rtc.yaml`
directly — restart-safe env vars feed into the generated config
each startup.

**Listener ports** (default 1984 / 8554 / 8889). Change when
something else on the host already wants those numbers — the
classic case is Frigate sitting on `:1984`:

```bash
GO2RTC_API_PORT=1985
GO2RTC_RTSP_PORT=8555
GO2RTC_WEBRTC_PORT=8890
```

**Basic auth on go2rtc's `/api/*`.** Set both vars. When either is
empty, go2rtc uses the first `STREAM_AUTH` user; with no
`STREAM_AUTH`, auth is off. Loopback clients do not need credentials.
The bridge forwards the same credentials internally
so the WebUI grid / HLS / WebRTC player keep working without a
browser prompt.

```bash
GO2RTC_API_USERNAME=admin
GO2RTC_API_PASSWORD=change-me
```

**Extra streams.** Register additional stream sources alongside the
Wyze cameras. Any URL scheme go2rtc understands (`rtsp://`,
`onvif://`, `ffmpeg:`, etc.). Camera names always win on collision.

```bash
GO2RTC_EXTRA_STREAMS=frigate_front=rtsp://frigate:8554/front,onvif_gate=onvif://user:pass@10.0.0.30
```

**Substreams.** A `<cam>_sub` stream for grid views and NVR detect
streams, or for a player that needs H.264:
`rtsp://HOST:8554/<cam>_sub`. A camera has one substream, of one of these
kinds:

| Setting | Source | Cost | Cameras |
|---|---|---|---|
| `SUBSTREAM=true` | TUTK: the camera's own SD channel (360p). WebRTC: a copy of the main stream, or a 640 transcode when the main stream asks for a profile. Lake: a 640 H.264 transcode | TUTK: a second session to the camera, no CPU. WebRTC and Lake: no second session; CPU only for the transcode | TUTK, WebRTC, Lake |
| `SUBSTREAM_WIDTH=640` | go2rtc transcodes the camera's stream with ffmpeg (H.264 baseline, 15 fps, at most 1.2 Mbps) while it has a viewer | One ffmpeg encode per camera while watched | All |
| `SUBSTREAM_CODEC=h264` | go2rtc transcodes the camera's stream to H.264 in its full size and frame rate (at most 8 Mbps) while it has a viewer | One large ffmpeg encode per camera while watched | All |

`SUBSTREAM_WIDTH` wins, then `SUBSTREAM_CODEC`, then `SUBSTREAM`.
`SUBSTREAM_<CAM>`, `SUBSTREAM_WIDTH_<CAM>` and `SUBSTREAM_CODEC_<CAM>` set
one camera; `false`, `0` or `none` turns that kind off for the camera.
`SUBSTREAM_CODEC_<CAM>=h264` also wins over the `SUBSTREAM_WIDTH` for all
cameras. The width is rounded down to even, at most 1280. All are off by
default. `SUBSTREAM_WIDTH` and `SUBSTREAM_CODEC` are not available with
`GO2RTC_URL`.

Set `SUBSTREAM_CODEC` only for a camera that sends H.265, such as the Pan
v4, with an NVR that needs H.264. The decode and the encode of 2K take
about 0.4 of a desktop CPU core, and of 4K about 0.7. A small ARM host
needs much more. If the picture stops or falls behind, use
`SUBSTREAM_WIDTH_<CAM>=1280`.

With `SUBSTREAM`, the camera sends two streams at once. Some models and
firmware cannot do this. If the main stream drops to SD, turn it off
for that camera and use `SUBSTREAM_WIDTH_<CAM>`. For Frigate detect,
which watches all the time, `SUBSTREAM` costs the host nothing. A
WebRTC substream is lower than the main stream only when the main
stream asks for a profile, such as `2k` on the Bulb Cam. Gwell
P2P cameras (each `GW_` ID) have no `SUBSTREAM`. The V1
(`WYZEC1`) streams only 1080p, so it has no `SUBSTREAM` either; use
`SUBSTREAM_WIDTH_<CAM>`.

```bash
SUBSTREAM=true             # SD channel for each TUTK and WebRTC camera
SUBSTREAM_GARAGE=false
SUBSTREAM_WIDTH_DOORBELL=480  # a transcode for a Gwell doorbell
SUBSTREAM_CODEC_PAN_V4=h264   # full-size H.264 for an H.265 camera
```

#### Cameras with two lenses

A Cam Pan Duo and a Video Doorbell Duo send the pictures of their two lenses
one above the other. The bridge also serves each lens as a camera:

| Stream | Cam Pan Duo | Video Doorbell Duo |
|---|---|---|
| `<cam>` | The two lenses, 2304x2592 | The two lenses, 1600x2280 |
| `<cam>_lens1` | The top lens, 2304x1296 | The top lens, 1600x1200: the street |
| `<cam>_lens2` | The bottom lens, 2304x1296: the one that pans and tilts | The bottom lens, 1600x1080: the doorstep |

Each lens has its own dashboard tile, RTSP, HLS and WebRTC stream,
snapshot (`/api/snapshot/<cam>_lens1`), MQTT thumbnail, Home Assistant
camera and ONVIF device. The controls and settings are those of the
camera. Recordings and the snapshot files have the full picture.

go2rtc makes a lens stream with ffmpeg (H.264, at most 8 Mbps) only while
it has a viewer, and each lens costs one encode: about 17% of two threads of
an i5-12500T, and 125 MB of memory. The camera keeps one connection. The
dashboard tiles, the camera page and the snapshots cut the full picture
themselves and need no encode. `SPLIT_LENSES=false` turns the
lens streams and tiles off, and `SPLIT_LENSES_<CAM>=false` does so for one
camera.

There are no lens streams when the camera streams over WebRTC, because one
lens is then a small picture in the other, and none with `GO2RTC_URL`. For
another Gwell model that sends two lenses one above the other, use
`MODEL_OVERRIDES=<MODEL>:stacked_lenses=2`, and tell us the model.

**Verbatim YAML escape hatch** — appended after the managed
section. Use for anything the knobs above don't cover. An `ffmpeg:`
section is merged with the presets of the bridge; your values win:

```bash
GO2RTC_EXTRA_YAML="publish:
  wyze_v3: rtmp://youtube/live/KEY
"
```

HA add-on users get the same knobs under **Configuration → go2rtc**.

### Snapshots

JPEG frames grabbed periodically or on sunrise/sunset events via go2rtc's
frame API.

```bash
SNAPSHOT_INTERVAL=60s                       # 60, 60s, or 5m. 0 disables
SNAPSHOT_PATH=/media/snapshots/{cam_name}/%Y-%m-%d
SNAPSHOT_FILE_NAME=%H-%M-%S                 # no extension; .jpg is appended
SNAPSHOT_KEEP=14d                           # retention; 0 = keep forever
SNAPSHOT_CAMERAS=front_door,backyard        # optional allowlist
LATITUDE=37.7749                            # enables sunrise/sunset capture
LONGITUDE=-122.4194
```

### Alerts

The bridge copies the motion and sound events of the Wyze cloud, with
their snapshots and clips, to local storage. The WebUI shows them. It also
sends each event at once to MQTT and to the webhooks, when you use them.

```bash
ALERTS_INTERVAL=5s                          # poll interval; 0 disables
ALERTS_PATH=/media/alerts
ALERTS_KEEP=7d                              # retention; 0 = keep forever
ALERTS_LOOK_BACK=10m                        # 0 disables
```

One call gets the events of all cameras. For fewer calls set a longer
interval, such as `ALERTS_INTERVAL=1m`; the events then come later. The add-on
option is **alerts**, **Poll Interval**. After an error the bridge waits
longer, up to one minute.

Home Assistant gets these entities for each camera:

- A sensor for motion, sound, smoke alarm, CO alarm, person, pet, vehicle and
  package, and for the button of a doorbell. Wyze does not say when an event
  ends, so a sensor is on for 30 seconds.
- An event entity with all of these, and a **Ring** event for a doorbell.

Person, pet, vehicle and package come from the tags of Wyze, which can need a
Wyze plan. Wyze lists a button press as motion first, so the doorbell gives a
motion event and then the ring. A camera sends no events over the LAN, so they
need the internet, and Wyze's own delay adds to the interval.

The webhook is `camera_event`:

```json
{"event": "camera_event", "camera": "front_door", "timestamp": "2027-01-01T12:00:04Z",
 "data": {"event_type": "person", "id": "...", "time": "2027-01-01T12:00:00Z", "tags": ["person"]}}
```

Wyze can add the tags and the clip of an event after the bridge has copied it.
At most one time each minute the bridge asks again for the incomplete alerts
that are not older than `ALERTS_LOOK_BACK`. Make it longer than
`ALERTS_INTERVAL`. The add-on option is **alerts**, **Look-Back Time**.

### Recording

`ffmpeg -c copy -f segment` per recording-enabled camera, pulling from
our own RTSP endpoint on loopback. Runs only while the camera is
streaming; stops automatically when the camera goes offline.

```bash
RECORD_ALL=true                                 # or RECORD_<CAM>=true
RECORD_PATH=/media/recordings/{cam_name}/%Y/%m/%d
RECORD_FILE_NAME=%H-%M-%S                       # no extension; .mp4 is appended
RECORD_LENGTH=60s                               # segment duration
RECORD_KEEP=7d                                  # retention; 0 = keep forever
```

#### Custom ffmpeg command (`RECORD_CMD` / `RECORD_CMD_<CAM>`)

Replace the built-in ffmpeg argv entirely when you need a different
container, hardware encoder, metadata overlay, or anything else:

```bash
# Global — all recording-enabled cameras use this
RECORD_CMD=ffmpeg -hide_banner -rtsp_transport tcp -i {rtsp_url} -c:v h264_nvenc -preset p6 -b:v 4M -f segment -segment_time {segment_sec} -strftime 1 {output_stem}.webm

# Or per-camera — this wins over the global for one camera
RECORD_CMD_FRONT_DOOR=sh -c 'ffmpeg -i {rtsp_url} -c copy {output} | tee /mnt/archive/front_door.mp4'
```

Supported tokens:

| Token | Value |
| --- | --- |
| `{cam_name}` / `{CAM_NAME}` | Normalized camera name (lower/upper) |
| `{rtsp_url}` | `rtsp://127.0.0.1:8554/<cam_name>` — our loopback RTSP |
| `{rtsp_host}` / `{rtsp_port}` | Host + port separately, for custom URL schemes |
| `{output}` | Expanded `RECORD_PATH/RECORD_FILE_NAME.mp4` |
| `{output_dir}` / `{output_stem}` | Split of the above — stem is everything before `.mp4` so you can write a different extension |
| `{segment_sec}` | `RECORD_LENGTH` in integer seconds |
| `{quality}` | `hd` or `sd` per camera |

**Invocation semantics:**

- The template is tokenized respecting double/single quotes (no shell
  by default, no variable expansion, no pipes). The program in the
  first position is `exec`'d directly.
- For pipes / shell features, prefix with `sh -c "..."` — you're
  opting in explicitly.
- Unknown tokens (like `{typo_here}`) fail parsing at the first spawn
  attempt; the bridge falls back to the built-in default argv for that
  camera and raises a config error visible on `/metrics` and
  `/api/health`. Recording for other cameras is unaffected.

### Authentication

- `BRIDGE_AUTH=true` + `BRIDGE_USERNAME` + `BRIDGE_PASSWORD` — gates the
  WebUI + REST API. In the Home Assistant add-on, requests from the
  Supervisor ingress gateway (`172.30.32.2`) do not need them.
- `STREAM_AUTH=viewer:secret` — RTSP / HLS / WebRTC streams require
  these credentials. Per-camera auth is not supported in this rewrite.
  When `GO2RTC_API_USERNAME` / `GO2RTC_API_PASSWORD` are not set, the
  go2rtc API on port 1984 also requires the first user.

go2rtc listens on port 1984 on all interfaces. When `STREAM_AUTH`,
`GO2RTC_API_USERNAME` and `GO2RTC_API_PASSWORD` are all empty, any
client that can reach port 1984 can use the go2rtc API and native UI
with no credentials. Set `STREAM_AUTH`, or both go2rtc API variables,
or do not publish port 1984.

With a reverse proxy in front of port 5080, block the path `/internal/`.
go2rtc and the Gwell proxy use it with no login, from the same host only.
The bridge refuses requests that come through most proxies, but not
through one that changes the `Host` header and adds no header.

## Ports

| Port | Purpose |
| ---- | ------- |
| 5080 | Bridge WebUI + REST API, HLS |
| 1984 | go2rtc native UI (optional; useful for probing/debugging) |
| 8554 | RTSP |
| 8889 | WebRTC media (TCP) |
| 8889/udp | WebRTC media (UDP) |
| 8600 | ONVIF, all cameras (when `ONVIF_ENABLED=true`) |
| 3702/udp | ONVIF WS-Discovery (when `ONVIF_ENABLED=true`) |

## Observability

The bridge exposes several operational endpoints at `http://HOST:5080`:

| Path | Purpose |
| ---- | ------- |
| `/metrics` | Human-readable HTML dashboard: issues panel, bridge summary, per-camera table, Wyze cloud API call stats, storage footprint, recent events log. Auto-refreshes every 10 seconds. |
| `/metrics.prom` | Prometheus-format exposition. Gauges + counters under the `wyze_bridge_` prefix with labels for camera, protocol, endpoint. Unauthenticated by default so Grafana / VictoriaMetrics scrapers work without any extra config. |
| `/api/metrics` | Same snapshot as `/metrics` but as JSON — convenient for scripting or piping into other tooling. |
| `/api/health` | Compact health check: `{status, version, uptime, config_errors, issues}`. `status` flips to `"degraded"` whenever the issues list is non-empty, which maps cleanly to a HA `binary_sensor`. |
| `/dashboard.yaml` | Auto-generated Home Assistant Lovelace dashboard referencing the MQTT discovery entities the bridge publishes — one glance card per camera with snapshot, recording indicator, and audio/quality controls. See [Home Assistant](#home-assistant) below. |

The full log goes to the standard output of the container. Read it with
`docker logs --since 10m wyze-bridge`, or on the **Log** tab of the add-on.

### Recording controls

Every camera card in the WebUI (and the single-camera page) has a
record pulse button. Clicking starts a per-camera ffmpeg segment
writer pulling from loopback RTSP; clicking again stops it. The same
toggle is available over:

- MQTT: `<topic>/<cam>/recording` (ON/OFF, retained). HA discovery
  publishes a `binary_sensor` by default.
- REST: `POST /api/cameras/<name>/record` with body
  `{"action":"start"|"stop"}` (empty body = start). Returns the
  resulting state, so a client can render from the authoritative
  answer rather than optimistically.

Whatever toggles recording fires an SSE `recording_state` event, so
all open browser tabs + the metrics page update live.

### Issues registry — what does `config_errors > 0` mean?

When the bridge hits a soft failure that an operator needs to know
about, the affected subsystem posts an entry to a process-wide
**issues registry** (keyed for deduplication) instead of silently
warning to the log. The registry feeds three surfaces:

| Surface | What you see |
| ------- | ------------ |
| `/metrics` HTML | A red **Issues** panel at the top of the page lists every open entry: severity, scope, camera (if camera-specific), one-line message, longer detail, and the offending raw value where useful. |
| `/api/health` JSON | `config_errors` is the open issue count; `issues` is the full list; `status` flips to `"degraded"` when non-empty. Suitable for a HA `rest` sensor or a uptime monitor. |
| HA MQTT discovery | `sensor.wyze_bridge_cfg_err` exposes the count for HA dashboards/automations. Auto-published when MQTT is configured. |

Current categories that report:

- **`auth`** — Wyze API login or token refresh failed (bad credentials, MFA without a configured `WYZE_TOTP_KEY`, Wyze
  cloud down). The bridge waits between failed logins (30 s, doubled to 15 min; the time Wyze gives for a rate limit).
  Cleared automatically when the next attempt succeeds.
  A restart of the bridge ends the wait.
- **`config`** — invalid `RECORD_PATH` / `RECORD_FILE_NAME` template (missing strftime tokens), malformed `RECORD_CMD`
  override, etc.
- **`record_cmd/<cam>`** — a per-camera `RECORD_CMD` template failed to parse; bridge fell back to the built-in argv.
- **`camera/chronic/<cam>`** — a camera has failed to connect ≥10 consecutive times (stuck in error state behind a
  5-minute backoff). Cleared when that camera next reaches `streaming`.

Each entry includes enough context to act: the camera name, the
specific setting at fault, and (where available) a hint about what
to change. Always start at `/metrics` — it groups everything in one
view.

## FAQ

**How does this work?**
For TUTK cameras, go2rtc speaks Wyze's P2P protocol directly (no SDK).
For Gwell cameras (OG, Pan Duo, Doorbell Pro), a small `gwell-proxy`
sidecar handles the Gwell/IoTVideo handshake. For the Bulb Cam,
go2rtc's built-in Wyze WebRTC handler calls our internal shim for the
KVS signaling URL and dials Wyze's server itself. The bridge
orchestrates auth, discovery, MQTT, and the WebUI.

**Does it use internet bandwidth when streaming?**
For TUTK and Gwell cameras on the same LAN: effectively zero — media
flows directly between the camera and the bridge over UDP. For WebRTC
cameras (Bulb Cam): the signaling goes through Wyze's cloud,
and media may route through Wyze's AWS TURN servers if the direct path
can't be negotiated.

**Can this work offline?**
Streaming alone can survive without internet for TUTK/Gwell cameras
already paired, but tokens and some commands eventually need the cloud.
WebRTC cameras need the internet every session to fetch the signaling
URL from Wyze.

**Why isn't `GW_BE1` / `GW_DBD` "supported" on upstream mrlt8?**
Upstream is TUTK-only. We stream these cameras over Gwell P2P, which
upstream does not have.

**What about Battery Cam Pro?**
The bridge streams it over WebRTC. This is not tested on a camera yet, so
please report how it works. The camera must be turned on.

## Architecture

```goat
Docker Container
├── wyze-bridge (Go binary, port 5080)
│   ├── Wyze API Client        — auth, camera discovery, get_streams
│   ├── go2rtc Manager         — subprocess, skeletal YAML, AddStream API
│   ├── Camera Manager         — state machines, reconnection, routing
│   ├── MQTT Client            — HA discovery, commands, state
│   ├── WebUI Server           — REST API, SSE, embedded UI, WebRTC shim
│   ├── Snapshot Manager       — interval, sunrise/sunset, pruning
│   └── Recording Manager      — ffmpeg per camera, segment pruning
├── go2rtc (managed sidecar, ports 1984 / 8554 / 8889 TCP and UDP)
│   ├── wyze://   source       — TUTK P2P (built in)
│   ├── http:     source       — MPEG-TS pulled from gwell-proxy
│   └── webrtc:   source       — native Wyze KVS (via our shim)
└── gwell-proxy (when GWELL_ENABLED, loopback port 5081)
    └── Gwell P2P, then MPEG-TS over HTTP that go2rtc pulls
```

## Development

```bash
go test ./...                     # run tests
go build -o wyze-bridge ./cmd/wyze-bridge
docker compose up --build         # Docker build + run
./cycle.sh                        # local dev cycle with .env.dev
```

See [DEVELOPER.md](DEVELOPER.md) for local dev / devcontainer setup.

## Attribution

This fork builds on work from several upstream projects:

- `idisposable/docker-wyze-bridge`
- `akeslo/docker-wyze-bridge`
- `kroo/wyzecam`
- `AlexxIT/go2rtc`
- `wlatic/hacky-wyze-gwell`
- `idisposable/docker-wyze-bridge`

The `go2rtc` sidecar is [github.com/IDisposable/go2rtc](https://github.com/IDisposable/go2rtc), a fork of
AlexxIT/go2rtc. Both are MIT. The `gwell` sidecar uses a vendored copy of the Go protocol packages from
[github.com/wlatic/hacky-wyze-gwell](https://github.com/wlatic/hacky-wyze-gwell), which is licensed under MIT.

 See [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md).

## License

[GNU AGPL v3](LICENSE)
