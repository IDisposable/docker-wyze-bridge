# MQTT Specification

This document defines the full MQTT topic surface for the Wyze Bridge, covering both
published state (reporting) and subscribed commands (control). It is the reference
for the Go implementation and for Home Assistant MQTT discovery.

[asyncapi.yaml](asyncapi.yaml) has the same topics in the AsyncAPI 3.0 format, for programs.
A test keeps it equal to the code.

## Changes in 5.15.0

Each on/off topic has the values `on` and `off`.
A program that reads these topics needs a change:

| State topic | Before | Now |
|---|---|---|
| `irled`, `status_light`, `motion_detection`, `motion_tagging`, `notifications` | `1` on, `2` off | `on` / `off` |
| `hor_flip`, `ver_flip` | `2` flipped, `1` normal | `on` / `off` |
| `audio` | `true` / `false` | `on` / `off` |
| `recording`, `stream_ok` | `ON` / `OFF` | `on` / `off` |

The commands did not change: see [Accepted on/off values](#accepted-onoff-values).
After the update, a retained topic can keep its old value until the bridge reads the setting again (up to 5 minutes
for a setting from the cloud, and until the next viewer for one from the camera).

New topics: [`capabilities`](#capabilities), and for the events `event`, `ring`, `doorbell`, `motion`, `sound`,
`smoke`, `co`, `person`, `pet`, `vehicle` and `package`.

The Home Assistant discovery has one message for each device, not one for each entity:
see [Discovery messages](#discovery-messages).

## Phasing and architecture constraints

This spec includes the long-term target MQTT surface from the Python bridge and the
current Go rewrite implementation plan.

- The bridge uses cloud commands for supported cloud-backed properties and the
	go2rtc fork's local `/api/wyze/*` endpoints for properties supported through a
	live TUTK session.
- Local property writes require a camera routed through TUTK. WebRTC and Gwell
	cameras do not have a local TUTK control session.
- The bridge reads a TUTK camera's settings back with K10020 (`param_info`),
	and K10050 when K10020 leaves out bitrate and resolution, and publishes them
	on the state topics: every 60s for a camera with a live session (it never
	wakes a camera for this), and on `{topic}/{cam}/{property}/get` (it wakes the
	camera).
- The bridge reads each camera's cloud properties with `get_property_list`
	every 5 min (first read 30s after start) and publishes notifications, siren,
	light and, for a camera with no TUTK session, motion detection.
- Devicemgmt models (`LD_CFP`, `AN_RSCW`, the Lake cameras, and each `GW_`
	camera but `GW_BE1`) have their settings on another Wyze service. For them
	the same poll uses `get_iot_prop` and also publishes power and, for a battery
	camera, the battery level. The commands go to that service too.
- For a devicemgmt model with cloud settings (each one with no `GW_` code, and
	`GW_PANOG`, `GW_GC1`, `GW_OG2` and `GW_WBDC`) a second request reads the
	settings every 5 min, and one more reads the hardware state (charging
	and microSD card) of each devicemgmt model. `WYZE_CAKP2JFUS`, `HL_CAM4`,
	`HL_CAM3P`, `HL_CFL2` and `HL_BC` have the microSD card state there too.
- A TUTK camera reports its microSD card, with the size and the free space, at
	the login of its session. While it streams, the bridge reads that report each
	minute from the go2rtc fork (`GET /api/wyze/card`), which asks the camera
	nothing. The space is as old as the session.
- If Wyze refuses one of these requests, the bridge reads the properties
	in smaller parts to find the one that the camera does not have, and does
	not ask for it again until the next restart.
- A devicemgmt model with a light and no battery (`LD_CFP`, `GW_GC1`,
	`GW_OG2`, `GW_DUO`, `HL_PAN4`, `HL_BCP`, `HL_CAM4B`, `HL_BC2`) is read every
	25s, to see a light that motion turns on. The cloud shows a change after about 3s, so the bridge does not read a
	camera for 10s after a command.

Legend used in this document:

- `Phase 1` = planned and supported in first implementation pass.
- `Deferred` = intentionally out of scope for Phase 1.
- `Write-only` = accepted command and mirrored state publication, but not authoritative
	live GET from camera.

---

## Topic conventions

| Placeholder | Value |
|---|---|
| `{topic}` | `MQTT_TOPIC` env var, default `wyzebridge` |
| `{dtopic}` | `MQTT_DISCOVERY_TOPIC` env var, default `homeassistant` |
| `{cam}` | Camera name in lowercase, with `_` for a space |

### Accepted on/off values

Each on/off command takes `on` / `off`, `true` / `false`, and `1` for on with `2` or `0` for off.
Uppercase is permitted.
`hor_flip` and `ver_flip` are different: `1` is the normal picture and `2` is the flipped one, as in the camera.
The state topics have only `on` and `off`.

---

## Bridge-level topics

| Topic | Direction | Payload | Notes |
|---|---|---|---|
| `{topic}/bridge/state` | Publish | `online` / `offline` | LWT=`offline`, retained |
| `{topic}/bridge/uptime_s` | Publish | integer seconds | Metrics tick (30s) |
| `{topic}/bridge/camera_count` | Publish | integer | Metrics tick |
| `{topic}/bridge/streaming_count` | Publish | integer | Metrics tick |
| `{topic}/bridge/error_count` | Publish | integer | Metrics tick |
| `{topic}/bridge/config_errors` | Publish | integer | Metrics tick |
| `{topic}/bridge/recordings_bytes_total` | Publish | integer bytes | Metrics tick |
| `{topic}/bridge/panics` | Publish | JSON: `{count, last, last_at, by_name}` | Retained. Metrics tick. Panics the bridge recovered from since it started. `last` is the goroutine name of the last one. `by_name` counts each name, see below |
| `{topic}/bridge/version` | Publish | JSON: `{version, go2rtc_version, go2rtc_revision}` | Retained. On connect and metrics tick |
| `{topic}/bridge/go2rtc` | Publish | JSON: sidecar status, see below | Retained. On connect, each change and metrics tick |
| `{topic}/bridge/gwell_proxy` | Publish | JSON: sidecar status, see below | Same as `go2rtc`. Only when gwell-proxy runs |
| `{topic}/bridge/discover/set` | Subscribe | any | Trigger bridge-wide rediscovery |
| `{topic}/bridge/go2rtc/restart` | Subscribe | any | Kill go2rtc; it starts again after 2s and the bridge adds its streams again. Not with `GO2RTC_URL` |
| `{topic}/bridge/gwell_proxy/restart` | Subscribe | any | Kill gwell-proxy; it starts again after 2s. Only when gwell-proxy runs |

Sidecar status payload:

| Field | Type | Meaning |
|---|---|---|
| `healthy` | bool | go2rtc: it runs and its API answers. gwell-proxy: it runs and is not stuck |
| `problem` | string | Why it is not healthy. Not sent when healthy |
| `restarts` | integer | Restarts after an exit or a kill, since the bridge started |
| `last_restart_reason` | string | For example `API not answering`, `exited on its own` or `no video from any camera for 5m0s` |
| `last_restart_at` | RFC 3339 UTC | Time of the last restart |
| `panics` | JSON: `{count, last, last_at}` | Panics the sidecar recovered from, over all its runs since the bridge started. Only gwell-proxy reports them; go2rtc always has `count` 0 |
| `panics_by_name` | JSON object | gwell-proxy only: the count of each goroutine name, see below. Not sent when there are none |

Per-name panic counts (`by_name`, `panics_by_name`) keep at most 64
names. The first 16 names keep their place, because the first panics
often show the cause. The other 48 places hold the names that
panicked most recently: a new name takes the place of the name whose
last panic is oldest, and that name's count goes to `other`.

The `go2rtc` topic is not sent when `GO2RTC_URL` points to an external
go2rtc, because the bridge does not supervise it.

---

## Per-camera state topics (Publish)

All retained unless noted. The property topics (`night_vision`,
`hor_flip`, `ver_flip`, ...) are also republished when the same
property is set from the WebUI's camera controls
(`POST /api/cameras/{name}/property`), so HA follows either route.

| Topic | Payload | HA entity type | Notes |
|---|---|---|---|
| `{topic}/{cam}/state` | `connected` / `disconnected` | availability | Core streaming state |
| `{topic}/{cam}/power` | `on` / `off` | switch | The Wyze cloud `power_switch` from the device list (1 on, 0 off), published at each refresh that changes it (`REFRESH_INTERVAL`, or Rediscover). Without it, `on` while streaming. Devicemgmt models: `iot-power`, every 5 min (25 s with a cloud light); it wins over `power_switch` for 15 min after a read |
| `{topic}/{cam}/quality` | `hd` / `sd` | select | Configurable via `set` |
| `{topic}/{cam}/stream_ok` | `on` / `off` | binary_sensor | `on` while the camera streams, video is not `no_video`, and there is no fresh connect error |
| `{topic}/{cam}/video` | `unknown` / `idle` / `live` / `no_video` | sensor | Whether video arrives. `idle` is a camera with no viewer |
| `{topic}/{cam}/video_attrs` | JSON object | attributes of `video` | `{last_error, last_error_at, last_video}`. The times are RFC 3339 UTC or `null` |
| `{topic}/{cam}/capabilities` | JSON object | none | The controls of the camera, see [Capabilities](#capabilities) |
| `{topic}/{cam}/audio` | `on` / `off` | switch | |
| `{topic}/{cam}/night_vision` | `auto` / `on` / `off` | select | `param_info` 2: `3`/`1`/`2`. Devicemgmt models: `night-shot` |
| `{topic}/{cam}/net_mode` | `lan` | none | Always `lan` |
| `{topic}/{cam}/irled` | `on` / `off` | switch | `param_info` 50; `1`=on, `2`=off. A camera with `ir_range`: `on` for near and far. Devicemgmt models: `infrared-mode` |
| `{topic}/{cam}/ir_range` | `off` / `near` / `far` | select | K10620, for a camera that reports far and near IR LEDs |
| `{topic}/{cam}/night_trigger` | `dusk` / `dark` | select | K10624, when automatic night vision switches on; for a camera that reports it. Devicemgmt models: `night-shot-condition` |
| `{topic}/{cam}/status_light` | `on` / `off` | switch | `param_info` 1; `1`=on, `2`=off. Devicemgmt models: `indicator-light` |
| `{topic}/{cam}/motion`, `sound`, `smoke`, `co`, `person`, `pet`, `vehicle`, `package` | `on` / `off` | binary_sensor | `on` for 30 s after an event of the Wyze event list, else `off`. Wyze gives no end of an event. Not with `ALERTS_INTERVAL=0` |
| `{topic}/{cam}/doorbell` | `on` / `off` | binary_sensor | The same, for a press on a doorbell (`WYZEDB3`, `HL_DB2`, `ME_DB1`, `GW_BE1`, `GW_DBD`, `AN_RDB1`, or `MODEL_OVERRIDES` `is_doorbell=true`) |
| `{topic}/{cam}/event` | JSON object | event | **Not retained.** `{event_type, id, time, tags}`. `event_type` is a topic name of the two rows above, `automation` or `other`. One message for each label of an event, so a motion event with a person gives two with the same `id` |
| `{topic}/{cam}/ring` | JSON object | event | **Not retained.** The doorbell event again, with `event_type` `ring` |
| `{topic}/{cam}/motion_detection` | `on` / `off` | switch | `param_info` 13; `1`=on, `2`=off. A camera with no TUTK session: cloud `P1047` (`P1029` on `WVOD1`, `HL_WCO2`) every 5 min. Devicemgmt models: `motion-detect-recording` |
| `{topic}/{cam}/notifications` | `on` / `off` | switch | Cloud `P1` (`1` on, `0` off), read every 5 min. Devicemgmt models: `push-switch` |
| `{topic}/{cam}/motion_tagging` | `on` / `off` | switch | `param_info` 21; `1`=on, `2`=off. Devicemgmt models: `motion-tag` |
| `{topic}/{cam}/bitrate` | integer (kbps) | number | `param_info` 3; range 1 to 1000 |
| `{topic}/{cam}/fps` | integer | number | `param_info` 5; range 1 to 30 |
| `{topic}/{cam}/res` | integer (camera resolution code) | none | `param_info` 4, or K10050 `res` |
| `{topic}/{cam}/wifi` | integer, unit not known | sensor | Device list `signal_strength`, each 30s from the last refresh. Only when the device list has it |
| `{topic}/{cam}/rssi` | integer (dBm) | sensor | Device list `rssi`, each 30s from the last refresh. Only when the device list has it |
| `{topic}/{cam}/battery` | integer (percent) | sensor | Battery cameras only (`WVOD1`, `HL_WCO2`, `AN_RSCW`, `ME_WCO3`, `ME_DB1`, `ME_BTC`, `GW_BE1`, `GW_DBD`, or `MODEL_OVERRIDES` `is_battery=true`). Device list `electricity`, and `battery-level` every 5 min on `AN_RSCW`, `ME_WCO3`, `ME_DB1` and `ME_BTC` |
| `{topic}/{cam}/charging` | `on` / `off` | binary_sensor | `AN_RSCW`, `ME_WCO3`, `ME_DB1`, `ME_BTC`, `GW_DBD`: `battery` `charging-status`, every 5 min |
| `{topic}/{cam}/power_source` | integer | none | The same cameras: `battery` `power-source`, every 5 min. `1` is the battery on `GW_DBD`; the meaning of the others is not known |
| `{topic}/{cam}/sd_card` | `ready` / `none` / `error` / `formatting` | sensor | Devicemgmt models, `WYZE_CAKP2JFUS`, `HL_CAM4`, `HL_CAM3P`, `HL_CFL2` and `HL_BC`: `storage-status` or `sd-card-status`, every 5 min. Another TUTK camera: the report at its login |
| `{topic}/{cam}/sd_card_used` | integer (percent) | sensor | The devicemgmt models with `memory-card-management`: all but `GW_GC1`, `ME_BTC`, `HL_PAN4`, `HL_BCP`, `HL_BC2` and `HL_CAM4B`. A TUTK camera that reports the space at its login. Only while the card is `ready` |
| `{topic}/{cam}/sd_card_total` | integer, in MiB for a TUTK camera; the unit of the others is not known | none | The same cameras as `sd_card_used` |
| `{topic}/{cam}/hor_flip` | `on` / `off` | switch | `on` is flipped. `param_info` 6; `1`=normal, `2`=flipped |
| `{topic}/{cam}/ver_flip` | `on` / `off` | switch | `on` is flipped. `param_info` 7; `1`=normal, `2`=flipped. Both together rotate the picture by 180 degrees |
| `{topic}/{cam}/alarm` | `on` / `off` | siren | Cloud `P1049` (`1` on, `2` off), read every 5 min. Devicemgmt models: siren `state` |
| `{topic}/{cam}/spotlight` | `on` / `off` | switch | Cloud `P1056` (`1` on, `2` off), read every 5 min. Not on a camera with the garage door controller (`HL_CGDC`). `HL_CAM4`: `P1063` (`1` on, `2` off), every 25s; a write to it does not switch the light. Devicemgmt models: `on` of the spotlight or the floodlight, every 25s without a battery |
| `{topic}/{cam}/garage_door` | `open` / `closed` / `opening` / `closing` | cover, or binary_sensor without `GARAGE_ENABLED=true` | A camera with the garage door controller (`HL_CGDC`): cloud `P1056` (`1` open, `2` and `0` closed, as in wyzeapy), read every 25s. `opening` and `closing` come from a command, and for 30s after one the bridge does not publish the cloud value |
| `{topic}/{cam}/time_watermark` | `on` / `off` | switch | `param_info` 8. Devicemgmt models: `time-watermark` |
| `{topic}/{cam}/logo_watermark` | `on` / `off` | switch | `param_info` 47. Devicemgmt models: `logo-watermark` |
| `{topic}/{cam}/record_sound` | `on` / `off` | switch | `param_info` 26. Devicemgmt models: `sound-collection-on` |
| `{topic}/{cam}/sound_detection` | `on` / `off` | switch | `param_info` 15. `HL_PAN4`, `ME_WCO3`: `sound-detection` `on` |
| `{topic}/{cam}/wdr` | `on` / `off` | switch | `ME_WCO3`, `ME_DB1`, `HL_BC2`, `AN_RSCW`, `GW_OG2`, `GW_WBDC`: `camera` `wdr`. `GW_BE1`: a Gwell control session |
| `{topic}/{cam}/motion_sensitivity` | 1 to 100 | number | `param_info` 23, 1 to 255 on the camera. Devicemgmt models: `sensitivity-motion` |
| `{topic}/{cam}/sound_sensitivity` | 1 to 100 | number | `param_info` 24, 1 to 255 on the camera. `HL_PAN4`, `HL_BCP`, `ME_WCO3`, `GW_OG2`, `GW_WBDC`: from the devicemgmt service |
| `{topic}/{cam}/warning_sound` | `on` / `off` | switch | The camera makes a sound at motion. The devicemgmt models but `AN_RSCW`, `GW_GC1B` and `GW_WC`: `motion-warning-switch`. `HL_BC`, and `HL_CFL2` from firmware 4.53.6.0736, take the same property. `HL_CAM4`: `P1075` |
| `{topic}/{cam}/warning_tone` | `voice` / `tone` | select | The same models but `GW_DUO` and `GW_DBD`: `motion-warning-sound`, `0` or `1`. `HL_BC`, and `HL_CFL2` from firmware 4.53.6.0736, take the same property. `HL_CAM4`: `P1076`, the same numbers |
| `{topic}/{cam}/warning_interval` | `10` / `30` / `60` seconds, or `once` | select | The shortest time between two sounds, on the models with `warning_tone`: `motion-warning-interval`, `0` to `3`. `HL_BC`, and `HL_CFL2` from firmware 4.53.6.0736, take the same property. `HL_CAM4`: `P1077`, the same numbers |
| `{topic}/{cam}/rotate` | `on` / `off` | switch | Devicemgmt models: `rotate-angle` |
| `{topic}/{cam}/spotlight_brightness` | 1 to 100 | number | `HL_CAM4`: `P1067`, 0 to 255 in the cloud. `HL_CFL2`, `HL_BC`: K10788. `WYZE_CAKP2JFUS` with the floodlight accessory (`HL_CFL`): K10720. Devicemgmt models: `brightness` |
| `{topic}/{cam}/siren_light` | `on` / `off` | switch | The light flashes with the siren. K10788, or `flash-at-siren` / `flash-with-siren` |
| `{topic}/{cam}/motion_light` | `on` / `off` | switch | Motion turns the light on. `AN_RSCW`, `GW_OG2`, `HL_PAN4`, `ME_BTC`, `ME_WCO3`, `LD_CFP`: `motion-activate-light-switch`. `HL_BCP`: `motion-trigger`. `HL_CAM4`: `P1069`, `1` on, `2` off |
| `{topic}/{cam}/motion_light_time` | `15` / `30` / `60` / `180` / `300` seconds | select | How long the light stays on after motion. `GW_OG2`, `HL_BCP`, `HL_CAM4B`, `HL_PAN4`, `ME_BTC`, `ME_WCO3`: `lighting-time`. `LD_CFP`: `light-on-duration`. `HL_CAM4`: `P1070` |
| `{topic}/{cam}/ambient_light` | `on` / `off` | switch | The floodlight as a night light. `LD_CFP`: `ambient-light-switch`. `ME_WCO3`: `ambient-enabled` |
| `{topic}/{cam}/ambient_brightness` | 1 to 100 | number | `LD_CFP`: `ambient-light-brightness`. `ME_WCO3`: `ambient-brightness` |
| `{topic}/{cam}/light_for` | 1 to 900 seconds | none | The last `set/light_for`. The bridge cannot read it from the camera |
| `{topic}/{cam}/bulb`, `bulb_brightness`, `bulb_temperature`, `bulb_color` | `on` / `off`, 1 to 100, 2700 to 6500 K, `#rrggbb` | one light | The lamp of `HL_BCP` and `HL_BC2` |
| `{topic}/{cam}/speaker_volume` | 0 to 100 | number | Devicemgmt models: `camera` `volume` |
| `{topic}/{cam}/power_saving` | `on` / `off` | switch | Devicemgmt models: `battery` `power-saving` |
| `{topic}/{cam}/chime_type` | `none` / `digital` / `mechanical` | select | The chime of the house. `ME_DB1`: `chime` `chime-type` |
| `{topic}/{cam}/chime_length` | 1 to 10 seconds | number | How long a digital chime sounds. `ME_DB1`: `chime` `ring-tone-length` |
| `{topic}/{cam}/recording` | `on` / `off` | switch | Bridge-managed recording |
| `{topic}/{cam}/camera_info` | JSON object | — | `{ip, model, fw_version, mac}` |
| `{topic}/{cam}/stream_info` | JSON object | — | `{rtsp_url, webrtc_url, hls_url}`, `rtsp_sub_url` when the camera has a substream, and `rtsp_lens1_url` and `rtsp_lens2_url` when each lens has a stream |
| `{topic}/{cam}/thumbnail` | binary JPEG | camera | From snapshot manager |

### Capabilities

`{topic}/{cam}/capabilities` lists the controls that the camera has, for a program that does not use the Home
Assistant discovery. It is retained, and the bridge sends it with the discovery message:

```json
{
  "model": "HL_CAM4",
  "controls": [
    {"property": "night_vision", "label": "Night vision", "type": "select", "values": ["auto", "on", "off"],
     "state_topic": "wyzebridge/yard/night_vision", "command_topic": "wyzebridge/yard/set/night_vision"},
    {"property": "motion_sensitivity", "label": "Motion sensitivity", "type": "number", "min": 1, "max": 100,
     "unit": "%", "state_topic": "wyzebridge/yard/motion_sensitivity",
     "command_topic": "wyzebridge/yard/set/motion_sensitivity"}
  ]
}
```

| `type` | Fields |
|---|---|
| `switch`, `select` | `values`: what the state topic has and the command topic takes |
| `number` | `min` and `max`, and `step` when it is not 1 |
| `color` | `#rrggbb` |
| `command` | No `state_topic`. `values` or `min` and `max` say what it takes; without them it takes any payload |

`garage_door` takes `open` and `close`, and its state topic also has `closed`, `opening` and `closing`.
The siren and the garage door are in the list only when `SIREN_ENABLED` and `GARAGE_ENABLED` permit them.

### Pan-cam additional topics (IsPanCam)

A Lake pan camera and `GW_PANOG` have all but `cruise_points`, and `GW_DUO` only
`cruise_point` and `pan_cruise`.

| Topic | Payload | HA entity type | Notes |
|---|---|---|---|
| `{topic}/{cam}/pan_cruise` | `on` / `off` | switch | Lake models: `camera-pnt` `scan`. `GW_PANOG` and `GW_DUO`: a Gwell control session |
| `{topic}/{cam}/pan_speed` | 1 to 3 | number | Lake models: `moving-speed`. `GW_PANOG`: a Gwell control session |
| `{topic}/{cam}/motion_tracking` | `on` / `off` | switch | Lake models: `tracking` or `tracking-ai`. `GW_PANOG`: a Gwell control session |
| `{topic}/{cam}/cruise_point` | `1`–`4` | select | The last cruise point moved to |
| `{topic}/{cam}/cruise_points` | JSON list | — | `[{"vertical":v,"horizontal":h,"time":s}]`, the stored cruise points |

---

## Per-camera command topics (Subscribe)

### SET commands — `{topic}/{cam}/set/{property}`

| Property | Accepted values | Action |
|---|---|---|
| `quality` | `hd` / `sd` | `camera.Manager.SetQuality` + reconnect |
| `audio` | `on` / `off` | `camera.Manager.SetAudio`: a streaming TUTK camera reconnects, with `audio=false` in its URL when off |
| `night_vision` | `auto` / `on` / `off` | Local K10042 |
| `irled` | `on` / `off` | Local K10046. A camera with far and near IR LEDs: K10622, `on` is far, `off` turns off both |
| `ir_range` | `off` / `near` / `far` | Local K10622. Fails on a camera that does not answer it |
| `night_trigger` | `dusk` / `dark` | Local K10626. Fails on a camera that does not answer it |
| `hor_flip` | `on` / `off` | Local K10052. `on` and `2` flip the image; `off` and `1` make it normal |
| `ver_flip` | `on` / `off` | Local K10052. `on` and `2` flip the image; `off` and `1` make it normal |
| `spotlight` | `on` / `off` | Local K10646, then cloud `P1056` (`HL_BC`: `floodlight_on` / `floodlight_off`). No cloud write with the garage door controller (`HL_CGDC`), where `P1056` is the door. `HL_CFL2` and `HL_BC`: local K10790 with `wake=control`, so go2rtc opens a commands-only session when no viewer holds one; for an `HL_BC` (WebRTC) it goes to the `<cam>_tutk` stream. The cloud command is still sent, but it does not move these lights. `HL_CAM4`: the same path with local K10822, and no cloud command; with a light accessory, cloud `P1056` only, for the accessory |
| `alarm` | `on` / `off` | Local K10630, then cloud `siren_on` / `siren_off`. Needs `SIREN_ENABLED=true` |
| `garage_door` | `open` / `close` | Cloud `garage_door_trigger`, a trigger that moves the door either way. The bridge reads the state first, and sends nothing when the door is there already or its state is not known. It refuses a second command for 30s, and a retained message. Needs `GARAGE_ENABLED=true`. Not tested |
| `motion_detection` | `on` / `off` | Local K10202 or K10206 (by model), then cloud `P1047` and `P1001` (`1` / `0`); `WVOD1` and `HL_WCO2`: cloud `P1029` alone |
| `notifications` | `on` / `off` | Cloud `P1` (`1` / `0`) |
| `status_light` | `on` / `off` | Local K10032 |
| `motion_tagging` | `on` / `off` | Local K10292 |
| `bitrate` | integer 1 to 1000 | Local K10052 |
| `fps` | integer 1 to 30 | Local K10052 |
| `time_watermark`, `logo_watermark`, `record_sound` | `on` / `off` | Local K10072, K10076, K10332 |
| `sound_detection` | `on` / `off` | Local K10256. Not on `WYZEC1`, `WYZEDB3`, `WVOD1`, `HL_WCO2` |
| `motion_sensitivity`, `sound_sensitivity` | integer 1 to 100 | Local K10206, K10256. Not on `WYZEC1`, `WYZEDB3`, `WVOD1`, `HL_WCO2` |
| `motion_level` | integer 1 to 5, 5 the most sensitive | Gwell, `GW_BE1` only |
| `wdr` | `on` / `off` | Gwell, `GW_BE1` only |
| `rotate` | `on` / `off` | Cloud or Gwell only. A TUTK camera has `hor_flip` and `ver_flip` |
| `spotlight_brightness` | integer 1 to 100 | `HL_CFL2` and `HL_BC`: local K10790. `WYZE_CAKP2JFUS` with the floodlight accessory: local K10722. `HL_CAM4`: cloud `P1067`, 0 to 255; a write also turns the light on |
| `siren_light` | `on` / `off` | `HL_CFL2` and `HL_BC`: local K10790 |
| `light_for` | integer 1 to 900 | Cloud, `AN_RSCW`, `HL_PAN4` and `ME_WCO3`: turn the spotlight on for this number of seconds |
| `warning_sound`, `warning_tone`, `warning_interval`, `motion_light`, `motion_light_time`, `ambient_light`, `ambient_brightness`, `bulb`, `bulb_brightness`, `bulb_temperature`, `bulb_color`, `speaker_volume`, `power_saving`, `chime_type`, `chime_length` | as on the state topic | Cloud, devicemgmt models only. The three `warning_` settings also `HL_BC` and `HL_CFL2`, and the first five `HL_CAM4`, with `P1069`, `P1070` and `P1075` to `P1077` |
| `quick_reply` | `help` ("Can I help you?"), `coming` ("Be there shortly"), `package` ("Leave package at door"); `GW_DBD` also `recorded` ("You are currently being recorded") and `tone` | The doorbell says it. Cloud: `WYZEDB3`, `HL_DB2` and `ME_DB1`. `GW_DBD`, and `GW_BE1` from firmware 1.0.64: over the Gwell video session, so only while the stream runs. No state topic, and a retained message is ignored. Not tested |
| `ring_chime` | integer 1 to 100, the volume | Cloud: the camera rings as a chime. `WYZE_CAKP2JFUS`, `HL_CAM4`, `HL_PAN3`, `HL_PAN4`, `HL_BCP`, `HL_CAM4B`, `ME_BTC`, `ME_DB1`, and each known `GW_` model but `GW_BE1`, `GW_DBD` and `GW_DUO`. No state topic, and a retained message is ignored. Not tested |

`internal/camcmd` sends each setting. Local goes through the go2rtc
fork's `/api/wyze/*` control endpoints and needs a TUTK camera with a
live session. For properties with both local and cloud routes, the cloud
command follows the local one; local is tried only when the camera has
a live session, so a camera with no viewer goes to the cloud at once.
Properties with no cloud route for the camera need a TUTK camera;
they send `wake=1`, so go2rtc dials a camera with no viewer for the
command (up to 45s). The state topic updates when a command path
succeeds. Cloud IDs come from wyze-sdk and wyzeapy: `P1` notifications,
`P3` power, `P5` online.

A devicemgmt model gets these cloud commands in place of the P-ids
(`internal/wyzeapi/devicemgmt.go`; power, siren, spotlight, notifications
and motion detection as in wyzeapy and jfarmer08/wyze-api):

| Setting | Command |
|---|---|
| `power` | `iot-device` function `wakeup` / `sleep` |
| `alarm` | `siren` function `siren-on` / `siren-off`. Not on `HL_BCP`, `HL_CAM4B`, `HL_BC2`, `ME_BTC` and `GW_DBD` |
| `spotlight` | `floodlight` property `on` on `LD_CFP`, `HL_BCP` and `HL_BC2`, else `spotlight` property `on`: a JSON boolean, but `1` / `0` on `LD_CFP`, `AN_RSCW` and `GW_GC1`. Tested on `GW_GC1` only |
| `notifications` | `toggle-management` `ge.push_switch` |
| `motion_detection` | `toggle-management` `ge.motion_detect_recording` |
| `power` `restart` | `iot-device` function `restart`. Not tested |
| `light_for` | `spotlight` function `turn-on-for` with `secs`. Not tested |
| `ring_chime` | `chime` function `ring` with `volume` and `ringtone` `"1"`, on each model of the set topic. Not tested |
| `quick_reply` | `ME_DB1`: `doorbell` function `doorbell-quickreply` with `voice_id` 1 to 3. `WYZEDB3` and `HL_DB2` are not devicemgmt models: `run_action` `quick_response_message` with `message_id` 1 to 3. Not tested |
| `night_vision` | `camera` property `night-shot`: `"auto"`, `"on"` or `"off"`. Not on a `GW_` model. Not tested |
| `night_trigger` | `camera` property `night-shot-condition`: `"dusk"` or `"dark"`, on `HL_PAN4`, `HL_BCP` and `HL_CAM4B`. Not tested |
| `irled` | `camera` property `infrared-mode`, a JSON boolean. Not on `LD_CFP` or a `GW_` model. Not tested |
| `status_light` | `indicator-light` property `on`, a JSON boolean (`LD_CFP`, `HL_PAN4`, `HL_BCP`, `HL_CAM4B`, `HL_BC2`), or `mode`, `"on"` or `"off"` (`AN_RSCW`, `ME_WCO3`, `ME_DB1`, `ME_BTC`). Not on a `GW_` model. Not tested |
| `motion_tagging` | `motion-detection` property `motion-tag`, a JSON boolean. Not on a `GW_` model. Not tested |
| The other settings | The properties on the state topics above, as JSON booleans and numbers. `rotate-angle` is 180 or 0. `bulb` `color` is `"0xRRGGBB"`, sent with `light-mode` `"color"`; `color-temperature` with `"temperature"`. Not tested |

A camera with `gwell_lenses` (each known `GW_` model) takes `night_vision`,
`night_trigger`, `irled`, `status_light`, `motion_tagging`,
`motion_sensitivity`, `rotate`, `time_watermark`, `logo_watermark` and
`record_sound` over a Gwell control session (DESIGN.md 4.4). `GW_BE1` takes
`night_vision`, `time_watermark`, `logo_watermark`, `record_sound`, `wdr` and
`motion_level` over the same session. `HL_BC` streams
over WebRTC and takes the local commands, with the siren, on its
`<cam>_tutk` stream. A Lake camera takes `spotlight` and `alarm`
on its live session too: `HL_PAN4` the light from firmware 4.70.0.920,
`ME_WCO3` the light from 2.0.0.1160 and the siren from 2.0.0.1708, `ME_DB1`
the siren from 1.0.0.1708, and `HL_BCP`, `HL_CAM4B`, `HL_BC2` and `ME_BTC`
both on each firmware.

### Dedicated command topics

| Topic | Payload | Action |
|---|---|---|
| `{topic}/{cam}/state/set` | `start` / `stop` | Start or disable camera stream |
| `{topic}/{cam}/power/set` | `on` / `off` / `restart` | `on`: cloud `power_on`, then start the stream. `off`: stop the stream, then cloud `power_off`. `restart`: cloud `restart` and reconnect |
| `{topic}/{cam}/snapshot/take` | any | Trigger snapshot |
| `{topic}/{cam}/stream/restart` | any | `camera.Manager.RestartStream`: drop and open the stream. The camera keeps running |
| `{topic}/{cam}/record/set` | `start`, `on`, `1` or `true` starts it; each other payload stops it | Bridge recording |

### GET commands — `{topic}/{cam}/{property}/get`

Any payload. A camera setting reads all of the camera's settings over its
local TUTK session with `wake=1` (go2rtc dials a camera with no viewer) and
publishes each one on its state topic. A camera with Gwell settings is read
through gwell-proxy, for one of those settings or `param_info`. A read can
wake a battery camera.

| Property | Wyze command | Notes |
|---|---|---|
| `state`, `power` | none | Re-publish the bridge's state and power |
| `camera_info` | none | Re-publish camera_info JSON |
| `update_snapshot` | none | Take a snapshot |
| `cruise_points` | K11010 GetCruisePoints | Pan cameras. Live session only, no wake |
| `status_light`, `night_vision`, `bitrate`, `res`, `fps`, `hor_flip`, `ver_flip`, `motion_detection`, `motion_tagging`, `irled`, `ir_range`, `night_trigger`, `time_watermark`, `logo_watermark`, `record_sound`, `sound_detection`, `motion_sensitivity`, `sound_sensitivity`, `spotlight`, `spotlight_brightness`, `siren_light`, `param_info` | K10020 CheckCameraParams, K10620 for `ir_range`, K10624 for `night_trigger`, then K10050 GetVideoParam when K10020 has no bitrate or resolution | Publishes all of them. After 3 reads with no K10620 answer, the bridge does not ask that camera for an hour |

Other properties have no readback and are ignored.

### Pan-cam command topics

| Topic | Payload | Action |
|---|---|---|
| `{topic}/{cam}/set/pan_cruise` | `on`/`off` | K11016SetCruise. Lake models: the Wyze cloud. `GW_PANOG` and `GW_DUO`: a Gwell control session, not tested on `GW_DUO` |
| `{topic}/{cam}/set/pan_speed` | 1 to 3 | Lake models: the Wyze cloud. `GW_PANOG`: a Gwell control session, not tested |
| `{topic}/{cam}/set/motion_tracking` | `on`/`off` | K11022SetMotionTracking. Lake models: the Wyze cloud. `GW_PANOG`: a Gwell control session |
| `{topic}/{cam}/set/rotary_degree` | `up`/`down`/`left`/`right` or `(x,y)` | K11000SetRotaryByDegree |
| `{topic}/{cam}/set/rotary_action` | action string | K11002SetRotaryByAction |
| `{topic}/{cam}/set/rotary_step` | `left`, `right`, `up` or `down` | One step of 15 degrees: K11006GetCurCruisePoint, then K11018SetPTZPosition |
| `{topic}/{cam}/set/reset_rotation` | any | K11004ResetRotatePosition |
| `{topic}/{cam}/set/cruise_point` | `1`–`4` | K11010GetCruisePoints, then K11018SetPTZPosition to that point |
| `{topic}/{cam}/set/cruise_points` | JSON list of `{vertical, horizontal, time}` | K11012SetCruisePoints. `time` is the wait in seconds; `0` or no `time` is 10 |
| `{topic}/{cam}/set/ptz_position` | position | K11018SetPTZPosition |

The words `left`, `right`, `up` and `down` follow the picture. The motor
directions of a Pan v3 are right only while its picture is flipped, so the
bridge reads the flip settings and changes the direction when they are off
(`PTZ_INVERT_<CAM>`). Positions and numeric degrees go to the camera
unchanged.

A Lake or Gwell pan camera takes four of the commands that move the camera,
and only while its stream runs: `rotary_step` and `rotary_action` (both one step of about 15 degrees), `cruise_point` (a
waypoint of the Wyze app) and `reset_rotation` (go to the home waypoint). With
no home waypoint, a Lake camera and a `GW_DUO` reset their position, and a
`GW_PANOG` does not move.

---

## Home Assistant MQTT Discovery entities

### Discovery messages

The bridge sends one retained message for each device, which needs Home Assistant 2024.11 or newer:

| Topic | Device |
|---|---|
| `{dtopic}/device/wyze_{MAC}/config` | A camera |
| `{dtopic}/device/wyze_bridge/config` | The bridge |

The message has the device (`dev`), the origin (`o`: name, version and link of the bridge) and the entities (`cmps`).
An entity has the key `<component>_<entity key>` and the `unique_id` `wyze_<MAC>_<entity key>`.
When a camera loses a function, its entity has only `p`, and Home Assistant removes it.
When a camera goes away, the bridge sends an empty message, and Home Assistant removes the device.

The bridge sends the messages when it connects, when a camera comes or changes, and when Home Assistant starts.
For the start, it subscribes to the birth message `homeassistant/status`, and to `{dtopic}/status` when the prefix is
different. It waits up to 10 s after the birth message, so that not all devices send at the same time.

**Update from 5.14 or older.** Those versions sent one message for each entity
(`{dtopic}/<component>/<MAC>_<entity key>/config`).
At the first connect, the bridge reads the retained discovery messages.
For each old one of its own, it sends `{"migrate_discovery": true}`, then the device messages, and then it clears the
old topics. Home Assistant keeps the entity IDs, the history and the changes of the user.
The MQTT user needs read access to `{dtopic}/+/+/config`.
A bridge with another `MQTT_TOPIC` at the same broker is not changed.

### Names, categories and availability

- The names have no camera name: Home Assistant puts the device name before them.
- A setting has `entity_category: config`, and a health or hardware value has `diagnostic`. Home Assistant keeps both
  out of the automatic dashboards and the voice assistants.
- These entities are off when Home Assistant first registers them: `bitrate`, `fps`, `take_photo`, `wifi`, `rssi`, and
  the restart and panic counters of the bridge. Entities that are already in use stay on.
- Each entity needs `{topic}/bridge/state` `online`.
- The camera, `quality`, `audio` and each control that needs the stream also need `{topic}/{cam}/state` `connected`.
  On a camera that does not stream over TUTK, the settings, the spotlight and a siren that the cloud switches do not
  need it: they work with no stream.
- Such a camera gets no entity for a setting that it has no command for.

### All cameras

The switches have `payload_on=on` and `payload_off=off` if the notes do not say other values.

| Entity key | Component | State topic | Command topic | Notes |
|---|---|---|---|---|
| none | `camera` | `{base}thumbnail` | none | It has the name of the camera |
| `lens1`, `lens2` | `camera` | `{topic}/{cam}_lens1/thumbnail`, `_lens2` | none | A camera with two lenses, with `SPLIT_LENSES` |
| `stream` | `switch` | `{base}state` | `{base}state/set` | `payload_on=start`, `state_on=connected`, `payload_off=stop`, `state_off=disconnected` |
| `power` | `switch` | `{base}power` | `{base}power/set` | |
| `recording` | `switch` | `{base}recording` | `{base}record/set` | Bridge-managed |
| `reboot` | `button` | none | `{base}power/set` | config, device_class=restart, `payload_press=restart` |
| `reconnect` | `button` | none | `{base}stream/restart` | config, `payload_press=PRESS` |
| `snapshot` | `button` | none | `{base}snapshot/take` | `payload_press=take` |
| `quality` | `select` | `{base}quality` | `{base}set/quality` | config, options: `hd`, `sd` |
| `audio` | `switch` | `{base}audio` | `{base}set/audio` | config |
| `stream_ok` | `binary_sensor` | `{base}stream_ok` | none | diagnostic, device_class=connectivity |
| `video` | `sensor` | `{base}video` | none | diagnostic, device_class=enum, attributes from `{base}video_attrs` |
| `night_vision` | `select` | `{base}night_vision` | `{base}set/night_vision` | config, options: `auto`, `on`, `off` |
| `irled` | `switch` | `{base}irled` | `{base}set/irled` | config |
| `ir_range` | `select` | `{base}ir_range` | `{base}set/ir_range` | config, options: `off`, `near`, `far`. Sent when the camera first reports far and near IR LEDs |
| `night_trigger` | `select` | `{base}night_trigger` | `{base}set/night_trigger` | config, options: `dusk`, `dark`. A TUTK camera has it after it reports it |
| `status_light`, `motion_detection`, `motion_tagging`, `hor_flip`, `ver_flip`, `notifications` | `switch` | `{base}<key>` | `{base}set/<key>` | config |
| `alarm` | `siren` | `{base}alarm` | `{base}set/alarm` | Needs `SIREN_ENABLED=true` |
| `motion`, `sound`, `smoke`, `co`, `person`, `pet`, `vehicle`, `package` | `binary_sensor` | `{base}<key>` | none | Removed with `ALERTS_INTERVAL=0`, as the next two rows |
| `doorbell` | `binary_sensor` | `{base}doorbell` | none | Doorbells only |
| `event`, `ring` | `event` | `{base}<key>` | none | `ring` is device_class=doorbell, doorbells only |
| `bitrate` | `number` | `{base}bitrate` | `{base}set/bitrate` | config, min=1, max=1000. TUTK cameras only, as the next two rows |
| `fps` | `number` | `{base}fps` | `{base}set/fps` | config, min=1, max=30 |
| `take_photo` | `button` | none | `{base}set/take_photo` | |
| `wifi`, `rssi` | `sensor` | `{base}<key>` | none | diagnostic, only when the device list has the value |
| `battery` | `sensor` | `{base}battery` | none | diagnostic, device_class=battery; battery cameras only |
| `charging` | `binary_sensor` | `{base}charging` | none | diagnostic, device_class=battery_charging; the cameras of the `charging` topic |
| `sd_card` | `sensor` | `{base}sd_card` | none | diagnostic, device_class=enum; devicemgmt models, and another camera after its first report |
| `sd_card_used` | `sensor` | `{base}sd_card_used` | none | diagnostic; the cameras of the `sd_card_used` topic, a TUTK camera after its first report |
| `spotlight` | `switch` | `{base}spotlight` | `{base}set/spotlight` | Not on a camera with no light (`ModelSpec.NoLight`, no light accessory) or with the garage door controller |
| `garage_door` | `cover` | `{base}garage_door` | `{base}set/garage_door` | device_class=garage, no stop; only with the garage door controller. Without `GARAGE_ENABLED=true` it is a `binary_sensor`, device_class=garage_door |

`{base}` is `{topic}/{cam}/`.

Each other setting of `camcmd.Controls` that the camera takes is a
`switch` (`on` / `off`), a `select` or a `number`, with the property as the
entity key and `entity_category: config`. The four `bulb` topics are one
`light`. Each `quick_reply` of the doorbell is a `button`, with the entity key
`quick_reply_<value>`. `light_for` and `ring_chime` have no entity.

### Pan-cam only (`IsPanCam`)

| Entity key | Component | State topic | Command topic |
|---|---|---|---|
| `pan_cruise` | `switch` | `{base}pan_cruise` | `{base}set/pan_cruise` |
| `pan_speed` | `number` | `{base}pan_speed` | `{base}set/pan_speed` |
| `motion_tracking` | `switch` | `{base}motion_tracking` | `{base}set/motion_tracking` |
| `reset_rotation` | `button` | none | `{base}set/reset_rotation` |
| `step_left`, `step_right`, `step_up`, `step_down` | `button` | none | `{base}set/rotary_step` |
| `cruise_point` | `select` | `{base}cruise_point` | `{base}set/cruise_point` |

---

## PID / command reference

All opcodes cross-referenced against wyzecam Python
`tutk_protocol.py` @ mrlt8/docker-wyze-bridge blob 73dded9c
(65-class catalog, HW-tested against production hardware for years).

Response opcode is **always request + 1** — encoded in the `TutkWyzeProtocolMessage`
base class. Verified across 9 request/response pairs in the source.

| Property | param_info ID (not a cloud PID) | GET command | SET command | SET payload | Notes |
|---|---|---|---|---|---|
| status_light | 1 | K10030 GetNetworkLightStatus | K10032 SetNetworkLightStatus | `[value:1]` (1=on, 2=off) | |
| night_vision | 2 | K10040 GetNightVisionStatus | K10042 SetNightVisionStatus | `[status:1]` (1=on, 2=off, **3=auto**) | |
| bitrate | 3 | K10050 GetVideoParam | K10052 SetBitrate | `<HBBBB` = `bitrate:u16 LE + 4 zero bytes` | K10050 for GET only on FW 4.51+ |
| res | 4 | — | K10056 SetResolvingBit (WYZEDB3 uses K10052 variant) | multi-field | |
| fps | 5 | — | K10052 SetFPS | `[0,0,0,fps,0,0]` (6 bytes; fps at [3]) | |
| hor_flip | 6 | — | K10052 HorizontalFlip | `[0,0,0,0,h,0]` (6 bytes; horizontal at [4]) | Shares opcode 10052 with FPS/bitrate/ver_flip |
| ver_flip | 7 | — | K10052 VerticalFlip | `[0,0,0,0,0,v]` (6 bytes; vertical at [5]) | Shares opcode 10052 |
| motion_detection | P13 | K10200 GetMotionAlarm | K10202 (WYZEDB3/WVOD1/HL_WCO2/WYZEC1) or K10206 SetMotionAlarm | `[value:1, 0]` | Model-branched SET |
| motion_tagging | P21 | K10290 GetMotionTagging | K10292 SetMotionTagging | `[value:1]` | |
| irled | P50 | K10044 GetIRLEDStatus | K10046 SetIRLEDStatus | `[status:1]` (1=on, 2=off) | A camera with far and near IR LEDs: K10046 and P50 are the far LEDs only; K10044 is 1 when any IR LED is on |
| night_trigger | none | K10624: `[trigger:1]` | K10626; the K10627 reply is `[1]` | `[trigger:1]` (1=dusk, 2=dark) | Applies when night vision is auto |
| ir_range | none | K10620: `[count:1]`, then count x `[id:1, state:1]` | K10622; the K10623 reply repeats the payload | `[2, 1, far, 2, near]` (1=on, 2=off) | Cameras with far and near IR LEDs |
| alarm (siren) | — | K10632 GetAlarmFlashing | K10630 SetAlarmFlashing | `[value:1, value:1]` (**value duplicated, 2 bytes**) | Fires both siren AND flashing LED — no separate opcode |
| spotlight | — | K10640 GetSpotlightStatus | K10646 SetSpotlightStatus | `[status:1]` (1=on, 2=off) | WYZEC3L / floodlight lineage only |
| spotlight (`HL_CAM4`) | — | K10820 getWhiteLightInfo: `realSwitch` 1=on, 2=off | K10822 setAccessoriesInfo | `{"whiteLightInfo":{"temSwitch":1}}` (1=on, 2=off) | Built-in light |
| spotlight (`HL_CFL2`, `HL_BC`) | — | K10788 getIntegratedFloodlightInfo | K10790 setIntegratedFloodlightInfo | `{"floodlightInfo":{"protocolVersion":"1","switchActionType":"1","switch":"1"}}` (1=on, 2=off) | Integrated light. From jdeath/WYZE-HL_CFL2-LightToggle |
| take_photo | — | — | K10058 TakePhoto | `[1]` (always) | To SD card; separate BOA retrieval |
| pan_cruise | — | K11014 GetCruise | K11016 SetCruise | `[value:1]` | |
| motion_tracking (pan) | — | K11020 GetMotionTracking | K11022 SetMotionTracking | `[value:1]` | |
| rotate_degree | — | — | K11000 SetRotaryByDegree | `<hhB` = `h:i16 LE, v:i16 LE, speed:u8` | Vertical clamped to int8 range by firmware (#862) |
| rotate_action | — | — | K11002 SetRotaryByAction | `[direction:1, direction:1, speed:1]` (3 bytes, direction duplicated) | 1=L, 2=R, 3=U, 4=D |
| reset_rotation | — | — | K11004 ResetRotatePosition | `[position:1]` (default 3) | |
| ptz_position | — | — | K11018 SetPTZPosition | `<IBH` = `timestamp_ms:u32 LE, v:u8 (0-40), h:u16 LE (0-350)` | **Absolute** position; timestamp injected by handler |
| get_cruise_point | — | K11006 GetCurCruisePoint | — | resp: `<IBH` | |
| cruise_points | — | K11010 GetCruisePoints | K11012 SetCruisePoints | multi-field | |
| osd_text | — | K10070 GetOSDStatus | K10072 SetOSDStatus | `[value:1]` | Camera name overlay |
| osd_logo | — | K10074 GetOSDLogoStatus | K10076 SetOSDLogoStatus | `[value:1]` | Wyze logo overlay |
| camera_time | — | K10090 GetCameraTime | K10092 SetCameraTime | `<I` = `timestamp:u32 LE` | |
| timezone | — | — | K10302 SetTimeZone | `<b` = `tz:i8 (-11..13)` | |
| rtsp_switch | — | K10604 GetRtspParam | K10600 SetRtspSwitch | `[value:1]` | Turn cam into RTSP-firmware mode |
| device_state | — | — | K10444 SetDeviceState | `[value:1]` | Outdoor Cam wake |
| battery | — | K10448 GetBatteryUsage | — | resp: JSON | Battery-powered models |
| format_sd | — | — | K10242 FormatSDCard | asserts `value==1` | **DESTRUCTIVE — not exposed via MQTT** |

### Not implemented via TUTK

- **`restart` / `reboot`** — there is no K-code for camera reboot in wyzecam.
	Bridge uses Wyze cloud API `wyzeapi.RunAction(cam, "restart")` instead.

### Fork-guess corrections (2026-07-06 research)

Our private go2rtc fork's `pkg/wyze/control.go` initially shipped with 7
opcodes reverse-engineered from public sources. Cross-referenced against
wyzecam Python (5 parallel research angles), **all 7 were wrong**:

| Fork guess (wrong) | What that opcode actually does | Correct opcode |
|---|---|---|
| SetSpotlight = 11000 | K11000 = PTZ rotate-by-degree | **K10646** |
| SetNightVision = 10626 | K10626 = dusk/dark auto-switch threshold | **K10042** |
| SetIRLED = 10646 | K10646 = spotlight | **K10046** |
| SetSiren = 11635 | K11635 = doorbell quick-response canned phrases | **K10630** |
| SetFlip = 10058 (1-byte per axis) | K10058 = TakePhoto | **K10052** (6-byte, index 4/5) |
| PTZ = 11018 (2×i16) | K11018 payload is `<IBH` not `<hh` | **K11018** (`<IBH`) |
| Restart = 10004 (empty) | No such opcode exists | none (use cloud API) |

Fork PR to correct all 7 tracked in `DOCS/fork-control-plane-patch.md`.

---

## Implementation status

| Area | Status |
|---|---|
| Bridge state LWT | Implemented |
| Bridge metrics | Implemented |
| Camera state (connected/disconnected) | Implemented |
| `quality`, `audio`, `net_mode` publish | Implemented |
| `camera_info`, `stream_info` JSON | Implemented |
| `thumbnail` binary | Implemented |
| `recording` state | Implemented |
| HA discovery: camera, quality, audio, night_vision | Implemented |
| `quality/set`, `audio/set`, `night_vision/set` | Implemented |
| Snapshot trigger | Implemented |
| Stream restart | Implemented |
| Record start/stop | Implemented |
| Bridge rediscovery | Implemented |
| `power` state + `power/set` (on/off/restart) | Phase 1 |
| `state/set` start/stop stream | Phase 1 |
| SET: irled, status_light, motion_detection, motion_tagging, bitrate, fps, hor_flip, ver_flip | Implemented |
| Property publish mirror for the above SET commands | Implemented. The readback poll corrects it from the camera |
| HA discovery: stream, power, reboot, update_snapshot, ir, status_light, motion_detection, motion_tagging, bitrate, fps, flip_h/v, recording | Phase 1 |
| Notifications (`set/notifications`, discovery entity) | Implemented |

## Phase 2: TUTK control-plane (in progress, targets 4.7)

The private go2rtc fork's `pkg/wyze/` exposes IOCtrl transport +
HL K-command encoders. Fork PR (see `DOCS/fork-control-plane-patch.md`)
adds HTTP endpoints so the bridge can send commands via
`internal/wyzectl/` — one endpoint per Wyze-semantic command
(Shape A). Settings are read back with K10020 and K10050
(`GET /api/wyze/params`, `GET /api/wyze/video_param`).

Scoping: TUTK cameras only. Doorbell / OG / floodlight-pro
route through mars-webcsrv WebRTC and use the Wyze cloud API
for control (unchanged from Phase 1).

Confidence rating per command family:

- `[HW-verified: V3]` — testable on the maintainer's V3 fleet
- `[Spec-only]` — opcode/payload verified against wyzecam, but
	no hardware in the test fleet. First community reporter to
	confirm gets a mention.

| Command | Wyze opcode | Confidence | Notes |
|---|---|---|---|
| SET `night_vision` (on/off/auto) | K10042 | HW-verified: V3 | 1/2/3 |
| SET `ir_led` (on/off) | K10046 | HW-verified: V3 4.36.17.43 | 1=far LEDs on, 2=far LEDs off. The near LEDs do not change |
| GET / SET `night_trigger` | K10624 / K10626 | HW-verified: V3 4.36.17.43, V4 4.52.17.26 | dusk, dark |
| GET / SET `ir_groups` (far, near) | K10620 / K10622 | HW-verified: V3 4.36.17.43. Read only: V4 | far, near, off |
| SET `hor_flip` (on/off) | K10052 (h at [4]) | HW-verified: V3, V4. `1` normal, `2` flipped | |
| SET `ver_flip` (on/off) | K10052 (v at [5]) | HW-verified: V3, V4. `1` normal, `2` flipped | |
| SET `spotlight` (on/off) | K10646 | HW-verified: WYZEC3L | Silent no-op on plain V3 |
| SET `spotlight` (`HL_CAM4`) | K10822 | HW-verified: HL_CAM4 4.52.17.26 | JSON body. K10646, K10790, K12060 and cloud writes to `P1056` or `P1063` have no effect |
| SET `spotlight` (`HL_CFL2`, `HL_BC`) | K10790 | Third party: `HL_CFL2` (jdeath), `HL_BC` (SecKatie/ha-wyzeapi#1038). Not tested with this bridge | JSON body |
| SET `time_watermark`, `logo_watermark`, `record_sound` | K10072, K10076, K10332 | HW-verified: V3 4.36.17.43, V4 4.52.17.26 | 1=on, 2=off |
| SET `motion_sensitivity`, `sound_detection`, `sound_sensitivity` | K10206, K10256 | HW-verified: V3 4.36.17.43, V4 4.52.17.26 | `[state, sensitivity]`; 0 keeps the sensitivity |
| SET `spotlight_brightness`, `siren_light` (`HL_CFL2`, `HL_BC`) | K10790 | Not tested with this bridge. The level read with K10788 agrees with the Wyze app on `HL_BC` 21.1.7.1256 (IDisposable/go2rtc#5) | JSON body. The camera counts the brightness from 0 to 255; go2rtc converts it to percent. `HL_CAM4` also counts from 0 to 255, and the bridge reads and writes it through the cloud |
| GET / SET `spotlight_brightness` (`WYZE_CAKP2JFUS` with the floodlight accessory) | K10720 / K10722 | Not tested | JSON body. 1 to 100 percent is 18 to 255 on the accessory. go2rtc reads the accessory type first, and writes to a floodlight only |
| SET `siren` (on/off) | K10630 | HW-verified: V3 | See safety note below |
| CMD `take_photo` | K10058 | HW-verified: V3 | |
| SET `pan_cruise` (on/off) | K11016 | Spec-only | Pan-cam only |
| SET `motion_tracking` (on/off) | K11022 | Spec-only | Pan-cam only |
| CMD `rotate_action` (L/R/U/D + speed) | K11002 | Spec-only | Pan-cam only |
| CMD `rotate_degree` (h/v deg + speed) | K11000 | Spec-only | vDeg clamped to int8 range (#862) |
| CMD `ptz_position` (v 0-40, h 0-350) | K11018 | Spec-only | |
| CMD `reset_rotation` | K11004 | Spec-only | |
| GET / SET `cruise_points` | K11010 / K11012 | Spec-only (mrlt8 wire format) | Pan-cam only |
| CMD `cruise_point` (1-4) | K11010 then K11018 | Spec-only | Pan-cam only |

### Safety notes

**Siren** (K10630) fires the hardware siren (~90-100dB on V3-family)
AND the flashing status LED simultaneously — there is no separate
opcode for either. New env var `SIREN_ENABLED=false` (default) gates
the entire `set/alarm` subscription so a stray MQTT publish can't
trigger a 3-AM incident. Operators must explicitly opt in.

**Format SD** (K10242) is deliberately not exposed via MQTT. Wiring
an "erase disk" button through a subscribable topic is asking for
trouble; if operators want this they can call the cloud API
directly. No bridge surface will invoke K10242.

**PTZ** commands have no camera-side rate limit but the motor can't
absorb rapid direction changes without visible jitter (mrlt8 #728).
The bridge does not debounce; upstream automations are responsible
for reasonable command cadence.

### Firmware quirks noted during research

- **HL_CAM4 4.52.7.0367+** — WAN P2P blocked, some LAN works.
	Bridge auto-fallback to WebRTC (4.5.0) is the recovery path.
- **HL_PAN4 4.70.1.3311+** — `IOTC_ER_UNLICENSE (-10)` on session
	setup, distinct from CAM4's issue. Wyze-side SDK-version bump.
	Can't be reached via TUTK at all. The bridge streams it over Lake.
- **Cam v3 4.36.14.2589 / Pan v3 4.50.15.4900** — auth-drift Feb
	2025. `network_mode: host` recovers LAN-mode for most.
- **Motion alarm SET is model-branched**: K10202 on
	WYZEDB3/WVOD1/HL_WCO2/WYZEC1; K10206 on everything else.
	Fork PR handles the branch server-side.
- **Bitrate GET** moved to K10050 on FW 4.51+ (was K10052).

| Area | Status |
|---|---|
| Phase 2: fork opcodes + HTTP endpoints | On `IDisposable/go2rtc` `2045fd8`. `pan_cruise` and `motion_tracking` are not in that commit. |
| Phase 2: `internal/wyzectl/` HTTP client | Implemented |
| Phase 2: MQTT `set/<control>` subscribers | Implemented. Needs a live TUTK session. |
| Phase 2: HA discovery for Phase 2 controls | Implemented for TUTK-only controls, including status light, motion tagging, bitrate, and fps |
| Phase 2: `SIREN_ENABLED` safety env | Implemented. Default false. |
| Property state from live TUTK polling (`param_info`, `K10050`) | Implemented: 60s poll of live sessions, and `{cam}/{property}/get` |
| Motion events (`{cam}/motion`, `event`, `ring`) | Implemented from the Wyze event list. No camera is known to send them over TUTK |
| `res` from readback | Implemented, raw camera code |
| `wifi` / `rssi` sensors | Implemented from the device list |
