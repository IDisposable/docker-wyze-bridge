FROM golang:1.27.5-alpine AS go2rtc-build
ARG TARGETARCH
ARG GO2RTC_REPO=https://github.com/IDisposable/go2rtc.git
ARG GO2RTC_REF=edge
WORKDIR /src
ADD ${GO2RTC_REPO}#${GO2RTC_REF} /src
RUN set -eu; \
    ARCH="${TARGETARCH:-$(go env GOARCH)}"; \
    if [ "$ARCH" = "arm" ]; then export GOARM=7; fi; \
    CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" \
      go build -trimpath -ldflags="-s -w" -o /out/go2rtc .

FROM mcr.microsoft.com/devcontainers/base:bookworm

# ffmpeg is required by go2rtc's JPEG snapshot endpoint (/api/frame.jpeg).
# The bridge itself never calls ffmpeg — go2rtc uses it only to decode
# H.264 keyframes into JPEG when a snapshot is requested.
RUN apt-get update && \
    apt-get install -y --no-install-recommends \
      ffmpeg \
      gnupg2 \
      gpg-agent \
      dirmngr \
      pinentry-curses \
      ripgrep && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

COPY --from=go2rtc-build /out/go2rtc /usr/local/bin/go2rtc

# Create local dev directories
RUN mkdir -p /workspaces/docker-wyze-bridge/local/config \
             /workspaces/docker-wyze-bridge/local/img
