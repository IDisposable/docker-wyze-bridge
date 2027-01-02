# Vendored upstream: hacky-wyze-gwell

This directory was a verbatim copy of the Go protocol packages from
[github.com/wlatic/hacky-wyze-gwell](https://github.com/wlatic/hacky-wyze-gwell).

It carries Wyze Gwell/IoTVideo P2P protocol code that the sidecar at
`cmd/gwell-proxy` builds on.

## Provenance

- **Upstream repo:** https://github.com/wlatic/hacky-wyze-gwell
- **Upstream module path:** `github.com/wlatic/wyze-gwell-bridge/wyze-p2p` (note: the module path does not match the
  repo name)
- **Pinned commit:** `9c1b99f8b6e4e4aea17a19a3cd7d2d169dda6e45`
- **Commit date:** 2026-02-25
- **License:** MIT, from the upstream README. Upstream has no LICENSE file.
- **Vendored on:** 2026-04-17

## What lives here

| Subdirectory | Upstream source | Purpose |
| ------------ | --------------- | ------- |
| `gwell/` | `wyze-p2p/pkg/gwell/` | P2P protocol primitives: RC5 cipher, XOR, HMAC-MD5, KCP, MTP relay, frame encoding, handshake, session lifecycle. |
Upstream's `wyze-p2p/pkg/stream/` (NAL extractor and ffmpeg RTSP
publisher) is not vendored: `cmd/gwell-proxy` serves MPEG-TS itself
(DOCS/DESIGN.md 4.3).

Files were copied byte-for-byte. No import-path rewrites were needed:
the package references nothing across module paths.

## Changes from upstream

1. **`gwell/certify_test.go`: `TestBuildInitInfoMsg` wrapped in `t.Skip()`.**
   The test was committed broken at the pinned SHA (expected encrypted
   proto 0x7E and a specific session_id constant that the current
   `BuildInitInfoMsg` implementation does not produce). Skipping keeps
   `go test ./...` green without masking other tests. When rebasing
   onto a newer upstream SHA that fixes this, delete the `t.Skip` line.

2. **`gwell/session.go`: CALLING ACK `0.0.0.0:0` — NO fast-fail (reverted).**
   When we give no LAN IP, the CALLING ACK
   returns `peer=0.0.0.0:0`.
   This is normal. The upstream code continues into `startRelayActivation()`
   which dials TCP to the P2P server as a relay fallback. We previously
   had a fast-fail that short-circuited this flow — that was incorrect.
   The calling() function now matches upstream: single CALLING attempt,
   no retry, proceeds to Phase 5 regardless of peer address.

3. **`gwell/session.go`: periodic AVSTREAM INITREQ renewal every 15s.**
   The Wyze doorbell firmware (battery-design lineage, even on wired power)
   has a ~20-25s live-view session timeout. Without renewal the camera
   silently stops sending video after ~22s while the P2P relay stays up.
   We re-send INITREQ on the CTRL KCP every 15s so the camera's AV-layer
   session timer is reset before it expires.
   When rebasing, re-apply the `lastStreamRenew`/`15*time.Second` block in
   the main streaming loop.

4. **`gwell/session.go`: silent-skip foreign-session packets during
   initInfo.** The P2P server broadcasts `0xAA` push-notification frames
   to all sessions sharing an endpoint. These packets fail to decrypt
   (wrong session key) and are harmless. Upstream logs `decrypt FAILED`
   for each one; we silently `continue` instead to keep debug output
   clean. The raw-header line is also moved to after successful decrypt
   so foreign-session packets produce no output at all.
   When rebasing, re-apply the reordering: try `TryDecrypt` first, skip
   if `nil`, then log the raw header and decrypted fields.

5. **`gwell/session.go`: relay replies, stall timeout, early lock
   release.** KCP ACKs and meter ACKs for a frame that came through a
   UDP relay use `BuildExtendedMTPFrame`. The relay routes on the
   destination TID, so a standard frame never reaches the camera and
   the camera drops the path after about 20 s.
   `SessionConfig.StallTimeout` makes `Run` return `ErrStreamStalled`
   when no media arrives for that time, or when the TCP relay closes
   and no other path is left. `SessionConfig.OnStreaming` fires when
   the stream loop starts. `logDeathDiagnostics` is split out of
   `streamLoop`.
   When rebasing, re-apply `replyFrame` in the UDP receive path, the
   stall check at the top of the stream loop and `lastMediaAt` in
   `drainKCPRecv`.

6. **Offline cameras.**
   - `gwell/certify.go`: `ParseInitInfoResp` reads the device count
     as 16 bits (`payload[4:6]`). Bytes `[6:8]` are flags; a non-zero
     value is logged. Upstream reads 32 bits, so an offline-flag
     value gives a very large count and the parse fails for all
     cameras on the account.
   - `gwell/session.go`: `SessionConfig.Discovery` marks a list-only
     session. Otherwise, when the named device is not in
     InitInfoResp, `initInfo` fails. Upstream falls back to
     `devices[0]`, which streams a different camera.
     An empty list gives `ErrNoDeviceList`.
   When rebasing, re-apply both.

7. **Settings control (our files, not in upstream).**
   `gwell/control.go`, `gwell/controlwire.go` and `gwell/quicklz.go`,
   with their tests, are the control session that gwell-proxy uses for
   camera settings and the `GW_DUO` position reset (DOCS/DESIGN.md 4.4). They use the handshake in
   `session.go` and the RC5 helpers, and change no upstream file.
   When rebasing, keep them.

8. **Panic guards.** `session.go`, `discovery.go` and `control.go`
   start each goroutine with `safe.Go` (`internal/safe`), not `go`.
   After a panic in a session goroutine, `closeNow` (in
   `gwell/guard.go`) closes the session, so `Run` returns and
   gwell-proxy connects again. A detect probe that panics sends a
   failed result.
   When rebasing, change each new `go` statement to `safe.Go`.
   `TestNoBareGoStatements` finds the ones you miss.

9. **`gwell/session.go`: the wait after the network detect probe ends on
   the 0xB9 answer.** Upstream always waits 5 s. An OG answers in about
   30 ms, and after that only repeats of earlier messages arrive.
   `SessionConfig.FullDetectWait` keeps the full wait; gwell-proxy sets
   it for a camera whose session cut the wait and gave no video.
   When rebasing, re-apply `networkDetect` and `CutDetectWait`.
10. **`gwell/userdata.go` (our file, not in upstream): pan and tilt.** JSON
    messages to the camera on the control KCP channel. In `session.go`,
    `streamLoop` calls `flushUserData` and `drainKCPRecv` calls
    `logUserData`. When rebasing, keep both calls and the two `Session`
    fields.
11. **`gwell/mtp.go`, `gwell/session.go`: the media stream has its packet
    headers.** `DecryptMTPPayload` returns the full payload, and
    `SessionConfig.MediaWriter` (upstream: `H264Writer`) gets it. Upstream
    removes a header only from the start of a payload, so the sound and the
    other headers are in its H.264. `cmd/gwell-proxy/media.go` reads the
    packets. When rebasing, re-apply both.
12. **`gwell/session.go`: the LAN address in `MTP_RES`.** The reply holds the
    LAN IP of the camera at 0x64, next to its port at 0x5A (0.0.0.0 on an
    OG). `calling` keeps it in `lanProbeAddr`, and `probeAndWait` sends a
    probe there. The session uses the address only when the camera answers.
    When rebasing, re-apply `mtpLanAddr` and the two uses of the field.
13. **`gwell/session.go`: short packets.** `certify` ignores a reply that is
    shorter than a frame header, and the length check of a passthrough packet
    does not overflow 16 bits. Each one was a panic that ended the session.
14. **`gwell/session.go`, `gwell/mtp.go`: hang-up.** `Session.Close` sends
    `BuildPassthroughHangUp` to the P2P server before it closes the sockets,
    three times in 100 ms, when `calling` got as far as the camera. Upstream
    leaves with no message, and the camera sends video until its own timeout.
    `Close` can run in another goroutine than the stream loop, so `sqnum` is
    atomic. When rebasing, re-apply both and the `called` flag.
15. **`gwell/session.go`: shared login.** With `SessionConfig.Login`, a
    session uses the handshake of another camera (DOCS/DESIGN.md 4.4);
    `OnLogin` gives the login. `Run` is split into `login` and
    `selectDevice`, and `calling` ignores the `MTP_RES_RESPONSE` of another
    camera. When rebasing, re-apply all of them.

## Updating

When upstream cuts a new commit:

```bash
git clone --depth 1 https://github.com/wlatic/hacky-wyze-gwell.git /tmp/hwg
cp /tmp/hwg/wyze-p2p/pkg/gwell/*.go  internal/gwell/upstream/gwell/
# Re-apply the t.Skip in certify_test.go if the bug is still there.
# Update the "Pinned commit" and "Vendored on" lines above.
go test ./internal/gwell/upstream/...
```

If upstream starts depending on a non-stdlib package, you'll need to add
it to our `go.mod` too — today they're stdlib-only.

## Why vendor instead of `require`?

Upstream's `go.mod` declares module path
`github.com/wlatic/wyze-gwell-bridge/wyze-p2p`, which doesn't match the
actual GitHub repo URL `github.com/wlatic/hacky-wyze-gwell`. Go's module
resolver cannot follow that mismatch via GOPROXY — `go get
github.com/wlatic/wyze-gwell-bridge/wyze-p2p@<sha>` returns 404. The
alternatives were (a) fork upstream to a repo whose path matches its
module declaration, (b) use a filesystem `replace` directive that pins
an absolute path (Docker-only, breaks local dev), or (c) vendor. (c)
makes `go test ./...` and `go build` work uniformly in every environment
with zero setup, which matched this project's minimal-dependency bias.
