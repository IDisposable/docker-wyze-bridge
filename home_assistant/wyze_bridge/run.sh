#!/usr/bin/with-contenv bashio

set -euo pipefail

# Map the add-on options to the flat env vars the Go bridge reads. An
# option with no value exports nothing, so the Go default applies.

OPTIONS=/data/options.json

# export_opt KEY VAR: export the option at dotted KEY to VAR.
export_opt() {
    if bashio::config.has_value "$1"; then
        export "$2=$(bashio::config "$1")"
    fi
}

# export_jq VAR SEP FILTER: join the strings that FILTER gives with SEP
# and export them to VAR. Exports nothing when FILTER gives nothing.
export_jq() {
    local joined
    joined=$(jq -r --arg sep "$2" "[$3] | join(\$sep)" "$OPTIONS")
    if [ -n "$joined" ]; then
        export "$1=$joined"
    fi
}

# export_array PATH VAR: join the string array at jq PATH with commas.
export_array() {
    export_jq "$2" , "${1}[]? | select(. != null and . != \"\")"
}

# ── Wyze account ────────────────────────────────────────────────────────────
export_opt 'wyze.email'    WYZE_EMAIL
export_opt 'wyze.password' WYZE_PASSWORD
export_opt 'wyze.api_id'   WYZE_API_ID
export_opt 'wyze.api_key'  WYZE_API_KEY
export_opt 'wyze.totp_key' WYZE_TOTP_KEY

# ── Bridge HTTP server and auth ─────────────────────────────────────────────
export_opt 'bridge.ip'          BRIDGE_IP
export_opt 'bridge.auth'        BRIDGE_AUTH
export_opt 'bridge.username'    BRIDGE_USERNAME
export_opt 'bridge.password'    BRIDGE_PASSWORD
export_opt 'bridge.api_token'   BRIDGE_API_TOKEN
export_opt 'bridge.stream_auth' STREAM_AUTH
export_opt 'bridge.go2rtc_url'  GO2RTC_URL
export_opt 'bridge.stun_server' STUN_SERVER

# ── Camera defaults ─────────────────────────────────────────────────────────
export_opt 'camera.quality'                 QUALITY
export_opt 'camera.audio'                   AUDIO
export_opt 'camera.siren_enabled'           SIREN_ENABLED
export_opt 'camera.garage_enabled'          GARAGE_ENABLED
export_opt 'camera.webrtc_profile'          WEBRTC_PROFILE
export_opt 'camera.stream_linger'           STREAM_LINGER
export_opt 'camera.lake_linger'             LAKE_LINGER
# LAN IP check for TUTK cameras (ARP by MAC). See README "Cameras whose
# IP changed".
export_opt 'camera.lan_ip_resolve'          LAN_IP_RESOLVE
export_opt 'camera.lan_ip_sweep'            LAN_IP_SWEEP
export_opt 'camera.lan_ip_recheck'          LAN_IP_RECHECK
export_opt 'camera.tutk_remote'             TUTK_REMOTE
export_opt 'camera.tutk_fallback_threshold' TUTK_FALLBACK_THRESHOLD
export_opt 'camera.refresh_interval'        REFRESH_INTERVAL
export_opt 'camera.ha_stream_cameras'       HA_STREAM_CAMERAS
export_opt 'camera.split_lenses'            SPLIT_LENSES

# ── Per-camera overrides ────────────────────────────────────────────────────
# camera.options[] gives QUALITY_<NAME>, AUDIO_<NAME>, RECORD_<NAME>,
# WEBRTC_PROFILE_<NAME>, RTSP_URL_<NAME>, ONVIF_PORT_<NAME>, RECORD_CMD_<NAME>,
# SUBSTREAM_WIDTH_<NAME>, SUBSTREAM_CODEC_<NAME>, SUBSTREAM_<NAME>,
# SPLIT_LENSES_<NAME>, PTZ_INVERT_<NAME> and AUTO_WAKE_<NAME>. NAME is
# cam_name in upper case, spaces made "_", other characters not in
# [A-Z0-9_] removed so the name is a valid env var. A line break in a
# value becomes a space: each value must stay on one line.
cam_overrides=0
while IFS= read -r kv; do
    export "$kv"
    cam_overrides=$((cam_overrides + 1))
done < <(jq -r '
    .camera.options[]?
    | ((.cam_name // "") | ascii_upcase | split(" ") | join("_")
       | explode | map(select((. >= 65 and . <= 90) or (. >= 48 and . <= 57) or . == 95))
       | implode) as $name
    | select($name != "")
    | {QUALITY: .quality, AUDIO: .audio, RECORD: .record,
       WEBRTC_PROFILE: .webrtc_profile, RTSP_URL: .rtsp_url, ONVIF_PORT: .onvif_port,
       RECORD_CMD: .record_cmd, SUBSTREAM_WIDTH: .substream_width,
       SUBSTREAM_CODEC: .substream_codec, SUBSTREAM: .substream,
       SPLIT_LENSES: .split_lenses, PTZ_INVERT: .ptz_invert,
       AUTO_WAKE: .auto_wake}
    | to_entries[]
    | select(.value != null and .value != "")
    | "\(.key)_\($name)=\(.value | tostring | gsub("\n"; " "))"' "$OPTIONS")
if [ "$cam_overrides" -gt 0 ]; then
    bashio::log.info "Per-camera overrides: ${cam_overrides}"
fi

# ── MQTT ────────────────────────────────────────────────────────────────────
# Use the Mosquitto add-on when it is present and mqtt.host is not set.
if bashio::services.available "mqtt"; then
    export MQTT_ENABLED=true
    if ! bashio::config.has_value 'mqtt.host'; then
        export MQTT_HOST="$(bashio::services mqtt "host")"
        export MQTT_PORT="$(bashio::services mqtt "port")"
        export MQTT_USERNAME="$(bashio::services mqtt "username")"
        export MQTT_PASSWORD="$(bashio::services mqtt "password")"
    fi
fi
export_opt 'mqtt.enabled'         MQTT_ENABLED
export_opt 'mqtt.host'            MQTT_HOST
export_opt 'mqtt.port'            MQTT_PORT
export_opt 'mqtt.username'        MQTT_USERNAME
export_opt 'mqtt.password'        MQTT_PASSWORD
export_opt 'mqtt.topic'           MQTT_TOPIC
export_opt 'mqtt.discovery_topic' MQTT_DISCOVERY_TOPIC

# ── Filter ──────────────────────────────────────────────────────────────────
export_array '.filter.names'  FILTER_NAMES
export_array '.filter.models' FILTER_MODELS
export_array '.filter.macs'   FILTER_MACS
export_opt   'filter.blocks'  FILTER_BLOCKS

# ── Recording ───────────────────────────────────────────────────────────────
# HA keeps only /config and /media, so the default path is on /media.
export RECORD_PATH="/media/wyze_bridge/recordings/{cam_name}/%Y/%m/%d"
export_opt 'record.all'       RECORD_ALL
export_opt 'record.path'      RECORD_PATH
export_opt 'record.file_name' RECORD_FILE_NAME
export_opt 'record.length'    RECORD_LENGTH
export_opt 'record.keep'      RECORD_KEEP
export_opt 'record.cmd'       RECORD_CMD

# ── Snapshots ───────────────────────────────────────────────────────────────
# Same layout as the recordings.
export SNAPSHOT_PATH="/media/wyze_bridge/snapshots/{cam_name}/%Y-%m-%d"
export SNAPSHOT_FILE_NAME="%H-%M-%S"
export_opt   'snapshot.path'      SNAPSHOT_PATH
export_opt   'snapshot.file_name' SNAPSHOT_FILE_NAME
export_opt   'snapshot.interval'  SNAPSHOT_INTERVAL
export_opt   'snapshot.keep'      SNAPSHOT_KEEP
export_array '.snapshot.cameras'  SNAPSHOT_CAMERAS

# ── Location (sunrise and sunset snapshots) ─────────────────────────────────
export_opt 'location.latitude'  LATITUDE
export_opt 'location.longitude' LONGITUDE

# ── Webhooks ────────────────────────────────────────────────────────────────
export_array '.webhooks.urls' WEBHOOK_URLS

# ── Alerts ──────────────────────────────────────────────────────────────────
export_opt 'alerts.interval' ALERTS_INTERVAL
export_opt 'alerts.path'     ALERTS_PATH
export_opt 'alerts.keep'     ALERTS_KEEP
export_opt 'alerts.look_back' ALERTS_LOOK_BACK

# ── ONVIF ───────────────────────────────────────────────────────────────────
export_opt 'onvif.enabled'   ONVIF_ENABLED
export_opt 'onvif.port'      ONVIF_PORT
export_opt 'onvif.camera_ports' ONVIF_CAMERA_PORTS
export_opt 'onvif.discovery' ONVIF_DISCOVERY
export_opt 'onvif.username'  ONVIF_USERNAME
export_opt 'onvif.password'  ONVIF_PASSWORD

# ── Debug ───────────────────────────────────────────────────────────────────
export_opt 'debug.log_level'         LOG_LEVEL
export_opt 'debug.force_iotc_detail' FORCE_IOTC_DETAIL

# ── Gwell ───────────────────────────────────────────────────────────────────
export_opt 'gwell.enabled'          GWELL_ENABLED
export_opt 'gwell.deadman_timeout'  GWELL_DEADMAN_TIMEOUT
export_opt 'gwell.stall_timeout'    GWELL_STALL_TIMEOUT
export_opt 'gwell.reconnect_delay'  GWELL_RECONNECT_DELAY
export_opt 'gwell.linger'           GWELL_LINGER
export_opt 'gwell.port'             GWELL_PORT

# Manual LAN IPs, "MAC=IP,MAC=IP", for cameras whose LAN IP the Wyze
# cloud does not give. An entry needs both keys.
export_jq GWELL_LAN_IPS , '
    .gwell.manual_ips[]?
    | select((.mac // "") != "" and (.lan_ip // "") != "")
    | "\(.mac)=\(.lan_ip)"'
if [ -n "${GWELL_LAN_IPS:-}" ]; then
    bashio::log.info "Pinned LAN IPs for $(jq -r '[.gwell.manual_ips[]? | select((.mac // "") != "" and (.lan_ip // "") != "")] | length' "$OPTIONS") Gwell cameras"
fi

# ── Model registry overrides ────────────────────────────────────────────────
# "MODEL:flag=v,flag=v;MODEL:...". Each entry is the full flag set: the
# HA UI leaves out a switch that is off, so a missing flag is false. An
# empty name keeps the registry name.
export_jq MODEL_OVERRIDES ';' '
    .models.overrides[]?
    | select((.model // "") != "")
    | .model + ":" + ([
        (if .name then "name=\(.name)" else empty end),
        (("is_gwell", "is_gwell_p2p", "is_webrtc", "is_pan") as $f
         | "\($f)=\(.[$f] // false)"),
        (if .port_sweep != null then "port_sweep=\(.port_sweep)" else empty end),
        (if .no_webrtc != null then "no_webrtc=\(.no_webrtc)" else empty end),
        (if .gwell_lenses != null then "gwell_lenses=\(.gwell_lenses)" else empty end),
        (if .stacked_lenses != null then "stacked_lenses=\(.stacked_lenses)" else empty end),
        (if .lake_resolution then "lake_resolution=\(.lake_resolution)" else empty end),
        (if .lake_codec then "lake_codec=\(.lake_codec)" else empty end),
        (("is_lake", "lake_sealed", "lake_wakeup", "is_battery", "is_doorbell") as $f
         | if .[$f] != null then "\($f)=\(.[$f])" else empty end)
      ] | join(","))'
if [ -n "${MODEL_OVERRIDES:-}" ]; then
    bashio::log.info "Model registry overrides: ${MODEL_OVERRIDES}"
fi

# ── go2rtc ──────────────────────────────────────────────────────────────────
# Ports default to 1984, 8554 and 8889. api_username and api_password turn
# on Basic auth for /api/*.
export_opt 'go2rtc.api_port'     GO2RTC_API_PORT
export_opt 'go2rtc.api_username' GO2RTC_API_USERNAME
export_opt 'go2rtc.api_password' GO2RTC_API_PASSWORD
export_opt 'go2rtc.rtsp_port'    GO2RTC_RTSP_PORT
export_opt 'go2rtc.webrtc_port'  GO2RTC_WEBRTC_PORT
export_opt 'go2rtc.substream_width' SUBSTREAM_WIDTH
export_opt 'go2rtc.substream_codec' SUBSTREAM_CODEC
export_opt 'go2rtc.substream'       SUBSTREAM
export_opt 'go2rtc.extra_yaml'   GO2RTC_EXTRA_YAML

# Extra streams, "name=source,name=source", the same format as Docker.
export_jq GO2RTC_EXTRA_STREAMS , '
    .go2rtc.extra_streams[]?
    | select((.name // "") != "" and (.source // "") != "")
    | "\(.name)=\(.source)"'
if [ -n "${GO2RTC_EXTRA_STREAMS:-}" ]; then
    # Names only: a source can hold credentials.
    bashio::log.info "go2rtc extra streams: $(jq -r '[.go2rtc.extra_streams[]? | select((.name // "") != "" and (.source // "") != "") | .name] | join(",")' "$OPTIONS")"
fi

# ── Storage ─────────────────────────────────────────────────────────────────
export STATE_DIR="/config"
mkdir -p /media/wyze_bridge/snapshots /media/wyze_bridge/recordings

bashio::log.info "Starting Wyze Bridge..."
exec /usr/local/bin/wyze-bridge
