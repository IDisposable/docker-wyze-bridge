package wyzeapi

import (
	"maps"
	"strings"
	"testing"
)

func TestCameraInfo_NormalizedName(t *testing.T) {
	tests := []struct {
		nickname string
		mac      string
		want     string
	}{
		{"Front Door", "AABBCCDDEEFF", "front_door"},
		{"  Backyard Cam  ", "112233445566", "backyard_cam"},
		{"", "AABBCCDDEEFF", "aabbccddeeff"},
		{"Living Room (Main)", "112233", "living_room_main"},
	}

	for _, tt := range tests {
		cam := CameraInfo{Nickname: tt.nickname, MAC: tt.mac}
		got := cam.NormalizedName()
		if got != tt.want {
			t.Errorf("NormalizedName(%q) = %q, want %q", tt.nickname, got, tt.want)
		}
	}
}

func TestCameraInfo_StreamURLVerbose(t *testing.T) {
	cam := CameraInfo{LanIP: "192.168.1.10", P2PID: "UID", MAC: "AABBCCDDEEFF"}
	if strings.Contains(cam.StreamURL("hd"), "verbose") {
		t.Error("verbose set without VerboseStreams")
	}
	VerboseStreams = true
	t.Cleanup(func() { VerboseStreams = false })
	if !strings.Contains(cam.StreamURL("hd"), "&verbose=true") {
		t.Error("VerboseStreams did not add verbose=true")
	}
}

func TestCameraInfo_StreamURLRemote(t *testing.T) {
	cam := CameraInfo{LanIP: "192.168.1.10", P2PID: "UID", MAC: "AABBCCDDEEFF", DTLS: true}
	if strings.Contains(cam.StreamURL("hd"), "remote") {
		t.Error("remote set without TUTKRemote")
	}
	TUTKRemote.Store(true)
	t.Cleanup(func() { TUTKRemote.Store(false) })
	if !strings.Contains(cam.StreamURL("hd"), "&remote=true") {
		t.Error("TUTKRemote did not add remote=true")
	}
	cam.DTLS = false
	if strings.Contains(cam.StreamURL("hd"), "remote") {
		t.Error("remote set for a camera without DTLS")
	}
}

func TestCameraInfo_StreamURL(t *testing.T) {
	cam := CameraInfo{
		LanIP: "192.168.1.10",
		P2PID: "TESTUID123456789012",
		ENR:   "abc123+/=",
		MAC:   "AABBCCDDEEFF",
		Model: "WYZE_CAKP2JFUS",
		DTLS:  true,
	}

	url := cam.StreamURL("hd")

	if !strings.HasPrefix(url, "wyze://192.168.1.10?") {
		t.Errorf("StreamURL should start with wyze://IP, got %q", url)
	}
	if !strings.Contains(url, "uid=TESTUID123456789012") {
		t.Error("StreamURL missing uid")
	}
	if !strings.Contains(url, "mac=AABBCCDDEEFF") {
		t.Error("StreamURL missing mac")
	}
	if !strings.Contains(url, "model=WYZE_CAKP2JFUS") {
		t.Error("StreamURL missing model")
	}
	if !strings.Contains(url, "subtype=hd") {
		t.Error("StreamURL missing subtype")
	}
	if !strings.Contains(url, "dtls=true") {
		t.Error("StreamURL missing dtls")
	}
	// ENR should be URL-encoded
	if !strings.Contains(url, "enr=abc123") {
		t.Error("StreamURL missing enr")
	}
}

func TestCameraInfo_ModelName(t *testing.T) {
	tests := []struct {
		model, want string
	}{
		{"WYZE_CAKP2JFUS", "V3"},
		{"HL_CAM4", "V4"},
		{"WYZEDB3", "Doorbell"},
		{"UNKNOWN_MODEL", "UNKNOWN_MODEL"},
	}

	for _, tt := range tests {
		cam := CameraInfo{Model: tt.model}
		if got := cam.ModelName(); got != tt.want {
			t.Errorf("ModelName(%q) = %q, want %q", tt.model, got, tt.want)
		}
	}
}

func TestCameraInfo_IsGwell(t *testing.T) {
	// Doorbell-lineage Gwell models still carry IsGwell.
	gwell := CameraInfo{Model: "GW_BE1"}
	if !gwell.IsGwell() {
		t.Error("GW_BE1 should be Gwell")
	}
	// LAN-direct Gwell (Window Cam) still carries IsGwell.
	wc := CameraInfo{Model: "GW_WC"}
	if !wc.IsGwell() {
		t.Error("GW_WC should be Gwell")
	}
	og := CameraInfo{Model: "GW_GC1"}
	if !og.IsGwell() {
		t.Error("GW_GC1 should be Gwell")
	}
	normal := CameraInfo{Model: "HL_CAM4"}
	if normal.IsGwell() {
		t.Error("HL_CAM4 should not be Gwell")
	}
}

func TestCameraInfo_IsGwellP2P(t *testing.T) {
	tests := []struct {
		model string
		want  bool
	}{
		{"GW_WC", true},
		{"GW_GC1", true},
		{"GW_GC2", true},
		{"GW_BE1", true},
		{"AN_RDB1", false},
		{"GW_DBD", true},
		{"GW_PANOG", true},
		{"GW_NEW", true}, // not registered
		{"HL_CAM4", false},
	}
	for _, tt := range tests {
		cam := CameraInfo{Model: tt.model}
		if got := cam.IsGwellP2P(); got != tt.want {
			t.Errorf("IsGwellP2P(%q) = %v, want %v", tt.model, got, tt.want)
		}
	}
}

func TestCameraInfo_IsWebRTCStreamer(t *testing.T) {
	tests := []struct {
		name  string
		model string
		ip    string
		want  bool
	}{
		{"doorbell pro is not webrtc", "GW_BE1", "", false},
		{"doorbell pro 2 always webrtc", "AN_RDB1", "", true},
		{"doorbell duo is not webrtc", "GW_DBD", "", false},
		{"OG with LAN IP is not webrtc", "GW_GC1", "10.0.0.7", false},
		{"OG with empty IP is not webrtc", "GW_GC1", "", false},
		{"OG with 0.0.0.0 is not webrtc", "GW_GC1", "0.0.0.0", false},
		{"OG 3X with empty IP is not webrtc", "GW_GC2", "", false},
		{"unknown GW_ code is not webrtc", "GW_NEW", "", false},
		{"battery doorbell is lake", "ME_DB1", "", false},
		{"TUTK camera is not webrtc", "HL_CAM4", "10.0.0.5", false},
		{"bulb cam is webrtc", "HL_BC", "10.0.0.8", true},
		{"battery cam pro is webrtc", "AN_RSCW", "10.0.0.9", true},
		{"pan v4 is lake", "HL_PAN4", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cam := CameraInfo{Model: tt.model, LanIP: tt.ip}
			if got := cam.IsWebRTCStreamer(); got != tt.want {
				t.Errorf("IsWebRTCStreamer() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCameraInfo_WindowCam_IsLanDirectGwell(t *testing.T) {
	// Wyze Window Cam (GW_WC) uses the same Gwell P2P stack as OG, but
	// the cloud returns an empty LAN IP for it. Must stay LAN-direct
	// Gwell (gwell-proxy), NOT misrouted to WebRTC by the "no LAN IP"
	// heuristic.
	wc := CameraInfo{Model: "GW_WC", LanIP: ""}
	if !wc.IsGwell() {
		t.Error("GW_WC should be Gwell")
	}
	if wc.IsWebRTCStreamer() {
		t.Error("GW_WC with empty LAN IP must NOT be a WebRTC streamer (it is LAN-direct Gwell)")
	}
	if got, want := wc.ModelName(), "Window Cam"; got != want {
		t.Errorf("ModelName(GW_WC) = %q, want %q", got, want)
	}

	db := CameraInfo{Model: "AN_RDB1", LanIP: ""}
	if !db.IsWebRTCStreamer() {
		t.Error("AN_RDB1 with empty LAN IP should remain a WebRTC streamer")
	}
}

func TestCameraInfo_FloodlightPro_IsWebRTC(t *testing.T) {
	// Floodlight Pro (LD_CFP) is NOT Gwell — Wyze serves it over AWS KVS
	// WebRTC. Must route to WebRTC, not TUTK or Gwell.
	fl := CameraInfo{Model: "LD_CFP", LanIP: ""}
	if fl.IsGwell() {
		t.Error("LD_CFP must not be classified as Gwell")
	}
	if !fl.IsWebRTCStreamer() {
		t.Error("LD_CFP should be a WebRTC streamer")
	}
	if got, want := fl.ModelName(), "Floodlight Pro"; got != want {
		t.Errorf("ModelName(LD_CFP) = %q, want %q", got, want)
	}
}

func TestCameraInfo_PanDuo_IsGwell(t *testing.T) {
	pd := CameraInfo{Model: "GW_DUO", LanIP: ""}
	if !pd.IsGwell() || pd.IsWebRTCStreamer() || !pd.HasWebRTCRoute() {
		t.Errorf("GW_DUO: gwell=%v webrtc=%v route=%v, want true false true", pd.IsGwell(), pd.IsWebRTCStreamer(), pd.HasWebRTCRoute())
	}
	if got, want := pd.ModelName(), "Cam Pan Duo"; got != want {
		t.Errorf("ModelName(GW_DUO) = %q, want %q", got, want)
	}
}

func TestModelSpecFor_UnknownGwellCode(t *testing.T) {
	saved := make(map[string]ModelSpec, len(modelRegistry))
	maps.Copy(saved, modelRegistry)
	t.Cleanup(func() { modelRegistry = saved })

	c := CameraInfo{Model: "GW_NEW"}
	if !c.IsGwell() || c.IsTutkStreamer() || c.ModelName() != "GW_NEW" {
		t.Errorf("GW_NEW: gwell=%v tutk=%v name=%q", c.IsGwell(), c.IsTutkStreamer(), c.ModelName())
	}
	if other := (CameraInfo{Model: "XX_NEW"}); !other.IsTutkStreamer() {
		t.Error("XX_NEW is not TUTK")
	}
	// An override keeps the default route unless it changes it.
	ApplyModelOverrides("GW_NEW:is_pan=true;GW_DUO:is_webrtc=true")
	if !c.IsGwellP2P() || !c.IsPanCam() {
		t.Errorf("override of GW_NEW lost the route: %+v", ModelSpecFor("GW_NEW"))
	}
	if !(CameraInfo{Model: "GW_DUO"}).IsWebRTCStreamer() {
		t.Error("GW_DUO:is_webrtc=true does not select WebRTC")
	}
}

func TestModelBatteryDoorbell(t *testing.T) {
	c := CameraInfo{Model: "ME_DB1"}
	spec := ModelSpecFor("ME_DB1")
	if !c.IsLakeStreamer() || !c.HasBattery() || !spec.LakeWakeup || spec.LakeSealed || spec.LakeResolution != "hd" || spec.LakeAudioUID != 3 || c.SendsHEVC() {
		t.Errorf("ME_DB1 = %+v", spec)
	}
}

func TestApplyModelOverrides(t *testing.T) {
	// Snapshot + restore so test mutations don't leak.
	saved := make(map[string]ModelSpec, len(modelRegistry))
	maps.Copy(saved, modelRegistry)
	t.Cleanup(func() {
		modelRegistry = saved
	})

	raw := strings.Join([]string{
		"GW_NEW:name=Made-up Cam,is_gwell=true,is_gwell_p2p=true",
		"GW_DUO:is_webrtc=false,is_gwell=true,is_gwell_p2p=true,is_doorbell=true", // is_doorbell has no effect
		"  ", // empty line tolerated
		"BAD_FLAG:fancy=true",
		"BAD_KV:name",
		":name=NoModel",
	}, ";")

	errs := ApplyModelOverrides(raw)

	// New entry added.
	if got := ModelSpecFor("GW_NEW"); got.Name != "Made-up Cam" || !got.IsGwell || !got.IsGwellP2P {
		t.Errorf("GW_NEW spec = %+v", got)
	}
	// Existing entry flipped.
	duo := ModelSpecFor("GW_DUO")
	if duo.IsWebRTCStreamer || !duo.IsGwell || !duo.IsGwellP2P {
		t.Errorf("GW_DUO override not applied: %+v", duo)
	}
	// Three error entries.
	wantErrEntries := map[string]bool{
		"BAD_FLAG:fancy=true": true,
		"BAD_KV:name":         true,
		":name=NoModel":       true,
	}
	for _, e := range errs {
		delete(wantErrEntries, e.Entry)
	}
	if len(wantErrEntries) != 0 {
		t.Errorf("missing expected errors for: %v (got: %v)", wantErrEntries, errs)
	}
}

func TestCameraInfo_IsPanCam(t *testing.T) {
	pan := CameraInfo{Model: "HL_PAN3"}
	if !pan.IsPanCam() {
		t.Error("HL_PAN3 should be a pan cam")
	}

	notPan := CameraInfo{Model: "HL_CAM4"}
	if notPan.IsPanCam() {
		t.Error("HL_CAM4 should not be a pan cam")
	}

	pan4 := CameraInfo{Model: "HL_PAN4"}
	if !pan4.IsPanCam() || !pan4.IsLakeStreamer() {
		t.Errorf("HL_PAN4 pan=%v lake=%v", pan4.IsPanCam(), pan4.IsLakeStreamer())
	}
	bulb := CameraInfo{Model: "HL_BC"}
	if bulb.IsPanCam() || !bulb.IsWebRTCStreamer() {
		t.Errorf("HL_BC pan=%v webrtc=%v", bulb.IsPanCam(), bulb.IsWebRTCStreamer())
	}
}

func TestCameraInfo_StreamURL_BaseStation(t *testing.T) {
	cam := CameraInfo{
		LanIP: "192.168.1.124", P2PID: "UID", ENR: "cam+enr", MAC: "AABBCCDDEEFF",
		Model: "WVOD1", DTLS: true, ParentMAC: "AABBCCDDEE00", ParentENR: "base/enr=",
	}
	got := cam.StreamURL("hd")
	if !strings.HasSuffix(got, "&parent_mac=AABBCCDDEE00&parent_enr=base%2Fenr%3D") {
		t.Errorf("StreamURL = %q", got)
	}
	cam.ParentMAC, cam.ParentENR = "", ""
	if got := cam.StreamURL("hd"); strings.Contains(got, "parent_") {
		t.Errorf("StreamURL without parent = %q", got)
	}
}

func TestCameraInfo_StreamURL_PortSweep(t *testing.T) {
	saved := make(map[string]ModelSpec, len(modelRegistry))
	maps.Copy(saved, modelRegistry)
	t.Cleanup(func() { modelRegistry = saved })

	cfl2 := CameraInfo{LanIP: "192.168.1.50", P2PID: "UID", MAC: "AABBCCDDEEFF", Model: "HL_CFL2", DTLS: true}
	if got := cfl2.StreamURL("hd"); !strings.Contains(got, "&sweep=true") {
		t.Errorf("HL_CFL2 StreamURL = %q, want sweep=true", got)
	}
	v3 := CameraInfo{LanIP: "192.168.1.51", P2PID: "UID", MAC: "AABBCCDDEEF0", Model: "WYZE_CAKP2JFUS", DTLS: true}
	if got := v3.StreamURL("hd"); strings.Contains(got, "sweep") {
		t.Errorf("V3 StreamURL = %q, want no sweep", got)
	}

	if errs := ApplyModelOverrides("HL_CFL2:port_sweep=false;WYZE_CAKP2JFUS:port_sweep=true"); len(errs) != 0 {
		t.Fatal(errs)
	}
	if cfl2.HasPortSweep() || !v3.HasPortSweep() {
		t.Errorf("port_sweep override not applied: HL_CFL2=%v V3=%v", cfl2.HasPortSweep(), v3.HasPortSweep())
	}
	if !cfl2.HasLocalLight() {
		t.Error("port_sweep override cleared LocalLight")
	}
}

func TestHasWebRTCRoute(t *testing.T) {
	saved := make(map[string]ModelSpec, len(modelRegistry))
	maps.Copy(saved, modelRegistry)
	t.Cleanup(func() { modelRegistry = saved })

	v3 := CameraInfo{Model: "WYZE_CAKP2JFUS"}
	v3p := CameraInfo{Model: "HL_CAM3P"}
	if v3.HasWebRTCRoute() || !v3p.HasWebRTCRoute() {
		t.Fatalf("built-in: V3=%v V3 Pro=%v, want false true", v3.HasWebRTCRoute(), v3p.HasWebRTCRoute())
	}
	if errs := ApplyModelOverrides("WYZE_CAKP2JFUS:no_webrtc=false;HL_CAM3P:no_webrtc=true"); len(errs) != 0 {
		t.Fatal(errs)
	}
	if !v3.HasWebRTCRoute() || v3p.HasWebRTCRoute() {
		t.Errorf("override: V3=%v V3 Pro=%v, want true false", v3.HasWebRTCRoute(), v3p.HasWebRTCRoute())
	}
	if v3p.ModelName() != "V3 Pro" {
		t.Errorf("no_webrtc override changed the name to %q", v3p.ModelName())
	}
}

func TestGwellLenses(t *testing.T) {
	saved := make(map[string]ModelSpec, len(modelRegistry))
	maps.Copy(saved, modelRegistry)
	t.Cleanup(func() { modelRegistry = saved })

	for model, want := range map[string]int{"GW_DUO": 2, "GW_GC1": 1, "GW_BE1": 1, "GW_GC2": 1, "GW_DBD": 2, "GW_NEW": 0, "HL_CAM4": 0} {
		if got := (CameraInfo{Model: model}).GwellLenses(); got != want {
			t.Errorf("%s: %d, want %d", model, got, want)
		}
	}
	be1 := CameraInfo{Model: "GW_BE1"}
	if errs := ApplyModelOverrides("GW_BE1:gwell_lenses=0"); len(errs) != 0 || be1.GwellLenses() != 0 || !be1.IsGwellP2P() {
		t.Errorf("override: %v lenses %d p2p %v", errs, be1.GwellLenses(), be1.IsGwellP2P())
	}
	if errs := ApplyModelOverrides("GW_BE1:is_webrtc=true"); len(errs) != 0 || !be1.IsWebRTCStreamer() {
		t.Errorf("is_webrtc=true: %v webrtc %v", errs, be1.IsWebRTCStreamer())
	}
	if errs := ApplyModelOverrides("GW_BE1:gwell_lenses=3"); len(errs) != 1 {
		t.Errorf("gwell_lenses=3: %v", errs)
	}
}

func TestStackedLenses(t *testing.T) {
	saved := make(map[string]ModelSpec, len(modelRegistry))
	maps.Copy(saved, modelRegistry)
	t.Cleanup(func() { modelRegistry = saved })

	if errs := ApplyModelOverrides("GW_WC:stacked_lenses=2"); len(errs) != 0 {
		t.Fatal(errs)
	}
	for model, want := range map[string]int{"GW_DUO": 2, "GW_DBD": 2, "GW_WC": 2, "GW_GC1": 0} {
		if got := (CameraInfo{Model: model}).StackedLenses(); got != want {
			t.Errorf("%s: %d, want %d", model, got, want)
		}
	}
	if errs := ApplyModelOverrides("GW_GC1:stacked_lenses=3"); len(errs) != 1 {
		t.Errorf("stacked_lenses=3: %v", errs)
	}
}

func TestLakeRouting(t *testing.T) {
	for _, model := range []string{"HL_PAN4", "HL_BCP", "ME_WCO3"} {
		c := CameraInfo{Model: model}
		if !c.IsLakeStreamer() || c.IsWebRTCStreamer() || c.IsTutkStreamer() || c.IsGwell() {
			t.Errorf("%s: lake=%t webrtc=%t tutk=%t gwell=%t", model, c.IsLakeStreamer(), c.IsWebRTCStreamer(), c.IsTutkStreamer(), c.IsGwell())
		}
	}
}

// is_lake wins over the flags a model already has, and is_lake=false gives
// them back.
func TestLakeOverride(t *testing.T) {
	saved := modelRegistry["GW_GC1"]
	t.Cleanup(func() { modelRegistry["GW_GC1"] = saved })

	if errs := ApplyModelOverrides("GW_GC1:is_lake=true,lake_resolution=1080p,lake_sealed=true,lake_wakeup=true"); len(errs) > 0 {
		t.Fatal(errs)
	}
	c := CameraInfo{Model: "GW_GC1"}
	if !c.IsLakeStreamer() || c.IsGwell() || c.IsGwellP2P() || c.IsWebRTCStreamer() {
		t.Error("GW_GC1 is not on Lake alone")
	}
	if s := ModelSpecFor("GW_GC1"); s.LakeResolution != "1080p" || !s.LakeSealed || !s.LakeWakeup {
		t.Errorf("spec %+v", s)
	}
	if !c.SendsHEVC() {
		t.Error("a Lake camera sends H.265 when no codec is set")
	}
	if errs := ApplyModelOverrides("GW_GC1:lake_codec=H264"); len(errs) > 0 || c.SendsHEVC() || ModelSpecFor("GW_GC1").LakeCodec != "h264" {
		t.Errorf("lake_codec=H264: %v, %+v", errs, ModelSpecFor("GW_GC1"))
	}
	if errs := ApplyModelOverrides("GW_GC1:lake_codec=vp9"); len(errs) != 1 {
		t.Errorf("lake_codec=vp9: %v", errs)
	}
	ApplyModelOverrides("GW_GC1:is_lake=false")
	if c.IsLakeStreamer() || !c.IsGwellP2P() {
		t.Error("GW_GC1 did not go back to Gwell P2P")
	}
}

func TestLakeCommandsByFirmware(t *testing.T) {
	for _, tc := range []struct {
		model, fw string
		siren     bool
		light     string
	}{
		{"HL_BCP", "", true, "floodlight::on"},
		{"HL_PAN4", "4.70.0.920", false, "spotlight::on"},
		{"HL_PAN4", "4.69.9.9999", false, ""},
		{"ME_WCO3", "2.0.0.1159", false, ""},
		{"ME_WCO3", "2.0.0.1160", false, "spotlight::on"},
		{"ME_WCO3", "2.0.1.5", true, "spotlight::on"},
		{"ME_WCO3", "", false, ""},
		{"ME_DB1", "1.0.0.1708", true, ""},
		{"ME_DB1", "1.0.0", false, ""},
		{"HL_CAM4", "99.0.0.0", false, ""},
	} {
		c := CameraInfo{Model: tc.model, FWVersion: tc.fw}
		if c.HasLakeSiren() != tc.siren || c.LakeLight() != tc.light {
			t.Errorf("%s %q: siren %v light %q", tc.model, tc.fw, c.HasLakeSiren(), c.LakeLight())
		}
	}
}

func TestBatteryOverride(t *testing.T) {
	saved := modelRegistry["GW_BE1"]
	t.Cleanup(func() {
		modelRegistry["GW_BE1"] = saved
		delete(modelRegistry, "ME_TEST")
	})

	if errs := ApplyModelOverrides("ME_TEST:is_webrtc=true,is_battery=true;GW_BE1:is_battery=false"); len(errs) > 0 {
		t.Fatal(errs)
	}
	if !(CameraInfo{Model: "ME_TEST"}).HasBattery() {
		t.Error("is_battery=true gave no battery")
	}
	be1 := CameraInfo{Model: "GW_BE1"}
	if be1.HasBattery() || !be1.IsGwellP2P() {
		t.Error("is_battery=false did not clear the battery alone")
	}
}
