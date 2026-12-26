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

- A test of the sound: `HL_BCP` with the audio of `uid` 3, and `HL_PAN4` and
  `ME_WCO3` by ear. Video and pan and tilt work on the three models.
- A test of the `HL_BCP` siren, which goes over the live session.
- A hardware test of `ME_DB1` ([#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162)).
  The session starts and gives no video. The model flag `lake_codec=h264` is
  the next test.

## Gwell for the `GW_` cameras

Each `GW_` model but `GW_BE1` streams through gwell-proxy. `GW_DUO`
([#177](https://github.com/IDisposable/docker-wyze-bridge/issues/177)),
`GW_DBD` ([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170))
and `GW_GC1` work on hardware. Left to do:

- A hardware test of `GW_PANOG` ([#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184)),
`GW_GC2` and `GW_WC`.
- A test of the camera for each lens on a `GW_DUO`
  ([#222](https://github.com/IDisposable/docker-wyze-bridge/issues/222)), with
  the CPU load of two lens streams.
- The picture layout of a `GW_DBD`, to know if it can have a camera for each
  lens ([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170)).
- A shorter wait after the network detect probe, which takes 5 s of each
  start ([#218](https://github.com/IDisposable/docker-wyze-bridge/issues/218)).
  This needs a test on a camera.

## Next: full-size H.264 substream

`SUBSTREAM_CODEC=h264` makes `<cam>_sub` an H.264 stream in the full size of
the camera. Left to do:

- A test with an H.265 camera and an NVR that needs H.264, such as UniFi
  Protect ([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)).
- The CPU load of 2K and 4K on a small ARM host.

## TUTK cameras on another network

`TUTK_REMOTE` connects to a V3, a V4 and a Pan v2 over the internet. Left to do
([#216](https://github.com/IDisposable/docker-wyze-bridge/issues/216)):

- A test of pan and tilt on the Pan v2, with the ONVIF stop, and of the Pan v3.
- A relay for a router that does not permit the direct connection.

## Later

- **Devicemgmt settings.** The cloud controls of `LD_CFP`, `AN_RSCW`,
  `GW_GC1`, `GW_GC2`, `HL_PAN4`, `HL_BCP` and `ME_WCO3` are written from
  other projects' research. `GW_GC1`, `HL_PAN4` and `HL_BCP` work on
  hardware, and night vision and the status light on `ME_WCO3`. The others
  need a test.
- **microSD downloads** ([#167](https://github.com/IDisposable/docker-wyze-bridge/pull/167)).
  Needs the RDT client of
  [AlexxIT/go2rtc#2637](https://github.com/AlexxIT/go2rtc/pull/2637), which is
  on the `sd-download` branch of the go2rtc fork.
