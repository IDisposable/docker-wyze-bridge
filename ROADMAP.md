# Roadmap

Work the maintainers plan, in order. Each entry names the tracking
issues, what works now, and what is left. An item leaves this file when
it ships in a release; the CHANGELOG then has it. The triage of all open
issues and PRs is in [BACKLOG_ANALYSIS.md](BACKLOG_ANALYSIS.md).

## Gwell for the `GW_` cameras

Each `GW_` model streams through gwell-proxy. `GW_BE1`, `GW_DUO`
([#177](https://github.com/IDisposable/docker-wyze-bridge/issues/177)),
`GW_DBD` ([#170](https://github.com/IDisposable/docker-wyze-bridge/issues/170)),
`GW_PANOG` ([#184](https://github.com/IDisposable/docker-wyze-bridge/issues/184)),
`GW_OG2` ([#80](https://github.com/IDisposable/docker-wyze-bridge/issues/80)),
`GW_WC` ([#190](https://github.com/IDisposable/docker-wyze-bridge/issues/190))
and `GW_GC1` work on hardware. The sound works on `GW_GC1`, `GW_BE1`, `GW_DBD`
and `GW_DUO`. Left to do:

- A hardware test of `GW_GC2`, `GW_GC1B` and `GW_WBDC`.
- A test of a `GW_BE1` that runs only on its battery, and of one with no chime.
- A test of the sound on the other models.

## Lake (Agora) cameras

`HL_PAN4`, `HL_BCP`
([#161](https://github.com/IDisposable/docker-wyze-bridge/pull/161)), `ME_WCO3`
([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)) and
`ME_DB1` ([#162](https://github.com/IDisposable/docker-wyze-bridge/issues/162))
stream on hardware. The sound of `HL_BCP`, `ME_WCO3` and `ME_DB1` works. The
protocol is in [DOCS/LAKE_RESEARCH.md](DOCS/LAKE_RESEARCH.md). Left to do:

- A hardware test of `ME_BTC`, `HL_CAM4B` and `HL_BC2`.
- A test of the sound of `HL_PAN4` by ear: its track has packets.
- A test of home on `HL_PAN4` and `HL_BCP`.

## WebRTC (KVS) cameras

`LD_CFP` and `HL_BC` stream on hardware. Left to do:

- A hardware test of `AN_RSCW`, which the bridge wakes before the stream. The
  reporter of [#140](https://github.com/IDisposable/docker-wyze-bridge/issues/140)
  has one.
- A hardware test of `AN_RDB1`.

## Full-size H.264 substream

`SUBSTREAM_CODEC=h264` makes `<cam>_sub` an H.264 stream in the full size of
the camera. It works in UniFi Protect with an H.265 camera
([#141](https://github.com/IDisposable/docker-wyze-bridge/issues/141)). Left to
do:

- The CPU load of 2K and 4K on a small ARM host.

## TUTK cameras on another network

`TUTK_REMOTE` connects to a V3, a V4 and a Pan v2 over the internet
([#216](https://github.com/IDisposable/docker-wyze-bridge/issues/216)). Left to
do:

- A test of the Pan v3.
- A relay for a router that does not permit the direct connection.

## Warning sound, quick reply and chime

The controls are in the WebUI and in MQTT. Left to do:

- A test of the warning sound on `HL_BC` and `HL_CFL2`.
- A test of the quick reply on `GW_BE1`, `GW_DBD`, `ME_DB1`, `WYZEDB3` and
  `HL_DB2`.
- A test of `ring_chime`. It is not known if each camera that takes it rings.
- A test of the house chime setting on `ME_DB1`.

## Events

Motion, sound, person and doorbell events are in MQTT and the webhooks. Left
to do:

- A measurement of Wyze's delay. The `alert stored` log line has the age of
  each event.

## Light brightness

- A test on `LD_CFP`. It works on a V3 with the floodlight accessory.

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
