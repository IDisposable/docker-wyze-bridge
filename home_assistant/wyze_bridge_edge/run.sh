#!/usr/bin/with-contenv bashio

set -euo pipefail

# HA add-on options (nested under wyze/bridge/camera/snapshot/record/
# mqtt/filter/location/webhooks/gwell/debug) → flat env vars for the Go
# bridge. Bashio's jq-backed bashio::config accepts dotted keys.

# Export the value at <key> to <env_var> if the user populated it.
export_opt() {
    local key=$1
    local var=$2
    if bashio::config.has_value "$key"; then
        export "$var=$(bashio::config "$key")"
    fi
}

# Join a schema array at <jq_path> into a comma-separated env var. Empty
# arrays and missing paths produce no export so Go falls back to defaults.
# Example: export_array '.filter.names' FILTER_NAMES
export_array() {
    local jq_path=$1
    local var=$2
    local joined
    joined=$(jq -r "${jq_path}? // [] | map(select(. != null and . != \"\")) | join(\",\")" /data/options.json)
    if [ -n "$joined" ]; then
        export "$var=$joined"
    fi
}

# ── Wyze account ────────────────────────────────────────────────────────────
export_opt 'wyze.email'      WYZE_EMAIL
export_opt 'wyze.password'   WYZE_PASSWORD
export_opt 'wyze.api_id'     WYZE_API_ID
export_opt 'wyze.api_key'    WYZE_API_KEY
export_opt 'wyze.totp_key'   WYZE_TOTP_KEY

# ── Bridge HTTP server + auth ───────────────────────────────────────────────
export_opt 'bridge.ip'          BRIDGE_IP
export_opt 'bridge.auth'        BRIDGE_AUTH
export_opt 'bridge.username'    BRIDGE_USERNAME
export_opt 'bridge.password'    BRIDGE_PASSWORD
export_opt 'bridge.api_token'   BRIDGE_API_TOKEN
export_opt 'bridge.stream_auth' STREAM_AUTH
export_opt 'bridge.go2rtc_url'  GO2RTC_URL

# ── Camera defaults ─────────────────────────────────────────────────────────
export_opt 'camera.quality'       QUALITY
export_opt 'camera.audio'         AUDIO
export_opt 'camera.siren_enabled' SIREN_ENABLED
export_opt 'camera.webrtc_profile' WEBRTC_PROFILE
# LAN IP verification for TUTK cameras (ARP by MAC); see README
# "Cameras whose IP changed". Defaults are on / on / 2m.
export_opt 'camera.lan_ip_resolve' LAN_IP_RESOLVE
export_opt 'camera.lan_ip_sweep'   LAN_IP_SWEEP
export_opt 'camera.lan_ip_recheck' LAN_IP_RECHECK

# ── MQTT — auto-detect Mosquitto addon if the user didn't set a host ───────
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
export_opt 'record.all'       RECORD_ALL
export_opt 'record.path'      RECORD_PATH
export_opt 'record.file_name' RECORD_FILE_NAME
export_opt 'record.length'    RECORD_LENGTH
export_opt 'record.keep'      RECORD_KEEP

# ── Snapshots ───────────────────────────────────────────────────────────────
export_opt 'snapshot.path'      SNAPSHOT_PATH
export_opt 'snapshot.file_name' SNAPSHOT_FILE_NAME
export_opt 'snapshot.interval'  SNAPSHOT_INTERVAL
export_opt 'snapshot.keep'      SNAPSHOT_KEEP
export_array '.snapshot.cameras' SNAPSHOT_CAMERAS

# ── Location (sunrise/sunset snapshots) ─────────────────────────────────────
export_opt 'location.latitude'  LATITUDE
export_opt 'location.longitude' LONGITUDE

# ── Webhooks + ONVIF + Gwell + Debug ────────────────────────────────────────────────
export_array '.webhooks.urls'        WEBHOOK_URLS
export_opt 'gwell.enabled'           GWELL_ENABLED
export_opt 'gwell.deadman_timeout'   GWELL_DEADMAN_TIMEOUT
export_opt 'gwell.stall_timeout'     GWELL_STALL_TIMEOUT
export_opt 'gwell.reconnect_delay'   GWELL_RECONNECT_DELAY
export_opt 'gwell.keep_publisher'    GWELL_KEEP_PUBLISHER
export_opt 'onvif.enabled'           ONVIF_ENABLED
export_opt 'onvif.port'              ONVIF_PORT
export_opt 'onvif.discovery'         ONVIF_DISCOVERY
export_opt 'onvif.username'          ONVIF_USERNAME
export_opt 'onvif.password'          ONVIF_PASSWORD
export_opt 'debug.log_level'         LOG_LEVEL
export_opt 'debug.force_iotc_detail' FORCE_IOTC_DETAIL

# Gwell manual LAN IPs — fan the schema's [{mac, lan_ip}, ...] into the
# GWELL_LAN_IPS env var ("MAC=IP,MAC=IP") the bridge reads at discovery.
# Used by cameras whose LAN IP the Wyze cloud doesn't report (GW_DUO,
# GW_WC). Both keys must be non-empty for the entry to apply.
if bashio::config.has_value 'gwell.manual_ips'; then
    joined=$(jq -r '.gwell.manual_ips[]? | select(.mac and .lan_ip and .mac != "" and .lan_ip != "") | "\(.mac)=\(.lan_ip)"' /data/options.json | paste -sd,)
    if [ -n "$joined" ]; then
        export GWELL_LAN_IPS="$joined"
        bashio::log.info "Pinned LAN IPs for $(echo "$joined" | tr ',' '\n' | wc -l) Gwell cameras"
    fi
fi

# Model registry overrides: fan [{model, name, is_*}, ...] into the
# MODEL_OVERRIDES env var format (`MODEL:flag=v,flag=v;MODEL:...`).
# Each entry is the full flag set. The HA UI omits a switch that is
# off, so a missing flag means false. An empty name keeps the
# registry name.
if bashio::config.has_value 'models.overrides'; then
    joined=$(jq -r '
        .models.overrides[]?
        | select(.model and .model != "")
        | .model + ":"
          + ([
              (if .name then "name=" + (.name|tostring) else empty end),
              "is_gwell="     + ((.is_gwell     // false)|tostring),
              "is_gwell_p2p=" + ((.is_gwell_p2p // false)|tostring),
              "is_webrtc="    + ((.is_webrtc    // false)|tostring),
              "is_pan="       + ((.is_pan       // false)|tostring),
              "is_doorbell="  + ((.is_doorbell  // false)|tostring)
          ] | join(","))
    ' /data/options.json | paste -sd';')
    if [ -n "$joined" ]; then
        export MODEL_OVERRIDES="$joined"
        bashio::log.info "Model registry overrides: $joined"
    fi
fi

# ── go2rtc customization ─────────────────────────────────────────────────────
# Simple scalars map straight to env vars. Ports fall back to 1984/8554/8889
# if unset. api_username + api_password enable Basic auth on /api/*.
export_opt 'go2rtc.api_port'     GO2RTC_API_PORT
export_opt 'go2rtc.api_username' GO2RTC_API_USERNAME
export_opt 'go2rtc.api_password' GO2RTC_API_PASSWORD
export_opt 'go2rtc.rtsp_port'    GO2RTC_RTSP_PORT
export_opt 'go2rtc.webrtc_port'  GO2RTC_WEBRTC_PORT
export_opt 'go2rtc.extra_yaml'   GO2RTC_EXTRA_YAML

# Extra streams: [{name, source}, ...] → "name=source,name=source" so the
# Go side's ParseExtraStreams reads it identically to bare-Docker users.
if bashio::config.has_value 'go2rtc.extra_streams'; then
    joined=$(jq -r '.go2rtc.extra_streams[]? | select(.name and .source and .name != "" and .source != "") | "\(.name)=\(.source)"' /data/options.json | paste -sd,)
    if [ -n "$joined" ]; then
        export GO2RTC_EXTRA_STREAMS="$joined"
        bashio::log.info "go2rtc extra streams: $(jq -r '[.go2rtc.extra_streams[]?.name // empty] | join(",")' /data/options.json)"
    fi
fi

# ── Per-camera overrides ────────────────────────────────────────────────────
# Fan camera.options[] out to QUALITY_<NAME>/AUDIO_<NAME>/RECORD_<NAME>/WEBRTC_PROFILE_<NAME>/ONVIF_PORT_<NAME> env
# vars that internal/config/yaml.go:loadCamOverrides consumes. Bashio has no
# native array iterator so we go straight to jq. Name normalization matches
# Go's normalizeCamName (uppercase, spaces→underscores, strip non-alnum_).
if bashio::config.has_value 'camera.options'; then
    bashio::log.info "Applying per-camera overrides from camera.options..."
    while IFS=$'\t' read -r cam_name quality audio record webrtc_profile onvif_port; do
        [ -z "$cam_name" ] && continue
        key="$(printf '%s' "$cam_name" | tr '[:lower:]' '[:upper:]' | tr ' ' '_' | tr -cd 'A-Z0-9_')"
        [ -z "$key" ] && continue
        if [ "$quality" != "null" ] && [ -n "$quality" ]; then
            export "QUALITY_${key}=${quality}"
        fi
        if [ "$audio" != "null" ] && [ -n "$audio" ]; then
            export "AUDIO_${key}=${audio}"
        fi
        if [ "$record" != "null" ] && [ -n "$record" ]; then
            export "RECORD_${key}=${record}"
        fi
        if [ "$webrtc_profile" != "null" ] && [ -n "$webrtc_profile" ]; then
            export "WEBRTC_PROFILE_${key}=${webrtc_profile}"
        fi
        if [ "$onvif_port" != "null" ] && [ -n "$onvif_port" ]; then
            export "ONVIF_PORT_${key}=${onvif_port}"
        fi
    done < <(jq -r '.camera.options[]? | [.cam_name, (.quality // "null"), (.audio // "null"), (.record // "null"), (.webrtc_profile // "null"), (.onvif_port // "null")] | @tsv' /data/options.json)
fi

# ── State dir — HA persists /config ─────────────────────────────────────────
export STATE_DIR="/config"

# HA-specific defaults for paths that land on disk. The Go bridge's flat
# defaults (/img snapshots, /record recordings) assume bare-Docker with
# explicit volume mounts. In HA only /config and /media are persisted;
# anything else is ephemeral. Structured layouts below mirror RECORD_* so
# snapshots and recordings have parallel on-disk shapes. Base dirs are
# created up front so first write doesn't trip on a missing parent.
if ! bashio::config.has_value 'snapshot.path'; then
    export SNAPSHOT_PATH="/media/wyze_bridge/snapshots/{cam_name}/%Y-%m-%d"
fi
if ! bashio::config.has_value 'snapshot.file_name'; then
    export SNAPSHOT_FILE_NAME="%H-%M-%S"
fi
if ! bashio::config.has_value 'record.path'; then
    export RECORD_PATH="/media/wyze_bridge/recordings/{cam_name}/%Y/%m/%d"
fi
mkdir -p /media/wyze_bridge/snapshots /media/wyze_bridge/recordings

# Drop an auto-generated Lovelace dashboard into /config so users can
# add it as a resource in HA (or edit it further to taste). We run this
# in the background and retry for a while because the bridge has to
# finish discovery before it can emit a camera list. If the bridge
# never comes up the loop gives up after ~30s and the add-on continues
# without the dashboard file — not a fatal condition.
(
    bridge_port="${BRIDGE_PORT:-5080}"
    target=/config/wyze_bridge_dashboard.yaml
    for i in $(seq 1 15); do
        sleep 2
        if curl -fsS "http://127.0.0.1:${bridge_port}/dashboard.yaml" -o "${target}.tmp" 2>/dev/null; then
            mv "${target}.tmp" "${target}"
            bashio::log.info "Wrote Lovelace dashboard to ${target}"
            exit 0
        fi
    done
    bashio::log.warning "Bridge didn't respond in 30s; skipping dashboard drop-in"
    rm -f "${target}.tmp"
) &

bashio::log.info "Starting Wyze Bridge..."
exec /usr/local/bin/wyze-bridge
