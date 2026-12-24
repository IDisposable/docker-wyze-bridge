# Open issues and pull requests: triage

**Snapshot:** 2026-12-24 (UTC). 5.9.0 is the latest release.

**Repository:** [IDisposable/docker-wyze-bridge](https://github.com/IDisposable/docker-wyze-bridge)
**Scope:** 16 open issues and 1 open PR.

This document sorts the backlog. It does not approve a merge. Check the current diff and tests before you take a change.

## Branch rules

- `dev` is the default branch. All changes go into `dev`.
- `main` accepts a PR from `dev` only (ruleset "Mainline only", check "main accepts dev only"). A contributor PR that targets `main` cannot merge. Change its base to `dev`, or port it.
- A commit that takes a PR has `Closes #<PR>`. A commit that fixes an issue has `Fixes #<issue>`. A push to `dev` closes both.
- All builds use the [IDisposable/go2rtc](https://github.com/IDisposable/go2rtc) fork. Edge and beta builds use the head of its `edge` branch. Release builds use the commit pinned in `docker/Dockerfile`; a weekly workflow opens a PR when the branch moves.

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
| #60, #81, #90, #97, #103, #105, #124, #131, #136, #137, #140, #188, #210 | Closed. |

## Open PRs

| PR | Base | Author | Recommendation |
|---|---|---|---|
| [#167](https://github.com/IDisposable/docker-wyze-bridge/pull/167) | `dev` | KTheMan | **Wait for AlexxIT/go2rtc#2637.** microSD download through an external helper. #2637 is on the `sd-download` branch of the go2rtc fork, not on `edge`. |

## Actionable issues

| Issue | Next step |
|---|---|
| [#147](https://github.com/IDisposable/docker-wyze-bridge/issues/147) | Pan v4: works on 5.8.0 (reported in #161). Doorbell Duo: same as #170. |
| [#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170) | Doorbell Duo (`GW_DBD`) gives no video. mrgarnica confirmed this on 5.3.0 on 2026-12-22 (firmware 1.0.24.37; signaling completes, no media) and offers the trace log. 5.8.0 streams it over Gwell; ask for a test. |
| [#133](https://github.com/IDisposable/docker-wyze-bridge/issues/133) | Doorbell V2 DTLS failure. The reporter and a second user now stream on firmware 4.51.3.6791, so the firmware does not block DTLS. The reporter runs a local build; ask for a test of 5.6.0, then close. |
| [#168](https://github.com/IDisposable/docker-wyze-bridge/issues/168), [#101](https://github.com/IDisposable/docker-wyze-bridge/issues/101) | Doorbell V1 (`WYZEDB3`): `hd` is 1728x1296, confirmed on the 5.9.0 edge build. `sd` (640x480) is not tested. A rotated stream is also asked for: the WebUI can turn the picture, but RTSP cannot without a transcode. Merge the two issues. |
| [#144](https://github.com/IDisposable/docker-wyze-bridge/issues/144) | Floodlight V2 discovery timeout. The port sweep is in 5.4.0, and #132 confirmed it. Close if the reporter does not answer. |
| [#213](https://github.com/IDisposable/docker-wyze-bridge/issues/213) | OG spotlight. Switch and state go through devicemgmt in 5.8.0. Tested on an OG on 2026-12-22: the `spotlight` write switches the light, and the cloud state follows in 3 s, also when a Wyze rule or motion switches it (one motion light was on for 42 s). A `floodlight` write is accepted and does nothing. The bridge reads every 25 s. Open: the siren, which the OG does not report. |
| [#203](https://github.com/IDisposable/docker-wyze-bridge/issues/203) | Pan v1 on TUTK SDK 3.1.10: login works, then K10000 gets no answer. The `0x09` messages are the receive counters of the newer protocol, and say that the camera got no command. The go2rtc fork picks the protocol from the login reply (`0x0021`) since `a2ac15e7`. Needs a hardware test; a Cam v1 must also stream as before. AlexxIT/go2rtc#2248 shows the same messages. |
| [#216](https://github.com/IDisposable/docker-wyze-bridge/issues/216) | V4 and two Pan v2 on another network, over WebRTC with `MODEL_OVERRIDES`. `TUTK_REMOTE` connects over the internet (tested on V3 and V4). Ask for a test with no override: video and PTZ on the Pan v2. Open: the picture is squished over WebRTC. |
| [#130](https://github.com/IDisposable/docker-wyze-bridge/issues/130) | Frigate's external go2rtc. Reproduce with the exact go2rtc version. |
| [#145](https://github.com/IDisposable/docker-wyze-bridge/issues/145) | OG producer stub. Ask for a retest on 5.6.0: OG streams over Gwell LAN-direct, which go2rtc pulls as MPEG-TS. |
| [#169](https://github.com/IDisposable/docker-wyze-bridge/issues/169) | Discovery timeout. Point to the firewall note (#175) and the LAN resolver. |

## Model requests

Do not add a model without hardware evidence: discovery metadata, firmware and logs.

| Issue | Model | Evidence in the issue | Test to ask for |
|---|---|---|---|
| [#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184) | Indoor Cam Pan (`WYZECPANL`) | Firmware 2.1.0.136, no RTSP option. No log. | A `LOG_LEVEL=debug` discovery line, for the real model code: `WYZECPANL` is the store number. It is probably `GW_PANOG` (Cam Pan Lite), which 5.8.0 streams over Gwell. |
| [#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162) | `ME_DB1` doorbell | Skipped for missing P2P params on 4.5.0; no LAN IP. TUTK gave `IOTC_ER_UNLICENSE` on the old bridge. | 5.8.0 streams it over Lake. If there is no video, look at the codec the camera sends: the bridge offers H.265 only. |
| [#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141) | `ME_WCO3` Solar Cam Pan | SecKatie/wyzeapy#336 played it live over Agora (Lake), not KVS, and uses devicemgmt for its settings. | Video (H.265), pan and tilt, night vision and the status light work on 5.8.0. The live view stayed still in the browser, probably because it does not play H.265: the WebUI now plays the H.264 substream there. Open: the battery level and the sound. |
| [#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80) | Battery video doorbell | No model code, no log. | A `LOG_LEVEL=debug` discovery line with the model code. |
| [#181](https://github.com/IDisposable/docker-wyze-bridge/issues/181) | OG (`GW_GC1`) firmware 1.1.0.123 | Full Lake flow from my.wyze.com; web live view needs a subscription. | Retest on 5.6.0: OG streams over Gwell LAN-direct, so it does not need Lake. #207 is confirmed on this path. |
| [#177](https://github.com/IDisposable/docker-wyze-bridge/issues/177) | `GW_DUO` split lenses | racketier: gwell-proxy LAN-direct gives both lenses stacked, 2304x2592, no PIP. | Gwell is the default route in 5.8.0. Split with the card's `view_box`. The stream's color matrix value shows as green and magenta in Chrome on macOS, on WebRTC too. Confirmed on 5.8.0. Open reports: with no `token_cache.json` the first connection fails, because the handshake of `refreshDiscovery` is not counted in the 23 s spacing; the wait after the network detect probe takes 5 s of the start. |

## Wyze cloud commands

From a source review of wyzeapy, ha-wyzeapi, wyze-sdk, jfarmer08/wyze-api, homebridge-wyze-smart-home and the old Python bridge (2026-12-19).

| Item | Status |
|---|---|
| Devicemgmt models (`LD_CFP`, `AN_RSCW`, `GW_GC1`, `GW_GC2`, `HL_PAN4`, `ME_WCO3`) | **Done** (`internal/wyzeapi/devicemgmt.go`, with `HL_BCP`). Power, light, notifications and motion work on `HL_PAN4` and `HL_BCP` (#161). The siren of `HL_BCP` goes over the Lake session (`LakeSiren`) and needs a test. Commands and state (`devicemgmt-service-beta.wyze.com`) take the access token only; the notifications and motion toggles (`ai-subscription-service-beta.wyzecam.com`) also take the "Olive" signature. The OG light and state read are tested. Open: the toggles, which have less evidence. Also open: discovery sets the power state from `power_switch` and the state poll sets it from `iot-power`; if a camera gives different values, the MQTT power state changes back and forth. No reboot command is known. |
| Commands a model does not have | **Not fixing at this time.** `GW_BE1` has no siren, power off or motion switch; `HL_DB2` has no power control; `WYZEC1-JZ` and `WYZECP1_JEF` have no siren. The bridge still sends them, and the cloud refuses or ignores them. |
| Floodlight v2 (`HL_CFL2`) light | Done over TUTK (K10790). The cloud `P1056` returns success and does nothing. |
| Garage door controller (`HL_CGDC`) | Done. With this accessory `P1056` is the door, so there is no cloud spotlight write and no spotlight entity. A garage door cover (`garage_door_trigger`, state on `P1056` or `P1301`) is a possible follow-up. |
| Outdoor Cam motion | Done. `WVOD1` and `HL_WCO2` use `P1029` alone (262f525). |
| Wi-Fi signal | Done. `wifi` from device list `signal_strength` (unit not known), `rssi` from `rssi` (dBm). |
| Battery | Done. Device list `electricity` for the battery models (ha-wyzeapi's list and `ME_WCO3`), `battery-level` on `AN_RSCW` and `ME_WCO3`. |
| Login back-off | Done. A failed login or a rate limit pauses the next login (wyzeapy#407, #412, #418). |
| Resolution names | Not done. `res` is the raw camera code; no code table found. |
| `sc` / `sv` keys | **Document note, no change.** `set_device_Info` sends a key pair that matches no source: the old bridge sends the default pair, wyzeapy sends `9f27...` / `9d74...`. The calls work today. If set_property starts to fail, try those pairs first. |

## Architecture

| Item | Plan |
|---|---|
| Lake pan and tilt | **Done** (`internal/lake/remote.go`, from SecKatie/ha-wyzeapi#1041). Move, step and waypoints in the WebUI, REST, MQTT and ONVIF (move and stop only). Works on `HL_PAN4`, `HL_BCP` and `ME_WCO3`. |
| Lake source | A loopback websocket shim for go2rtc's `#format=lake`, and the Agora gateway session in the bridge, with no FFmpeg. Hardware test open. Protocol: [DOCS/LAKE_RESEARCH.md](DOCS/LAKE_RESEARCH.md). |
| Lake resolution guard | **Done**: the bridge asks for the top resolution with each control message, every 12 s. #215 found the drop on an `HL_BCP` and measured the same change there: back in 1 to 11 s. |
| `GW_DUO` night vision for one lens | Not started. The bridge sets both lenses; #195 can set the pan lens or the fixed lens alone. |
| Not in the go2rtc fork | Keep Gwell out of go2rtc. In go2rtc, a Gwell hang stops all cameras, the fork diverges more from upstream, and the GPL header of the vendored code mixes with go2rtc's MIT license. The separate process costs some duplicate memory. |

## Close-out rules

- Close an issue when its fix is on `dev` and in an edge or beta build. Name the build in the comment.
- For an old device report, ask for a retest on the current edge build before you spend time on it.
- Keep go2rtc fork changes, upstream go2rtc changes and bridge changes as separate deliverables.
