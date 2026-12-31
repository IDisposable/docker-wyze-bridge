# Open issues and pull requests: triage

**Snapshot:** 2026-12-31 (UTC). 5.14.3 is the latest release.

**Repository:** [IDisposable/docker-wyze-bridge](https://github.com/IDisposable/docker-wyze-bridge)
**Scope:** 3 open issues and 1 open PR.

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
| #80 | `ME_DB1` (5.10.0), `GW_OG2` and the V1 doorbell work for the reporter. The larger tiles and the turned picture are in 5.12.0. |
| #101, #168 | Doorbell V1: `hd` is 1728x1296 (5.9.0). The reporter of #101 confirmed it. `sd` (640x480) is not tested. |
| #130 | Frigate's own go2rtc is not our fork. Answered: use the bridge's RTSP streams. |
| #133 | Doorbell V2 streams on firmware 4.51.3.6791 for the reporter and a second user. |
| #145, #181 | OG on firmware 1.1.x streams over Gwell. Tested on 1.1.0.123. |
| #141 | Solar Cam Pan: picture, sound, battery level, card state and home work. UniFi Protect shows a clean picture (5.12.1) and has the sound (5.13.0). |
| #147 | Pan v4 (#161) and Doorbell Duo (#170) work on 5.8.0. |
| #162 | `ME_DB1` works on 5.11.0, firmware 1.0.1.2388, with no override. |
| #169 | Discovery timeout on a Docker bridge network. The reporter fixed it with host networking. |
| #170 | Doorbell Duo over Gwell, firmware 1.0.24.21. The settings, the camera for each lens and its cut, the sound (AAC, 16 kHz) and Stop with an open page work on 5.13.0. |
| #177 | Pan Duo gives both lenses over Gwell (5.8.0). |
| #203 | Pan v1 on TUTK SDK 3.1.10 (5.8.0), and its settings, firmware 4.10.9.5575. The reporter confirmed both. Two writes of the sound sensitivity took about 30 s; the cause is not known. |
| #213 | OG spotlight switch and state (5.8.0). The spotlight at motion and the card state work on 5.11.0; the camera has no spotlight brightness and does not report the used space. |
| #216 | V4 and two Pan v2 on another network. Each stop goes 3 times (5.12.0), and the 90 degree turn after a short click did not come back in the reporter's first test. |
| #218 | Gwell first connection: the first picture of a `GW_DUO` comes in 2.1 s (5.11.0). The reporter confirmed it. |
| #219 | Alert pictures and clips with a generic content type (5.10.0). |
| #220 | Night vision for one lens of a `GW_DUO` in one write (5.10.0). The reporter confirmed it on 5.12.0, firmware 1.0.0.167. |
| #222 | A camera for each lens of a `GW_DUO` (5.10.0), and pan, tilt and waypoints (5.11.0). The reporter confirmed them on firmware 1.0.0.167, and also pan cruise, home (5.12.0) and the sound (5.13.0: AAC, 16 kHz, very quiet). An audio change reaches a page that is already open (5.14.0, confirmed). The page connects again at once from 5.14.1; tested here. |
| #223 | Pan v3 directions follow the picture (`PTZ_INVERT_<CAM>`, 5.10.0). Confirmed on an upright and an upside-down camera. |
| #228 | Reimplemented from the PR's idea: the bridge asks for incomplete alerts again by ID (5.12.1). |
| #60, #81, #90, #97, #103, #105, #124, #131, #136, #137, #140, #188, #210 | Closed. |

## Open PRs

| PR | Base | Author | Recommendation |
|---|---|---|---|
| [#167](https://github.com/IDisposable/docker-wyze-bridge/pull/167) | `dev` | KTheMan | **Wait for AlexxIT/go2rtc#2637.** microSD download through an external helper. #2637 is on the `sd-download` branch of the go2rtc fork, not on `edge`. |

## Actionable issues

| Issue | Next step |
|---|---|
| [#235](https://github.com/IDisposable/docker-wyze-bridge/issues/235) | Talk and voice messages are static on a Cam v2 (4.9.9.3006) and a Pan v1 (4.10.9.5575), and the speaker stays busy. Live talk and the busy speaker are fixed in 5.14.2, confirmed on both cameras. A voice message stopped when another viewer came or left, and the next one was refused for 15 seconds: fixed in 5.14.3. No such camera is here. Next: the reporter's test of voice messages. |
| [#231](https://github.com/IDisposable/docker-wyze-bridge/issues/231) | Slow and failed starts with two V3 (WebRTC), two V2 and a Doorbell V2 on 5.9.0 and 5.13.0; 4.5.0 is better. 5.14.0 has longer limits, a faster close and clearer errors. The cause at the reporter is not proven: WebRTC and TUTK dials of the V3 here all pass, and no V2 is available. On 5.14.0 all five cameras start over TUTK on the first try, but the players of the two V3 (Wi-Fi 55 % and 65 %) stop and connect again. 5.14.1 has AV retransmission for the V3 and V4. Next: the result on 5.14.1. |
| [#144](https://github.com/IDisposable/docker-wyze-bridge/issues/144) | Floodlight V2, firmware 4.53.13.7771 on 5.14.0: no answer on the LAN, from the TUTK servers or to the port sweep, and no video over WebRTC on 5.13.0. Failed snapshots did not count for the WebRTC fallback: fixed in 5.14.1. Next: the WebRTC error on 5.14.0 or 5.14.1. |
| ONVIF `RelativeMove` on Gwell and Lake pan cameras | These cameras have no position, so `RelativeMove` and `AbsoluteMove` give an error, but the device announces both. `RelativeMove` is the default of the `onvif.ptz` action of Home Assistant; `ContinuousMove` has no such limit. Possible fix: send a step. |
| Sound of Gwell cameras | Works on an OG, a Doorbell Duo and a Pan Duo (AAC), and on a Doorbell Pro (G.711). Left: a test on the OG v2, the Window Cam and the Cam Pan Lite. The intercom is not built. |
| Doorbell Pro over Gwell | The default in 5.13.0, tested on a doorbell on wires. Left: a test of one on its battery, and of one with no chime. |
| `ME_DB1` narrow view | The command is not known (#80). |
| Stream rotation | Open decision. Version 3 rotated the V1 doorbell with a transcode (`ROTATE_DOOR`, `ROTATE_CAM_<CAM>`); the bridge does not. #80 uses `transpose=1` in Scrypted. A rotated `<cam>_sub` is possible with the go2rtc ffmpeg source. |

## Model requests

Do not add a model without hardware evidence: discovery metadata, firmware and logs.

| Issue | Model | Evidence in the issue | Test to ask for |
|---|---|---|---|
| [#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184) | `GW_PANOG` Cam Pan Lite | On 5.12.0, firmware 2.1.0.99, the arrows, the step sizes, home, the points 1 to 4, pan cruise, motion tracking and the Home Assistant buttons work. The motor speed, and ONVIF with a port for each camera, work on the newest build. | None. The issue can be closed. |

## Wyze cloud commands

From a source review of wyzeapy, ha-wyzeapi, wyze-sdk, jfarmer08/wyze-api, homebridge-wyze-smart-home and the old Python
bridge (2026-12-19).

| Item | Status |
|---|---|
| Devicemgmt models (`LD_CFP`, `AN_RSCW`, `GW_GC1`, `GW_GC2`, `HL_PAN4`, `ME_WCO3`) | **Done** (`internal/wyzeapi/devicemgmt.go`, with `HL_BCP`). Power, light, notifications and motion work on `HL_PAN4` and `HL_BCP` (#161). The siren of `HL_BCP` goes over the Lake session (`LakeSiren`) and works (#161). Commands and state (`devicemgmt-service-beta.wyze.com`) take the access token only; the notifications and motion toggles (`ai-subscription-service-beta.wyzecam.com`) also take the "Olive" signature. The OG light and state read are tested. Open: a test of the toggles on the other models. No reboot command is known. |
| Commands a model does not have | **Not fixing at this time.** `GW_BE1` has no siren, power off or motion switch; `HL_DB2` has no power control; `WYZEC1-JZ` and `WYZECP1_JEF` have no siren. The bridge still sends them, and the cloud refuses or ignores them. |
| Resolution names | Not done. `res` is the raw camera code; no code table found. |
| `sc` / `sv` keys | **Document note, no change.** `set_device_Info` sends a key pair that matches no source: the old bridge sends the default pair, wyzeapy sends `9f27...` / `9d74...`. The calls work today. If set_property starts to fail, try those pairs first. |

## Camera settings left out on purpose

- Commands that can do harm: card format and eject, factory reset, firmware update, bind and share, Wi-Fi off.
- Settings of the Wyze service: push types, AI detection, event recording mode and schedules.
- "Light on for a number of seconds" on `HL_CAM4`, and an editor for the motion zone.

## Architecture

| Item | Plan |
|---|---|
| Speak codecs | Open. A camera whose microphone sends `opus/48000` or `aac/8000` cannot play a voice message: go2rtc has no FFmpeg template with that name (`go2rtcAudioArg` in `internal/webui/speak.go`). It is not known if a camera sends one of these. Browser talk is converted only for PCM speakers, not for the AAC of the V4. |
| Not in the go2rtc fork | Keep Gwell out of go2rtc. In go2rtc, a Gwell hang stops all cameras, and the fork diverges more from upstream. The separate process costs some duplicate memory. |

## Close-out rules

- Close an issue when its fix is on `dev` and in an edge or beta build. Name the build in the comment.
- For an old device report, ask for a retest on the current edge build before you spend time on it.
- Keep go2rtc fork changes, upstream go2rtc changes and bridge changes as separate deliverables.
