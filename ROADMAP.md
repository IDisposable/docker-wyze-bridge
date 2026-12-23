# Roadmap

Work the maintainers plan, in order. Each entry names the tracking
issues, what works now, and what is left. An item leaves this file when
it ships in a release; the CHANGELOG then has it. The triage of all open
issues and PRs is in [BACKLOG_ANALYSIS.md](BACKLOG_ANALYSIS.md).

## Next: Lake (Agora) cameras

**Tracks:** [#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141),
[#147](https://github.com/IDisposable/docker-wyze-bridge/issues/147) (Pan v4),
[#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161)

The Cam Pan v4 (`HL_PAN4`), Bulb Cam Pan (`HL_BCP`) and Solar Cam Pan
(`ME_WCO3`) stream only over Lake, which is Wyze's name for Agora RTC. The
bridge does the Agora signaling, and go2rtc receives the video. The bridge
runs no FFmpeg for it. The protocol is in
[DOCS/LAKE_RESEARCH.md](DOCS/LAKE_RESEARCH.md).

**Left to do:**

- A hardware test of `HL_PAN4` and `HL_BCP`, and of audio and pan and tilt
  on each model. `ME_WCO3` gives video (#141).
- The real speed of a turn: a step uses 30 ms for each degree, which is a
  guess.
- A hardware test of `ME_DB1` ([#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162)).
  The bridge offers H.265 only; a camera that sends H.264 gives no video.

## Gwell for the `GW_` cameras

Each `GW_` model but `GW_BE1` streams through gwell-proxy. `GW_DUO`
([#177](https://github.com/IDisposable/docker-wyze-bridge/issues/177)) and
`GW_GC1` work on hardware. Left to do: a hardware test of `GW_DBD`
([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170)),
`GW_PANOG` ([#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184)),
`GW_GC2` and `GW_WC`.

## Next, after 5.8.0

- **H.264 from an H.265 camera.** A setting for each camera, off by
  default, that adds `ffmpeg:<cam>#video=h264` as the second source of its
  go2rtc stream. `rtsp://HOST:8554/<cam>?video=h264&audio` then gives
  full-size H.264, and the encoder runs only while someone watches. Tested
  with go2rtc and test video.
  - ONVIF gives out that address when the setting is on, for an NVR such as
    UniFi Protect.
  - The camera status code must handle a stream with two sources.
  - A request for an audio codec that the camera does not have starts the
    encoder for about a second.
  - Measure the CPU load of 2K and 4K on a small host.
  - No H.265 output.

## Later

- **Devicemgmt settings.** The cloud controls of `LD_CFP`, `AN_RSCW`,
  `GW_GC1`, `GW_GC2`, `HL_PAN4`, `HL_BCP` and `ME_WCO3` are written from
  other projects' research. They need a hardware test.
- **microSD downloads** ([#167](https://github.com/IDisposable/docker-wyze-bridge/pull/167)).
  Needs the RDT client of
  [AlexxIT/go2rtc#2637](https://github.com/AlexxIT/go2rtc/pull/2637), which is
  on the `sd-download` branch of the go2rtc fork.
- **Pan v1 on TUTK SDK 3.1.10**
  ([#203](https://github.com/IDisposable/docker-wyze-bridge/issues/203)).
  The camera uses the newer TUTK commands (`Session25`), but its version
  number is below the one that go2rtc looked for. The fix is in the go2rtc
  fork (`a2ac15e7`) and needs a hardware test.

## Waits on others

- **Doorbell V1** (`WYZEDB3`,
  [#101](https://github.com/IDisposable/docker-wyze-bridge/issues/101),
  [#168](https://github.com/IDisposable/docker-wyze-bridge/issues/168)).
  The go2rtc of 5.7.0 has fixes for the DTLS handshake
  ([AlexxIT/go2rtc#2097](https://github.com/AlexxIT/go2rtc/issues/2097)).
  Needs a hardware test.
