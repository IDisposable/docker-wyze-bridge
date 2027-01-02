// wyze-bridge is a WebRTC/RTSP/RTMP/HLS bridge for Wyze cameras.
// It uses go2rtc as a managed sidecar for all camera streaming.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/IDisposable/docker-wyze-bridge/internal/alerts"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/gwellctl"
	"github.com/IDisposable/docker-wyze-bridge/internal/hacore"
	"github.com/IDisposable/docker-wyze-bridge/internal/issues"
	"github.com/IDisposable/docker-wyze-bridge/internal/lake"
	"github.com/IDisposable/docker-wyze-bridge/internal/lanresolve"
	"github.com/IDisposable/docker-wyze-bridge/internal/mqtt"
	"github.com/IDisposable/docker-wyze-bridge/internal/onvif"
	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
	"github.com/IDisposable/docker-wyze-bridge/internal/recording"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/snapshot"
	"github.com/IDisposable/docker-wyze-bridge/internal/webhooks"
	"github.com/IDisposable/docker-wyze-bridge/internal/webui"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// Version is set at build time with -ldflags "-X main.Version=...".
// A build without it reports "dev", plus the VCS revision when known.
var Version = "dev"

func main() {
	Version = resolveVersion(Version)

	// Load configuration
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		os.Exit(1)
	}

	// Initialize logging
	initLogging(cfg)

	log.Info().
		Str("version", Version).
		Str("log_level", cfg.LogLevel.String()).
		Msg("starting wyze-bridge")

	for _, v := range config.SetLegacyVars() {
		ev := log.Warn().Str("var", v.Old)
		if v.New == "" {
			ev.Msg("old variable is set and ignored: the setting was removed (see MIGRATION.md)")
		} else {
			ev.Str("use", v.New).Msg("old variable is set and ignored: use the new name (see MIGRATION.md)")
		}
	}

	lastCrash := setupCrashOutput(cfg.StateDir)

	// Context with signal handling
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	safe.Go("signal", func() {
		sig := <-sigCh
		log.Info().Str("signal", sig.String()).Msg("shutdown signal received")
		cancel()
	})

	state := loadOrInitState(cfg.StateDir)

	// Initialize Wyze API client
	apiLog := log.With().Str("c", "wyzeapi").Logger()
	creds := wyzeapi.Credentials{
		Email:    cfg.WyzeEmail,
		Password: cfg.WyzePassword,
		APIID:    cfg.WyzeAPIID,
		APIKey:   cfg.WyzeAPIKey,
		TOTPKey:  cfg.WyzeTOTPKey,
	}
	apiClient := wyzeapi.NewClient(creds, Version, apiLog)

	// MODEL_OVERRIDES — apply before discovery so the registry is
	// authoritative when CameraInfo accessors are first called.
	if cfg.ModelOverrides != "" {
		for _, e := range wyzeapi.ApplyModelOverrides(cfg.ModelOverrides) {
			log.Warn().Str("entry", e.Entry).Err(e.Err).Msg("MODEL_OVERRIDES parse error")
		}
		log.Info().Str("raw", cfg.ModelOverrides).Msg("applied model registry overrides")
	}

	// Restore auth from state if available
	if state.Auth != nil && state.Auth.AccessToken != "" {
		apiClient.SetAuth(state.Auth)
		log.Info().Msg("restored auth from state file")
	}

	// Construct the camera manager and WebUI server immediately
	// as this lets the WebUI come online and users see a
	// active page while we're still discovering cameras and
	// spinning up the go2rtc/gwell_proxy subprocess in
	// the background.
	// Process-wide issues registry. Subsystems Report into it when
	// they hit a soft failure (bad config value, unreachable broker,
	// ffmpeg crash-looping); the WebUI surfaces it on /api/health
	// and /metrics so operators see problems without grepping logs.
	issueReg := issues.New()

	// Surface Wyze API auth failures via the issues registry.
	apiClient.SetAuthObserver(
		func(err error) {
			issueReg.Report(issues.Issue{
				ID:       "wyzeapi/auth",
				Severity: issues.SeverityError,
				Scope:    "auth",
				Message:  "Wyze API authentication failed — bridge can't talk to the cloud",
				Detail:   err.Error(),
			})
		},
		func() {
			issueReg.Resolve("wyzeapi/auth")
			// A fresh login must hit disk. Otherwise the next start
			// reloads the token Wyze already rejected.
			persistState(state, apiClient, cfg.StateDir)
		},
	)

	camLog := log.With().Str("c", "camera").Logger()
	camMgr := camera.NewManager(cfg, apiClient, nil, camLog)
	// The operator's ignore list (edited from the WebUI) rides in the
	// state file so it survives restarts; install it before the first
	// discovery so ignored cameras never get a go2rtc stream at all.
	camMgr.SetIgnored(state.Ignored)
	if len(state.Ignored) > 0 {
		log.Info().Int("count", len(state.Ignored)).Msg("restored ignore list from state file")
	}
	// Operator-pinned addresses go in before discovery too, so a pinned
	// camera is never dialed at the cloud's address even once.
	camMgr.SetPinnedIPs(state.PinnedIPs)
	if len(state.PinnedIPs) > 0 {
		log.Info().Int("count", len(state.PinnedIPs)).Msg("restored pinned addresses from state file")
	}
	// Saved HD/SD choices too, so the first dial asks for the right size.
	camMgr.SetSavedQualities(state.Qualities)
	camMgr.SetSavedOptions(state.CameraOptions)
	camMgr.SetSavedStopped(state.Stopped)
	if len(state.Stopped) > 0 {
		log.Info().Int("count", len(state.Stopped)).Msg("cameras stay stopped until a start command")
	}
	// Runtime camera rules (Settings page) apply after the env filters
	// on every discovery; the "local subnets only" scope needs to know
	// this host's subnets.
	camMgr.SetLocalSubnets(lanresolve.LocalSubnets)
	if state.Rules != nil {
		if err := camMgr.SetRules(*state.Rules); err != nil {
			log.Warn().Err(err).Msg("camera rules in state file are invalid; ignoring them")
		} else {
			log.Info().Str("scope", state.Rules.Scope).Int("names", len(state.Rules.Names)).Int("macs", len(state.Rules.MACs)).Int("models", len(state.Rules.Models)).Bool("block", state.Rules.Block).Msg("restored camera rules from state file")
		}
	}
	var lanResolver *lanresolve.Resolver
	if cfg.LanIPResolve {
		// Verifies TUTK cameras' LAN addresses by MAC before go2rtc
		// dials them. Built early so the engine choice (raw ARP vs
		// neighbor cache) is in the startup log next to the rest of
		// the configuration.
		lanLog := log.With().Str("c", "lanresolve").Logger()
		lanResolver = lanresolve.New(lanresolve.Config{Sweep: cfg.LanIPSweep}, lanLog)
		camMgr.SetLANResolver(lanResolver)
	}
	camMgr.OnChronicError(
		func(camName string, errorCount int) {
			detail := "Backoff is capped at 5min; reconnects keep firing. Check logs for the underlying go2rtc / stream error."
			// Model-specific hints for known-bad routing defaults.
			// See MIGRATION.md "Known Issues" for the full list. When
			// TUTK_FALLBACK_THRESHOLD > 0 the runtime auto-promotes
			// affected cameras before this fires, so hitting the
			// chronic threshold means fallback either failed or was
			// disabled — the manual override still helps.
			if cam := camMgr.GetCamera(camName); cam != nil {
				info := cam.GetInfo()
				switch info.Model {
				case "HL_CAM4":
					if !cam.UsesWebRTC() {
						detail = "V4 on newer Wyze firmware (~2025-02+) blocks TUTK. Try MODEL_OVERRIDES=HL_CAM4:is_webrtc=true (HA: Camera Model Registry → Model Overrides → model=HL_CAM4, is_webrtc=true). See MIGRATION.md → Known Issues."
					}
				}
			}
			issueReg.Report(issues.Issue{
				ID:       "camera/chronic/" + camName,
				Severity: issues.SeverityWarn,
				Scope:    "camera",
				Camera:   camName,
				Message:  fmt.Sprintf("Camera stuck in error after %d consecutive failed connects", errorCount),
				Detail:   detail,
			})
		},
		func(camName string) { issueReg.Resolve("camera/chronic/" + camName) },
	)

	camMgr.OnProtocolFallback(func(camName, oldProtocol, newProtocol string, streak int) {
		switch {
		case newProtocol == "rtsp":
			issueReg.Resolve("camera/rtsp/" + camName)
			return
		case oldProtocol == "rtsp":
			issueReg.Report(issues.Issue{
				ID:       "camera/rtsp/" + camName,
				Severity: issues.SeverityWarn,
				Scope:    "camera",
				Camera:   camName,
				Message:  fmt.Sprintf("The camera's RTSP server does not work; using %s", newProtocol),
				Detail:   "Check that RTSP is on in the camera's Advanced Settings, and that RTSP_URL_<CAM> has the same address, user name and password. Then press Reconnect on the camera page.",
			})
			return
		}
		if newProtocol != "webrtc" {
			issueReg.Resolve("camera/fallback/" + camName)
			return
		}
		issueReg.Report(issues.Issue{
			ID:       "camera/fallback/" + camName,
			Severity: issues.SeverityWarn,
			Scope:    "camera",
			Camera:   camName,
			Message:  fmt.Sprintf("Auto-promoted %s → %s after %d consecutive failures", oldProtocol, newProtocol, streak),
			Detail:   "Wyze's newer firmware disables TUTK on some models (notably HL_CAM4), and a Gwell camera needs a direct LAN path to the bridge. The WebRTC path via mars-webcsrv can still work. If WebRTC also fails to deliver video, the camera goes back to its own protocol. Set TUTK_FALLBACK_THRESHOLD=0 to disable the auto-promotion.",
		})
	})

	webuiLog := log.With().Str("c", "webui").Logger()
	lakeRemote := lake.NewRemote(apiClient.GetWaypoints)
	webServer := webui.NewServer(webui.Options{
		LakeRemote: lakeRemote,
		Waypoints:  apiClient.GetWaypoints,
		Config:     cfg,
		CameraMgr:  camMgr,
		Version:    Version,
		Log:        webuiLog,
		RootCtx:    ctx,
		Issues:     issueReg,
		Mars:       apiClient,
		KVS:        kvsAdapter{api: apiClient},
		Lake:       apiClient,
		Cloud:      apiClient,
		AuthPhoneID: func() string {
			if a := apiClient.Auth(); a != nil {
				return a.PhoneID
			}
			return ""
		},
	})
	if evLog := webServer.Events(); lastCrash != nil && evLog != nil {
		evLog.Record(webui.Event{Kind: "error", Message: lastCrash.message(), Detail: lastCrash.head})
	}
	if lanResolver != nil {
		// A typed nil in the interface would read as "resolver present",
		// so only hand it over when the resolver was actually built.
		webServer.SetLanResolver(lanResolver)
	}

	// Dashboard tile order + lock live in the state file so every
	// browser sees the same grid; install before the listener starts
	// and persist every change the UI makes.
	if state.Layout != nil {
		webServer.SetLayout(*state.Layout)
	}
	webServer.OnLayoutChange(func(l wyzeapi.Layout) {
		state.SetLayout(l)
		persistState(state, apiClient, cfg.StateDir)
	})

	wireSavedLists(cfg, camMgr, apiClient, state)

	// Start the WebUI HTTP listener ASAP. Handlers that need go2rtc
	// return 503 "bridge still starting" until we inject the API below.
	// Static pages, SSE, and the /internal/wyze shim are all ready.
	safe.Go("webui server", func() {
		if err := webServer.Start(); err != nil && ctx.Err() == nil {
			log.Fatal().Err(err).Msg("WebUI server error")
		}
	})

	go2rtcLog := log.With().Str("c", "go2rtc").Logger()
	go2rtcAPI, go2rtcMgr := setupGo2RTC(ctx, cfg, camMgr, go2rtcLog)

	// Inject the API client into camera manager and WebUI now that
	// go2rtc is reachable. Any in-flight WebUI request that was waiting
	// on this (or that got a 503 earlier) will succeed on retry.
	camMgr.SetGo2RTCAPI(go2rtcAPI)
	webServer.SetGo2RTCAPI(go2rtcAPI)

	// go2rtc only ever reports a failed camera dial in its log, so
	// route the stream= warnings back to the camera they belong to.
	// RecordStreamError may run a LAN IP recheck (a second or two),
	// hence the goroutine: the log relay must not stall on it.
	if go2rtcMgr != nil {
		go2rtcMgr.OnWarning(func(_, msg string) {
			if name, errText, ok := go2rtcmgr.ParseStreamError(msg); ok {
				safe.Go(safe.Name{"stream error", name}, func() { camMgr.RecordStreamError(ctx, name, errText) })
			}
		})
		// go2rtc restarted after a crash: its runtime streams are gone.
		go2rtcMgr.OnRestart(func() { camMgr.Reregister(ctx) })
		webServer.AddSidecar(webui.Sidecar{Name: "go2rtc", Label: "go2rtc", Restart: go2rtcMgr.Restart})
	}

	// Spawn gwell-proxy now that the shim it reads is listening.
	gwellProxy := startGwellProxyIfEnabled(ctx, cfg, gwellLink{shimKey: webServer.ShimKey(), failed: camMgr.RecordGwellError})
	if gwellProxy != nil {
		webServer.SetGwellPanics(func() webui.PanicSummary {
			return webui.PanicSummary{Stats: gwellProxy.health.Status().Panics, ByName: gwellProxy.health.PanicsByName()}
		})
		webServer.AddSidecar(webui.Sidecar{Name: "gwell_proxy", Label: "gwell-proxy", Restart: gwellProxy.Restart})
	}

	mqttClient := setupMQTT(ctx, cfg, camMgr, apiClient, go2rtcAPI, go2rtcMgr, gwellProxy, lakeRemote)
	webhookClient := setupWebhooks(cfg)
	if srv := setupONVIF(ctx, cfg, state, apiClient, camMgr, go2rtcAPI, lakeRemote); srv != nil {
		// The add-on is on the host network, so it knows its LAN address.
		host := cfg.BridgeIP
		if cfg.HAAddon {
			host = onvif.LANHost(host)
		}
		user, _ := onvifCreds(cfg)
		webServer.SetONVIF(webui.ONVIF{Host: host, User: user, Devices: srv.Devices, SetPort: srv.SetPort})
	}

	// A property set from the WebUI (flip, night vision) is mirrored to
	// the MQTT state topic so HA's switches don't show the old value.
	webServer.OnPropertySet(func(camName, property, value string) {
		if mqttClient != nil {
			mqttClient.PublishProperty(camName, property, value)
		}
	})
	webServer.OnSettingsRead(func(camName string, settings map[string]string) {
		if mqttClient != nil {
			mqttClient.PublishSettings(camName, settings)
		}
	})
	// Recording manager owns the per-camera ffmpeg supervisors. Needs
	// to exist before wireCameraStateChanges so state-change callbacks
	// can start/stop recorders on transitions.
	recLog := log.With().Str("c", "recording").Logger()
	recMgr := recording.NewManager(cfg, issueReg, recLog)

	// Storage sampler walks RECORD_PATH on a 60s cadence so the
	// metrics page can render recording disk usage without blocking
	// the request on a tree walk.
	storageSampler := recording.NewStorageSampler(cfg.RecordPath, 60*time.Second)

	// Event log for the /metrics page. In-memory ring, retains the
	// last 200 events; feeds from wireCameraStateChanges and the
	// recording manager's OnChange callback.
	eventLog := webui.NewEventLog(200)

	// Wire the observability sources into the WebUI. All four are
	// optional so the server can still boot if any were nil.
	webServer.SetMetricsSources(recMgr, storageSampler, apiClient, eventLog)

	// Record recording-state flips as events + publish over SSE so the
	// metrics page's table cell updates without a full reload, and
	// flip the matching MQTT topic so HA's binary_sensor reflects
	// live state.
	recMgr.OnChange(func(camName string, recording bool) {
		msg := "stopped"
		if recording {
			msg = "started"
		}
		eventLog.Record(webui.Event{Kind: "record", Camera: camName, Message: msg})
		webServer.SSE().SendJSON("recording_state", map[string]any{
			"name":      camName,
			"recording": recording,
		})
		if mqttClient != nil {
			mqttClient.PublishCameraRecording(camName, recording)
		}
	})

	streamCams := newHAStreamCameras(cfg, state, apiClient)
	webServer.SetStreamCameras(streamCams)
	wireCameraStateChanges(ctx, cfg, camMgr, webServer, mqttClient, webhookClient, apiClient, recMgr, state, streamCams)

	snapLog := log.With().Str("c", "snapshot").Logger()
	snapMgr := snapshot.NewManager(cfg, camMgr, go2rtcAPI, snapLog)
	wireSnapshotHandlers(webServer, snapMgr, mqttClient)
	wireMQTTCommands(ctx, camMgr, recMgr, webServer, mqttClient)
	webServer.OnDiscoverRequest(func(_ context.Context) {
		runDiscover(ctx, camMgr, webServer, "webui")
	})

	startBridgeHeartbeat(ctx, camMgr, webServer)

	// Alerts: mirror Wyze cloud events (snapshot + clip), and report them
	// over MQTT and webhooks.
	alertMgr := alerts.NewManager(cfg.AlertsPath, cfg.AlertsInterval, cfg.AlertsKeep, cfg.AlertsLookBack, apiClient,
		func() []alerts.Camera {
			var out []alerts.Camera
			for _, c := range camMgr.Cameras() {
				info := c.GetInfo()
				out = append(out, alerts.Camera{Name: c.Name(), Nickname: info.Nickname, MAC: info.MAC})
			}
			return out
		}, log.With().Str("c", "alerts").Logger())
	alertMgr.OnNew(func(a alerts.Alert) { webServer.BroadcastAlert(a) })
	alertMgr.OnDetect(func(a alerts.Alert, label string) {
		at := time.UnixMilli(a.Time).UTC()
		if mqttClient != nil {
			mqttClient.PublishDetection(a.Camera, mqtt.Detection{Label: label, ID: a.ID, Time: at, Tags: a.Tags})
		}
		if webhookClient != nil {
			webhookClient.SendCameraEvent(ctx, a.Camera, map[string]any{"event_type": label, "id": a.ID, "time": at, "tags": a.Tags})
		}
	})
	webServer.SetAlerts(alertMgr)
	go safe.Loop(ctx, "alerts", alertMgr.Run)

	// Snapshot pruner
	snapPruner := snapshot.NewPruner(cfg.SnapshotPath, cfg.SnapshotKeep, snapLog)

	// Start all background goroutines. The WebUI listener is already running
	go safe.Loop(ctx, "discovery", camMgr.RunDiscoveryLoop)
	safe.Go("snapshots", func() { snapMgr.Run(ctx) })
	go safe.Loop(ctx, "snapshot pruner", snapPruner.Run)
	go safe.Loop(ctx, "recording pruner", recMgr.RunPruner)
	go safe.Loop(ctx, "storage sampler", storageSampler.Run)
	if mqttClient != nil {
		startedAt := time.Now()
		go safe.Loop(ctx, "mqtt param poller", func(ctx context.Context) { mqttClient.RunParamPoller(ctx, 0) })
		go safe.Loop(ctx, "mqtt cloud poller", mqttClient.RunCloudPoller)
		go safe.Loop(ctx, "mqtt metrics", func(ctx context.Context) {
			mqttClient.RunMetricsPublisher(ctx, 30*time.Second,
				func() int { return int(time.Since(startedAt).Seconds()) },
				func() int {
					n := 0
					for _, cam := range camMgr.Cameras() {
						if cam.GetState() == camera.StateStreaming {
							n++
						}
					}
					return n
				},
				func() int {
					n := 0
					for _, cam := range camMgr.Cameras() {
						if cam.GetState() == camera.StateError {
							n++
						}
					}
					return n
				},
				func() int { return issueReg.Count() },
				func() int64 { return storageSampler.TotalBytes() },
				func(name string) bool { return recMgr.IsRecording(name) },
			)
		})
	} else {
		cards := wyzectl.NewClient(go2rtcAPI.BaseURL(), camLog)
		cards.SetBasicAuth(go2rtcAPI.BasicAuthCreds())
		cards.SetStreams(camMgr.ControlStream)
		go safe.Loop(ctx, "hardware poller", func(ctx context.Context) { runHardwarePoller(ctx, apiClient, cards, camMgr, camLog) })
	}

	// Wait for shutdown
	<-ctx.Done()
	log.Info().Msg("shutting down")
	recMgr.Shutdown()
	shutdownBridge(webServer, mqttClient, gwellProxy, go2rtcMgr)

	// Save final state
	state.Auth = apiClient.Auth()
	if err := state.Save(cfg.StateDir); err != nil {
		log.Error().Err(err).Msg("save state on shutdown")
	}

	log.Info().Msg("goodbye")
}

func initLogging(cfg *config.Config) {
	if isatty.IsTerminal(os.Stdout.Fd()) {
		// Human-readable console output
		output := zerolog.ConsoleWriter{Out: os.Stdout, TimeFormat: time.RFC3339}
		log.Logger = zerolog.New(output).With().Timestamp().Logger()
	} else {
		// JSON output in Docker/production
		log.Logger = zerolog.New(os.Stdout).With().Timestamp().Logger()
	}
	zerolog.SetGlobalLevel(cfg.LogLevel)

	wyzeapi.TUTKRemote.Store(cfg.TUTKRemote)
	if cfg.ForceIOTCDetail {
		zerolog.SetGlobalLevel(zerolog.TraceLevel)
		wyzeapi.VerboseStreams = true
	}

	safe.SetReporter(func(name string, v any, stack []byte) {
		log.Error().
			Str("goroutine", name).
			Str("panic", fmt.Sprint(v)).
			Str("stack", string(stack)).
			Msg("recovered from a panic")
	})
}

func loadOrInitState(stateDir string) *wyzeapi.StateFile {
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		log.Fatal().Err(err).Str("dir", stateDir).Msg("cannot create state dir")
	}

	stateLog := log.With().Str("c", "state").Logger()
	state, err := wyzeapi.LoadState(stateDir, stateLog)
	if err != nil {
		log.Fatal().Err(err).Msg("load state")
	}

	return state
}

type gwellProxyHandle struct {
	cancel  context.CancelFunc
	done    chan struct{}
	restart chan struct{}
	health  proc.Tracker
}

// Restart asks for a new gwell-proxy process. A request that is
// already waiting absorbs this one.
func (h *gwellProxyHandle) Restart() error {
	select {
	case h.restart <- struct{}{}:
	default:
	}
	return nil
}

// startGwellProxyIfEnabled starts gwell-proxy when GWELL_ENABLED is on.
// It is idle until go2rtc pulls a Gwell P2P camera from it, so an OG
// found after start-up needs no restart.
func startGwellProxyIfEnabled(ctx context.Context, cfg *config.Config, link gwellLink) *gwellProxyHandle {
	if !cfg.GwellEnabled {
		log.Info().Msg("GWELL_ENABLED=false; GW_ cameras will be skipped")
		return nil
	}

	log.Info().Msg("GWELL_ENABLED=true; spawning gwell-proxy")
	proxyCtx, proxyCancel := context.WithCancel(ctx)
	handle := &gwellProxyHandle{
		cancel:  proxyCancel,
		done:    make(chan struct{}),
		restart: make(chan struct{}, 1),
	}
	gwellLog := log.With().Str("c", "gwell-proxy").Logger()
	safe.Go("gwell-proxy supervisor", func() {
		defer close(handle.done)
		safe.Loop(proxyCtx, "gwell-proxy supervisor", func(ctx context.Context) {
			spawnGwellProxy(ctx, cfg, handle.restart, &handle.health, link, gwellLog)
		})
	})
	return handle
}

func (h *gwellProxyHandle) Stop(ctx context.Context) error {
	if h == nil {
		return nil
	}

	h.cancel()

	select {
	case <-h.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func setupMQTT(ctx context.Context, cfg *config.Config, camMgr *camera.Manager, apiClient *wyzeapi.Client, go2rtcAPI *go2rtcmgr.APIClient, go2rtcMgr *go2rtcmgr.Manager, gwellProxy *gwellProxyHandle, lakeRemote *lake.Remote) *mqtt.Client {
	if !cfg.MQTTEnabled {
		return nil
	}

	mqttCfg := mqtt.Config{
		Host:           cfg.MQTTHost,
		Port:           cfg.MQTTPort,
		Username:       cfg.MQTTUsername,
		Password:       cfg.MQTTPassword,
		Topic:          cfg.MQTTTopic,
		DiscoveryTopic: cfg.MQTTDiscoveryTopic,
		RTSPPort:       cfg.Go2RTCRTSPPort,
		APIPort:        cfg.Go2RTCAPIPort,
		Version:        Version,
		Substream:      camMgr.HasSubstream,
		Events:         cfg.AlertsInterval > 0,
	}
	mqttLog := log.With().Str("c", "mqtt").Logger()
	mqttClient := mqtt.NewClient(ctx, mqttCfg, camMgr, apiClient, cfg.BridgeIP, mqttLog)
	// Attach before Connect. The connect handler publishes HA discovery
	// and that publish reads the siren gate.
	ctlBase := cfg.Go2RTCURL
	if ctlBase == "" {
		port := cfg.Go2RTCAPIPort
		if port == 0 {
			port = 1984
		}
		ctlBase = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	ctl := wyzectl.NewClient(ctlBase, mqttLog)
	ctl.SetBasicAuth(go2rtcAPI.BasicAuthCreds())
	ctl.SetStreams(camMgr.ControlStream)
	ctl.SetInvert(camMgr.PTZInverter())
	mqttClient.SetCameraControl(ctl, cfg.SirenEnabled)
	mqttClient.AllowGarageDoor(cfg.GarageEnabled)
	mqttClient.SetLakeControl(lakeRemote)
	if cfg.GwellEnabled {
		gwellCtl := gwellctl.New(cfg.GwellProxyPort(), apiClient.GetWaypoints)
		mqttClient.SetGwellControl(gwellCtl)
	}
	camMgr.OnPowerChange(func(cam *camera.Camera, power string) {
		if mqttClient.IsConnected() {
			mqttClient.PublishPower(cam.Name(), power)
		}
	})

	mqttClient.SetGo2RTCInfo(func(ctx context.Context) (string, string, error) {
		info, err := go2rtcAPI.GetInfo(ctx)
		if err != nil {
			return "", "", err
		}
		return info.Version, info.Revision, nil
	})
	if go2rtcMgr != nil {
		mqttClient.AddSidecar("go2rtc", "go2rtc", go2rtcMgr.Health(), go2rtcMgr.Restart, false)
	}
	if gwellProxy != nil {
		mqttClient.AddSidecar("gwell_proxy", "gwell-proxy", &gwellProxy.health, gwellProxy.Restart, true)
	}

	if err := mqttClient.Connect(); err != nil {
		log.Warn().Err(err).Msg("MQTT connect failed; retrying in the background")
	}

	return mqttClient
}

func setupWebhooks(cfg *config.Config) *webhooks.Client {
	if cfg.WebhookURLs == "" {
		return nil
	}

	whLog := log.With().Str("c", "webhooks").Logger()
	webhookClient := webhooks.NewClient(webhooks.Config{
		URLs: webhooks.ParseURLs(cfg.WebhookURLs),
	}, whLog)
	log.Info().Int("urls", len(webhookClient.URLs())).Msg("webhooks configured")
	return webhookClient
}

// wireSavedLists saves the ignore list, the pinned addresses, the stopped
// cameras and the camera rules at each change. The WebUI can change them as
// soon as it listens, so call it before that.
func wireSavedLists(cfg *config.Config, camMgr *camera.Manager, apiClient *wyzeapi.Client, state *wyzeapi.StateFile) {
	// Ignore-list edits persist immediately; a crash between the click
	// and the next state save would otherwise bring the camera back.
	camMgr.OnIgnoreChange(func(list []wyzeapi.IgnoredCamera) {
		state.SetIgnored(list)
		persistState(state, apiClient, cfg.StateDir)
	})
	camMgr.OnPinChange(func(pins map[string]string) {
		state.SetPinnedIPs(pins)
		persistState(state, apiClient, cfg.StateDir)
	})
	camMgr.OnStoppedChange(func(macs []string) {
		state.SetStopped(macs)
		persistState(state, apiClient, cfg.StateDir)
	})
	camMgr.OnRulesChange(func(r wyzeapi.CameraRules) {
		state.SetRules(r)
		persistState(state, apiClient, cfg.StateDir)
	})
}

func wireCameraStateChanges(ctx context.Context, cfg *config.Config, camMgr *camera.Manager, webServer *webui.Server, mqttClient *mqtt.Client, webhookClient *webhooks.Client, apiClient *wyzeapi.Client, recMgr *recording.Manager, state *wyzeapi.StateFile, streamCams *hacore.StreamCameras) {
	camMgr.OnStateChange(func(cam *camera.Camera, oldState, newState camera.State) {
		name := cam.Name()
		snap := cam.Snapshot()

		autoToggleRecording(ctx, recMgr, webServer, name, newState)
		recordStateEvent(webServer, name, oldState, newState)
		safe.Go(safe.Name{"state sse", name}, func() { pushStateSSE(webServer, name, snap.Quality, newState) })
		safe.Go(safe.Name{"state mqtt", name}, func() { publishStateMQTT(mqttClient, cam) })
		safe.Go(safe.Name{"state webhook", name}, func() { sendStateWebhook(ctx, webhookClient, name, snap, newState) })
		safe.Go("state save", func() { persistState(state, apiClient, cfg.StateDir) })
		safe.Go(safe.Name{"ha stream camera", name}, func() { ensureHAStreamCamera(ctx, streamCams, camMgr, cam, newState) })
	})

	camMgr.OnQualityChange(func(cam *camera.Camera, quality string, saved map[string]string) {
		state.SetQualities(saved)
		persistState(state, apiClient, cfg.StateDir)
		// Keep Home Assistant's quality select in step with a change
		// made on the Settings page or the detail page.
		if mqttClient != nil {
			mqttClient.PublishProperty(cam.Name(), "quality", quality)
		}
	})
	camMgr.OnOptionChange(func(cam *camera.Camera, option string, saved map[string]map[string]string) {
		state.SetCameraOptions(saved)
		persistState(state, apiClient, cfg.StateDir)
		switch option {
		case config.OptAudio:
			if mqttClient != nil {
				mqttClient.PublishProperty(cam.Name(), "audio", strconv.FormatBool(cam.GetAudioOn()))
			}
		case config.OptRecord:
			if recMgr.IsEnabled(cam.Name()) {
				autoToggleRecording(ctx, recMgr, webServer, cam.Name(), cam.GetState())
			} else {
				recMgr.Stop(cam.Name())
			}
		case config.OptSubstream:
			if mqttClient != nil && mqttClient.IsConnected() {
				safe.Go("mqtt camera info", func() { mqttClient.PublishCameraInfo(cam) })
			}
		case config.OptSplitLenses:
			if mqttClient != nil && mqttClient.IsConnected() {
				safe.Go("mqtt discovery", func() {
					mqttClient.PublishDiscovery(cam)
					mqttClient.PublishCameraInfo(cam)
				})
			}
			safe.Go(safe.Name{"ha stream camera", cam.Name()}, func() { ensureHAStreamCamera(ctx, streamCams, camMgr, cam, cam.GetState()) })
		}
	})

	// A camera leaving the registry (ignored, or reaped after a rename)
	// takes its card, its recorder and its HA entities with it. A camera
	// arriving (first discovery, or restored from the ignore list) gets
	// a card and HA entities; the dashboard reloads on camera_added.
	camMgr.OnCameraRemoved(func(cam *camera.Camera, reason string) {
		name := cam.Name()
		recMgr.Stop(name)
		if evLog := webServer.Events(); evLog != nil {
			evLog.Record(webui.Event{Kind: "discover", Camera: name, Message: "removed (" + reason + ")"})
		}
		sendSSE(webServer, "camera_removed", map[string]any{"name": name})
		if mqttClient != nil && mqttClient.IsConnected() {
			mac := cam.GetInfo().MAC
			safe.Go("mqtt remove discovery", func() { mqttClient.RemoveDiscovery(mac) })
		}
	})
	camMgr.OnCameraAdded(func(cam *camera.Camera) {
		sendSSE(webServer, "camera_added", map[string]any{"name": cam.Name()})
		if mqttClient != nil && mqttClient.IsConnected() {
			safe.Go("mqtt discovery", func() { mqttClient.PublishDiscovery(cam) })
		}
	})

	// Video status is the honest version of "streaming": whether bytes
	// are arriving. Changes go to the dashboard over SSE and, when a
	// stream dies or recovers, to the event log with go2rtc's reason.
	pushVideo := func(cam *camera.Camera) {
		snap := cam.Snapshot()
		sendSSE(webServer, "camera_video", map[string]any{
			"name":          cam.Name(),
			"video":         snap.Video.String(),
			"last_video":    snap.LastVideo,
			"last_error":    snap.LastError,
			"last_error_at": snap.LastErrorAt,
			"stream_ok":     snap.StreamOk,
		})
	}
	camMgr.OnVideoChange(func(cam *camera.Camera, old, cur camera.Video) {
		pushVideo(cam)
		if mqttClient != nil {
			safe.Go("mqtt health", func() { mqttClient.PublishCameraHealth(cam) })
		}
		// The dashboard shows this picture when it does not play the
		// camera. The camera is awake now, so it costs little.
		if cur == camera.VideoLive && !camMgr.AutoWake(cam) {
			webServer.RefreshSnapshot(cam.Name())
		}
		if cur != camera.VideoNoVideo && old != camera.VideoNoVideo {
			return // live ↔ idle is routine
		}
		if evLog := webServer.Events(); evLog != nil {
			msg := old.String() + " → " + cur.String()
			if cur == camera.VideoNoVideo {
				if snap := cam.Snapshot(); snap.LastError != "" {
					msg += " (" + snap.LastError + ")"
				}
			}
			evLog.Record(webui.Event{Kind: "video", Camera: cam.Name(), Message: msg})
		}
	})
	camMgr.OnStreamError(func(cam *camera.Camera, msg string) {
		pushVideo(cam)
		if mqttClient != nil {
			safe.Go("mqtt health", func() { mqttClient.PublishCameraHealth(cam) })
		}
	})
	if cfg.GwellEnabled {
		gwellCtl := gwellctl.New(cfg.GwellProxyPort(), apiClient.GetWaypoints)
		camMgr.SetGwellReconnect(gwellCtl.Reconnect)
		camMgr.SetGwellStop(gwellCtl.Stop)
	}
	// A stream was replaced (gone silent, quality changed); players still
	// on the old one have to reconnect to reach it.
	camMgr.OnStreamRestart(func(cam *camera.Camera, reason string) {
		n := webServer.DropStreamSockets(cam.Name())
		sendSSE(webServer, "stream_restarted", map[string]any{"name": cam.Name()})
		log.Info().Str("cam", cam.Name()).Str("reason", reason).Int("players", n).Msg("stream restarted; players reconnecting")
		if evLog := webServer.Events(); evLog != nil {
			evLog.Record(webui.Event{Kind: "video", Camera: cam.Name(), Message: reason + "; stream restarted"})
		}
	})

	// A corrected LAN address shows up in the event log (so the
	// /metrics page explains why go2rtc's URL stopped matching the
	// cloud's IP), updates the dashboard in place, and refreshes the
	// MQTT attributes that carry the IP.
	camMgr.OnLanIPChange(func(cam *camera.Camera, oldIP, newIP, source string) {
		name := cam.Name()
		if evLog := webServer.Events(); evLog != nil {
			evLog.Record(webui.Event{
				Kind:    "lan_ip",
				Camera:  name,
				Message: oldIP + " → " + newIP,
				Detail:  "verified via " + source,
			})
		}
		cloudIP, _ := cam.LanIPs()
		lanSource, verifiedAt, misses := cam.LanStatus()
		sendSSE(webServer, "camera_ip", map[string]any{
			"name":         name,
			"ip":           newIP,
			"cloud_ip":     cloudIP,
			"source":       lanSource,
			"source_label": webui.LanSourceLabel(lanSource),
			"verified_at":  verifiedAt,
			"sweep_misses": misses,
		})
		safe.Go("state mqtt", func() { publishStateMQTT(mqttClient, cam) })
	})
	// Every resolver outcome drives the dashboard's "not on this LAN?"
	// hint (shown after a couple of sweeps in a row missed the camera,
	// cleared the moment it verifies again).
	camMgr.OnLanStatus(func(cam *camera.Camera) {
		snap := cam.Snapshot()
		sendSSE(webServer, "camera_lan", map[string]any{
			"name":         cam.Name(),
			"absent":       snap.LanAbsent,
			"sweep_misses": snap.LanMisses,
			"source":       snap.LanSource,
		})
	})
}

func autoToggleRecording(ctx context.Context, recMgr *recording.Manager, webServer *webui.Server, name string, newState camera.State) {
	if newState != camera.StateStreaming {
		recMgr.Stop(name)
		return
	}
	if !recMgr.IsEnabled(name) {
		return
	}
	if err := recMgr.Start(ctx, name); err != nil {
		log.Warn().Err(err).Str("cam", name).Msg("auto-start recording failed")
		if evLog := webServer.Events(); evLog != nil {
			evLog.Record(webui.Event{
				Kind:    "recording",
				Camera:  name,
				Message: "auto-start failed: " + err.Error(),
			})
		}
	}
}

func recordStateEvent(webServer *webui.Server, name string, oldState, newState camera.State) {
	evLog := webServer.Events()
	if evLog == nil {
		return
	}
	evLog.Record(webui.Event{
		Kind:    "state",
		Camera:  name,
		Message: oldState.String() + " → " + newState.String(),
	})
}

func pushStateSSE(webServer *webui.Server, name, quality string, newState camera.State) {
	webServer.SSE().SendJSON("camera_state", map[string]any{
		"name":    name,
		"state":   newState.String(),
		"quality": quality,
	})
}

func publishStateMQTT(mqttClient *mqtt.Client, cam *camera.Camera) {
	if mqttClient == nil || !mqttClient.IsConnected() {
		return
	}
	mqttClient.PublishCameraState(cam)
	mqttClient.PublishCameraHealth(cam)
}

func sendStateWebhook(ctx context.Context, webhookClient *webhooks.Client, name string, snap camera.Snapshot, newState camera.State) {
	if webhookClient == nil || !webhookClient.Enabled() {
		return
	}
	data := webhooks.FormatCameraData(
		snap.Info.LanIP, snap.Info.Model, snap.Info.FWVersion,
		snap.Info.MAC, snap.Quality,
	)
	switch newState {
	case camera.StateStreaming:
		webhookClient.SendCameraOnline(ctx, name, data)
	case camera.StateOffline:
		webhookClient.SendCameraOffline(ctx, name, data)
	case camera.StateError:
		webhookClient.SendCameraError(ctx, name, data)
	}
}

func persistState(state *wyzeapi.StateFile, apiClient *wyzeapi.Client, stateDir string) {
	state.Auth = apiClient.Auth()
	if err := state.Save(stateDir); err != nil {
		log.Error().Err(err).Msg("save state on state change")
	}
}

func wireSnapshotHandlers(webServer *webui.Server, snapMgr *snapshot.Manager, mqttClient *mqtt.Client) {
	snapMgr.OnCapture(func(camName string, jpeg []byte) {
		webServer.KeepSnapshot(camName, jpeg)
		if mqttClient != nil {
			mqttClient.PublishThumbnail(camName, jpeg)
		}
	})
	if mqttClient != nil {
		mqttClient.OnSnapshotRequest(func(ctx context.Context, camName string) {
			snapMgr.CaptureOne(ctx, camName)
		})
	}

	webServer.OnSnapshotRequest(func(ctx context.Context, camName string) {
		snapMgr.CaptureOne(ctx, camName)
	})
}

// wireMQTTCommands wires the MQTT command callbacks that aren't tied
// to a specific per-camera property — record start/stop and the
// bridge-wide rediscovery trigger. Other commands (quality, audio,
// night_vision, snapshot, stream restart) are handled inside
// internal/mqtt directly since they don't need a bridge-level view.
func wireMQTTCommands(ctx context.Context, camMgr *camera.Manager, recMgr *recording.Manager, webServer *webui.Server, mqttClient *mqtt.Client) {
	if mqttClient == nil {
		return
	}
	mqttClient.OnRecordRequest(func(_ context.Context, camName, action string) {
		switch action {
		case "start":
			if err := recMgr.Start(ctx, camName); err != nil {
				log.Warn().Err(err).Str("cam", camName).Msg("MQTT record start failed")
				if evLog := webServer.Events(); evLog != nil {
					evLog.Record(webui.Event{
						Kind:    "recording",
						Camera:  camName,
						Message: "MQTT start failed: " + err.Error(),
					})
				}
			}
		case "stop":
			recMgr.Stop(camName)
		}
	})
	mqttClient.OnDiscoverRequest(func(_ context.Context) {
		runDiscover(ctx, camMgr, webServer, "mqtt")
	})
}

// runDiscover kicks off a discovery + reconnect pass and logs an
// event to the metrics events panel. Shared by the REST, MQTT, and
// UI triggers so all three have identical side effects.
func runDiscover(ctx context.Context, camMgr *camera.Manager, webServer *webui.Server, source string) {
	before := len(camMgr.Cameras())
	err := camMgr.Discover(ctx)
	after := len(camMgr.Cameras())
	if err != nil {
		log.Warn().Err(err).Str("source", source).Msg("manual discovery failed")
		if evLog := webServer.Events(); evLog != nil {
			evLog.Record(webui.Event{
				Kind:    "discover",
				Message: "failed (" + source + "): " + err.Error(),
			})
		}
		return
	}
	camMgr.ConnectAll(ctx)
	log.Info().Str("source", source).Int("before", before).Int("after", after).Msg("manual discovery complete")
	if evLog := webServer.Events(); evLog != nil {
		evLog.Record(webui.Event{
			Kind:    "discover",
			Message: fmt.Sprintf("complete (%s): %d cameras (was %d)", source, after, before),
		})
	}
}

func startBridgeHeartbeat(ctx context.Context, camMgr *camera.Manager, webServer *webui.Server) {
	go safe.Loop(ctx, "heartbeat", func(ctx context.Context) {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				webServer.SSE().SendHeartbeat()
				cams := camMgr.Cameras()
				streaming := 0
				for _, c := range cams {
					if c.GetState() == camera.StateStreaming {
						streaming++
					}
				}
				webServer.SSE().SendJSON("bridge_status", map[string]any{
					"uptime":    int(time.Since(webServer.StartTime()).Seconds()),
					"streaming": streaming,
					"total":     len(cams),
				})
			}
		}
	})
}

func shutdownBridge(webServer *webui.Server, mqttClient *mqtt.Client, gwellProxy *gwellProxyHandle, go2rtcMgr *go2rtcmgr.Manager) {
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	if err := webServer.Shutdown(shutdownCtx); err != nil {
		log.Error().Err(err).Msg("shutdown web server")
	}

	if mqttClient != nil {
		mqttClient.Disconnect()
	}

	if err := gwellProxy.Stop(shutdownCtx); err != nil {
		log.Error().Err(err).Msg("stop gwell-proxy")
	}

	if go2rtcMgr != nil {
		if err := go2rtcMgr.Stop(); err != nil {
			log.Error().Err(err).Msg("stop go2rtc manager")
		}
	}
}

func setupGo2RTC(ctx context.Context, cfg *config.Config, camMgr *camera.Manager, go2rtcLog zerolog.Logger) (*go2rtcmgr.APIClient, *go2rtcmgr.Manager) {
	// Two go2rtc modes:
	if cfg.Go2RTCURL != "" {
		// External (GO2RTC_URL set) — talk to an existing instance
		// (e.g. Frigate's). Skip spawn, skip yaml write, skip
		// STREAM_AUTH (that's on their side). Recording is ignored
		// with a warning; it would write into their config which
		// we don't own. Discovery still runs so the WebUI knows the
		// camera list, but stream sources are the remote's problem.
		log.Info().Str("url", cfg.Go2RTCURL).Msg("using external go2rtc")
		perCamRecord := false
		for _, ov := range cfg.CamOverrides {
			if ov.Record != nil && *ov.Record {
				perCamRecord = true
				break
			}
		}
		if cfg.RecordAll || perCamRecord {
			log.Warn().Msg("RECORD_* settings are ignored in external go2rtc mode — configure recording in the remote go2rtc yaml")
		}
		if cfg.StreamAuth != "" {
			log.Warn().Msg("STREAM_AUTH is ignored in external go2rtc mode — configure auth in the remote go2rtc yaml")
		}
		if len(cfg.SubstreamWidths()) > 0 || cfg.FullSubstreams() {
			log.Warn().Msg("SUBSTREAM_WIDTH and SUBSTREAM_CODEC are ignored in external go2rtc mode: the remote go2rtc has no substream preset")
		}
		cfg.DisableSubstreams()

		go2rtcAPI := go2rtcmgr.NewAPIClient(cfg.Go2RTCURL, go2rtcLog)
		// GO2RTC_API_USERNAME/PASSWORD apply to external mode too when
		// the operator's shared go2rtc is Basic-auth-protected.
		go2rtcAPI.SetBasicAuth(cfg.Go2RTCAPIUsername, cfg.Go2RTCAPIPassword)
		// Probe once to fail fast if the URL is unreachable.
		probeCtx, probeCancel := context.WithTimeout(ctx, 5*time.Second)
		defer probeCancel()
		if _, err := go2rtcAPI.ListStreams(probeCtx); err != nil {
			log.Fatal().Err(err).Str("url", cfg.Go2RTCURL).Msg("external go2rtc unreachable")
		}

		return go2rtcAPI, nil
	}

	// Embedded (default) — run discovery so we have the camera list
	// for MQTT / WebUI / snapshot wiring, then write a skeletal YAML
	// (listener ports, STUN, auth) and launch go2rtc. Individual stream
	// registrations happen via the HTTP API once go2rtc is ready
	// (camera.Manager.ConnectAll iterates and calls AddStream per
	// camera, picking the source URL by protocol — see
	// camera.Manager.streamSourceFor).
	log.Info().Msg("running initial Wyze discovery (pre-go2rtc-launch)")
	discoverCtx, discoverCancel := context.WithTimeout(ctx, 30*time.Second)
	defer discoverCancel()
	if err := camMgr.Discover(discoverCtx); err != nil {
		log.Warn().Err(err).Msg("initial discovery failed; starting go2rtc without streams")
	}

	logLevel := "warn"
	if cfg.ForceIOTCDetail {
		logLevel = "debug"
	}
	configBuilder := go2rtcmgr.NewConfigBuilder(logLevel, cfg.STUNServer, cfg.BridgeIP)
	if cfg.ForceIOTCDetail && cfg.LogLevel <= zerolog.TraceLevel {
		configBuilder.SetWebRTCLogLevel("trace")
	}
	configBuilder.SetAPIPort(cfg.Go2RTCAPIPort)
	configBuilder.SetRTSPPort(cfg.Go2RTCRTSPPort)
	configBuilder.SetWebRTCPort(cfg.Go2RTCWebRTCPort)
	configBuilder.SetAPIAuth(cfg.Go2RTCAPIUsername, cfg.Go2RTCAPIPassword)
	configBuilder.SetSubstreamWidths(cfg.PresetWidths())
	// All presets: a user can turn on these streams while go2rtc runs.
	configBuilder.SetFullSubstream(true)
	configBuilder.SetLensPresets(wyzeapi.AllLensHeights())

	if cfg.StreamAuth != "" {
		entries := go2rtcmgr.ParseStreamAuth(cfg.StreamAuth)
		configBuilder.SetStreamAuth(entries)
		log.Info().Int("users", len(entries)).Msg("STREAM_AUTH configured")
		if cfg.Go2RTCAPIUsername == "" && configBuilder.APIUsername() != "" {
			log.Info().Str("user", configBuilder.APIUsername()).Msg("go2rtc API uses the first STREAM_AUTH user")
		}
	}

	if extras := go2rtcmgr.ParseExtraStreams(cfg.Go2RTCExtraStreams); len(extras) > 0 {
		for _, e := range extras {
			configBuilder.AddExtraStream(e)
		}
		log.Info().Int("count", len(extras)).Msg("GO2RTC_EXTRA_STREAMS registered")
	}
	if cfg.Go2RTCExtraYAML != "" {
		configBuilder.AppendRawYAML(cfg.Go2RTCExtraYAML)
		log.Info().Msg("GO2RTC_EXTRA_YAML appended to go2rtc config")
	}

	go2rtcConfigPath := cfg.StateDir + "/go2rtc.yaml"
	if err := configBuilder.WriteConfig(go2rtcConfigPath); err != nil {
		log.Fatal().Err(err).Msg("write go2rtc config")
	}

	go2rtcBinary := findGo2RTCBinary()
	mgr := go2rtcmgr.NewManager(go2rtcBinary, go2rtcConfigPath, configBuilder.APIPort(), go2rtcLog)
	mgr.SetBasicAuth(configBuilder.APIUsername(), configBuilder.APIPassword())

	if err := mgr.Start(ctx); err != nil {
		log.Fatal().Err(err).Msg("start go2rtc")
	}

	readyCtx, readyCancel := context.WithTimeout(ctx, 10*time.Second)
	defer readyCancel()
	if err := mgr.WaitReady(readyCtx, 10*time.Second); err != nil {
		log.Fatal().Err(err).Msg("go2rtc not ready")
	}

	go2rtcAPI := go2rtcmgr.NewAPIClient(mgr.APIURL(), go2rtcLog)
	go2rtcAPI.SetBasicAuth(configBuilder.APIUsername(), configBuilder.APIPassword())
	return go2rtcAPI, mgr
}

// kvsAdapter glues wyzeapi.GetCameraKVSConfig to webui's
// KVSStreamProvider interface; parsing lives in wyzeapi/webrtc.go.
type kvsAdapter struct {
	api *wyzeapi.Client
}

func (a kvsAdapter) GetCameraStream(_ context.Context, cam wyzeapi.CameraInfo) (string, []webui.KVSIceServer, string, error) {
	cfg, err := a.api.GetCameraKVSConfig(cam)
	if err != nil {
		return "", nil, "", err
	}
	ice := make([]webui.KVSIceServer, 0, len(cfg.IceServers))
	for _, s := range cfg.IceServers {
		ice = append(ice, webui.KVSIceServer{URL: s.URL, Username: s.Username, Credential: s.Credential})
	}
	return cfg.SignalingURL, ice, cfg.AuthToken, nil
}

func findGo2RTCBinary() string {
	// Check common locations, then PATH
	paths := []string{
		"./go2rtc",     // local dev (current dir)
		"./go2rtc.exe", // local dev (Windows)
		"/usr/local/bin/go2rtc",
		"/usr/bin/go2rtc",
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "go2rtc" // fall back to PATH lookup
}

// sendSSE sends one SSE event on its own goroutine.
func sendSSE(webServer *webui.Server, event string, payload any) {
	safe.Go(safe.Name{"sse", event}, func() { webServer.SSE().SendJSON(event, payload) })
}
