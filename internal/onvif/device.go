package onvif

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ONVIF version the services report.
const (
	verMajor = 2
	verMinor = 60
)

// device is one camera served as one ONVIF device.
type device struct {
	srv  *Server
	uuid string
	own  *http.Server // own port listener; guarded by srv.mu
	want int          // own port asked for; guarded by srv.mu

	mu   sync.Mutex
	cam  Camera
	port int // own port; 0 means the shared port
}

func (d *device) setPort(p int) {
	d.mu.Lock()
	d.port = p
	d.mu.Unlock()
}

func (d *device) ownPort() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.port
}

// endpoint is the port and device service path a client uses.
func (d *device) endpoint() (int, string) {
	if p := d.ownPort(); p != 0 {
		return p, "/onvif/device_service"
	}
	return d.srv.cfg.Port, "/onvif/" + url.PathEscape(d.camera().Name) + "/device_service"
}

func (d *device) setCamera(c Camera) {
	d.mu.Lock()
	d.cam = c
	d.mu.Unlock()
}

func (d *device) camera() Camera {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cam
}

func (d *device) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "ONVIF services take SOAP requests by POST", http.StatusMethodNotAllowed)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<16))
	if err != nil {
		writeFault(w, faultInvalidArg("request body too large"))
		return
	}
	env, err := parseEnvelope(b)
	if err != nil {
		writeFault(w, &soapFault{http.StatusBadRequest, "s:Sender", "ter:WellFormed", err.Error()})
		return
	}
	op := env.op.name.Local
	cfg := d.srv.cfg
	if !preAuthOps[op] && !authorized(cfg.Username, cfg.Password, env.header, r, &d.srv.nonces) {
		d.srv.log.Debug().Str("cam", d.camera().Name).Str("op", op).Str("remote", r.RemoteAddr).Msg("ONVIF auth failed")
		writeFault(w, faultNotAuthorized())
		return
	}
	body, f := d.dispatch(r, env.op)
	if f != nil {
		d.srv.log.Debug().Str("cam", d.camera().Name).Str("op", op).Str("ns", env.op.name.Space).Msg("ONVIF fault: " + f.reason)
		writeFault(w, f)
		return
	}
	d.srv.log.Trace().Str("cam", d.camera().Name).Str("op", op).Msg("ONVIF request")
	writeSOAP(w, http.StatusOK, body)
}

func (d *device) dispatch(r *http.Request, op *node) (string, *soapFault) {
	switch op.name.Space {
	case nsDevice:
		return d.deviceOp(r, op)
	case nsMedia:
		return d.mediaOp(r, op)
	case nsMedia2:
		return d.media2Op(r, op)
	case nsIO:
		return d.deviceIOOp(op)
	case nsPTZ:
		if !d.camera().PTZ {
			return "", faultNotSupported(op.name.Local)
		}
		return d.ptzOp(r, op)
	}
	return "", faultNotSupported(op.name.Local)
}

// host is the address to put in URIs: the host the client dialed, else
// HostIP, else the local address of the connection. HostIP can be a public
// name for remote viewers, which a client on the LAN may not reach.
func (d *device) host(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.Host); err == nil && h != "" {
		return h
	}
	if r.Host != "" && !strings.Contains(r.Host, ":") {
		return r.Host
	}
	if h := d.srv.cfg.HostIP; h != "" {
		return h
	}
	return localIP(r)
}

func localIP(r *http.Request) string {
	if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if h, _, err := net.SplitHostPort(a.String()); err == nil {
			return h
		}
	}
	return "127.0.0.1"
}

// ipv4 is an IPv4 address for GetNetworkInterfaces.
func (d *device) ipv4(r *http.Request) string {
	for _, h := range []string{d.srv.cfg.HostIP, d.host(r), localIP(r)} {
		if ip := net.ParseIP(h); ip != nil && ip.To4() != nil {
			return ip.String()
		}
	}
	return "0.0.0.0"
}

func (d *device) xaddr(host, service string) string {
	if p := d.ownPort(); p != 0 {
		return "http://" + net.JoinHostPort(host, strconv.Itoa(p)) + "/onvif/" + service
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(d.srv.cfg.Port)) +
		"/onvif/" + url.PathEscape(d.camera().Name) + "/" + service
}

func (d *device) scopes() []string {
	c := d.camera()
	s := []string{
		"onvif://www.onvif.org/type/video_encoder",
		"onvif://www.onvif.org/type/Network_Video_Transmitter",
		"onvif://www.onvif.org/Profile/Streaming",
	}
	if c.PTZ {
		s = append(s, "onvif://www.onvif.org/type/ptz")
	}
	if c.Audio.on() {
		s = append(s, "onvif://www.onvif.org/type/audio_encoder")
	}
	model := c.ModelName
	if model == "" {
		model = c.Model
	}
	name := c.Nickname
	if name == "" {
		name = c.Name
	}
	return append(s,
		"onvif://www.onvif.org/hardware/"+url.PathEscape(model),
		"onvif://www.onvif.org/name/"+url.PathEscape(name),
	)
}

func (d *device) deviceOp(r *http.Request, op *node) (string, *soapFault) {
	c := d.camera()
	cfg := d.srv.cfg
	host := d.host(r)
	switch op.name.Local {
	case "GetSystemDateAndTime":
		now := time.Now().UTC()
		return fmt.Sprintf(`<tds:GetSystemDateAndTimeResponse><tds:SystemDateAndTime>`+
			`<tt:DateTimeType>NTP</tt:DateTimeType><tt:DaylightSavings>false</tt:DaylightSavings>`+
			`<tt:TimeZone><tt:TZ>UTC0</tt:TZ></tt:TimeZone><tt:UTCDateTime>`+
			`<tt:Time><tt:Hour>%d</tt:Hour><tt:Minute>%d</tt:Minute><tt:Second>%d</tt:Second></tt:Time>`+
			`<tt:Date><tt:Year>%d</tt:Year><tt:Month>%d</tt:Month><tt:Day>%d</tt:Day></tt:Date>`+
			`</tt:UTCDateTime></tds:SystemDateAndTime></tds:GetSystemDateAndTimeResponse>`,
			now.Hour(), now.Minute(), now.Second(), now.Year(), int(now.Month()), now.Day()), nil

	case "GetCapabilities":
		var b strings.Builder
		b.WriteString(`<tds:GetCapabilitiesResponse><tds:Capabilities><tt:Device>`)
		b.WriteString(`<tt:XAddr>` + d.xaddr(host, "device_service") + `</tt:XAddr>`)
		b.WriteString(`<tt:Network><tt:IPFilter>false</tt:IPFilter><tt:ZeroConfiguration>false</tt:ZeroConfiguration>` +
			`<tt:IPVersion6>false</tt:IPVersion6><tt:DynDNS>false</tt:DynDNS></tt:Network>`)
		b.WriteString(`<tt:System><tt:DiscoveryResolve>false</tt:DiscoveryResolve><tt:DiscoveryBye>true</tt:DiscoveryBye>` +
			`<tt:RemoteDiscovery>false</tt:RemoteDiscovery><tt:SystemBackup>false</tt:SystemBackup>` +
			`<tt:SystemLogging>false</tt:SystemLogging><tt:FirmwareUpgrade>false</tt:FirmwareUpgrade>` +
			fmt.Sprintf(`<tt:SupportedVersions><tt:Major>%d</tt:Major><tt:Minor>%d</tt:Minor></tt:SupportedVersions>`, verMajor, verMinor) +
			`</tt:System>`)
		b.WriteString(`<tt:Security><tt:TLS1.1>false</tt:TLS1.1><tt:TLS1.2>false</tt:TLS1.2>` +
			`<tt:OnboardKeyGeneration>false</tt:OnboardKeyGeneration><tt:AccessPolicyConfig>false</tt:AccessPolicyConfig>` +
			`<tt:X.509Token>false</tt:X.509Token><tt:SAMLToken>false</tt:SAMLToken>` +
			`<tt:KerberosToken>false</tt:KerberosToken><tt:RELToken>false</tt:RELToken></tt:Security>`)
		b.WriteString(`</tt:Device><tt:Media>`)
		b.WriteString(`<tt:XAddr>` + d.xaddr(host, "media_service") + `</tt:XAddr>`)
		b.WriteString(`<tt:StreamingCapabilities><tt:RTPMulticast>false</tt:RTPMulticast>` +
			`<tt:RTP_TCP>true</tt:RTP_TCP><tt:RTP_RTSP_TCP>true</tt:RTP_RTSP_TCP></tt:StreamingCapabilities></tt:Media>`)
		if c.PTZ {
			b.WriteString(`<tt:PTZ><tt:XAddr>` + d.xaddr(host, "ptz_service") + `</tt:XAddr></tt:PTZ>`)
		}
		b.WriteString(fmt.Sprintf(`<tt:Extension><tt:DeviceIO><tt:XAddr>%s</tt:XAddr><tt:VideoSources>1</tt:VideoSources>`+
			`<tt:VideoOutputs>0</tt:VideoOutputs><tt:AudioSources>%d</tt:AudioSources><tt:AudioOutputs>0</tt:AudioOutputs>`+
			`<tt:RelayOutputs>0</tt:RelayOutputs></tt:DeviceIO></tt:Extension>`, d.xaddr(host, "deviceio_service"), audioSources(c)))
		b.WriteString(`</tds:Capabilities></tds:GetCapabilitiesResponse>`)
		return b.String(), nil

	case "GetServices":
		withCaps := strings.EqualFold(op.child("IncludeCapability").value(), "true")
		var b strings.Builder
		b.WriteString(`<tds:GetServicesResponse>`)
		service := func(ns, path, caps string) {
			b.WriteString(`<tds:Service><tds:Namespace>` + ns + `</tds:Namespace>`)
			b.WriteString(`<tds:XAddr>` + d.xaddr(host, path) + `</tds:XAddr>`)
			if withCaps {
				b.WriteString(`<tds:Capabilities>` + caps + `</tds:Capabilities>`)
			}
			b.WriteString(fmt.Sprintf(`<tds:Version><tt:Major>%d</tt:Major><tt:Minor>%d</tt:Minor></tds:Version></tds:Service>`, verMajor, verMinor))
		}
		service(nsDevice, "device_service", deviceCaps)
		service(nsMedia, "media_service", mediaCaps)
		service(nsMedia2, "media2_service", media2Caps)
		service(nsIO, "deviceio_service", deviceIOCaps(c))
		if c.PTZ {
			service(nsPTZ, "ptz_service", ptzCaps)
		}
		b.WriteString(`</tds:GetServicesResponse>`)
		return b.String(), nil

	case "GetServiceCapabilities":
		return `<tds:GetServiceCapabilitiesResponse>` + deviceCaps + `</tds:GetServiceCapabilitiesResponse>`, nil

	case "GetDeviceInformation":
		model := c.ModelName
		if model == "" {
			model = c.Model
		}
		fw := c.Firmware
		if fw == "" {
			fw = cfg.Version
		}
		return `<tds:GetDeviceInformationResponse><tds:Manufacturer>Wyze</tds:Manufacturer>` +
			`<tds:Model>` + esc(model) + `</tds:Model>` +
			`<tds:FirmwareVersion>` + esc(fw) + `</tds:FirmwareVersion>` +
			`<tds:SerialNumber>` + strings.ToUpper(normalizeMAC(c.MAC)) + `</tds:SerialNumber>` +
			`<tds:HardwareId>` + esc(c.Model) + `</tds:HardwareId></tds:GetDeviceInformationResponse>`, nil

	case "GetHostname":
		return `<tds:GetHostnameResponse><tds:HostnameInformation><tt:FromDHCP>false</tt:FromDHCP>` +
			`<tt:Name>` + esc(hostname(c.Name)) + `</tt:Name></tds:HostnameInformation></tds:GetHostnameResponse>`, nil

	case "GetScopes":
		var b strings.Builder
		b.WriteString(`<tds:GetScopesResponse>`)
		for _, s := range d.scopes() {
			b.WriteString(`<tds:Scopes><tt:ScopeDef>Fixed</tt:ScopeDef><tt:ScopeItem>` + esc(s) + `</tt:ScopeItem></tds:Scopes>`)
		}
		b.WriteString(`</tds:GetScopesResponse>`)
		return b.String(), nil

	case "GetNetworkInterfaces":
		return `<tds:GetNetworkInterfacesResponse><tds:NetworkInterfaces token="eth0">` +
			`<tt:Enabled>true</tt:Enabled><tt:Info><tt:Name>eth0</tt:Name>` +
			`<tt:HwAddress>` + colonMAC(c.MAC) + `</tt:HwAddress><tt:MTU>1500</tt:MTU></tt:Info>` +
			`<tt:IPv4><tt:Enabled>true</tt:Enabled><tt:Config><tt:Manual><tt:Address>` + d.ipv4(r) + `</tt:Address>` +
			`<tt:PrefixLength>24</tt:PrefixLength></tt:Manual><tt:DHCP>false</tt:DHCP></tt:Config></tt:IPv4>` +
			`</tds:NetworkInterfaces></tds:GetNetworkInterfacesResponse>`, nil

	case "GetNetworkProtocols":
		return fmt.Sprintf(`<tds:GetNetworkProtocolsResponse>`+
			`<tds:NetworkProtocols><tt:Name>HTTP</tt:Name><tt:Enabled>true</tt:Enabled><tt:Port>%d</tt:Port></tds:NetworkProtocols>`+
			`<tds:NetworkProtocols><tt:Name>RTSP</tt:Name><tt:Enabled>true</tt:Enabled><tt:Port>%d</tt:Port></tds:NetworkProtocols>`+
			`</tds:GetNetworkProtocolsResponse>`, httpPort(d), cfg.RTSPPort), nil

	case "GetDNS":
		return `<tds:GetDNSResponse><tds:DNSInformation><tt:FromDHCP>true</tt:FromDHCP></tds:DNSInformation></tds:GetDNSResponse>`, nil

	case "GetNTP":
		return `<tds:GetNTPResponse><tds:NTPInformation><tt:FromDHCP>true</tt:FromDHCP></tds:NTPInformation></tds:GetNTPResponse>`, nil

	case "GetNetworkDefaultGateway":
		return `<tds:GetNetworkDefaultGatewayResponse><tds:NetworkGateway/></tds:GetNetworkDefaultGatewayResponse>`, nil

	case "GetDiscoveryMode":
		mode := "NonDiscoverable"
		if cfg.Discovery {
			mode = "Discoverable"
		}
		return `<tds:GetDiscoveryModeResponse><tds:DiscoveryMode>` + mode + `</tds:DiscoveryMode></tds:GetDiscoveryModeResponse>`, nil

	case "GetUsers":
		if cfg.Username == "" {
			return `<tds:GetUsersResponse/>`, nil
		}
		return `<tds:GetUsersResponse><tds:User><tt:Username>` + esc(cfg.Username) + `</tt:Username>` +
			`<tt:UserLevel>Administrator</tt:UserLevel></tds:User></tds:GetUsersResponse>`, nil

	case "GetWsdlUrl":
		return `<tds:GetWsdlUrlResponse><tds:WsdlUrl>https://www.onvif.org/profiles/specifications/</tds:WsdlUrl></tds:GetWsdlUrlResponse>`, nil

	// Clients set these while they adopt a device. The camera keeps its
	// own clock and network settings, so they change nothing.
	case "SetSystemDateAndTime", "SetNTP", "SetDNS", "SetHostname", "SetDiscoveryMode":
		return `<tds:` + op.name.Local + `Response/>`, nil
	}
	return "", faultNotSupported(op.name.Local)
}

func httpPort(d *device) int {
	p, _ := d.endpoint()
	return p
}

// hostname turns a stream name into an RFC 1123 label.
func hostname(name string) string {
	var b strings.Builder
	b.WriteString("wyze-")
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	h := strings.TrimRight(b.String(), "-")
	if len(h) > 63 {
		h = strings.TrimRight(h[:63], "-")
	}
	return h
}

const deviceCaps = `<tds:Capabilities>` +
	`<tds:Network IPFilter="false" ZeroConfiguration="false" IPVersion6="false" DynDNS="false"` +
	` Dot11Configuration="false" HostnameFromDHCP="false" NTP="0"/>` +
	`<tds:Security TLS1.0="false" TLS1.1="false" TLS1.2="false" OnboardKeyGeneration="false"` +
	` AccessPolicyConfig="false" DefaultAccessPolicy="false" Dot1X="false" RemoteUserHandling="false"` +
	` X.509Token="false" SAMLToken="false" KerberosToken="false" UsernameToken="true" HttpDigest="false" RELToken="false"/>` +
	`<tds:System DiscoveryResolve="false" DiscoveryBye="true" RemoteDiscovery="false" SystemBackup="false"` +
	` SystemLogging="false" FirmwareUpgrade="false" HttpFirmwareUpgrade="false" HttpSystemBackup="false"` +
	` HttpSystemLogging="false" HttpSupportInformation="false"/>` +
	`</tds:Capabilities>`
