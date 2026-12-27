# Open issues and pull requests: triage

**Snapshot:** 2026-12-26 (UTC). 5.10.0 is the latest release.

**Repository:** [IDisposable/docker-wyze-bridge](https://github.com/IDisposable/docker-wyze-bridge)
**Scope:** 5 open issues and 2 open PRs.

This document sorts the backlog. It does not approve a merge. Check the current diff and tests before you take a change.

## Branch rules

- `dev` is the default branch. All changes go into `dev`.
- `main` accepts a PR from `dev` only (ruleset "Mainline only", check "main accepts dev only").
  A contributor PR that targets `main` cannot merge.
  Change its base to `dev`, or port it.
- A commit that takes a PR has `Closes #<PR>`.
  A commit that fixes an issue has `Fixes #<issue>`.
  A push to `dev` closes both.
- All builds use the [IDisposable/go2rtc](https://github.com/IDisposable/go2rtc) fork.
  Edge and beta builds use the head of its `edge` branch.
  Release builds use the commit pinned in `docker/Dockerfile`; a weekly workflow opens a PR when the branch moves.

## Closed since the 2026-12-20 snapshot

| Item | Result |
|---|---|
| #34 | ONVIF server (5.2.0). |
| #132 | Floodlight V2 port sweep (5.4.0). The reporter confirmed it. |
| #195 | Reimplemented from the PR's research: gwell-proxy sets night vision on `GW_DUO` and `GW_GC1` (DOCS/DESIGN.md 4.4). |
| #205 | Floodlight V2 and Bulb Cam light over K10790, with a switch in the WebUI. |
| #207 | OG over gwell-proxy MPEG-TS. Confirmed on 5.5.0, firmware 1.0.98. |
| #209 | go2rtc's KVS dial has a time limit. |
| #161 | Reimplemented from the PR's Lake client and gateway code, without its FFmpeg transcode (5.7.0). |
| #101, #168 | Doorbell V1: `hd` is 1728x1296 (5.9.0). The reporter of #101 confirmed it. `sd` (640x480) is not tested. |
| #130 | Frigate's own go2rtc is not our fork. Answered: use the bridge's RTSP streams. |
| #133 | Doorbell V2 streams on firmware 4.51.3.6791 for the reporter and a second user. |
| #145, #181 | OG on firmware 1.1.x streams over Gwell. Tested on 1.1.0.123. |
| #144 | Floodlight V2 uses WebRTC until the port sweep finds the TUTK port (5.4.0). #132 confirmed the sweep. |
| #147 | Pan v4 (#161) and Doorbell Duo (#170) work on 5.8.0. |
| #169 | Discovery timeout on a Docker bridge network. The reporter fixed it with host networking. |
| #170 | Doorbell Duo streams over Gwell on 5.8.0. A second user confirmed it, firmware 1.0.24.21. |
| #177 | Pan Duo gives both lenses over Gwell (5.8.0). |
| #203 | Pan v1 on TUTK SDK 3.1.10 (5.8.0). The reporter confirmed it. |
| #213 | OG spotlight switch and state (5.8.0). |
| #219 | Alert pictures and clips with a generic content type (5.10.0). |
| #60, #81, #90, #97, #103, #105, #124, #131, #136, #137, #140, #188, #210 | Closed. |

## Open PRs

| PR | Base | Author | Recommendation |
|---|---|---|---|
| [#167](https://github.com/IDisposable/docker-wyze-bridge/pull/167) | `dev` | KTheMan | **Wait for AlexxIT/go2rtc#2637.** microSD download through an external helper. #2637 is on the `sd-download` branch of the go2rtc fork, not on `edge`. |
| [#221](https://github.com/IDisposable/docker-wyze-bridge/pull/221) | `dev` | jaxzin | **Do not merge as it is.** Sends camera names and MAC addresses to one receiver over mutual TLS. It refuses each `GW_` device ID, its failures have no reason in the log, and `TestEdgeAddonMapsEveryEnvVar` fails. MQTT `<topic>/<cam>/camera_info` already has the MAC, IP address and model. The review of 2026-12-26 asks what is missing there. |

## Actionable issues

| Issue | Next step |
|---|---|
| [#218](https://github.com/IDisposable/docker-wyze-bridge/issues/218) | Closed. The Gwell first connection and the colors (5.10.0), confirmed by the reporter. Left: a test on a camera of the shorter wait after the network detect probe (5.10.1-edge); and two Gwell sessions on one camera, which the bridge cannot change. |
| [#216](https://github.com/IDisposable/docker-wyze-bridge/issues/216) | V4 and two Pan v2 on another network. On 5.9.0 all three give video over the internet, and the picture is not squished. Left: a test of the ONVIF stop, which the bridge now sends in order and tries again (5.10.0). The login page that the reporter asks for is `BRIDGE_AUTH`. |
| [#220](https://github.com/IDisposable/docker-wyze-bridge/issues/220) | Closed. Night vision for one lens of a `GW_DUO` in one write: the `modes` field (5.10.0). Left: a test on a camera. |
| [#222](https://github.com/IDisposable/docker-wyze-bridge/issues/222) | Closed. A camera for each lens of a `GW_DUO` (`SPLIT_LENSES`, 5.10.0). The reporter confirmed the streams and measured the load. Left: a test of the lens ONVIF devices and the Home Assistant cameras. |
| [#223](https://github.com/IDisposable/docker-wyze-bridge/issues/223) | Closed. Pan v3 directions follow the picture (`PTZ_INVERT_<CAM>`, 5.10.0), confirmed on an upright and an upside-down camera. The Pan v3 ignores the speed of K11002. The WebUI has a step size of 5, 15 or 30 degrees (5.10.1-edge). |
| [#203](https://github.com/IDisposable/docker-wyze-bridge/issues/203) | Closed. A second user tested the settings of a Pan v1, firmware 4.10.9.5575: the reads work, but K10620 and K10624 time out and the sound detection is `unknown`. Left: the writes, which this user offers to test. |
| Stream rotation | Open decision. Version 3 rotated the V1 doorbell with a transcode (`ROTATE_DOOR`, `ROTATE_CAM_<CAM>`); the bridge does not. #80 uses `transpose=1` in Scrypted. A rotated `<cam>_sub` is possible with the go2rtc ffmpeg source. |
| [#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170) | Closed. The new requests in it are done in 5.10.0: battery cameras stay asleep (`AUTO_WAKE_<CAM>`), and Stop stays across a restart. Left: the picture size of a `GW_DBD`, to know if `stacked_lenses=2` applies. |

## Model requests

Do not add a model without hardware evidence: discovery metadata, firmware and logs.

| Issue | Model | Evidence in the issue | Test to ask for |
|---|---|---|---|
| [#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184) | `GW_PANOG` Cam Pan Lite | Streams on 5.10.0, firmware 2.1.0.99, first picture after 30 s. The reporter asks for pan and tilt. | The next edge build has pan and tilt for the `GW_PANOG` and the `GW_DUO` over Gwell (move, step, waypoints and home). Ask for a test on both. |
| [#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162) | `ME_DB1` doorbell | Firmware 1.0.1.2388. The Lake session starts and two uids have sound, but there is no video. | The next edge build, which asks for H.264 (#80 needed it), with a charged battery. |
| [#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141) | `ME_WCO3` Solar Cam Pan | Video (H.265), pan and tilt, night vision and the status light work on 5.8.0. On 5.10.0 the live view does not start in Edge, and the battery level is not reported. | The next edge build: it changes to the H.264 substream when H.265 gives no picture, and reads the battery without MQTT. Ask if a substream is on, if the page shows the H.265 hint, and if MQTT is on. |
| [#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80) | `ME_DB1` doorbell, `GW_OG2` beta, `WYZEDB3` | The `ME_DB1` streams on 5.10.0 with `lake_codec=h264`, firmware 1.0.0.1689. It plays on the camera page but not in the dashboard tile. The `GW_OG2` streams. | Does the tile play after **Play**? Then the requests: larger tiles, and the narrow view of the `ME_DB1` (the command is not known). |

## Wyze cloud commands

From a source review of wyzeapy, ha-wyzeapi, wyze-sdk, jfarmer08/wyze-api, homebridge-wyze-smart-home and the old Python
bridge (2026-12-19).

| Item | Status |
|---|---|
| Devicemgmt models (`LD_CFP`, `AN_RSCW`, `GW_GC1`, `GW_GC2`, `HL_PAN4`, `ME_WCO3`) | **Done** (`internal/wyzeapi/devicemgmt.go`, with `HL_BCP`). Power, light, notifications and motion work on `HL_PAN4` and `HL_BCP` (#161). The siren of `HL_BCP` goes over the Lake session (`LakeSiren`) and works (#161). Commands and state (`devicemgmt-service-beta.wyze.com`) take the access token only; the notifications and motion toggles (`ai-subscription-service-beta.wyzecam.com`) also take the "Olive" signature. The OG light and state read are tested. Open: the toggles, which have less evidence.. No reboot command is known. |
| Commands a model does not have | **Not fixing at this time.** `GW_BE1` has no siren, power off or motion switch; `HL_DB2` has no power control; `WYZEC1-JZ` and `WYZECP1_JEF` have no siren. The bridge still sends them, and the cloud refuses or ignores them. |
| Floodlight v2 (`HL_CFL2`) light | Done over TUTK (K10790). The cloud `P1056` returns success and does nothing. |
| Garage door controller (`HL_CGDC`) | Done. With this accessory `P1056` is the door, so there is no cloud spotlight write and no spotlight entity. A garage door cover (`garage_door_trigger`, state on `P1056` or `P1301`) is a possible follow-up. |
| Outdoor Cam motion | Done. `WVOD1` and `HL_WCO2` use `P1029` alone (262f525). |
| Wi-Fi signal | Done. `wifi` from device list `signal_strength` (unit not known), `rssi` from `rssi` (dBm). |
| Battery | Done. Device list `electricity` for the battery models (ha-wyzeapi's list and `ME_WCO3`), `battery-level` on `AN_RSCW`, `ME_WCO3`, `ME_DB1` and `ME_BTC`, with or without MQTT. |
| Login back-off | Done. A failed login or a rate limit pauses the next login (wyzeapy#407, #412, #418). |
| Resolution names | Not done. `res` is the raw camera code; no code table found. |
| `sc` / `sv` keys | **Document note, no change.** `set_device_Info` sends a key pair that matches no source: the old bridge sends the default pair, wyzeapy sends `9f27...` / `9d74...`. The calls work today. If set_property starts to fail, try those pairs first. |

## Camera settings to add

No code and no test on a camera yet.
A model can accept a setting that its hardware does not have, so each row needs a test on a camera.
They are devicemgmt properties, except in rows 6 and 9.

| Order | Setting | Models | Work |
|---|---|---|---|
| 1 | Charging state and power source | `ME_WCO3`, `ME_DB1`, `ME_BTC`, `AN_RSCW`, `GW_DBD` | Small. Read only, in the same request as the battery level |
| 2 | microSD state, size and used space | Most models with a card slot | Small. Read only |
| 3 | Settings that the bridge has on other models: `wdr`, `night_trigger`, `speaker_volume`, `sound_detection`, `sound_sensitivity` | `ME_WCO3`: all but the volume. `ME_DB1`: `wdr`. `HL_BC2`: `wdr`, `night_trigger`, `speaker_volume`. `HL_PAN4`: `sound_detection` | Small. Table entries |
| 4 | Pan scan, tracking and motor speed | `GW_PANOG`: all. `ME_WCO3`, `HL_PAN4`, `HL_BCP`: scan and speed | Small. `pan_cruise` and `motion_tracking` exist for TUTK |
| 5 | Spotlight brightness | `GW_GC1`, `GW_OG2`, `AN_RSCW` | Small |
| 6 | Picture, motion and sound settings | `GW_PANOG`, `GW_OG2`, `GW_WC`, `GW_WBDC`, `GW_GC1B`, `GW_GC2`, `GW_DBD` | Maybe no code. Ask an owner to test `MODEL_OVERRIDES=<MODEL>:gwell_lenses=1` first |
| 7 | Light on at motion, and light on for a number of seconds | `HL_PAN4`, `ME_WCO3`, `AN_RSCW`, `HL_CAM4`, `LD_CFP` | Medium. The names are different on each family |
| 8 | Warning sound at motion: on or off, tone and interval | Lake and `GW_` models, `HL_CAM4`, `HL_BC`, `HL_CFL2` | Medium |
| 9 | Garage door cover in Home Assistant | V3, V3 Pro and V4 with the `HL_CGDC` | Medium. `garage_door_trigger`, state on `P1056` or `P1301`. It moves a door, so it needs a confirmation in the WebUI |
| 10 | Doorbell quick reply and chime ring | `ME_DB1`, `GW_DBD`, `HL_DB2`, `WYZEDB3`; the chime also on other models | Medium. The numbers of the voices and tones are not known |
| 11 | Ambient light | `LD_CFP`, `ME_WCO3` | Medium |
| 12 | Motion zone | Lake models, `LD_CFP`, `AN_RSCW`, `GW_OG2`, `WYZEC1-JZ`, `WYZECP1_JEF` | Large. Needs a grid editor in the WebUI |

Left out on purpose:

- Commands that can do harm: card format and eject, factory reset, firmware update, bind and share, Wi-Fi off.
- Settings of the Wyze service: push types, AI detection, event recording mode and schedules.

## Architecture

| Item | Plan |
|---|---|
| Lake pan and tilt | **Done** (`internal/lake/remote.go`, from SecKatie/ha-wyzeapi#1041). Move, step, waypoints and home in the WebUI, REST, MQTT and ONVIF (move, stop and home only; home not tested). Works on `HL_PAN4`, `HL_BCP` and `ME_WCO3`. |
| Lake source | A loopback websocket shim for go2rtc's `#format=lake`, and the Agora gateway session in the bridge, with no FFmpeg. Hardware test open. Protocol: [DOCS/LAKE_RESEARCH.md](DOCS/LAKE_RESEARCH.md). |
| Lake resolution guard | **Done**: the bridge asks for the top resolution with each control message, every 12 s. #215 found the drop on an `HL_BCP` and measured the same change there: back in 1 to 11 s. |
| `GW_DUO` night vision for one lens | **Done** in the gwell-proxy API (#220). The WebUI and MQTT set both lenses. |
| Not in the go2rtc fork | Keep Gwell out of go2rtc. In go2rtc, a Gwell hang stops all cameras, and the fork diverges more from upstream. The separate process costs some duplicate memory. |

## Close-out rules

- Close an issue when its fix is on `dev` and in an edge or beta build. Name the build in the comment.
- For an old device report, ask for a retest on the current edge build before you spend time on it.
- Keep go2rtc fork changes, upstream go2rtc changes and bridge changes as separate deliverables.
