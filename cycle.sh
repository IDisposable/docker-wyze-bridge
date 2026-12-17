#!/usr/bin/env bash

# Local dev cycle: test, build, run with .env.dev credentials loaded.
# Assumes you're running outside the devcontainer (for in-container dev
# see DEVELOPER.md — the devcontainer sets STATE_DIR et al. for you).

set -euo pipefail

# Local paths — overridden by anything the user puts in .env.dev.
# The bridge's own defaults (/config, /media/...) are Docker-only.
#
# Defaults are assigned to intermediate vars (not inlined into
# ${VAR:-...}) because bash parameter expansion doesn't track
# nested braces: the literal {cam_name} close-brace inside the
# default would terminate the ${...} early, producing a mangled
# path like "{cam_name/%Y/%m/%d}". Separating the default assignment
# keeps the {cam_name} token intact.
ROOT="$(cd "$(dirname "$0")" && pwd)"
DEFAULT_SNAPSHOT_PATH="$ROOT/local/snapshots/{cam_name}/%Y-%m-%d"
DEFAULT_RECORD_PATH="$ROOT/local/recordings/{cam_name}/%Y/%m/%d"
export STATE_DIR="${STATE_DIR:-$ROOT/local/config}"
export SNAPSHOT_PATH="${SNAPSHOT_PATH:-$DEFAULT_SNAPSHOT_PATH}"
export RECORD_PATH="${RECORD_PATH:-$DEFAULT_RECORD_PATH}"
mkdir -p "$STATE_DIR" "$ROOT/local/snapshots" "$ROOT/local/recordings"

# Build the IDisposable/go2rtc fork into the repo root, the same
# GO2RTC_REF the image builds. A branch is rebuilt when its head moves.
# findGo2RTCBinary() checks ./go2rtc[.exe] before PATH.
GO2RTC_REF="$(sed -n 's/^ARG GO2RTC_REF=\(.*\)$/\1/p' "$ROOT/docker/Dockerfile" | head -1)"
GO2RTC_REPO="$(sed -n 's/^ARG GO2RTC_REPO=\(.*\)$/\1/p' "$ROOT/docker/Dockerfile" | head -1)"
if [ -z "$GO2RTC_REF" ] || [ -z "$GO2RTC_REPO" ]; then
    echo "cycle.sh: could not read GO2RTC_REF / GO2RTC_REPO from docker/Dockerfile" >&2
    exit 1
fi
case "$(uname -s)" in
    MINGW*|MSYS*|CYGWIN*) GO2RTC_BIN="$ROOT/go2rtc.exe" ;;
    Linux|Darwin)         GO2RTC_BIN="$ROOT/go2rtc" ;;
    *) echo "cycle.sh: unsupported OS $(uname -s)"; exit 1 ;;
esac
GO2RTC_STAMP="$GO2RTC_BIN.ref"
if printf '%s' "$GO2RTC_REF" | grep -Eq '^[0-9a-f]{40}$'; then
    GO2RTC_WANT="$GO2RTC_REF"
else
    # Empty when offline: keep the existing binary.
    GO2RTC_WANT="$(git ls-remote "$GO2RTC_REPO" "$GO2RTC_REF" 2>/dev/null | awk 'NR==1 {print $1}')"
fi
if [ ! -f "$GO2RTC_BIN" ] || { [ -n "$GO2RTC_WANT" ] && [ "$(cat "$GO2RTC_STAMP" 2>/dev/null)" != "$GO2RTC_WANT" ]; }; then
    GO2RTC_WANT="${GO2RTC_WANT:-$GO2RTC_REF}"
    echo "Building go2rtc ${GO2RTC_REF} (${GO2RTC_WANT})..."
    GO2RTC_SRC="$(mktemp -d)"
    git -C "$GO2RTC_SRC" init -q
    git -C "$GO2RTC_SRC" remote add origin "$GO2RTC_REPO"
    git -C "$GO2RTC_SRC" fetch --depth 1 origin "$GO2RTC_WANT"
    git -C "$GO2RTC_SRC" checkout -q --detach FETCH_HEAD
    ( cd "$GO2RTC_SRC" && CGO_ENABLED=0 go build -ldflags="-s -w" -o "$GO2RTC_BIN" . )
    rm -rf "$GO2RTC_SRC"
    chmod +x "$GO2RTC_BIN"
    echo "$GO2RTC_WANT" > "$GO2RTC_STAMP"
fi

# Fast path: just run tests. Set COVERAGE=1 to also emit coverage.html.
if [ -n "${COVERAGE:-}" ]; then
    go test ./... -coverprofile=coverage.out
    go tool cover -html=coverage.out -o coverage.html
else
    go test ./...
fi
go build -o wyze-bridge ./cmd/wyze-bridge

# Build gwell-proxy to the repo root. cmd/wyze-bridge/gwell_spawn.go's
# binary resolver checks ./gwell-proxy[.exe] before giving up, so
# putting it here means `go run ./cmd/wyze-bridge` with GWELL_ENABLED=true
# finds and spawns the sidecar exactly like the container does.
# Cheap build — shares the same Go module cache as wyze-bridge above.
GWELL_PROXY_BIN="$ROOT/gwell-proxy"
case "$(uname -s)" in
    MINGW*|MSYS*|CYGWIN*) GWELL_PROXY_BIN="$ROOT/gwell-proxy.exe" ;;
esac
go build -o "$GWELL_PROXY_BIN" ./cmd/gwell-proxy

# Load Wyze credentials (and any overrides). Use POSIX `.` so this works
# even when the script is invoked by dash. set -a auto-exports every
# assignment in the sourced file.
if [ -f .env.dev ]; then
    set -a
    . .env.dev
    set +a
fi

rm -f local/config/gwell/token_cache.json
# Sweep zero-byte dump files (runs that never got any bytes) but keep
# non-empty ones so successful sessions can be compared.
find local/gwell-dumps -maxdepth 1 -type f -size 0 -delete 2>/dev/null || true
go run ./cmd/wyze-bridge
