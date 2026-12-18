# Open issues and pull requests: triage

**Snapshot:** 2026-12-18 (UTC), after `dev` at 94b42ad.

**Repository:** [IDisposable/docker-wyze-bridge](https://github.com/IDisposable/docker-wyze-bridge)
**Scope:** 58 open issues and 12 open PRs.

This document sorts the backlog. It does not approve a merge. Check the current diff and tests before you take a change.

## Branch rules

- `dev` is the default branch. All changes go into `dev`.
- `main` accepts a PR from `dev` only (ruleset "Mainline only", check "main accepts dev only"). A contributor PR that targets `main` cannot merge. Change its base to `dev`, or port it.
- A commit that takes a PR has `Closes #<PR>`. A commit that fixes an issue has `Fixes #<issue>`. A push to `dev` closes both.
- Stable builds use upstream go2rtc `v1.11.0`. Edge and beta builds use the [IDisposable/go2rtc](https://github.com/IDisposable/go2rtc) fork. A feature that needs the fork is *edge only*.

## Done since the 2026-12-17 snapshot

| Item | Result |
|---|---|
| #191, #185 | Taken (7a55fa4). |
| #194, #193, #153 | #194 taken (edce2ad). #193 closed in favor of #194. The go2rtc API uses the first `STREAM_AUTH` user when `GO2RTC_API_*` is not set (2583bce). |
| #198, #176, #143 | `dev` already had the code 2001 retry. The auth race fix, the empty-refresh guard and the warn-once log from #198 are ported (2d025d6). |
| #175 | Taken (dd8451d). |
| #186, #187 | Fixed by 914c129. Still open on GitHub. |
| PR #200 review | All 12 Copilot comments fixed (f4aa1f3 to 9e8d4a9). |

## Open PRs

| PR | Base | Author | Recommendation |
|---|---|---|---|
| [#200](https://github.com/IDisposable/docker-wyze-bridge/pull/200) | `main` | IDisposable | **Release PR.** Merge after the next beta. |
| [#199](https://github.com/IDisposable/docker-wyze-bridge/pull/199) | `main` | steasdal | **Take next.** WebUI player fixes in `video-stream.js` only (Safari MSE loop, HLS proxy rewrite, buffer overflow, watchdog). Change the base to `dev`. Test Safari, Chrome, HLS through `/hls/` (which now allows only playlists and segments), and reconnect. |
| [#197](https://github.com/IDisposable/docker-wyze-bridge/pull/197) | `main` | steasdal | **Split, then take the recovery part.** Frozen-WebRTC recovery is a candidate for #180. The reversible TUTK to WebRTC fallback changes policy; review it apart. Change the base to `dev`. |
| [#174](https://github.com/IDisposable/docker-wyze-bridge/pull/174) | `main` | artile | **Test, then take.** H.264 NAL escaper in gwell-proxy for #163 and part of #157. It is on by default for all Gwell video. Test an OG in Chrome and Safari, and VLC/FFmpeg. Change the base to `dev`. |
| [#173](https://github.com/IDisposable/docker-wyze-bridge/pull/173) | `dev` | artile | **Rebase and test.** Relay stall fix. The OG now streams LAN-direct by default (7e62596), so the relay path matters for cameras the resolver cannot find, and for the Window Cam (#149). Conflicts with `dev`. |
| [#183](https://github.com/IDisposable/docker-wyze-bridge/pull/183) | `dev` | github-actions | **Close.** `dev` already pins go2rtc `v1.11.0`. |
| [#172](https://github.com/IDisposable/docker-wyze-bridge/pull/172) | `main` | ymmoon | **Hold.** `dev` lists `HL_BC` on TUTK (edge only), not on hardware yet. Close when #148 confirms that path. The PR's go2rtc patch is not needed if TUTK works. |
| [#171](https://github.com/IDisposable/docker-wyze-bridge/pull/171) | `main` | delzear | **Compare, then close.** `dev` has the PTZ pad, `/api/cameras/<cam>/ptz` and MQTT PTZ (edge only). Take only what `dev` does not have. |
| [#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161) | `dev` | t0nyz0 | **Hold.** Pan v4 4K over Lake (Agora) with a go2rtc patch. A new provider; review on its own. Conflicts with `dev`. Related: #181. |
| [#195](https://github.com/IDisposable/docker-wyze-bridge/pull/195) | `dev` | jaxzin | **Defer.** 9k lines of Gwell control protocol with no bridge client or UI. Agree on scope first. |
| [#167](https://github.com/IDisposable/docker-wyze-bridge/pull/167) | `dev` | KTheMan | **Defer.** microSD download API. Needs a separate review of auth, input checks and cleanup. Conflicts with `dev`. |

## Issues fixed on `dev`, still open on GitHub

Close each one with a pointer to the release that has the fix. Ask the reporter to reopen if the problem stays.

| Issue | Fix on `dev` |
|---|---|
| [#186](https://github.com/IDisposable/docker-wyze-bridge/issues/186) | Edge docs give `gwell.enabled` default `true`. |
| [#187](https://github.com/IDisposable/docker-wyze-bridge/issues/187) | `GW_DUO` is in the README table. |
| [#154](https://github.com/IDisposable/docker-wyze-bridge/issues/154) | `gwell.deadman_timeout` option. The OG streams LAN-direct. #173 is still open for the relay stall. |
| [#138](https://github.com/IDisposable/docker-wyze-bridge/issues/138) | Both add-ons include gwell-proxy. |
| [#128](https://github.com/IDisposable/docker-wyze-bridge/issues/128) | `SNAPSHOT_INTERVAL` accepts durations. |
| [#123](https://github.com/IDisposable/docker-wyze-bridge/issues/123) | `GO2RTC_API_USERNAME` / `GO2RTC_API_PASSWORD`, and `STREAM_AUTH` protects the API. |
| [#108](https://github.com/IDisposable/docker-wyze-bridge/issues/108) | go2rtc port overrides. |
| [#106](https://github.com/IDisposable/docker-wyze-bridge/issues/106) | `GO2RTC_EXTRA_STREAMS`. |
| [#192](https://github.com/IDisposable/docker-wyze-bridge/issues/192) | The OG uses gwell-proxy LAN-direct, not WebRTC. |
| [#182](https://github.com/IDisposable/docker-wyze-bridge/issues/182), [#178](https://github.com/IDisposable/docker-wyze-bridge/issues/178), [#135](https://github.com/IDisposable/docker-wyze-bridge/issues/135), [#129](https://github.com/IDisposable/docker-wyze-bridge/issues/129) | Edge builds the go2rtc fork, with PTZ and the talk-back fix. Edge only; stable returns 501. |

## Actionable issues

| Issue | Next step |
|---|---|
| [#196](https://github.com/IDisposable/docker-wyze-bridge/issues/196) | HA ingress returns 401 with `bridge.auth` on. Reproduce. Do not trust an ingress header alone; check the Supervisor's ingress source address. |
| [#189](https://github.com/IDisposable/docker-wyze-bridge/issues/189) | `/api/cameras` says `streaming` while go2rtc fails. Compare the state with the video status the dashboard uses. |
| [#180](https://github.com/IDisposable/docker-wyze-bridge/issues/180) | V4 WebRTC stalls after close 1001. Test the recovery part of #197. |
| [#188](https://github.com/IDisposable/docker-wyze-bridge/issues/188) | Cam V2 is not DTLS. Change the README from "Should work" to not supported, unless go2rtc adds non-DTLS TUTK. |
| [#179](https://github.com/IDisposable/docker-wyze-bridge/issues/179) | TUTK read ignores deadlines. The patch is for go2rtc; take it into the fork. |
| [#163](https://github.com/IDisposable/docker-wyze-bridge/issues/163), [#157](https://github.com/IDisposable/docker-wyze-bridge/issues/157) | Candidate #174. #157 also reports a 16-bit device count; split that into its own issue. |
| [#149](https://github.com/IDisposable/docker-wyze-bridge/issues/149), [#190](https://github.com/IDisposable/docker-wyze-bridge/issues/190) | Window Cam freezes on the Gwell relay. Retest with LAN-direct and with #173. |
| [#148](https://github.com/IDisposable/docker-wyze-bridge/issues/148), [#124](https://github.com/IDisposable/docker-wyze-bridge/issues/124) | Ask the reporters to test Bulb Cam on the edge add-on (TUTK through the fork). |
| [#147](https://github.com/IDisposable/docker-wyze-bridge/issues/147), [#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170) | WebRTC cameras with no frames. Ask for a retest on the edge add-on with `force_iotc_detail` and `log_level: trace`. |
| [#133](https://github.com/IDisposable/docker-wyze-bridge/issues/133), [#168](https://github.com/IDisposable/docker-wyze-bridge/issues/168), [#101](https://github.com/IDisposable/docker-wyze-bridge/issues/101) | Doorbell DTLS failures after firmware updates. Get current logs. Merge duplicates when the cause is the same. |
| [#144](https://github.com/IDisposable/docker-wyze-bridge/issues/144), [#132](https://github.com/IDisposable/docker-wyze-bridge/issues/132) | Floodlight V2 discovery timeout. Ask for a retest with the LAN resolver and the firewall note (#175). |
| [#130](https://github.com/IDisposable/docker-wyze-bridge/issues/130) | Frigate's external go2rtc. Reproduce with the exact go2rtc version. |
| [#139](https://github.com/IDisposable/docker-wyze-bridge/issues/139) | V3 forced to WebRTC stalls with no SDP. Retest with the trace logging above. |
| [#145](https://github.com/IDisposable/docker-wyze-bridge/issues/145) | OG producer stub. Retest; LAN-direct may fix it. |
| [#169](https://github.com/IDisposable/docker-wyze-bridge/issues/169) | Discovery timeout. Point to the firewall note (#175) and the LAN resolver. |
| [#97](https://github.com/IDisposable/docker-wyze-bridge/issues/97), [#164](https://github.com/IDisposable/docker-wyze-bridge/issues/164) | V4 WebUI or decoder errors. Retest after #199. |
| [#103](https://github.com/IDisposable/docker-wyze-bridge/issues/103) | Substreams. Document the supported quality settings. |
| [#90](https://github.com/IDisposable/docker-wyze-bridge/issues/90) | MQTT with RTSP firmware. Ask for a retest. |

## Model requests

Do not add a model without hardware evidence: discovery metadata, firmware and logs.

| Issue | Model |
|---|---|
| [#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184) | Indoor Cam Pan (`WYZECPANL`) |
| [#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162) | `ME_DB1` doorbell |
| [#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141) | `ME_WCO3` |
| [#125](https://github.com/IDisposable/docker-wyze-bridge/issues/125) | Outdoor V2 |
| [#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80) | Battery doorbell |
| [#181](https://github.com/IDisposable/docker-wyze-bridge/issues/181) | OG over Lake (Agora). Related to #161. |
| [#177](https://github.com/IDisposable/docker-wyze-bridge/issues/177) | `GW_DUO` split lenses |

## Feature requests and support questions

| Issue | Next step |
|---|---|
| [#34](https://github.com/IDisposable/docker-wyze-bridge/issues/34) | ONVIF. Large; defer. |
| [#81](https://github.com/IDisposable/docker-wyze-bridge/issues/81) | Power state sync. Ask which state source is correct. |
| [#105](https://github.com/IDisposable/docker-wyze-bridge/issues/105) | Pan V3 cruise points. MQTT `pan_cruise` exists (edge only); cruise points do not. |
| [#131](https://github.com/IDisposable/docker-wyze-bridge/issues/131) | Snapshot on an HA dashboard. Document the snapshot URL. |
| [#137](https://github.com/IDisposable/docker-wyze-bridge/issues/137) | Flip lens. MQTT `hor_flip` / `ver_flip` exist; confirm and close. |
| [#140](https://github.com/IDisposable/docker-wyze-bridge/issues/140) | Outdoor base station image upload. Confirm scope. |
| [#60](https://github.com/IDisposable/docker-wyze-bridge/issues/60) | Unraid. Community docs. |
| [#142](https://github.com/IDisposable/docker-wyze-bridge/issues/142), [#151](https://github.com/IDisposable/docker-wyze-bridge/issues/151) | Support questions. Answer and close. |
| [#122](https://github.com/IDisposable/docker-wyze-bridge/issues/122), [#127](https://github.com/IDisposable/docker-wyze-bridge/issues/127), [#136](https://github.com/IDisposable/docker-wyze-bridge/issues/136) | No usable detail. Ask once, then close. |

## Close-out rules

- Close an issue when its fix is on `dev` and in an edge or beta build. Name the build in the comment.
- For an old device report, ask for a retest on the current edge build before you spend time on it.
- Keep go2rtc fork changes, upstream go2rtc changes and bridge changes as separate deliverables.
