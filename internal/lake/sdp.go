package lake

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// videoCodec is the only video codec the bridge offers to the gateway. With a
// second codec in the offer the gateway can move the whole channel to it.
const videoCodec = "H265"

// offer is go2rtc's SDP offer in the form of the gateway's ORTC messages.
type offer struct {
	bundle      string
	ufrag, pwd  string
	fingerprint []string // hash function, value
	medias      []*media
}

type media struct {
	kind       string
	mid        string
	direction  string
	codecs     []object
	extensions []object
}

func (m *media) codec(pt string) object {
	n := num(pt)
	for _, c := range m.codecs {
		if num(c["payloadType"]) == n {
			return c
		}
	}
	return nil
}

func parseOffer(sdp string) (*offer, error) {
	o := &offer{}
	var m *media
	for line := range strings.Lines(sdp) {
		line = strings.TrimRight(line, "\r\n")
		if desc, ok := strings.CutPrefix(line, "m="); ok {
			kind, _, _ := strings.Cut(desc, " ")
			if kind != "video" && kind != "audio" {
				return nil, fmt.Errorf("SDP offer: media %q is not supported", kind)
			}
			m = &media{kind: kind, mid: strconv.Itoa(len(o.medias)), direction: "sendrecv"}
			o.medias = append(o.medias, m)
			continue
		}
		attr, ok := strings.CutPrefix(line, "a=")
		if !ok {
			continue
		}
		key, value, _ := strings.Cut(attr, ":")
		// The transport values are at session level or in each media.
		switch key {
		case "group":
			if mids, ok := strings.CutPrefix(value, "BUNDLE "); ok {
				o.bundle = mids
			}
		case "ice-ufrag":
			o.ufrag = cmp.Or(o.ufrag, value)
		case "ice-pwd":
			o.pwd = cmp.Or(o.pwd, value)
		case "fingerprint":
			if f := strings.Fields(value); len(f) == 2 && o.fingerprint == nil {
				o.fingerprint = f
			}
		}
		if m != nil {
			if err := m.parseAttribute(key, value); err != nil {
				return nil, err
			}
		}
	}

	if o.ufrag == "" || o.pwd == "" || o.fingerprint == nil {
		return nil, errors.New("SDP offer: no transport values")
	}
	hasVideo := false
	for _, m := range o.medias {
		if m.kind == "video" {
			m.codecs = slices.DeleteFunc(m.codecs, func(c object) bool {
				return !strings.EqualFold(str(obj(c["rtpMap"])["encodingName"]), videoCodec)
			})
			hasVideo = hasVideo || len(m.codecs) > 0
		}
	}
	if !hasVideo {
		return nil, errors.New("SDP offer: no " + videoCodec)
	}
	return o, nil
}

func (m *media) parseAttribute(key, value string) error {
	head, rest, _ := strings.Cut(value, " ")
	switch key {
	case "mid":
		m.mid = value
	case "recvonly", "sendonly", "sendrecv", "inactive":
		m.direction = key
	case "rtpmap":
		pt, err := strconv.Atoi(head)
		parts := strings.Split(rest, "/")
		if err != nil || len(parts) < 2 {
			return fmt.Errorf("SDP offer: bad rtpmap %q", value)
		}
		rate, err := strconv.Atoi(parts[1])
		if err != nil {
			return fmt.Errorf("SDP offer: bad rtpmap %q", value)
		}
		rtpMap := object{"encodingName": parts[0], "clockRate": rate, "encodingParameters": nil}
		if len(parts) > 2 {
			rtpMap["encodingParameters"] = parts[2]
		}
		m.codecs = append(m.codecs, object{
			"payloadType":   pt,
			"rtpMap":        rtpMap,
			"rtcpFeedbacks": []any{},
			"fmtp":          object{"parameters": object{}},
		})
	case "fmtp":
		if c := m.codec(head); c != nil {
			params := obj(obj(c["fmtp"])["parameters"])
			for param := range strings.SplitSeq(rest, ";") {
				if k, v, ok := strings.Cut(strings.TrimSpace(param), "="); ok {
					params[k] = v
				}
			}
		}
	case "rtcp-fb":
		if c := m.codec(head); c != nil {
			kind, param, _ := strings.Cut(rest, " ")
			c["rtcpFeedbacks"] = append(array(c["rtcpFeedbacks"]), object{"type": kind, "parameter": param})
		}
	case "extmap":
		id, _, _ := strings.Cut(head, "/")
		uri, _, _ := strings.Cut(rest, " ")
		if n, err := strconv.Atoi(id); err == nil {
			m.extensions = append(m.extensions, object{"entry": n, "extensionName": uri})
		}
	}
	return nil
}

// ortc is the offer as the join message takes it.
func (o *offer) ortc() object {
	newCaps := func() object {
		return object{"audioCodecs": []any{}, "videoCodecs": []any{}, "audioExtensions": []any{}, "videoExtensions": []any{}}
	}
	send, recv := newCaps(), newCaps()
	for _, m := range o.medias {
		add := func(caps object) {
			for _, c := range m.codecs {
				caps[m.kind+"Codecs"] = append(array(caps[m.kind+"Codecs"]), c)
			}
			for _, e := range m.extensions {
				caps[m.kind+"Extensions"] = append(array(caps[m.kind+"Extensions"]), e)
			}
		}
		if m.direction != "recvonly" {
			add(send)
		}
		if m.direction != "sendonly" {
			add(recv)
		}
	}
	return object{
		"iceParameters": object{"iceUfrag": o.ufrag, "icePwd": o.pwd},
		"dtlsParameters": object{
			"role":         "client",
			"fingerprints": []any{object{"hashFunction": o.fingerprint[0], "fingerprint": o.fingerprint[1]}},
		},
		"rtpCapabilities": object{"send": send, "recv": recv},
		"version":         "2",
	}
}

// answer builds the SDP answer from the gateway's ORTC reply and the camera's
// streams. audio is nil for no audio. fingerprint is the edge's, for a reply
// that has none.
func (o *offer) answer(ortc, video, audio object, fingerprint string) (string, error) {
	ice := obj(ortc["iceParameters"])
	if fps := array(obj(ortc["dtlsParameters"])["fingerprints"]); len(fps) > 0 {
		fp := obj(fps[0])
		if value := str(fp["fingerprint"]); value != "" {
			fingerprint = cmp.Or(str(fp["hashFunction"]), str(fp["algorithm"]), "sha-256") + " " + value
		}
	}
	if fingerprint == "" || str(ice["iceUfrag"]) == "" || str(ice["icePwd"]) == "" {
		return "", errors.New("gateway reply: no transport values")
	}
	caps := obj(ortc["rtpCapabilities"])
	for _, direction := range []string{"sendrecv", "recv", "send"} {
		if c := obj(caps[direction]); len(c) > 0 {
			caps = c
			break
		}
	}
	if num(video["ssrcId"]) == 0 {
		return "", errors.New("gateway reply: no video SSRC")
	}
	streams := map[string]object{"video": video, "audio": audio}

	var sdp strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&sdp, format+"\r\n", args...) }

	line("v=0")
	line("o=- 0 0 IN IP4 127.0.0.1")
	line("s=lake")
	line("t=0 0")
	if o.bundle != "" {
		line("a=group:BUNDLE %s", o.bundle)
	}
	line("a=ice-lite")
	line("a=msid-semantic: WMS")

	for _, m := range o.medias {
		codecs := array(caps[m.kind+"Codecs"])
		if len(codecs) == 0 {
			return "", fmt.Errorf("gateway reply: no %s codec", m.kind)
		}
		formats := make([]string, len(codecs))
		for i, c := range codecs {
			formats[i] = strconv.FormatInt(num(obj(c)["payloadType"]), 10)
		}
		line("m=%s 9 UDP/TLS/RTP/SAVPF %s", m.kind, strings.Join(formats, " "))
		line("c=IN IP4 127.0.0.1")
		line("a=rtcp:9 IN IP4 0.0.0.0")
		line("a=ice-ufrag:%s", str(ice["iceUfrag"]))
		line("a=ice-pwd:%s", str(ice["icePwd"]))
		line("a=fingerprint:%s", fingerprint)
		line("a=setup:active")
		line("a=mid:%s", m.mid)
		for i, v := range array(ice["candidates"]) {
			c := obj(v)
			line("a=candidate:%s 1 %s %d %s %d typ %s",
				cmp.Or(str(c["foundation"]), fmt.Sprintf("gateway%d", i)),
				cmp.Or(str(c["protocol"]), "udp"),
				cmp.Or(num(c["priority"]), 2103266323),
				str(c["ip"]), num(c["port"]),
				cmp.Or(str(c["type"]), "host"))
		}
		for _, v := range array(caps[m.kind+"Extensions"]) {
			for _, local := range m.extensions {
				if local["extensionName"] == obj(v)["extensionName"] {
					line("a=extmap:%d %s", num(local["entry"]), str(local["extensionName"]))
				}
			}
		}
		stream := streams[m.kind]
		ssrc := num(stream["ssrcId"])
		if ssrc != 0 {
			line("a=sendonly")
		} else {
			line("a=inactive")
		}
		line("a=rtcp-mux")
		line("a=rtcp-rsize")
		for _, v := range codecs {
			writeCodec(line, obj(v))
		}
		if ssrc != 0 {
			line("a=msid:lake lake-%s", m.kind)
			line("a=ssrc:%d cname:%s", ssrc, cmp.Or(str(stream["cname"]), "lake"))
			line("a=ssrc:%d msid:lake lake-%s", ssrc, m.kind)
		}
	}
	return sdp.String(), nil
}

func writeCodec(line func(string, ...any), codec object) {
	pt := num(codec["payloadType"])
	rtpMap := obj(codec["rtpMap"])
	name := fmt.Sprintf("%s/%d", str(rtpMap["encodingName"]), num(rtpMap["clockRate"]))
	if p := rtpMap["encodingParameters"]; p != nil && fmt.Sprint(p) != "" {
		name += "/" + fmt.Sprint(p)
	}
	line("a=rtpmap:%d %s", pt, name)
	for _, v := range array(codec["rtcpFeedbacks"]) {
		line("a=rtcp-fb:%s", strings.TrimSpace(fmt.Sprintf("%d %s %s", pt, str(obj(v)["type"]), str(obj(v)["parameter"]))))
	}
	params := obj(obj(codec["fmtp"])["parameters"])
	if len(params) == 0 {
		return
	}
	fields := make([]string, 0, len(params))
	for _, k := range slices.Sorted(maps.Keys(params)) {
		fields = append(fields, k+"="+fmt.Sprint(params[k]))
	}
	line("a=fmtp:%d %s", pt, strings.Join(fields, ";"))
}
