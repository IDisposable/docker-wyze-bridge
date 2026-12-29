# Wyze Bridge for Home Assistant

Stream your Wyze cameras via WebRTC, RTSP and HLS.
Video normally goes from the camera to the bridge on your LAN.
The Wyze cloud is necessary for the login and the camera list, which need a Wyze API key, and for the WebRTC setup of
doorbells and other WebRTC cameras. The video of the Pan v4, Bulb Cam Pan and Solar Cam Pan comes through Wyze's Agora
service on the internet.

## Setup

1. Install the add-on from the repository
2. In the **Configuration** tab, fill in the **Wyze** section:
   - **email** — your Wyze account email
   - **password** — your Wyze account password
   - **api_id** — API ID from [Wyze Developer Console](https://developer-api-console.wyze.com/#/apikey/view)
   - **api_key** — API Key from the same page
3. For WebRTC streaming, fill in the **Bridge** section:
   - **ip** — your Home Assistant host's LAN IP (required for in-browser WebRTC to work through ingress)
4. Start the add-on
5. Open the WebUI from the sidebar

The Configuration tab is grouped into collapsible sections: **wyze**, **bridge**, **camera**, **snapshot**, **record**,
**mqtt**, **filter**, **location**, **webhooks**, **alerts**, **onvif**, **gwell**, **models**, **go2rtc**, **debug**.
Anything beyond the fields above is optional.
Click "Show unused optional configuration options" to see the rest.
After an add-on update, reload the Configuration page before you save: a page loaded before the update can fail with
`Missing option`.

## MQTT Auto-Detection

If the Mosquitto broker add-on is installed, MQTT is auto-configured — leave the **mqtt** section empty and the bridge
picks up Mosquitto's host/credentials automatically.
Home Assistant discovery messages are published so cameras appear as entities without further setup.

To know if a camera shows video, use its **Stream OK** binary sensor or its **Video** sensor (`unknown`, `idle`, `live`,
`no_video`; the last go2rtc error is an attribute).
The camera's connected state says only that go2rtc accepted the stream.

## Camera Filtering

Under the **filter** section:

- **names**, **models**, **macs** — each is a list; the UI gives you an "Add" button per entry.
  Narrows which cameras the bridge exposes.
- **blocks** — when `true`, the lists above act as a block-list instead of an allow-list.

## Cameras Whose IP Changed

Wyze's cloud only knows a camera's IP from the last time the camera phoned home, so after a DHCP change the bridge used
to dial a dead address until a restart. The add-on runs with host networking, so the bridge can ask the LAN itself: it
verifies each TUTK camera's address by MAC (ARP) before go2rtc dials it, re-checks streaming cameras every couple of
minutes, and sweeps the subnet as a last resort.
All of that is on by default; the **camera** section has `lan_ip_resolve`, `lan_ip_sweep` and `lan_ip_recheck` if you
need to turn any of it off or change the interval.
The address that checked out is shown on the camera card and in `/api/cameras`.

## Cameras on Another Network

The bridge can show a TUTK camera, such as the Cam v3, Cam v4 or Pan v3, that is on another network.
When the camera does not answer on this network, the bridge asks the TUTK servers for its address and connects to it
over the internet. The video and the controls work as on this network.
No port forwarding is necessary. The first picture takes about 10 seconds.

Some routers do not permit a direct connection.
Then the bridge changes to WebRTC after a number of failures, for a model that Wyze serves over WebRTC.
The Cam v3 has no WebRTC, so for that camera use a VPN.
To use TUTK only on this network, set `tutk_remote` to off in the **camera** section.

If you do not want these cameras, they can be ignored from the WebUI with the 🚫 button on their card; they stay ignored
across restarts and can be restored from the strip at the bottom of the dashboard.
For the whole-account version, the WebUI's **Settings** page has a *local subnets only* switch that skips every camera
whose address isn't on this network, plus block or allow lists by name, MAC and model.
Those live in the bridge's state file, not in the add-on options, so they apply right away without a restart.

## Recording

Under the **record** section:

- **all** — `true` records every camera; per-camera overrides via `camera.options` below still apply.
- **path** — directory template. HA default: `/media/wyze_bridge/recordings/{cam_name}/%Y/%m/%d`.
- **file_name** — filename template; `.mp4` auto-appended. Default: `%H-%M-%S`.
- **length** — segment length. Examples: `60s`, `5m`, `1h`.
- **keep** — auto-delete segments older than this. `0` = keep forever. Examples: `7d`, `72h`.

## Snapshots

Under the **snapshot** section:

- **path** — directory template. HA default: `/media/wyze_bridge/snapshots/{cam_name}/%Y/%m/%d`.
- **file_name** — filename template; `.jpg` auto-appended. Default: `%H-%M-%S` (time-of-day).
- **interval** — seconds between captures. `0` disables periodic capture.
- **keep** — auto-delete old snapshots. Same format as `record.keep`.
- **cameras** — list of camera names to restrict snapshots to.
  Empty list = all cameras, but interval snapshots do not wake a battery camera that is not in the list.

Both `path` and `file_name` accept `{cam_name}`, `{CAM_NAME}`, and strftime tokens `%Y %m %d %H %M %S %s`.
Subdirectories in `path` are created automatically.

### Snapshot on a dashboard

With MQTT on, each camera's main entity (the `camera` entity with the camera's name) shows the last snapshot.
It has no image until a snapshot is taken, so do one of these:

- Set **snapshot.interval**, for example `60`. The image then updates every 60 seconds.
- Press the **<camera name> Snapshot** button entity, or call it from an automation.

Show it with a **Picture Entity** or **Picture Glance** card on that camera entity.

For a fresh frame on each refresh, add the **Generic Camera** integration with the still image URL
`http://<HA host IP>:5080/api/snapshot/<cam_name>`.
If bridge auth is on, enter the bridge username and password.

### Ready-made dashboard

The bridge makes a full dashboard with a status card and a card for each camera. To add it:

1. In the bridge's Web UI, open **Settings** and click **Download dashboard.yaml** (or open
   `http://<HA host IP>:5080/dashboard.yaml`).
   Copy all of the text.
2. Go to **Settings > Dashboards > Add dashboard > New dashboard from scratch**, and open the new dashboard.
3. Click the pencil, then the three-dot menu > **Raw configuration editor**.
   Replace all of the text with the copied text and save.

The entity IDs come from Home Assistant's entity registry, so they match your entities, also the ones you renamed.
The **Diagnostics** card opens the add-on's Web UI.

The dashboard is a copy. After you add or rename a camera, do these steps again.

### Live video in Home Assistant

The MQTT camera entity shows snapshots only; MQTT cannot carry a stream.
For live video, turn on **camera.ha_stream_cameras**.
When a camera starts to stream, the bridge adds a **Generic Camera** for it in Home Assistant, with the name of the MQTT
camera's device followed by ` (generic)` and in the same area, with the entity `camera.wyze_<mac>_live` and the stream
`rtsp://127.0.0.1:8554/<cam_name>`. Home Assistant plays it with its own go2rtc, also away from home.
The ready-made dashboard then uses it, with `camera_view: live`.

- The bridge adds each camera one time and remembers it.
  If you delete one while the option is on, the bridge adds it again the next time that camera starts to stream.
- If Home Assistant cannot open the stream, the bridge tries again after 10 minutes. The add-on log tells why.
- Turning the option off does not remove the cameras. Delete them in **Settings > Devices & services > Generic Camera**.
- With **bridge.stream_auth** set to one user with no camera list, the stream URL has that user in it.

## Per-Camera Options

Add per-camera overrides under `camera.options`:

```yaml
camera:
  options:
    - cam_name: front_door
      quality: hd
      record: true
    - cam_name: backyard
      audio: false
      substream_width: 0
```

You can also set **auto_wake**, **audio**, **record**, the substream, **split_lenses** and **ptz_invert** on the
camera's page in the WebUI: **Camera settings**, **Bridge**.
The add-on does not restart. A choice there wins over the option here, and **Default** goes back to it.
The tab also has **Scheduled snapshots**, which wins over the **snapshot.cameras** list for that camera.
The audio switch in Home Assistant saves the same choice as the tab.

**rtsp_url** takes the video from the RTSP server of a Cam v3, Pan v3 or Cam v4:
`rtsp://user:password@<camera IP>:554/stream0`.
First turn on RTSP in the camera's Advanced Settings in the Wyze app.
Give the camera a fixed IP address in your router.
The camera controls continue to work.

**go2rtc.substream_width** (for example 640, at most 1280) adds a `<cam_name>_sub` stream to each camera at that width,
for grid views and NVR substreams: `rtsp://<HA host>:8554/<cam_name>_sub`. go2rtc transcodes it with ffmpeg only while
it has a viewer, and each viewer costs one encode, so check the CPU of a small host.
**camera.options[].substream_width** sets one camera's width; `0` turns it off for that camera.

**camera.options[].substream_codec: h264** makes a camera's `<cam_name>_sub` stream H.264 in the full size and frame
rate of the camera, at most 8 Mbps. Use it for a camera that sends H.265 (such as the Pan v4) and an NVR that needs
H.264, such as UniFi Protect. It wins over **go2rtc.substream_width**; the camera's own **substream_width** wins over
it. go2rtc transcodes only while the stream has a viewer, but the CPU cost is high: a 2K or 4K camera can be too much
for a small host, such as a Home Assistant Green.
If the picture stops or falls behind, use **substream_width: 1280**. **go2rtc.substream_codec** sets it for all cameras;
`none` turns it off for one.

**go2rtc.substream** adds the `<cam_name>_sub` stream from each TUTK camera's own SD channel (360p) instead, with no
transcode and no CPU cost. A WebRTC camera gets a copy of its main stream, with no second session.
When the main stream asks for a profile (**camera.webrtc_profile**, or `2k` on the Bulb Cam at quality `hd`), go2rtc
transcodes it to 640 wide instead. A Lake camera (Pan v4, Bulb Cam Pan, Solar Cam Pan) gets a 640 wide H.264 transcode,
for players that cannot show its HEVC stream.
Use it for Frigate detect. On a TUTK camera it opens a second session to the camera; if the main stream drops to SD,
turn it off for that camera with **camera.options[].substream: false**.
Substream Width and Substream Codec win when they are set, and are the only kinds for Gwell P2P cameras and the V1
(`WYZEC1`), which streams only 1080p.

**camera.split_lenses** (on by default) makes one camera for each lens of a Cam Pan Duo: `<cam_name>_lens1` is the top
lens and `<cam_name>_lens2` the bottom lens.
Each one has its own tile, RTSP stream, snapshot, Home Assistant camera and ONVIF device.
The stream `<cam_name>` keeps the full picture with the two lenses, and recordings use it. go2rtc makes a lens stream
with ffmpeg only while it has a viewer, and each lens costs one 1296p encode.
The WebUI needs no encode for its tiles.
If a small host cannot do the encode, use the full picture.
To have no lens cameras, turn the option off, or set **camera.options[].split_lenses: false** for one camera.
A Cam Pan Duo on WebRTC has one camera: that picture cannot be split.

**camera.options[].auto_wake** is for battery cameras.
The dashboard does not play a battery camera by itself: it shows the last picture and a **Play** button, and interval
snapshots leave the camera out. Set **auto_wake: true** for a doorbell that is on wires.
A recording, an NVR or a Home Assistant card that opens the stream always wakes the camera.

**camera.options[].ptz_invert** is for a pan camera that turns the wrong way: `yes`, `no` or `follow`.
`follow` uses the camera's Rotate 180 setting, and is the default for the Pan v3.
It has an effect on the WebUI arrows, the MQTT words `left`, `right`, `up` and `down`, and ONVIF.
MQTT positions in degrees stay the camera's own.

With **audio: false**, the stream of a TUTK, Gwell or Lake camera has no audio track, and a TUTK or Lake camera has no
intercom.

Camera names are matched case-insensitively; spaces become underscores.
Only letters, digits, and underscores are preserved — cameras with other punctuation in their Wyze-account names can't
be matched via this option.

## Location (sunrise/sunset snapshots)

Fill **location.latitude** and **location.longitude** to have the bridge capture an extra snapshot at civil sunrise and
sunset.

## Webhooks

Add entries to **webhooks.urls** (the UI gives a "+" Add button per URL).
The bridge POSTs JSON to each URL on every camera state change (offline → discovering → connecting → streaming → error).
HA validates each entry as a URL.

## Gwell Cameras (OG, OG 3X, Window Cam, Pan Duo, Doorbell Duo)

The **gwell.enabled** toggle controls Wyze's Gwell/IoTVideo cameras. The default is `true`.

| Model | Stream path |
|---|---|
| Each model code that starts with `GW_`, except GW_BE1 | gwell-proxy sidecar, directly on your LAN. If it fails again and again, the bridge tries WebRTC. |
| GW_BE1 (Doorbell Pro) | WebRTC through go2rtc. No sidecar. |

Set it to `false` to use WebRTC for these cameras. The OG (GW_GC1) has no WebRTC, so the bridge then skips it.

To keep the Pan Duo on WebRTC, add `GW_DUO` with `is_webrtc` on in **Model Overrides**.

## REST API / WebUI Auth

Under the **bridge** section:

- **auth** — when `true`, WebUI and REST API require HTTP Basic auth with `username` + `password`.
  The sidebar panel (ingress) does not ask for them: Home Assistant authenticates the user first.
  Direct access on port 5080 asks for them.
- **api_token** — bearer token for REST API requests specifically. Independent of `auth` and the username/password pair.
- **stream_auth** — `user:pass` applied to RTSP/WebRTC stream consumers via go2rtc.
  When **go2rtc.api_username** and **go2rtc.api_password** are empty, the go2rtc API on port 1984 also requires this
  user. Clients on the Home Assistant host (loopback) do not need it.

The add-on uses host networking, so port 1984 is open on the LAN.
When **stream_auth**, **go2rtc.api_username** and **go2rtc.api_password** are all empty, anyone on the LAN can use the
go2rtc API and native UI with no credentials.
Set **stream_auth**, or both **go2rtc.api_username** and **go2rtc.api_password**.

## ONVIF

Turn on **onvif.enabled** to serve each camera as its own ONVIF device, at
`http://<HA host>:8600/onvif/<cam_name>/device_service` (**onvif.port** sets the port).
The add-on log lists each URL (`ONVIF device up`).
For an NVR that takes only a host and a port, turn on **onvif.camera_ports**: each device then has a port of its own,
and keeps it. The ports start one above **onvif.port**: 8601 with the default 8600.
**Settings** in the WebUI lists the addresses, and you can change the ports there. **camera.options[].onvif_port** sets
the port of one camera yourself. With **onvif.discovery** on (the default), NVRs find the cameras through WS-Discovery
on UDP 3702.

A camera with a substream has a second ONVIF device for it, at `/onvif/<cam_name>_sub/device_service`.
Each device gives one stream only. Use this device for an NVR that does not play H.265 or does not let you select a
stream, such as UniFi Protect.

Each lens of a Cam Pan Duo also has a device, at `/onvif/<cam_name>_lens1/device_service` and
`/onvif/<cam_name>_lens2/device_service`.

UniFi Protect takes only one camera from each IP address, because it knows a camera by the network MAC address.
A second camera from the add-on, also on another port, replaces the first one in Protect.
Add the camera with its host and port (**try advanced adoption**).
Do not adopt one from the list of found cameras: Protect then changes between all the cameras of the add-on.
We [reported this to
Ubiquiti](https://community.ui.com/questions/Protect-treats-all-ONVIF-cameras-at-one-IP-address-as-one-camera-and-overwrites-the-adopted-one/71677934-e655-4907-a34e-eab0e2e2c9e0).

The ONVIF user is **onvif.username** / **onvif.password**, else the first **bridge.stream_auth** user, else the WebUI
user when **bridge.auth** is on. Clients use the same user for RTSP and snapshots, so keep it the same as the stream
user. When the ONVIF user is the **stream_auth** user (one user, no camera list), the stream URI carries it, for NVRs
such as UniFi Protect. Pan cameras on TUTK get PTZ: continuous, absolute and relative moves, stop and home.
Lake and Gwell cameras get continuous moves, stop and home only.
There are no presets and no events yet.

go2rtc also has an ONVIF server, at `http://<HA host>:1984/onvif/device_service`.
It is one ONVIF device, with one profile for each stream.
There is no WS-Discovery. Auth is WS-Security, with the **stream_auth** user (one user, no camera list), else
**go2rtc.api_username** / **go2rtc.api_password**, else the first **stream_auth** user.
There is no PTZ, and a client that takes one camera per device sees one camera only.

## Ports

| Port | Protocol | Purpose |
| ------ | ---------- | --------- |
| 5080 | TCP | WebUI (ingress), HLS at `/hls/<camera_name>.m3u8` |
| 1984 | TCP | go2rtc native UI |
| 8554 | TCP | RTSP |
| 8889 | TCP and UDP | WebRTC media |
| 8600 | TCP | ONVIF, all cameras (when enabled) |
| 3702 | UDP | ONVIF WS-Discovery (when enabled) |

The add-on uses host networking, so it opens these ports on the Home Assistant host itself, and the port mappings on the
add-on's Network tab have no effect. TUTK cameras need host networking: a camera can answer the bridge from a port other
than the one the bridge sent to, and Docker's NAT drops that answer.
OG cameras and the LAN IP check also need it. **go2rtc.api_port**, **go2rtc.rtsp_port** and **go2rtc.webrtc_port** move
go2rtc off ports that another add-on, such as Frigate, already uses.

### Edge and stable at the same time

Do not run the edge and stable add-ons at the same time.
Both use port 5080 for the WebUI, which is the ingress port and is not an option, so the second add-on cannot open it.
Moving the go2rtc ports does not change that.
A doorbell that streams over WebRTC (tested on the Doorbell Pro) also takes only one viewer session, so two bridges take
it from each other. Stop one add-on before you start the other.

## Support

For stream problems, turn on **debug.force_iotc_detail** and attach the go2rtc lines to the issue. **debug.log_level**
changes only the bridge's own log; go2rtc stays at `warn` until **force_iotc_detail** is on.

- [GitHub Issues](https://github.com/IDisposable/docker-wyze-bridge/issues)
- [Migration Guide](https://github.com/IDisposable/docker-wyze-bridge/blob/main/MIGRATION.md)
