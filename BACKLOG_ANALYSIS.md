# Open issues and pull requests: triage and merge order

**Snapshot:** 2026-12-17 (UTC)

**Repository:** [IDisposable/docker-wyze-bridge](https://github.com/IDisposable/docker-wyze-bridge)
**Scope:** 61 open issues and 16 open PRs visible at the time of review.

This is a triage and sequencing document, not approval to merge without reviewing the current diff, target branch, and tests. Most conclusions are from the issue/PR descriptions and changed-file lists; validate the reported behavior against the current release before closing older reports.

## Executive recommendation

1. **Address the go2rtc API exposure concern first, but do not merge a partial fix as a complete resolution.** Review [PR #193](https://github.com/IDisposable/docker-wyze-bridge/pull/193) against `main`. It hardens bridge proxy routes and adds optional go2rtc API credentials. Verify the direct `:1984` listener is protected in the default Home Assistant `host_network` setup; optional credentials alone do not close [issue #153](https://github.com/IDisposable/docker-wyze-bridge/issues/153). [PR #194](https://github.com/IDisposable/docker-wyze-bridge/pull/194) targets `dev` and overlaps the proxy-route part—do not merge both into the same branch.
2. **Take the small MQTT configuration fix** [PR #191](https://github.com/IDisposable/docker-wyze-bridge/pull/191) for [issue #185](https://github.com/IDisposable/docker-wyze-bridge/issues/185), after verifying explicit `MQTT_ENABLED=false` still wins over auto-detection in both add-ons and environment/YAML precedence.
3. **Resolve expired Wyze auth with exactly one of [PR #198](https://github.com/IDisposable/docker-wyze-bridge/pull/198) or [PR #176](https://github.com/IDisposable/docker-wyze-bridge/pull/176).** They overlap on code `2001` recovery and both claim [issue #143](https://github.com/IDisposable/docker-wyze-bridge/issues/143). Prefer #198 only if its concurrency/race behavior and expanded scope pass review; otherwise take the narrower #176 and split out any separately needed concurrency hardening. Do not merge both wholesale.
4. **Take focused Gwell fixes separately:** [PR #173](https://github.com/IDisposable/docker-wyze-bridge/pull/173) for relay stalls and [PR #174](https://github.com/IDisposable/docker-wyze-bridge/pull/174) for malformed H.264. Both need current-camera regression testing; #173 targets `dev`, so port the minimal change if `main` is the release target.
5. **Keep the go2rtc integration work in a separate queue.** Do not treat the [go2rtc v1.10.0 bump, PR #183](https://github.com/IDisposable/docker-wyze-bridge/pull/183), as equivalent to the fork patches or custom builds required by [PRs #161](https://github.com/IDisposable/docker-wyze-bridge/pull/161), [#171](https://github.com/IDisposable/docker-wyze-bridge/pull/171), and [#172](https://github.com/IDisposable/docker-wyze-bridge/pull/172). Decide the fork/upstream strategy first.
6. **Defer the broad or incomplete changes** [#195](https://github.com/IDisposable/docker-wyze-bridge/pull/195), [#197](https://github.com/IDisposable/docker-wyze-bridge/pull/197), and [#167](https://github.com/IDisposable/docker-wyze-bridge/pull/167) until they are split or reviewed against explicit acceptance criteria.

## Contributor history

Among the merged PRs returned by the repository history, prior outside contributors are:

| Contributor | Previously merged PR(s) |
|---|---|
| `TrevE` | [#165](https://github.com/IDisposable/docker-wyze-bridge/pull/165) |
| `rjosephporter` | [#158](https://github.com/IDisposable/docker-wyze-bridge/pull/158), [#159](https://github.com/IDisposable/docker-wyze-bridge/pull/159), [#160](https://github.com/IDisposable/docker-wyze-bridge/pull/160) |
| `choumarin` | [#156](https://github.com/IDisposable/docker-wyze-bridge/pull/156) |
| `sawlerio` | [#155](https://github.com/IDisposable/docker-wyze-bridge/pull/155) |

None of the 16 currently open PRs is authored by one of these contributors. Use prior successful collaboration as a review signal if useful, but it does not change the technical ordering below. The automated dependency PRs and repository-owner PRs are not counted as outside contributors.

## Recommended sequence

### Phase 0 — establish a safe merge baseline

- Choose the destination branch for each change (`main` for release work; `dev` only when intentionally staging there). Open PRs are split across these bases.
- The workspace was already dirty when this analysis began. Do not overwrite or assume those local changes are represented by any GitHub PR; compare each candidate with the actual branch and local work before applying it.
- The GitHub status queries for #191, #193, #176, and #198 returned no commit statuses. Treat their CI as **not verified by this review**, regardless of test claims in PR descriptions.

### Phase 1 — security and configuration correctness

#### 1. Review #193 for issue #153 and #123

- #193 targets `main`; #194 is a route-only counterpart targeting `dev`. They modify the same proxy-routing area, so select one branch path rather than merging both.
- #193 adds optional go2rtc API credentials and closes three bridge routes that proxy to go2rtc. The issue also describes direct access to go2rtc on `:1984` under Home Assistant `host_network`. Confirm that the direct listener is inaccessible or authenticated with the default configuration, not merely when an operator opts into new credentials.
- Keep the new go2rtc API authentication settings and the route hardening separable if that makes review/testing clearer.
- Required checks: Home Assistant host networking, direct `:1984` access, bridge-auth on/off, proxied HLS/snapshot routes, and existing local go2rtc API calls. Do not use an ingress header by itself as an auth bypass.

#### 2. Merge #191 for issue #185

- The PR changes `config.Load()` so an automatically supplied `MQTT_HOST` does not override an explicit `MQTT_ENABLED=false`; it includes a focused test.
- Check both add-on `run.sh` variants and confirm `MQTT_HOST` continues to imply enabled only when the enabled setting is unset.

### Phase 2 — Wyze auth recovery

- #176 and #198 are competing implementations of code `2001` recovery. #198 explicitly says it overlaps #176 and adds synchronization, refresh coalescing, empty-token handling, and warn-once discovery logging.
- Review the auth-state locking and retry boundaries in #198 carefully; do not hold locks over network calls or retry non-idempotent operations more than intended. Run race tests and test expired refresh token, empty refresh response, simultaneous callers, and failed re-login.
- If #198 is too broad or fails those checks, prefer #176's narrower retry behavior and submit the race hardening separately. Close/withdraw the unselected PR after the selected fix is released.

### Phase 3 — focused stream stability and documentation

- Review #173 against issue #154, with forced relay-path tests and reconnect/deadman validation. It changes Gwell session behavior and targets `dev`.
- Review #174 against issue #163. Its NAL escaper is enabled by default and changes all Gwell H.264 passed through that stage; test both affected Apple/browser playback and unaffected VLC/FFmpeg and non-OG Gwell streams before enabling it broadly.
- Review #199 independently. It is a WebUI player change with Node-based tests and reported soak testing; validate Safari, HLS proxy URLs, reconnect timing, and non-Safari playback. It is not a go2rtc binary upgrade.
- #175 is a small documentation-only change on `dev`; verify the firewall explanation and command are accurate and appropriately scoped before merging.

### Phase 4 — defer broad behavioral changes until split or validated

- #197 combines frozen-WebRTC recovery, manual restart cleanup, TUTK fallback thresholds, and reversible protocol switching. It may address #180 and related stream-state reports, but it is a large state-machine change. Split recovery from fallback policy, then test TUTK, WebRTC, idle cameras, active consumers, fallback promotion/demotion, and recovery after manual restart.
- #195 adds a large Gwell control protocol/socket implementation, but explicitly has no bridge client or user-facing control path. It is based on `dev` and is substantially larger than a focused feature. Do not merge as-is without agreeing on the bridge API/UI scope, multi-camera/session behavior, and test/maintenance ownership.
- #167 adds an experimental microSD download API and process/file lifecycle code. Defer until the feature is explicitly prioritized and the authorization, request validation, resource cleanup, and camera/architecture behavior are independently reviewed.

### Phase 5 — go2rtc integration track (kept separate)

Do not mix these with routine bridge bug fixes or consider them solved by the upstream binary bump:

- **#183** only changes the downloaded go2rtc release to v1.10.0 and targets `dev`. Hold until the expected version and fork policy are agreed.
- **#161** is a large Cam Pan v4/Lake receiver implementation with a custom go2rtc patch/build path. Review as a distinct provider integration, including patch provenance, licensing/notices, reproducibility, and a supported upgrade path.
- **#172** adds Bulb Cam support and a go2rtc patch/build script tied to [AlexxIT/go2rtc#2324](https://github.com/AlexxIT/go2rtc/pull/2324). Do not merge the bridge model/config part as if the dependency were already in supported upstream go2rtc.
- **#171** adds extensive PTZ code plus a go2rtc patch. It overlaps the already-merged PTZ UI work in #158, and issue #182 reports that the currently bundled upstream binary lacks the required Wyze endpoints. Separate upstream/fork endpoint delivery from the bridge UI/API and only then decide whether #171 is still needed.
- Issues #178 and #179 also request or depend on go2rtc-side behavior. Track them upstream/in the fork separately; do not bundle upstream source patches into a bridge release without a deliberate maintenance plan.
- #195 and #167 each adapt go2rtc-related helpers, but remain separate feature reviews; they are not part of the version-bump decision.

## Open PR disposition

| PR | Base / author | Recommendation |
|---|---|---|
| [#199](https://github.com/IDisposable/docker-wyze-bridge/pull/199) | `main` / `steasdal` | **Review after security/config fixes.** Independent WebUI playback fixes; validate player behavior and tests. |
| [#198](https://github.com/IDisposable/docker-wyze-bridge/pull/198) | `main` / `steasdal` | **Candidate for #143; choose instead of #176 only after race/retry review.** Broader auth and discovery changes. |
| [#197](https://github.com/IDisposable/docker-wyze-bridge/pull/197) | `main` / `steasdal` | **Defer/split.** High-impact camera state and protocol-fallback behavior. Potentially relevant to #180, but not a proven one-issue fix. |
| [#195](https://github.com/IDisposable/docker-wyze-bridge/pull/195) | `dev` / `jaxzin` | **Defer/re-scope.** Large Gwell control mechanism with no bridge client/UI; needs explicit product scope and independent protocol review. |
| [#194](https://github.com/IDisposable/docker-wyze-bridge/pull/194) | `dev` / `racketier` | **Do not merge alongside #193.** Route hardening only; use only if intentionally fixing `dev`. |
| [#193](https://github.com/IDisposable/docker-wyze-bridge/pull/193) | `main` / `racketier` | **Highest priority, with a security-completeness gate.** Routes plus optional API auth; verify direct `:1984` behavior and defaults for #153/#123. |
| [#191](https://github.com/IDisposable/docker-wyze-bridge/pull/191) | `main` / `jmichelsen` | **Take early.** Narrow fix for #185; verify both add-on variants and config precedence. |
| [#183](https://github.com/IDisposable/docker-wyze-bridge/pull/183) | `dev` / `github-actions[bot]` | **Hold.** Version bump only; decide after go2rtc dependency/fork strategy. |
| [#176](https://github.com/IDisposable/docker-wyze-bridge/pull/176) | `main` / `CodeJuggernaut` | **Alternative to #198 for #143.** Narrower code-2001 recovery; do not merge both. |
| [#175](https://github.com/IDisposable/docker-wyze-bridge/pull/175) | `dev` / `Rustam751` | **Low-risk, after verification.** Documentation change; port to `main` if that is the intended release branch. |
| [#174](https://github.com/IDisposable/docker-wyze-bridge/pull/174) | `main` / `artile` | **Test, then consider.** H.264 NAL rewriting affects Gwell output globally by default. |
| [#173](https://github.com/IDisposable/docker-wyze-bridge/pull/173) | `dev` / `artile` | **Test, then port/merge for #154.** Gwell relay/reconnect behavior; verify hardware and recovery. |
| [#172](https://github.com/IDisposable/docker-wyze-bridge/pull/172) | `main` / `ymmoon` | **Hold for go2rtc track.** Model support depends on a nonstandard go2rtc patch/build workflow. |
| [#171](https://github.com/IDisposable/docker-wyze-bridge/pull/171) | `main` / `delzear` | **Defer/split.** Large PTZ implementation and go2rtc patch; compare with merged #158 and issue #182. |
| [#167](https://github.com/IDisposable/docker-wyze-bridge/pull/167) | `dev` / `KTheMan` | **Defer.** Experimental microSD download feature with significant API/resource lifecycle surface. |
| [#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161) | `dev` / `t0nyz0` | **Hold for go2rtc track.** Large new Lake receiver and custom go2rtc patch/build path. |

## Issue-by-issue disposition

### Current or directly actionable

| Issue | Triage |
|---|---|
| [#196](https://github.com/IDisposable/docker-wyze-bridge/issues/196) | Recent HA ingress/auth regression, no linked PR. Reproduce on current add-on. Keep separate from go2rtc `:1984` auth; do not bypass auth based only on a user-supplied ingress header. |
| [#192](https://github.com/IDisposable/docker-wyze-bridge/issues/192) | Recent Cam OG/no-video report on HA 4.7. Reproduce current stable and compare with older OG producer report #145 and Gwell issues before proposing a code fix. |
| [#190](https://github.com/IDisposable/docker-wyze-bridge/issues/190) | Recent but underspecified Window Camera report. Request model, firmware, logs, and stream path; deduplicate with #149/#157. |
| [#189](https://github.com/IDisposable/docker-wyze-bridge/issues/189) | Recent API/state correctness report. Reproduce with failed TUTK producers; compare with #197 but do not assume camera recovery code fixes the reported `streaming` state. |
| [#188](https://github.com/IDisposable/docker-wyze-bridge/issues/188) | Confirm model/protocol support and current behavior; update support matrix or mark unsupported with evidence. |
| [#187](https://github.com/IDisposable/docker-wyze-bridge/issues/187) | Documentation-only camera table update; verify the reported GW_DUO firmware/support and fix independently. |
| [#186](https://github.com/IDisposable/docker-wyze-bridge/issues/186) | Documentation/config mismatch; check current default and correct the Edge docs. |
| [#185](https://github.com/IDisposable/docker-wyze-bridge/issues/185) | Covered by candidate #191; close only after release verification. |
| [#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184) | New-model request. Require hardware/protocol evidence before registry or default-path changes. |
| [#182](https://github.com/IDisposable/docker-wyze-bridge/issues/182) | go2rtc binary/fork mismatch affecting PTZ. Keep in the dependency track; confirm expected fork packaging and Edge release policy. |
| [#181](https://github.com/IDisposable/docker-wyze-bridge/issues/181) | Agora/Lake vs Mars signaling report. Treat as a separate provider/go2rtc investigation, not a routine camera model toggle. |
| [#180](https://github.com/IDisposable/docker-wyze-bridge/issues/180) | Strong reproducible WebRTC stall report; #197 is a candidate but broad. Validate #197's detection and recovery against this exact failure. |
| [#179](https://github.com/IDisposable/docker-wyze-bridge/issues/179) | TUTK/DTLS deadline behavior with an upstream patch. Evaluate upstream/fork ownership and test the patch there before changing bridge code. |
| [#178](https://github.com/IDisposable/docker-wyze-bridge/issues/178) | Explicitly requests go2rtc fork fixes (talk-back/PTZ). Separate the upstream changes and version/build distribution from bridge changes. |
| [#177](https://github.com/IDisposable/docker-wyze-bridge/issues/177) | GW_DUO split-lens feature request. Defer until dual-stream support and the required Gwell/go2rtc architecture are established. |
| [#154](https://github.com/IDisposable/docker-wyze-bridge/issues/154) | Candidate fix #173 for Gwell LAN-to-relay stall; test relayed cameras and availability before closing. |
| [#153](https://github.com/IDisposable/docker-wyze-bridge/issues/153) | Security priority. #193/#194 are partial candidates; verify default direct `:1984` protection before closing. |
| [#149](https://github.com/IDisposable/docker-wyze-bridge/issues/149) | Window Cam Gwell EOF/freeze; cross-reference #190/#157 and retest current Gwell code. |
| [#148](https://github.com/IDisposable/docker-wyze-bridge/issues/148) | Candidate model path in #172, but depends on the go2rtc patch/build track. Verify current firmware and do not close until supported packaging exists. |
| [#147](https://github.com/IDisposable/docker-wyze-bridge/issues/147) | Older no-frames WebRTC report; retest current release, compare with #170/#161 and identify whether signaling or media receive is failing. |
| [#145](https://github.com/IDisposable/docker-wyze-bridge/issues/145) | Intermittent OG producer stub. Reproduce with current build; compare with #192, #173, and #197 without conflating different causes. |
| [#144](https://github.com/IDisposable/docker-wyze-bridge/issues/144) | Floodlight V2 timeout/fallback request. Reproduce current firmware and test model-specific fallback separately; #197 is not yet a confirmed resolution. |
| [#143](https://github.com/IDisposable/docker-wyze-bridge/issues/143) | Candidate #176 or #198; choose one and confirm HA state restore plus fresh login behavior. |
| [#139](https://github.com/IDisposable/docker-wyze-bridge/issues/139) | V3 forced-WebRTC silent producer failure. Reproduce; compare with #197's WebRTC recovery, but validate the initial ICE/SDP failure separately. |
| [#138](https://github.com/IDisposable/docker-wyze-bridge/issues/138) | Old add-on packaging report, updated recently. Verify against the current 4.7+ images; close if the binary is present, otherwise fix both channels. |
| [#135](https://github.com/IDisposable/docker-wyze-bridge/issues/135) | PTZ UI partly addressed by already-merged #158. Check the current endpoint implementation and #182's missing go2rtc endpoint before deciding whether #171 adds needed work. |
| [#133](https://github.com/IDisposable/docker-wyze-bridge/issues/133) | Updated today; prioritize fresh reproduction against the reported Doorbell V2 firmware and capture current handshake logs. |
| [#132](https://github.com/IDisposable/docker-wyze-bridge/issues/132) | Floodlight V2 discovery timeout; consolidate with #144 after testing current model/path rather than duplicate fallback fixes. |
| [#130](https://github.com/IDisposable/docker-wyze-bridge/issues/130) | Recently updated Frigate/external-go2rtc integration issue. Reproduce with exact external go2rtc version/config and separate it from the bundled sidecar path. |
| [#129](https://github.com/IDisposable/docker-wyze-bridge/issues/129) | PTZ-position regression; check against merged #158 and the separate missing-endpoint issue #182. |
| [#128](https://github.com/IDisposable/docker-wyze-bridge/issues/128) | Small documentation correction; verify `SNAPSHOT_INTERVAL` syntax and fix. |
| [#123](https://github.com/IDisposable/docker-wyze-bridge/issues/123) | Related to #153 and #193. Verify go2rtc API authentication on both host and bridge proxy paths. |
| [#97](https://github.com/IDisposable/docker-wyze-bridge/issues/97) | Older Cam V4 WebUI issue; compare with #164/#180 and retest current WebUI before retaining as distinct. |

### Revalidate against current releases; close or consolidate if no longer reproducible

| Issue | Triage |
|---|---|
| [#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170) | Doorbell Duo no-video report; retest current release and distinguish KVS/signaling from #147. |
| [#169](https://github.com/IDisposable/docker-wyze-bridge/issues/169) | Generic discovery timeout; request current logs/network details or close as stale after support follow-up. |
| [#168](https://github.com/IDisposable/docker-wyze-bridge/issues/168) | Doorbell V1 DTLS failure; compare with #101 and current model support. |
| [#164](https://github.com/IDisposable/docker-wyze-bridge/issues/164) | Cam V4 decoder errors; retest current firmware/browser. Keep separate from the Gwell-specific H.264 change in #174. |
| [#163](https://github.com/IDisposable/docker-wyze-bridge/issues/163) | Candidate for #174's Gwell NAL normalization; verify the exact camera/firmware and browser before closing. |
| [#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162) | ME_DB1 model/protocol support request; validate current discovery metadata and do not assume `is_webrtc` alone is sufficient. |
| [#157](https://github.com/IDisposable/docker-wyze-bridge/issues/157) | Multi-part Gwell report (device count and Window profile/NAL handling). Split into separate bugs; #174 only appears relevant to the NAL portion. |
| [#151](https://github.com/IDisposable/docker-wyze-bridge/issues/151) | Support question, not a code-change candidate; answer with current setup steps or close after follow-up. |
| [#142](https://github.com/IDisposable/docker-wyze-bridge/issues/142) | HLS help request; provide support guidance and close if no current repro remains. |
| [#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141) | ME_WCO3 feature request; require device/firmware evidence and prioritize against current model work. |
| [#140](https://github.com/IDisposable/docker-wyze-bridge/issues/140) | Outdoor/base-station image upload behavior; confirm product support expectations before implementation. |
| [#137](https://github.com/IDisposable/docker-wyze-bridge/issues/137) | Flip-lens feature request; check whether current camera controls/config already cover it. |
| [#136](https://github.com/IDisposable/docker-wyze-bridge/issues/136) | Vague question/feature request; request a concrete expected behavior or close as incomplete. |
| [#131](https://github.com/IDisposable/docker-wyze-bridge/issues/131) | Snapshot dashboard request; check current snapshot/API behavior and HA support before coding. |
| [#127](https://github.com/IDisposable/docker-wyze-bridge/issues/127) | Generic, misspelled report with no actionable reproduction; request details or close. |
| [#125](https://github.com/IDisposable/docker-wyze-bridge/issues/125) | Outdoor V2 streaming report; request current firmware/logs and retest supported protocol. |
| [#124](https://github.com/IDisposable/docker-wyze-bridge/issues/124) | Bulb Cam HD quality request; keep distinct from #148 model streaming support and verify resolution settings. |
| [#122](https://github.com/IDisposable/docker-wyze-bridge/issues/122) | Empty bug report; request a reproduction or close as incomplete. |
| [#108](https://github.com/IDisposable/docker-wyze-bridge/issues/108) | Older Frigate-on-HA add-on compatibility report; retest current versions and consolidate with #130 if same cause. |
| [#106](https://github.com/IDisposable/docker-wyze-bridge/issues/106) | Feature request to pass through arbitrary go2rtc streams; defer until configuration ownership, validation, and support boundaries are defined. |
| [#105](https://github.com/IDisposable/docker-wyze-bridge/issues/105) | Pan V3 cruise-point controls; separate from basic PTZ support in #158/#171 and confirm go2rtc endpoint requirements. |
| [#103](https://github.com/IDisposable/docker-wyze-bridge/issues/103) | Substream behavior; reproduce with current config and document supported source names/quality. |
| [#101](https://github.com/IDisposable/docker-wyze-bridge/issues/101) | Doorbell V1 handshake issue; compare with newer #168 and close/merge duplicates after current testing. |
| [#90](https://github.com/IDisposable/docker-wyze-bridge/issues/90) | MQTT with RTSP firmware; retest current MQTT discovery/firmware combinations and compare with #185 only if the failure is the same. |
| [#81](https://github.com/IDisposable/docker-wyze-bridge/issues/81) | Camera power-state sync; require current reproduction and clarify desired state source before implementation. |
| [#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80) | Battery doorbell support request; validate model and protocol support against current product scope. |
| [#60](https://github.com/IDisposable/docker-wyze-bridge/issues/60) | Unraid support request; retain as documentation/community support unless a concrete incompatibility is reported. |
| [#34](https://github.com/IDisposable/docker-wyze-bridge/issues/34) | ONVIF feature request; broad scope, defer unless explicitly prioritized and define compatibility requirements first. |

## Close-out criteria

- Close linked issues only after the selected fix lands in the relevant release and the reporter's path is verified (especially #153, #143, #154, #163, and #185).
- For old device/firmware reports, request a current reproduction before spending engineering time; merge duplicates when the root cause is confirmed, not merely because the titles look similar.
- Keep upstream go2rtc patches, fork-specific builds, and bridge code changes tracked as separate deliverables with explicit version/pinning and upgrade ownership.
