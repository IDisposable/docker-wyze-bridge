# Developer Guide

How to build, run, and test wyze-bridge.

## Recommended: VS Code Dev Container

The easiest way to develop is with the included devcontainer. It provides Go, go2rtc, and all tools pre-installed in a Linux environment.

### Setup

1. Install [Docker Desktop](https://www.docker.com/products/docker-desktop/) and the [Dev Containers](https://marketplace.visualstudio.com/items?itemName=ms-vscode-remote.remote-containers) VS Code extension
2. Copy `.env.dev.example` to `.env.dev` and fill in your Wyze credentials
3. Open the repo in VS Code, then **Reopen in Container** when prompted (or Ctrl+Shift+P → "Dev Containers: Reopen in Container")
4. The container builds with Go 1.27.5, go2rtc, gopls, and golangci-lint pre-installed

The devcontainer builds go2rtc from the `edge` branch of
[IDisposable/go2rtc](https://github.com/IDisposable/go2rtc). Rebuild the
container to pick up changes to that branch.

### Network requirements

The devcontainer uses `--network=host` because TUTK P2P (the protocol go2rtc uses to reach cameras) can't traverse Docker's default bridge network — UDP discovery times out. On WSL2 + Docker Desktop this works transparently; the container shares the WSL2 VM's network namespace. If you're on Docker Desktop Mac/Windows without WSL, host networking isn't supported the same way — you'll need to run the bridge natively instead.

You can tell it's working when the logs show `wyze: dial wyze://...` followed by `camera connected successfully` within a few seconds. A **discovery timeout** error means UDP isn't reaching the cameras.

### Run inside the devcontainer

```bash
set -a; source .env.dev; set +a
go run ./cmd/wyze-bridge
```

The WebUI is at http://localhost:5080 (ports are auto-forwarded).

## Alternative: Native Setup

If you prefer developing outside a container, you need:

- **Go 1.27.5+** — [go.dev/dl](https://go.dev/dl/)
- **go2rtc binary** — handles the actual camera streaming
- **Wyze account** with API credentials from [developer-api-console.wyze.com](https://developer-api-console.wyze.com/#/apikey/view)
- Cameras on the **same LAN** as your dev machine

### 1. Get go2rtc

`cycle.sh` builds the head of [IDisposable/go2rtc](https://github.com/IDisposable/go2rtc)'s `edge` branch and writes `./go2rtc`, rebuilding when the branch moves. Set `GO2RTC_REPO` / `GO2RTC_REF` to build something else. The bridge finds that file automatically. The PTZ pad and MQTT pan, spotlight, photo, and siren commands need this fork. Upstream AlexxIT go2rtc can still stream. Those commands then return "endpoint not found".

### 2. Create your env file

```bash
cp .env.dev.example .env.dev
# Edit .env.dev with your Wyze credentials
```

#### Required credentials

| Variable | Where to get it |
| ---------- | ----------------- |
| `WYZE_EMAIL` | Your Wyze account email |
| `WYZE_PASSWORD` | Your Wyze account password |
| `WYZE_API_ID` | [Wyze Developer Console](https://developer-api-console.wyze.com/#/apikey/view) → API Keys |
| `WYZE_API_KEY` | Same page as API ID |

#### Optional: WYZE_TOTP_KEY (for accounts with 2FA)

If your Wyze account has two-factor authentication enabled, the bridge needs the TOTP secret to generate login codes automatically. This is the base32-encoded seed your authenticator app uses — not the 6-digit code itself.

To get it: go to your Wyze account's 2FA setup and choose "can't scan QR code" to reveal the raw secret (looks like `JBSWY3DPEHPK3PXP`). Set it in `.env.dev`:

```
WYZE_TOTP_KEY=JBSWY3DPEHPK3PXP
```

If your account does **not** have 2FA enabled, leave it blank.

### 3. Create local directories

```bash
mkdir -p local/config local/img
```

## Running

### Source the env and run

**Linux/macOS:**
```bash
set -a; source .env.dev; set +a
go run ./cmd/wyze-bridge
```

**Windows (PowerShell):**
```powershell
Get-Content .env.dev | ForEach-Object {
    if ($_ -match '^([^#]\S+?)=(.*)$') {
        [Environment]::SetEnvironmentVariable($matches[1], $matches[2], "Process")
    }
}
go run ./cmd/wyze-bridge
```

**Windows (Git Bash / MSYS2):**
```bash
set -a; source .env.dev; set +a
go run ./cmd/wyze-bridge
```

### What happens on startup

1. Loads config from environment variables
2. Restores auth/camera state from `./local/config/wyze-bridge.state.json` (if exists)
3. Starts go2rtc subprocess (finds `./go2rtc` in current dir)
4. Waits for go2rtc to be ready (up to 10s)
5. Logs into Wyze API (or uses cached token)
6. Discovers cameras and adds them to go2rtc
7. Starts WebUI on [http://localhost:5080](http://localhost:5080)

### Accessing streams

| What | URL |
|------|-----|
| **Bridge WebUI** | http://localhost:5080 |
| **go2rtc native UI** | http://localhost:1984 |
| **RTSP stream** | `rtsp://localhost:8554/{camera_name}` |
| **HLS stream** | http://localhost:5080/hls/{camera_name}.m3u8 |
| **Health check** | http://localhost:5080/api/health |
| **Camera list** | http://localhost:5080/api/cameras |

Camera names are lowercase with underscores: "Front Door" becomes `front_door`.

## Testing

```bash
# Run all tests
go test ./...

# Run with coverage
go test -cover ./...

# Run a specific package
go test -v ./internal/wyzeapi/

# Run a specific test
go test -v -run TestIntegration_Login ./internal/wyzeapi/

# Race detector (Linux/macOS only — needs CGO)
CGO_ENABLED=1 go test -race ./...
```

## Debugging

### Log levels

```bash
LOG_LEVEL=debug go run ./cmd/wyze-bridge    # verbose bridge logs
LOG_LEVEL=trace go run ./cmd/wyze-bridge    # everything including go2rtc relay
FORCE_IOTC_DETAIL=true go run ./cmd/wyze-bridge  # TUTK protocol tracing
```

When running from a terminal, logs are human-readable (colored, timestamped). In Docker (non-TTY), logs are JSON.

### Inspecting the Wyze API response

Set `LOG_LEVEL=debug` to see every device discovered from the Wyze API, including devices that are skipped (wrong product_type, missing P2P params). This is useful for diagnosing why a camera doesn't appear.

### go2rtc native UI

Open http://localhost:1984 to access go2rtc's built-in interface. You can:
- See active streams and their codecs
- Test stream playback directly
- Add streams manually with `wyze://` URLs
- Check connection status for individual cameras

### State file

`./local/config/wyze-bridge.state.json` contains cached auth tokens and camera data. Delete it to force a fresh login:

```bash
rm local/config/wyze-bridge.state.json
```

## Project Structure

```
cmd/wyze-bridge/main.go     Entry point, DI wiring, signal handling
internal/
  config/                    Env vars, secrets, YAML, per-camera overrides
  wyzeapi/                   Wyze API client (auth, cameras, commands, TOTP)
  go2rtcmgr/                 go2rtc subprocess + config gen + HTTP API client
  camera/                    Per-camera state machine, manager, filter
  mqtt/                      Paho MQTT client, HA discovery, commands
  webui/                     net/http server, REST API, SSE, embedded assets
  snapshot/                  Interval + sunrise/sunset capture, pruning
  recording/                 Config generation, file pruning
  webhooks/                  HTTP POST notifications on state changes
```

## Adding a New Feature

1. Create your package in `internal/`
2. Write tests first (`*_test.go`)
3. Wire it into `cmd/wyze-bridge/main.go`
4. Add any new env vars to `internal/config/config.go` (in `Load()`)
5. Run `go vet ./...` and `go test ./...`
6. Update CLAUDE.md if the architecture changed significantly

## Common Tasks

### Adding a new env var

1. Add the field to `Config` struct in `internal/config/config.go`
2. Set its default in `Load()`
3. Add it to the edge add-on, `home_assistant/wyze_bridge_edge/`:
   - `config.yaml` schema: a `type?` leaf in an existing section.
     Every leaf is optional.
   - Do not add a section (a dict or a list of dicts) unless it must
     be one. The supervisor rejects a save that leaves a section out.
     After an update, the Configuration tab keeps the options it
     loaded before, so its save fails until the user reloads the page.
     A missing leaf does not fail. A new section needs `name: {}` or
     `name: []` in the options, an entry in `sections` in
     `home_assistant/addon_test.go`, and a CHANGELOG line that tells
     users to reload the Configuration page before they save.
   - `translations/en.yaml`: `name` and `description`. A nested key
     goes under its section's `fields:`, not as `section.key`.
   - `run.sh`: export the option to the env var.
4. Document in README.md

The stable add-on gets the change at the next release. Keep its files
in step with the stable code.

`go test ./home_assistant/` checks the two add-ons. It fails when the
bridge reads an env var that the edge add-on does not export. An env
var that must stay out of the add-on goes in `notInAddon` in
`home_assistant/addon_test.go`, with the reason.

### Adding a new camera command via MQTT

1. Add the topic handler in `internal/mqtt/subscribe.go`
2. Add the subscribe pattern in `subscribeCommands()`
3. Add the Wyze API call in `internal/wyzeapi/commands.go` if it's a cloud command
4. Add HA discovery entity in `internal/mqtt/discovery.go`
5. Test the topic parsing in `subscribe_test.go`

### Adding a new WebUI API endpoint

1. Add the handler in `internal/webui/api.go`
2. Register the route in `registerRoutes()` in `server.go`
3. Add a test in `api_test.go` using `httptest`

### Adding a new camera model

Every per-model attribute lives in one map: `modelRegistry` in
`internal/wyzeapi/models.go`. Add a row there, then a README table
row. That's it.

1. **Find the model code.** Wyze's app reports it as `product_model`
   in API responses. Easiest: enable `LOG_LEVEL=debug` and look for
   the discovery log line listing each camera; the unknown model
   shows up as the raw code rather than a friendly name.
2. **Add to `modelRegistry`** in `internal/wyzeapi/models.go`:
   ```go
   "NEW_CODE": {Name: "Marketing Name", IsPan: true, IsDoorbell: false},
   ```
   Pick the protocol flags from this matrix:
   - Plain TUTK camera (most models): no flags set.
   - LAN-direct Gwell P2P (OG-class): `IsGwell: true` and *do not*
     set `IsWebRTCStreamer`.
   - Doorbell-lineage WebRTC: `IsGwell: true` *and*
     `IsWebRTCStreamer: true` *and* `IsDoorbell: true`.
   - Pan/tilt firmware (PTZ-capable): also set `IsPan: true`.
3. **Add a row to the camera-support table in `README.md`** under
   `## Camera Support`, with status `Should work` (untested) or
   `Confirmed` (you've verified end-to-end).
4. **No other code changes required.** All routing
   (`streamSourceFor`, HA discovery, the gwell-proxy spawn check,
   the KVS shim) reads from `modelRegistry` via the `CameraInfo`
   accessor methods.

If a confirmed model doesn't stream, the protocol routing is the
suspect — flip the flags and re-test. The model logic is in
`internal/wyzeapi/models.go`; the path selection is in
`internal/camera/manager.go:streamSourceFor`.

## Release Flow

Two long-lived branches, two add-on channels.

`dev` is the GitHub default branch, so PRs target it. `main` takes
only the release PR from `dev`: the **PR base** check
(`.github/workflows/pr-base.yml`) fails any other PR into `main`, and
branch protection makes that check required. A fix that's urgent for
stable still lands on `dev` first and ships in a release PR.

| Branch | HA add-on | Image tag | Who pushes |
|--------|-----------|-----------|------------|
| `dev`  | Wyze Bridge (Edge) | `-homeassistant-edge:{version}` where `{version}` is `X.Y.Z-edgeYYYYMMDDHHMM` (UTC) | developer merges land here |
| `main` | Wyze Bridge (stable) | `-homeassistant:{version}` where `{version}` is the last semver tag | only tag-release commits + CI-driven edge config bumps |

### Daily edge flow

1. Commit to `dev` (directly or via PR).
2. CI builds the bridge image + edge add-on image and pushes both. The
   edge image is tagged with a timestamped version
   (`X.Y.Z-edgeYYYYMMDDHHMM`, UTC). HA orders the digits after
   `edge` as one number. It cannot order a dotted stamp.
3. CI's `addon-edge` job sets
   `home_assistant/wyze_bridge_edge/config.yaml` `version:` to the same
   timestamped string and pushes an `edge: publish ... [skip ci]`
   commit to `main` and to `dev`. On `main` the commit also copies
   the `home_assistant/wyze_bridge_edge/` folder of the built commit:
   a store that HA cloned before `dev` was the default branch reads
   the schema and translations off `main`. No merge back from `main`
   is needed. Pull `dev` before your next push, or the push is
   rejected.
4. HA users on the edge channel see an "update available" within
   minutes.

When you start a new cycle, change only the edge add-on on `dev`:

- `home_assistant/wyze_bridge_edge/config.yaml`: the new edge base (for
	example `4.5.0-edge`). CI removes an old stamp and adds the current
	one.
- `home_assistant/wyze_bridge_edge/CHANGELOG.md`: a new top section for
	that version.

**Do not change the stable version or its CHANGELOG before the release
cut.** HA reads the stable add-on's `config.yaml` off `dev`, the default
branch. A version there that is not published shows as an update to each
stable user, and the update fails because the image does not exist.

### Promoting an edge release to stable

When `dev` is ready to become the new stable, make one
`Release X.Y.Z` commit on `dev`. It syncs the stable add-on, and sets
its version and its CHANGELOG section. Push it only when you are ready
to merge the release PR and push the tag: from that push until
`addon-stable` publishes the image, HA offers an update that it cannot
install.

`addon-stable` tags the image with the stable `config.yaml` version, so
the release commit must have the new version. A push to `main` with a
version that is already tagged on another commit fails, because it would
publish new code under an old version.

**Sync the stable add-on first.** Between releases the stable folder
lags the edge folder. At the release cut, copy every file of
`home_assistant/wyze_bridge_edge/` to `home_assistant/wyze_bridge/`.
After the copy, only these three files differ:

| File | Stable keeps |
|---|---|
| `config.yaml` | The header keys only: `name`, `description`, `slug`, `url`, `image`, `version`, `stage`. The schema, options and the rest are the same as edge. |
| `Dockerfile` | The image tag only: `:latest`, not `:edge`. |
| `CHANGELOG.md` | One section per stable release (see below). |

`diff -rq home_assistant/wyze_bridge home_assistant/wyze_bridge_edge`
must list only those three files.

The stable `CHANGELOG.md` has a section only for a version that `main`
published as stable (the stable `config.yaml` version on `main`'s
first-parent line):

- Use the edge section text as written. Drop `-edge` from the heading
	and the "Edge builds are numbered" line. Add the go2rtc fork pin
	line, and move each breaking entry into a **Breaking** group.
- Fold an edge cycle that had no stable release into the stable
	release that shipped its code, as one block. Merge by meaning: one
	entry per change in its final state. Leave out a fix to a feature
	that is new in the same release, and a change that was added and
	removed again.
- Show only the end state, compared with the last stable release.
	When an edge build adds something and a later edge build in the
	same release undoes, revises or replaces it, the stable entry
	describes only the result. This applies inside one edge section
	and across folded ones. A "Before," line names the last stable
	behavior, never an edge-only one.
- A stable-only hotfix (for example `5.1.1`) has a section in the
	stable file only.

Tag each stable release on the `main` commit that first carries its
version.

**CI never goes back on semver.** A stable tag moves `latest`, `X` and
`X.Y` only when it is the newest release in that range. A tag on an
older release publishes its own `X.Y.Z` only, and `addon-stable` and
`version-bump` skip it. `version-bump` never writes a version below the
one in `config.yaml`, and `addon-stable` on a `main` push fails when
`config.yaml` is below the newest release tag.

A tag push runs the workflow file of the tagged commit. A commit older
than this guard has the old workflow, which moves `latest` and
rewrites `config.yaml` on `main`. To add a missing tag to such a
commit, turn the workflow off first:

```bash
gh workflow disable Docker
git push origin vX.Y.Z
gh workflow enable Docker
```

#### Release sequence

Push in two steps. The first push updates `main`'s copy of the edge
folder, so the release PR merges with no conflict. The second push has
only the release commit, so the time in which HA offers a version with no
image is as short as possible. Replace `X.Y.Z`, `<pr>` and
`<last-dev-sha>`.

**1. Commit everything that is not the release.** This includes each
change to `home_assistant/wyze_bridge_edge/`, the go2rtc fork pin in
`docker/Dockerfile`, `ROADMAP.md` and `BACKLOG_ANALYSIS.md`.

**2. Make the release commit.** It touches only the stable add-on, and
the "latest release" line of `BACKLOG_ANALYSIS.md`.

```bash
cd home_assistant
for f in run.sh DOCS.md README.md translations/en.yaml; do
  cp wyze_bridge_edge/$f wyze_bridge/$f
done
cd ..
# By hand: config.yaml (version X.Y.Z, and options and schema from edge)
# and CHANGELOG.md (new top section with the go2rtc fork pin line).
diff -rq home_assistant/wyze_bridge home_assistant/wyze_bridge_edge
diff home_assistant/wyze_bridge/config.yaml home_assistant/wyze_bridge_edge/config.yaml
go vet ./... && go test ./...
git add home_assistant/wyze_bridge BACKLOG_ANALYSIS.md
git commit
```

```text
Release X.Y.Z

The go2rtc fork pin moves from <old> to <new>: <what it brings>. The
stable add-on's <files> now match edge. The stable CHANGELOG has the
X.Y.Z notes.
```

**3. Push all but the release commit, and wait for the edge build.** It
ends with an `edge: publish` commit on `dev` and on `main`.

```bash
git log --oneline origin/dev..HEAD   # the release commit is on top
git push origin <last-dev-sha>:dev   # the commit below the release commit
gh run list --workflow Docker --branch dev --limit 1
gh run watch <run-id> --exit-status
```

**4. Push the release commit and open the PR.** Write the PR text to a
file first. A push that changes only the stable add-on and
`BACKLOG_ANALYSIS.md` starts no edge build. If another push adds an
`edge: publish ... [skip ci]` commit while the PR is open, the required
check never starts: push one more commit without `[skip ci]`.

```bash
git pull --rebase
git push
gh pr create --base main --head dev --title "Release X.Y.Z" --body-file <file>
```

```markdown
## Summary

Merges dev into main for the X.Y.Z stable release. The stable add-on goes
from <old> to X.Y.Z, and its <files> now match edge. Full notes are in
`home_assistant/wyze_bridge/CHANGELOG.md` under X.Y.Z.

The go2rtc fork pin moves from `<old>` to `<new>`.

## Breaking

## Cameras

## Fixes

## Docs

## Other

- Not yet tested on hardware: <list>.
```

Leave out a group that has no entries.

**5. Merge when the PR base check passes, then tag the merge commit.**
Use a merge commit, not a squash: `dev` and `main` keep a common history,
and the next release merges with no conflict.

```bash
gh pr merge <pr> --merge
git fetch origin
git tag vX.Y.Z "$(gh pr view <pr> --json mergeCommit --jq .mergeCommit.oid)"
git show --no-patch --oneline vX.Y.Z
git push origin vX.Y.Z
```

**6. Check the images.** Both runs must pass, and HA can then install
the update.

```bash
gh run list --workflow Docker --limit 3
docker manifest inspect ghcr.io/idisposable/docker-wyze-bridge-homeassistant:X.Y.Z
```

The tag push re-triggers `addon-stable` (same version, same image —
harmless idempotent republish) and fires the `version-bump` job. If
the stable `config.yaml` version already matches the tag, `version-bump`
is a no-op; if it doesn't, `version-bump` writes the tag's version
into `config.yaml` and commits it back to `main` with `[skip ci]`.

**Conflict note:** `main`'s edge folder is a copy of the last built
`dev` commit, so the release merge is clean when the last `dev` push
built. If `home_assistant/wyze_bridge_edge/` conflicts, the edge build
of step 3 did not finish. Wait for it, or take `dev`'s files.
