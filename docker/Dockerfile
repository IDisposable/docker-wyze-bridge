# The base images of all stages. GO_VERSION must not be older than the go
# line in go.mod.
ARG GO_VERSION=1.27.5
ARG GO_DISTRO=alpine
ARG ALPINE_VERSION=3.21

# Stage 1: build go2rtc from the IDisposable/go2rtc fork, which adds
# /api/wyze control and Wyze stream fixes. Releases pin a commit of the
# fork's edge branch. Edge builds (CI on dev, cycle.sh) pass the branch
# itself. GO2RTC_REF is a branch, tag or commit; ADD resolves a branch
# to its head on every build, so a new commit on the branch invalidates
# the cache.
#
# Both Go stages run on the build host's platform and cross-compile, so
# an arm64 image needs no emulated compiler. This needs BuildKit, as ADD
# from a git repository does.
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-${GO_DISTRO} AS go2rtc-build
ARG GO2RTC_REPO=https://github.com/IDisposable/go2rtc.git
ARG GO2RTC_REF=c40482ecadd6bd955f65fc5c08df18530fe813d4
WORKDIR /src
ADD ${GO2RTC_REPO}#${GO2RTC_REF} /src
RUN go mod download
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH GOARM=7 \
      go build -trimpath -ldflags="-s -w" -o /out/go2rtc .

# ── Stage 2: Build Go binary ──────────────────────────────────────────────────
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-${GO_DISTRO} AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Replace placeholder video-rtc.js with real one before embedding
COPY --from=go2rtc-build /src/www/video-rtc.js ./internal/webui/static/video-rtc.js
# gwell-proxy is the sidecar for OG Gwell cameras (GW_GC1/GC2). All three
# binaries go to /out so the runtime stage copies them in one layer.
ARG VERSION=dev
ARG TARGETARCH
RUN set -eu; \
    export CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH GOARM=7; \
    go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" \
      -o /out/wyze-bridge ./cmd/wyze-bridge; \
    go build -trimpath -ldflags="-s -w" -o /out/gwell-proxy ./cmd/gwell-proxy
COPY --from=go2rtc-build /out/go2rtc /out/go2rtc

# ── Stage 3: Runtime ──────────────────────────────────────────────────────────
FROM alpine:${ALPINE_VERSION}
# ffmpeg is used by go2rtc (JPEG snapshots, substreams) and by the
# bridge (recording, alerts, speak). Alpine's ffmpeg package adds ~40 MB.
# Without it, RTSP/HLS/WebRTC playback still works, OG cameras included.
RUN apk add --no-cache ca-certificates tzdata ffmpeg && \
    mkdir -p /config /media/snapshots /media/recordings

COPY --from=builder /out/ /usr/local/bin/

# 5080 WebUI, REST and HLS; 1984 go2rtc API and WebRTC signaling; 8554
# RTSP; 8889 WebRTC media (TCP and UDP); 8600 ONVIF (ONVIF_ENABLED).
EXPOSE 5080 1984 8554 8889 8889/udp 8600

VOLUME ["/config", "/media"]

# /api/health needs no auth and answers 200 while the WebUI serves.
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:${BRIDGE_PORT:-5080}/api/health" || exit 1

ENTRYPOINT ["/usr/local/bin/wyze-bridge"]
