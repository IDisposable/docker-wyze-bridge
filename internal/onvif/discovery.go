package onvif

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

var wsdGroup = &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 3702}

const (
	wsdTypes     = "dn:NetworkVideoTransmitter tds:Device"
	wsdAnonymous = "http://schemas.xmlsoap.org/ws/2004/08/addressing/role/anonymous"
	wsdTo        = "urn:schemas-xmlsoap-org:ws:2005:04:discovery"
)

// discovery answers WS-Discovery probes for every device and sends
// Hello and Bye when devices come and go.
type discovery struct {
	srv  *Server
	log  zerolog.Logger
	conn *net.UDPConn
	seq  atomic.Int64
}

func newDiscovery(s *Server, log zerolog.Logger) (*discovery, error) {
	conn, err := net.ListenMulticastUDP("udp4", nil, wsdGroup)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", wsdGroup, err)
	}
	return &discovery{srv: s, log: log, conn: conn}, nil
}

func (w *discovery) run(ctx context.Context) {
	safe.Go("ws-discovery close", func() {
		<-ctx.Done()
		_ = w.conn.Close()
	})
	buf := make([]byte, 65536)
	for {
		n, src, err := w.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		w.handle(buf[:n], src)
	}
}

func (w *discovery) handle(b []byte, src *net.UDPAddr) {
	env, err := parseEnvelope(b)
	if err != nil || env.op.name.Local != "Probe" || env.op.name.Space != nsWSD {
		return
	}
	if !typesMatch(env.op.child("Types").value()) {
		return
	}
	scopes := strings.Fields(env.op.child("Scopes").value())
	relates := env.header.child("MessageID").value()
	host := routeIP(src)
	for _, d := range w.srv.snapshot() {
		if !scopesMatch(scopes, d.scopes()) {
			continue
		}
		msg := w.message("ProbeMatches", relates, wsdAnonymous,
			`<d:ProbeMatches><d:ProbeMatch>`+w.endpoint(d, host)+`</d:ProbeMatch></d:ProbeMatches>`)
		if _, err := w.conn.WriteToUDP([]byte(msg), src); err != nil {
			w.log.Debug().Err(err).Str("to", src.String()).Msg("WS-Discovery reply failed")
		}
	}
	w.log.Trace().Str("from", src.String()).Msg("WS-Discovery probe")
}

func (w *discovery) hello(d *device) {
	w.send(w.message("Hello", "", wsdTo, `<d:Hello>`+w.endpoint(d, w.helloHost())+`</d:Hello>`))
}

// helloHost is the address in a Hello, which goes to no client in
// particular.
func (w *discovery) helloHost() string { return LANHost(w.srv.cfg.HostIP) }

// LANHost is hostIP when it is an IP address, else this host's address on
// the LAN: a name can be the public address, for remote viewers.
func LANHost(hostIP string) string {
	if net.ParseIP(hostIP) != nil {
		return hostIP
	}
	return routeIP(wsdGroup)
}

func (w *discovery) bye(d *device) {
	w.send(w.message("Bye", "", wsdTo,
		`<d:Bye><a:EndpointReference><a:Address>urn:uuid:`+d.uuid+`</a:Address></a:EndpointReference></d:Bye>`))
}

func (w *discovery) send(msg string) {
	if _, err := w.conn.WriteToUDP([]byte(msg), wsdGroup); err != nil {
		w.log.Debug().Err(err).Msg("WS-Discovery announce failed")
	}
}

func (w *discovery) endpoint(d *device, host string) string {
	return `<a:EndpointReference><a:Address>urn:uuid:` + d.uuid + `</a:Address></a:EndpointReference>` +
		`<d:Types>` + wsdTypes + `</d:Types>` +
		`<d:Scopes>` + esc(strings.Join(d.scopes(), " ")) + `</d:Scopes>` +
		`<d:XAddrs>` + esc(d.xaddr(host, "device_service")) + `</d:XAddrs>` +
		`<d:MetadataVersion>1</d:MetadataVersion>`
}

func (w *discovery) message(action, relatesTo, to, body string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	b.WriteString(`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"` +
		` xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing"` +
		` xmlns:d="` + nsWSD + `"` +
		` xmlns:dn="http://www.onvif.org/ver10/network/wsdl"` +
		` xmlns:tds="` + nsDevice + `"><s:Header>`)
	b.WriteString(`<a:MessageID>urn:uuid:` + randomUUID() + `</a:MessageID>`)
	if relatesTo != "" {
		b.WriteString(`<a:RelatesTo>` + esc(relatesTo) + `</a:RelatesTo>`)
	}
	b.WriteString(`<a:To>` + to + `</a:To>`)
	b.WriteString(`<a:Action>` + nsWSD + `/` + action + `</a:Action>`)
	b.WriteString(fmt.Sprintf(`<d:AppSequence InstanceId="%d" MessageNumber="%d"/>`, w.srv.instance, w.seq.Add(1)))
	b.WriteString(`</s:Header><s:Body>` + body + `</s:Body></s:Envelope>`)
	return b.String()
}

// typesMatch reports whether a probe's Types list asks for a device we
// are. An empty list matches everything.
func typesMatch(types string) bool {
	for t := range strings.FieldsSeq(types) {
		if i := strings.LastIndexByte(t, ':'); i >= 0 {
			t = t[i+1:]
		}
		if t != "NetworkVideoTransmitter" && t != "Device" {
			return false
		}
	}
	return true
}

// scopesMatch applies the RFC 3986 prefix rule: each probe scope must
// be a prefix, on segment boundaries, of one of the device scopes.
func scopesMatch(probe, have []string) bool {
	for _, p := range probe {
		p = strings.TrimRight(p, "/")
		ok := false
		for _, h := range have {
			if strings.EqualFold(h, p) || strings.HasPrefix(strings.ToLower(h), strings.ToLower(p)+"/") {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// routeIP is the local IPv4 address the host uses to reach dst.
func routeIP(dst *net.UDPAddr) string {
	c, err := net.DialUDP("udp4", nil, dst)
	if err != nil {
		return "127.0.0.1"
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}
