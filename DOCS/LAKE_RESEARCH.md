# Lake (Agora) streaming: research

Lake is Wyze's name for live view over Agora RTC. A Lake camera does not
answer TUTK, Gwell P2P or Kinesis (KVS) WebRTC. The bridge has no Lake
source yet. This file records what is known, so the work can start from it.

## Cameras

| Model | Camera | Evidence | Issue |
|---|---|---|---|
| `ME_WCO3` | Solar Cam Pan | wyzeapy#336 played it live (encrypted, `aes-128-gcm2`). ha-wyzeapi#917 rendered 640x360 in a browser. | [#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141) |
| `HL_PAN4` | Cam Pan v4 | PR #161 streamed native HEVC 3840x2160 over Lake (firmware 4.70.6.4312). | [#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161), [#147](https://github.com/IDisposable/docker-wyze-bridge/issues/147) |
| `GW_GC1` | Cam OG | my.wyze.com uses the full Lake flow (needs a subscription). The bridge streams it over Gwell LAN-direct, so Lake is not needed. | [#181](https://github.com/IDisposable/docker-wyze-bridge/issues/181) |
| `ME_DB1` | Doorbell | Not known. Possibly Lake if KVS does not answer. | [#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162) |

Discovery skips `ME_WCO3` today ("missing P2P params"): the cloud sends
no IP and no TUTK uid. A Lake model must get past discovery with MAC and
model only, as a WebRTC model does.

## Provisioning flow

All calls go to `https://app.wyzecam.com/app/v4/...` with the web API
headers: `appId`, `appInfo` (web app), `access_token`, `Authorization`
(the access token), `signature2`, `requestid`. Each body has a
millisecond `nonce`.

1. **`POST /camera/get-streams`**:
   `{"device_list":[{"device_id":MAC,"device_model":MODEL,"provider":"lake","parameters":{"use_trickle":true}}]}`.
   The reply `data[0]` has `provider: "lake"` and `params` with `channel`,
   `encryption_mode` (7), `encryption_key` and `encryption_salt`. Check
   `property["iot-device::iot-state"] == 1` (online).
2. **`POST /device/wakeup`** (wyzeapy#336 only; PR #161 does not send it):
   `{"device_id":MAC,"device_model":MODEL,"params":{"mode":3,"user_id":USER_ID,"rtc_client_uid":UID}}`.
   This makes a battery or solar camera join the channel. `USER_ID` is the
   `user_id` claim of the access token (a JWT). `UID` is a random client
   uid (wyzeapy: 10000 to 999999; PR #161: 10000 to 99999).
3. **`POST /wcsa/create-connection`**:
   `{"device_id":MAC,"device_model":MODEL,"mode":3,"uid":UID,"expire_time":3600,"resolution":2}`.
   The reply `data` has `app_id`, `rtc_token` and `uid`.
4. **Decrypt the media key and salt.** Both are base64 XXTEA ciphertext
   (the xxtea-js "with length" variant). The key is the account access
   token (its first 16 bytes). The plain key is a 32-character string. The
   plain salt is base64 of 32 bytes. Both feed Agora's encryption config
   (mode 7, `aes-128-gcm2`).

Token renewal: **`POST /wcsa/renew-token`**
`{"device_id":MAC,"device_model":MODEL,"uid":UID,"expire_time":3600}`
gives a new `rtc_token` (PR #161). PR #161 sends it on the gateway
socket at about 40 minutes of a 3600 s token.

`appInfo` differs per call in PR #161: `wyze_web_2.3.1` for get-streams,
`wyze_web_3.3.5` for create-connection and renew-token.

## Media path

The Agora Web SDK uses standard WebRTC under its own signaling. PR #161
does that signaling in Go, so go2rtc receives plain WebRTC/SRTP:

- Pick an edge: query `webrtc2-ap-web-{1,2,3}.agora.io`, then connect to
  `wss://<ip-with-dashes>.edge.agora.io:<port>` (the gateway).
- Send go2rtc's SDP offer through the gateway; return the answer to
  go2rtc. The gateway socket stays open after go2rtc closes its own
  signaling socket.
- On the open socket: pings every 3 s, camera ownership and quality
  controls every 12 s (quality only for the first 100 s), token renewal.
  `camera::resolution=2k` gave 3840x2160 on the Pan v4.
- The pattern is the same as the KVS shim (`/internal/wyze/webrtc/<cam>`):
  a loopback endpoint in the bridge that go2rtc's webrtc source calls.

## Known problems from PR #161

- The bridge ran FFmpeg for an H.264 preview of the HEVC stream. We do not
  accept this: the bridge does not run FFmpeg. The preview frames were also
  corrupt on a later firmware (4.70.8.4471) while the native HEVC was
  clean.
- go2rtc dropped late SRTP packets. PR #161 patched go2rtc 1.9.15 for a
  4096-packet receive window on Lake sessions, and for teardown of
  bridge-owned streams. These changes go to the go2rtc fork as their own PR.
- RTP arrived out of order. PR #161 used an FFmpeg reorder step.
- Host UDP receive buffers overflowed at 4K. Raising
  `net.core.rmem_default` and `rmem_max` to 2 MiB stopped the drops.
- A second session (another receiver or the Wyze app) competes for quality.

## Plan

1. Model registry: a Lake flag (`is_lake`) and a `MODEL_OVERRIDES` key.
   Add `ME_WCO3` (pan, spotlight, devicemgmt) and `HL_PAN4`. A Lake model
   needs only MAC and model in discovery.
2. `internal/wyzeapi`: get-streams (lake), wakeup, create-connection, XXTEA
   decryption, token renewal. Take this from PR #161 with the wakeup step
   added, and with no model gate.
3. Bridge: a loopback Lake shim for go2rtc's webrtc source, plus the
   gateway session (from PR #161 `internal/lake`). No FFmpeg.
4. go2rtc fork: receive window and teardown, and an RTP reorder if
   go2rtc needs it. Give go2rtc the camera's own codec.

## Open questions

- Which codec does `ME_WCO3` send? The browser played it through Agora's
  Web SDK, so probably H.264 or VP8. Not verified.
- Does a mains-powered `ME_WCO3` need the wakeup call?
- Does go2rtc's WebRTC receiver in the fork take HEVC, and which clients
  can play it?
- Does `ME_DB1` use Lake?

## Sources

- [SecKatie/wyzeapy#336](https://github.com/SecKatie/wyzeapy/pull/336): `ME_WCO3` devicemgmt and the Lake flow, with XXTEA (Python).
- [SecKatie/ha-wyzeapi#917](https://github.com/SecKatie/ha-wyzeapi/pull/917): Agora Web SDK player card for HA (browser only).
- [#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161): Go Lake receiver for `HL_PAN4` (`internal/wyzeapi/lake.go`, `internal/lake/`, `DOCS/LAKE_RECEIVER.md`).
- Protocol research named in #161: alphabin/ClaudeWyze4Sln, mitchross/homelab-images#8, Jezza34000/homeassistant_petkit.
