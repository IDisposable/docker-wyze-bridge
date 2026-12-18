# Stage 1: build go2rtc from the IDisposable/go2rtc fork, which adds
# /api/wyze control and Wyze stream fixes. Releases pin a commit of the
# fork's edge branch. Edge builds (CI on dev, cycle.sh) pass the branch
# itself. GO2RTC_REF is a branch, tag or commit; ADD resolves a branch
# to its head on every build, so a new commit on the branch invalidates
# the cache.
FROM golang:1.27.5-alpine AS go2rtc-build
# BuildKit sets TARGETARCH; the legacy builder and some GUI builds
# (Portainer, NAS apps) don't, so fall back to the build host's arch.
ARG TARGETARCH
ARG GO2RTC_REPO=https://github.com/IDisposable/go2rtc.git
ARG GO2RTC_REF=394ef7631fdc7ece21ab7097f2184149c9f8e071
WORKDIR /src
ADD ${GO2RTC_REPO}#${GO2RTC_REF} /src
RUN set -eu; \
    ARCH="${TARGETARCH:-$(go env GOARCH)}"; \
    if [ "$ARCH" = "arm" ]; then export GOARM=7; fi; \
    CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" \
      go build -ldflags="-s -w" -o /out/go2rtc .

# ── Stage 2: Build Go binary ──────────────────────────────────────────────────
FROM golang:1.27.5-alpine AS builder
RUN apk add --no-cache git ca-certificates
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Replace placeholder video-rtc.js with real one before embedding
COPY --from=go2rtc-build /src/www/video-rtc.js ./internal/webui/static/video-rtc.js
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux \
    go build -ldflags="-s -w -X main.Version=${VERSION}" \
    -o /wyze-bridge ./cmd/wyze-bridge

# gwell-proxy — sidecar for OG Gwell cameras (GW_GC1/GC2) that speak
# Wyze's Gwell/IoTVideo P2P protocol on the LAN. Doorbell-lineage GW_*
# models (GW_BE1 Doorbell Pro, GW_DBD Doorbell Duo) use WebRTC instead,
# handled by go2rtc's native `#format=wyze` source type — no sidecar
# there, just a shim handler in internal/webui/shim_kvs.go that feeds
# go2rtc the Wyze KVS signaling URL + ICE servers.
RUN CGO_ENABLED=0 GOOS=linux \
    go build -ldflags="-s -w" \
    -o /gwell-proxy ./cmd/gwell-proxy

# ── Stage 3: Runtime ──────────────────────────────────────────────────────────
FROM alpine:3.21
# ffmpeg is used by two things in this image:
#   1. go2rtc's /api/frame.jpeg snapshot endpoint (JPEG frame extraction)
#   2. the optional gwell-proxy sidecar, which spawns an ffmpeg subprocess
#      per GW_* camera to RTSP-PUSH H.264 into go2rtc's RTSP server.
# Alpine's ffmpeg package adds ~40 MB, bringing the total image to ~60–65 MB
# (still well under the 200+ MB Python bridge). If you have no GW_* cameras
# AND don't need JPEG snapshots, you could omit ffmpeg and everything else
# (RTSP/HLS/WebRTC playback) keeps working.
RUN apk add --no-cache ca-certificates tzdata ffmpeg && \
    mkdir -p /config /media/snapshots /media/recordings

COPY --from=builder      /wyze-bridge   /usr/local/bin/wyze-bridge
COPY --from=builder      /gwell-proxy   /usr/local/bin/gwell-proxy
COPY --from=go2rtc-build /out/go2rtc    /usr/local/bin/go2rtc

EXPOSE 5080
EXPOSE 1984
EXPOSE 8554
EXPOSE 8888
EXPOSE 8889
EXPOSE 8189/udp

VOLUME ["/config", "/media"]

# /api/health needs no auth and answers 200 while the WebUI serves.
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:${BRIDGE_PORT:-5080}/api/health" || exit 1

ENTRYPOINT ["/usr/local/bin/wyze-bridge"]
