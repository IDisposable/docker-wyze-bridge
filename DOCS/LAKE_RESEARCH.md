# Lake (Agora) streaming: protocol

Lake is Wyze's name for live view over Agora RTC. A Lake camera does not
answer TUTK, Gwell P2P or Kinesis (KVS) WebRTC. This file records the
protocol and the evidence for it. [DESIGN.md](DESIGN.md) 4.5 has the bridge's
design.

## Cameras

| Model | Camera | Evidence | Issue |
|---|---|---|---|
| `ME_WCO3` | Solar Cam Pan | wyzeapy#336 played it live (encrypted, `aes-128-gcm2`). ha-wyzeapi#917 rendered 640x360 in a browser. | [#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141) |
| `HL_PAN4` | Cam Pan v4 | PR #161 streamed native HEVC 3840x2160 over Lake (firmware 4.70.6.4312). | [#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161), [#147](https://github.com/IDisposable/docker-wyze-bridge/issues/147) |
| `HL_BCP` | Bulb Cam Pan | seitzbg streamed native HEVC 2560x1440 at 20 fps on a changed #161 build (firmware 21.2.2.1677). One camera. | [#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161), [t0nyz0#2](https://github.com/t0nyz0/docker-wyze-bridge/pull/2) |
| `GW_GC1` | Cam OG | my.wyze.com uses the full Lake flow (needs a subscription). The bridge streams it over Gwell LAN-direct, so Lake is not needed. | [#181](https://github.com/IDisposable/docker-wyze-bridge/issues/181) |
| `ME_DB1` | Battery Video Doorbell | Streams H.264 on firmware 1.0.0.1689. No picture with `h265`. | [#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80), [#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162) |

The cloud sends no LAN IP for `ME_WCO3` and `HL_BCP`, so a Lake model gets
past discovery with MAC and model only.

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
  go2rtc. The gateway socket stays open as long as the stream.
- On the open socket: pings every 3 s, camera ownership and quality
  controls every 12 s, token renewal. An `HL_BCP` can go down to 640x360
  hours into a stream and stays there until the next quality control (#215).
- The `sight-safe::check-user` action starts the video. It goes in a
  `data_stream` message with the `camera::resolution` property.
- The top `camera::resolution` value is different for each model. `2k` gives
  3840x2160 on `HL_PAN4`. `HL_BCP` accepts `2k` but stays at 640x360; `2.5k`
  gives 2560x1440.

### Audio

The gateway announces the camera's audio with `on_add_audio_stream`
(`uid`, `audio`, `ssrcId`), as it does for video. The Agora Web SDK 4.24.0
subscribes with the video's `subscribe` message and `stream_type: "audio"`.
The camera needs no command: ha-wyzeapi#1041 played the sound of an
`HL_PAN4` this way. The channel can also have the audio of another viewer
who talks to the camera, and the camera's audio can have another `uid` than
its video. `HL_BCP` announces two audio streams: `uid` 1, the one of the
video, gives no packets, and `uid` 3 has the sound (#161). `ME_WCO3` announces
two also (#141); that the second is `uid` 3 is not confirmed. `LakeAudioUID` of
the model selects `uid` 3 for both. For the other models the bridge takes the audio
with the `uid` of the video. If there is none after 2 s, it takes the lowest
`uid` below 10000, because viewers use higher ones.

### Codec

The camera sends only H.265 on `HL_PAN4` (ClaudeWyze4Sln) and `HL_BCP`
(wyze-bridge-unifi), so H.264 needs a transcode. Not known for `ME_WCO3`.

### Sealed data stream

`HL_BCP` ignores `data_stream` payloads that are not sealed as the Agora Web
SDK does with `encryptDataStream=true`. `HL_PAN4` accepts plain payloads; no
test shows if it accepts sealed ones. The scheme (seitzbg, t0nyz0#2):

- Key and IV: PBKDF2-SHA256 of `appId + channel + key` (the decrypted media
  key), the decoded 32-byte salt, 1000 iterations. The first 16 bytes are the
  AES-128-GCM key, the next 12 the IV.
- Header, 10 bytes, big-endian: `u32` 0, `u16` sequence from 0, `u16` plain
  length, `u16` checksum (sum of the plain bytes).
- AAD: the checksum as 2 bytes, little-endian.
- Plaintext: zero padding of `16 - len % 16` bytes.
- Payload: base64 of the header and the GCM output.

### Pan and tilt

The actions go in a `data_stream` message as one object with
`"cmd":"run_action"`, a `tid` and a `ts` (ha-wyzeapi#1041, `HL_PAN4`). They
work with the bridge on `HL_PAN4`, `HL_BCP` (#161) and `ME_WCO3` (#141). On
`HL_BCP` a step of 3 or 4 degrees does not turn the camera, and a step of 15
degrees is 14 to 20 position units sideways and 9 to 14 up.

| Action | Parameters | Effect |
|---|---|---|
| `camera-position::move-position` | `{"direction":"left","step":1000}` | Turns until the stop action |
| `camera-position::stop-move-position` | `{}` | Stops the turn |
| `camera-position::set-position` | `{"horizontal":h,"vertical":v}` | Goes to a position, in the units of the camera |
| `siren::siren-on`, `siren::siren-off` | `{}` | The siren of `HL_BCP` (`LakeSiren`). Works (#161) |

`POST /app/v2/waypoint/get_list` gives the waypoints saved in the Wyze app,
in the same units.

## Behavior seen in PR #161

- Repairs come late, up to hundreds of packets, and out of order. Pion's
  default SRTP replay window drops them.
- Host UDP receive buffers overflowed at 4K. Raising
  `net.core.rmem_default` and `rmem_max` to 2 MiB stopped the drops.
- A second session (another receiver or the Wyze app) competes for quality.

## Model settings

| `ModelSpec` | `MODEL_OVERRIDES` | Effect |
|---|---|---|
| `IsLake` | `is_lake` | Streams over Lake, before all other paths |
| `LakeResolution` | `lake_resolution` | `camera::resolution` value; empty is `2k` |
| `LakeCodec` | `lake_codec` | Codec of the channel, `h264` or `h265`; empty is `h265`. `ME_DB1` sends `h264` |
| `LakeSealed` | `lake_sealed` | Seals the data stream payloads |
| `LakeWakeup` | `lake_wakeup` | Sends `device/wakeup` before the join |
| `LakeSiren` | none | Sends the siren command on the live session |
| `LakeAudioUID` | none | The `uid` of the camera's sound; 0 is the `uid` of the video |

## Open questions

- Which audio codec does `ME_WCO3` send? The bridge offers Opus, G.711 and
  G.722. `HL_PAN4` and `HL_BCP` use PCMU.
- Which `uid` has the sound of `ME_WCO3`? The debug log line `lake: an audio
  stream was announced` gives each `uid`.
- Do the audio packets of `HL_PAN4` have sound? The track is there (#161),
  but nobody listened to it.
- Does a mains-powered `ME_WCO3` need the wakeup call?

- Does Lake permit one viewer only? The Wyze app dropped twice in 3 minutes
  while the bridge held an `HL_BCP` session (one test).

## Sources

- [SecKatie/wyzeapy#336](https://github.com/SecKatie/wyzeapy/pull/336): `ME_WCO3` devicemgmt and the Lake flow, with
  XXTEA (Python).
- [SecKatie/ha-wyzeapi#917](https://github.com/SecKatie/ha-wyzeapi/pull/917): Agora Web SDK player card for HA (browser
  only).
- [SecKatie/ha-wyzeapi#1041](https://github.com/SecKatie/ha-wyzeapi/pull/1041): pan and tilt actions and waypoints for
  `HL_PAN4`.
- [#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161): Go Lake receiver for `HL_PAN4`
  (`internal/wyzeapi/lake.go`, `internal/lake/`, `DOCS/LAKE_RECEIVER.md`).
- [t0nyz0#2](https://github.com/t0nyz0/docker-wyze-bridge/pull/2): `HL_BCP` on top of #161 (sealed data stream,
  resolution per model).
- [turbogizzmo/wyze-bridge-unifi](https://github.com/turbogizzmo/wyze-bridge-unifi/tree/main/agora-lake): `HL_BCP` with
  the Agora Python SDK, to UniFi Protect.
- Protocol research named in #161: alphabin/ClaudeWyze4Sln, mitchross/homelab-images#8, Jezza34000/homeassistant_petkit.
