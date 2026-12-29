# Open issues and pull requests: triage

**Snapshot:** 2026-12-29 (UTC). 5.13.0 is the latest release.

**Repository:** [IDisposable/docker-wyze-bridge](https://github.com/IDisposable/docker-wyze-bridge)
**Scope:** 5 open issues and 1 open PR.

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
| #213 | OG spotlight switch and state (5.8.0). The spotlight at motion and the card state work on 5.11.0; the camera has no spotlight brightness and does not report the used space. |
| #219 | Alert pictures and clips with a generic content type (5.10.0). |
| #228 | Reimplemented from the PR's idea: the bridge asks for incomplete alerts again by ID (5.12.1). |
| #60, #81, #90, #97, #103, #105, #124, #131, #136, #137, #140, #188, #210 | Closed. |

## Open PRs

| PR | Base | Author | Recommendation |
|---|---|---|---|
| [#167](https://github.com/IDisposable/docker-wyze-bridge/pull/167) | `dev` | KTheMan | **Wait for AlexxIT/go2rtc#2637.** microSD download through an external helper. #2637 is on the `sd-download` branch of the go2rtc fork, not on `edge`. |

## Actionable issues

| Issue | Next step |
|---|---|
| [#218](https://github.com/IDisposable/docker-wyze-bridge/issues/218) | Closed. The Gwell first connection and the colors (5.10.0), and the shorter wait after the network detect probe (5.11.0): the first picture of a `GW_DUO` comes in 2.1 s, not 7.1 s. Confirmed by the reporter. Left: two Gwell sessions on one camera, which the bridge cannot change. |
| [#216](https://github.com/IDisposable/docker-wyze-bridge/issues/216) | Closed. V4 and two Pan v2 on another network give video over the internet. On 5.11.0 the stop works, but a short click can turn a Pan v2 by about 90 degrees. 5.12.0 sends each stop 3 times, because one lost packet has this effect. Left: a test on the camera. The login page that the reporter asks for is `BRIDGE_AUTH`. |
| [#220](https://github.com/IDisposable/docker-wyze-bridge/issues/220) | Closed. Night vision for one lens of a `GW_DUO` in one write: the `modes` field (5.10.0). Left: a test on a camera. |
| [#222](https://github.com/IDisposable/docker-wyze-bridge/issues/222) | Closed. A camera for each lens of a `GW_DUO` (`SPLIT_LENSES`, 5.10.0), and pan and tilt over Gwell (5.11.0): four directions, a held move with a stop, and waypoints work on firmware 1.0.0.167. The log of a camera reply could start at a byte of the time; 5.12.0 corrects it. Left: a test of home, the lens ONVIF devices and the Home Assistant cameras. |
| [#223](https://github.com/IDisposable/docker-wyze-bridge/issues/223) | Closed. Pan v3 directions follow the picture (`PTZ_INVERT_<CAM>`, 5.10.0), confirmed on an upright and an upside-down camera. The Pan v3 ignores the speed of K11002. The WebUI has a step size of 5, 15 or 30 degrees (5.11.0). |
| [#203](https://github.com/IDisposable/docker-wyze-bridge/issues/203) | Closed. The settings of a Pan v1, firmware 4.10.9.5575, work: date and time, logo, motion and sound sensitivity, record sound and sound detection. Two writes of the sound sensitivity took about 30 s, with no error; the cause is not known. |
| [#231](https://github.com/IDisposable/docker-wyze-bridge/issues/231) | Slow and failed starts on 5.9.0 with two V3, two V2 and a Doorbell V2, against 4.5.0. Asked for a debug log of the dashboard and of one camera page. 5.10.0 and later changed the start of the cameras, so ask for a test on the latest release too. |
| Sound of Gwell cameras | Built in 5.13.0 (AAC, tested on an OG; G.711, tested on a Doorbell Pro). Left: a test on the Duo, the Video Doorbell Duo, the Window Cam and the Pan models. The intercom is not built. |
| Doorbell Pro over Gwell | The default in 5.13.0, tested on a doorbell on wires. Left: a test of one on its battery, and of one with no chime. |
| Stream rotation | Open decision. Version 3 rotated the V1 doorbell with a transcode (`ROTATE_DOOR`, `ROTATE_CAM_<CAM>`); the bridge does not. #80 uses `transpose=1` in Scrypted. A rotated `<cam>_sub` is possible with the go2rtc ffmpeg source. |
| [#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170) | Closed. The settings of a `GW_DBD` work on firmware 1.0.24.21, and its picture has the two lenses one above the other (1600x2280). 5.12.0 has a camera for each lens, Home Assistant settings that work with no stream, and the state of the alert switches. On 5.12.1 the order of the lenses is right and the motion detection switch works. 5.13.0 corrects the cut (1200 and 1080 lines), and Stop ends the viewers. Left: a test of both. |

## Model requests

Do not add a model without hardware evidence: discovery metadata, firmware and logs.

| Issue | Model | Evidence in the issue | Test to ask for |
|---|---|---|---|
| [#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184) | `GW_PANOG` Cam Pan Lite | On 5.12.0, firmware 2.1.0.99, the arrows, the step sizes, home, the points 1 to 4, pan cruise, motion tracking and the Home Assistant buttons work. The motor speed does nothing. | 5.12.1 sends the motor speed over Gwell. Asked for a test of speeds 1 and 3, and of ONVIF with a port for each camera. |
| [#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162) | `ME_DB1` doorbell | Works on 5.11.0, firmware 1.0.1.2388, with no override. The picture comes in about 15 s. | Close it. Ask if the sound works. |
| [#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141) | `ME_WCO3` Solar Cam Pan | The picture, the sound (audio stream 3), the battery level, the charging state and the microSD card work. In UniFi Protect the picture is clean on 5.12.1, but there is no sound: the ONVIF server announced none. The substream is `PCMU/8000/1`. | 5.13.0 announces the sound. Ask for a test in Protect. If G.711 stays silent there, transcode the sound to AAC. Home from Protect does nothing, also not on the reporter's Reolink camera. |
| [#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80) | `ME_DB1` doorbell, `GW_OG2` beta, `WYZEDB3` | The `ME_DB1` streams on 5.10.0 with `lake_codec=h264`, firmware 1.0.0.1689. On 5.12.0 the V1 doorbell looks right when turned, and the `GW_OG2` plays steadily. The top of the `ME_DB1` picture can be cut off. The `ME_DB1` lost 50% of its battery in some hours, with Scrypted connected. | Asked to compare the picture on the camera page with the Wyze app, and to try the tile sizes on a large screen. Does the drain stop without the Scrypted prebuffer? Left: the narrow view of the `ME_DB1` (the command is not known). |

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
They are devicemgmt properties, but a V4 has some of them as a P-id (`internal/wyzeapi/propsettings.go`).
Rows 10 and 12 are on hold.

| Order | Setting | Models | Work |
|---|---|---|---|
| 7 | Light on for a number of seconds | `HL_CAM4` | Medium. Three devicemgmt models have it. The command for a V4 is not known |
| 8 | Warning sound at motion: on or off, tone and interval | `HL_BC`, `HL_CFL2` | Small, but we have no camera to test. Try `P1075` to `P1077` of the V4 first |
| 10 | Doorbell quick reply and chime ring | `ME_DB1`, `GW_DBD`, `HL_DB2`, `WYZEDB3`; the chime also on other models | Medium. The numbers of the voices and tones are not known |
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
| Speak codecs | Open. A camera that asks for `opus/48000` or `aac/8000` cannot play a voice message: go2rtc has no FFmpeg template with that name (`go2rtcAudioArg` in `internal/webui/speak.go`). It is not known if a camera asks for one of these. |
| Not in the go2rtc fork | Keep Gwell out of go2rtc. In go2rtc, a Gwell hang stops all cameras, and the fork diverges more from upstream. The separate process costs some duplicate memory. |

## Close-out rules

- Close an issue when its fix is on `dev` and in an edge or beta build. Name the build in the comment.
- For an old device report, ask for a retest on the current edge build before you spend time on it.
- Keep go2rtc fork changes, upstream go2rtc changes and bridge changes as separate deliverables.
