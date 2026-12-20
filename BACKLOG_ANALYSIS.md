# Open issues and pull requests: triage

**Snapshot:** 2026-12-18 (UTC), after the 5.1.1 release (#202), for the 5.2.0-edge push.

**Repository:** [IDisposable/docker-wyze-bridge](https://github.com/IDisposable/docker-wyze-bridge)
**Scope:** 40 open issues and 3 open PRs, after the 5.2.0-edge push closes #157, #189 and #196.

This document sorts the backlog. It does not approve a merge. Check the current diff and tests before you take a change.

## Branch rules

- `dev` is the default branch. All changes go into `dev`.
- `main` accepts a PR from `dev` only (ruleset "Mainline only", check "main accepts dev only"). A contributor PR that targets `main` cannot merge. Change its base to `dev`, or port it.
- A commit that takes a PR has `Closes #<PR>`. A commit that fixes an issue has `Fixes #<issue>`. A push to `dev` closes both.
- All builds use the [IDisposable/go2rtc](https://github.com/IDisposable/go2rtc) fork. Edge and beta builds use the head of its `edge` branch. Release builds use the commit pinned in `docker/Dockerfile`; a weekly workflow opens a PR when the branch moves.

## Done since the 2026-12-17 snapshot

| Item | Result |
|---|---|
| #191, #185 | Taken (7a55fa4). |
| #194, #193, #153 | #194 taken (edce2ad). #193 closed in favor of #194. The go2rtc API uses the first `STREAM_AUTH` user when `GO2RTC_API_*` is not set (2583bce). |
| #198, #176, #143 | `dev` already had the code 2001 retry. The auth race fix, the empty-refresh guard and the warn-once log from #198 are ported (2d025d6). |
| #175 | Taken (dd8451d). |
| #199 | Taken (27f16fe). |
| #197, #180 | Taken in two parts: frozen-WebRTC recovery (0050c5d) and the reversible TUTK fallback (c9995ae). |
| #174, #163, #157 | NAL escaper taken (9e8dd90). On by default; gwell-proxy `-escape-nal=false` turns it off. No bridge env for it yet. |
| #173, #154, #149 | Relay reply fix and opt-in fast reconnect taken (2851ed7). The A/B and diagnostic flags are not taken. New options `gwell.stall_timeout`, `gwell.reconnect_delay`, `gwell.keep_publisher`. |
| #171 | Closed. `dev` does PTZ through go2rtc's control API. HA discovery buttons per direction are a possible follow-up. |
| #183 | Closed. Releases pin the go2rtc fork, which is upstream `v1.11.0` plus the Wyze changes. |
| #186, #187, #154, #138, #128, #123, #108, #106, #192 | Closed after `v5.1.0-beta.1`. |
| #182, #178, #135, #129 | Closed. Release builds now use the go2rtc fork, with PTZ and the talk-back fix. |
| #172, #148 | Bulb Cam on WebRTC with `WEBRTC_PROFILE` (reimplemented). The PR's `patches/` folder is not taken; AlexxIT/go2rtc#2324 is already in the fork at the pinned commit. |
| #200 | Release 5.1.0 merged. All 12 Copilot comments fixed (f4aa1f3 to 9e8d4a9). |
| #201, #202 | Release 5.1.1: go2rtc fork pin `394ef76`. The KVS client skips empty signaling frames (IDisposable/go2rtc@13b4d2c), and the fork has the pan cruise and motion tracking endpoints. |
| #157 | 5.2.0-edge: gwell-proxy survives an offline camera in the device list, and the Window Cam publishes at 20 fps. |
| #196 | 5.2.0-edge: requests from the Supervisor ingress address (`172.30.32.2`) skip bridge auth. |
| #189 | 5.2.0-edge: MQTT `stream_ok` and `video` entities with the last go2rtc error. |
| #34 | 5.2.0-edge: ONVIF server, one device per camera at `/onvif/<cam>/`, WS-Discovery, PTZ. Not tested on an NVR yet. |
| #188 | 5.2.0-edge: the go2rtc probe no longer panics with `verbose=true` and no audio (IDisposable/go2rtc@5b895fe). The V1 stream is still open. |
| #103 | `SUBSTREAM` (SD channel) and `SUBSTREAM_WIDTH` (transcode) on `dev` (0884e1b, c83f501). |
| #131 | Dashboard snapshot docs on `dev` (59b0297). |
| #137 | Closed. The flip switches exist since 4.3.0. |
| #81 | Power state from the device list `power_switch`; the Power switch sends cloud `power_on` / `power_off` (fcd95e6). |
| Camera settings | Local first through the go2rtc fork, then the right cloud command (`internal/camcmd`). Status light, motion tagging, bitrate, fps and local motion detection use IDisposable/go2rtc#2 (fork edc720b). A setting with no cloud command sends `wake=1`. |
| Readback | TUTK settings from K10020 and K10050 every 60s for a live session, and on `{cam}/{property}/get`. Cloud `get_property_list` every 5 min: notifications, siren, light, and motion detection for a camera with no TUTK session. |
| MQTT buttons | Per camera Reconnect; bridge restart for go2rtc and gwell-proxy. |
| #103 WebRTC | `SUBSTREAM` for WebRTC cameras: a second KVS session with no `#profile`. Not tested on a doorbell yet. |

## Open PRs

| PR | Base | Author | Recommendation |
|---|---|---|---|
| [#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161) | `dev` | t0nyz0 | **Retest after 5.1.0.** Pan v4 4K over Lake (Agora). Adds an FFmpeg transcode in the bridge for the H.264 preview, which the maintainer does not want. Its Lake client and gateway code are the base for a Lake source; see [DOCS/LAKE_RESEARCH.md](DOCS/LAKE_RESEARCH.md). Related: #141, #181. |
| [#195](https://github.com/IDisposable/docker-wyze-bridge/pull/195) | `dev` | jaxzin | **Retest after 5.1.0.** GW_DUO night vision over a gwell-proxy control socket, with no bridge client. `GW_DUO` streams over WebRTC, and gwell-proxy starts only for Gwell P2P cameras (OG, Window Cam). |
| [#167](https://github.com/IDisposable/docker-wyze-bridge/pull/167) | `dev` | KTheMan | **Wait for AlexxIT/go2rtc#2637.** microSD download through an external helper. Try #2637 in the go2rtc fork first. |

## Actionable issues

| Issue | Next step |
|---|---|
| [#180](https://github.com/IDisposable/docker-wyze-bridge/issues/180) | V4 WebRTC stalls after close 1001. The #197 recovery is on `dev`; ask for a retest on the next beta. |
| [#188](https://github.com/IDisposable/docker-wyze-bridge/issues/188) | Cam V1 (`WYZEC1`) on 5.1.0: K-auth works with `hltype=0x100`, then the camera drops after K10052 SetResolution with no frames. Make `0x100` the default for non-DTLS cameras in the fork, then find out what K10052 does on the V1. |
| [#179](https://github.com/IDisposable/docker-wyze-bridge/issues/179) | TUTK read ignores deadlines. The patch is for go2rtc; take it into the fork. |
| [#163](https://github.com/IDisposable/docker-wyze-bridge/issues/163) | The #174 escaper is in 5.1.0; ask for a retest. |
| [#149](https://github.com/IDisposable/docker-wyze-bridge/issues/149), [#190](https://github.com/IDisposable/docker-wyze-bridge/issues/190) | Window Cam freezes on the Gwell relay. The #173 fix is on `dev`; ask for a retest on the next beta, also with `gwell.stall_timeout`. |
| [#147](https://github.com/IDisposable/docker-wyze-bridge/issues/147), [#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170) | WebRTC cameras with no frames. Ask for a retest on the edge add-on with `force_iotc_detail` and `log_level: trace`. |
| [#133](https://github.com/IDisposable/docker-wyze-bridge/issues/133), [#168](https://github.com/IDisposable/docker-wyze-bridge/issues/168), [#101](https://github.com/IDisposable/docker-wyze-bridge/issues/101) | Doorbell DTLS failures after firmware updates. Get current logs. Merge duplicates when the cause is the same. |
| [#144](https://github.com/IDisposable/docker-wyze-bridge/issues/144), [#132](https://github.com/IDisposable/docker-wyze-bridge/issues/132) | Floodlight V2 discovery timeout. Ask for a retest with the LAN resolver and the firewall note (#175). |
| [#130](https://github.com/IDisposable/docker-wyze-bridge/issues/130) | Frigate's external go2rtc. Reproduce with the exact go2rtc version. |
| [#139](https://github.com/IDisposable/docker-wyze-bridge/issues/139) | V3 forced to WebRTC stalls with no SDP. Retest with the trace logging above. |
| [#145](https://github.com/IDisposable/docker-wyze-bridge/issues/145) | OG producer stub. Retest; LAN-direct may fix it. |
| [#169](https://github.com/IDisposable/docker-wyze-bridge/issues/169) | Discovery timeout. Point to the firewall note (#175) and the LAN resolver. |
| [#97](https://github.com/IDisposable/docker-wyze-bridge/issues/97), [#164](https://github.com/IDisposable/docker-wyze-bridge/issues/164) | V4 WebUI or decoder errors. The #199 player fixes are on `dev`; ask for a retest on the next beta. |
| [#90](https://github.com/IDisposable/docker-wyze-bridge/issues/90) | MQTT with RTSP firmware. Ask for a retest. |

## Model requests

Do not add a model without hardware evidence: discovery metadata, firmware and logs.

| Issue | Model | Evidence in the issue | Test to ask for |
|---|---|---|---|
| [#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184) | Indoor Cam Pan (`WYZECPANL`) | Firmware 2.1.0.136, no RTSP option. No log. | A `LOG_LEVEL=debug` discovery line. Then try `MODEL_OVERRIDES=WYZECPANL:is_webrtc=true,is_pan=true`. The 2.x firmware is not the 4.x TUTK line; that is a guess. |
| [#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162) | `ME_DB1` doorbell | Skipped for missing P2P params on 4.5.0; no LAN IP. TUTK gave `IOTC_ER_UNLICENSE` on the old bridge. | `MODEL_OVERRIDES=ME_DB1:is_webrtc=true,is_doorbell=true`. A WebRTC model now needs only MAC and model, so it gets past discovery. If KVS never answers, it is probably Lake, as `ME_WCO3` is. |
| [#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141) | `ME_WCO3` Solar Cam Pan | Skipped for missing P2P params. SecKatie/wyzeapy#336 played it live over Agora (Lake), not KVS, and uses devicemgmt for its settings. | None until there is a Lake source: [DOCS/LAKE_RESEARCH.md](DOCS/LAKE_RESEARCH.md). #161 has the Go client but gates it to `HL_PAN4` and does not send the `device/wakeup` call that wyzeapy#336 sends. |
| [#125](https://github.com/IDisposable/docker-wyze-bridge/issues/125) | Outdoor V2 (`HL_WCO2`) | Firmware 4.48.4.450, `dtls=false`, base station subnet, next to a `WVODB1`. Failed with `only DTLS cameras are supported`. | Retest on 5.1.1: the fork dials non-DTLS cameras now. If K-auth fails, try a `GO2RTC_EXTRA_STREAMS` copy of the URL with `&hltype=0x100` (see #188). |
| [#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80) | Battery video doorbell | No model code, no log. | A `LOG_LEVEL=debug` discovery line with the model code. |
| [#181](https://github.com/IDisposable/docker-wyze-bridge/issues/181) | OG (`GW_GC1`) firmware 1.1.0.123 | Full Lake flow from my.wyze.com; web live view needs a subscription. | Retest on 5.1.1: OG now streams over Gwell LAN-direct (7e62596), which may not need Lake. |
| [#177](https://github.com/IDisposable/docker-wyze-bridge/issues/177) | `GW_DUO` split lenses | racketier: gwell-proxy LAN-direct gives both lenses stacked, 2304x2592, no PIP. | `MODEL_OVERRIDES=GW_DUO:is_webrtc=false,is_gwell=true,is_gwell_p2p=true`, then split with the card's `view_box`. |

## Feature requests and support questions

| Issue | Next step |
|---|---|
| [#34](https://github.com/IDisposable/docker-wyze-bridge/issues/34) | ONVIF is in 5.2.0-edge. Ask for an NVR test (UniFi Protect, Blue Iris), then close. |
| [#81](https://github.com/IDisposable/docker-wyze-bridge/issues/81) | Power state from the Wyze device list on `dev` (fcd95e6). Close after the next edge build. |
| [#105](https://github.com/IDisposable/docker-wyze-bridge/issues/105) | Pan V3 cruise points. MQTT `pan_cruise` exists; cruise points do not. |
| [#140](https://github.com/IDisposable/docker-wyze-bridge/issues/140) | Outdoor v1 (`WVOD1`) behind a `WVODB1` base station: no stream on 4.6.0-beta (`only DTLS cameras are supported`). b27c100 (5.0.0) routes it through the base station. Ask for a retest on 5.1.1. |
| [#60](https://github.com/IDisposable/docker-wyze-bridge/issues/60) | Unraid. Community docs. |
| [#142](https://github.com/IDisposable/docker-wyze-bridge/issues/142), [#151](https://github.com/IDisposable/docker-wyze-bridge/issues/151) | Support questions. Answer and close. |
| [#122](https://github.com/IDisposable/docker-wyze-bridge/issues/122), [#127](https://github.com/IDisposable/docker-wyze-bridge/issues/127) | No usable detail. Ask once, then close. |

## Wyze cloud commands

From a source review of wyzeapy, ha-wyzeapi, wyze-sdk, jfarmer08/wyze-api, homebridge-wyze-smart-home and the old Python bridge (2026-12-19).

| Item | Status |
|---|---|
| Devicemgmt models (`LD_CFP`, `AN_RSCW`, `GW_GC1`, `GW_GC2`, `HL_PAN4`) | **Later.** Their cloud settings are on `devicemgmt-service-beta.wyze.com` (run_action, `get_iot_prop`) and `ai-subscription-service-beta.wyzecam.com` (toggles), with the "Olive" request signature. None of the bridge's P-id writes or actions reach them. The cloud poll skips them, and they have no notifications entity. |
| Commands a model does not have | **Not fixing at this time.** `GW_BE1` has no siren, power off or motion switch; `HL_DB2` has no power control; `WYZEC1-JZ` and `WYZECP1_JEF` have no siren. The bridge still sends them, and the cloud refuses or ignores them. |
| Floodlight v2 (`HL_CFL2`) light | **Not fixing at this time.** `P1056` returns success and does nothing. No source has a working command. |
| Garage door controller (`HL_CGDC`) | Done. With this accessory `P1056` is the door, so there is no cloud spotlight write and no spotlight entity. A garage door cover (`garage_door_trigger`, state on `P1056` or `P1301`) is a possible follow-up. |
| Outdoor Cam motion | Done. `WVOD1` and `HL_WCO2` use `P1029` alone (262f525). |
| Wi-Fi signal | Done. `wifi` from device list `signal_strength` (unit not known), `rssi` from `rssi` (dBm). |
| Battery | Not done. `P8` (old bridge) or device list `electricity` (ha-wyzeapi). |
| Resolution names | Not done. `res` is the raw camera code; no code table found. |
| `sc` / `sv` keys | **Document note, no change.** `set_device_Info` sends a key pair that matches no source: the old bridge sends the default pair, wyzeapy sends `9f27...` / `9d74...`. The calls work today. If set_property starts to fail, try those pairs first. |

## Architecture

| Item | Plan |
|---|---|
| gwell-proxy pull | Change gwell-proxy from publish to pull, so the P2P session runs only while there is a viewer. This removes the publish-only slots in `go2rtc.yaml`, the ffmpeg publish step and its timestamp flags. Options: an RTSP server in gwell-proxy (gortsplib) that go2rtc pulls, or go2rtc's `exec:` source on raw H.264 from stdout (check that go2rtc detects it). |
| gwell-proxy repo | Move gwell-proxy and the vendored Gwell code to its own repository. The Dockerfile builds it from a pinned commit, the same as the go2rtc fork. |
| Lake source | Lake (Agora) cameras: `ME_WCO3`, `HL_PAN4`. A loopback shim for go2rtc's webrtc source plus the Agora gateway session in the bridge, from #161, with no FFmpeg. Plan and protocol: [DOCS/LAKE_RESEARCH.md](DOCS/LAKE_RESEARCH.md). |
| Not in the go2rtc fork | Keep Gwell out of go2rtc. In go2rtc, a Gwell hang stops all cameras, the fork diverges more from upstream, and the GPL header of the vendored code mixes with go2rtc's MIT license. The separate process costs some duplicate memory. |

## Close-out rules

- Close an issue when its fix is on `dev` and in an edge or beta build. Name the build in the comment.
- For an old device report, ask for a retest on the current edge build before you spend time on it.
- Keep go2rtc fork changes, upstream go2rtc changes and bridge changes as separate deliverables.
