package camera

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

type mapConfig struct {
	URL, ClientDNS string
	Cameras        []mapBinding
	dir, serverDNS string
}

type mapBinding struct{ Name, Nickname string }

var dnsLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

func mapDNS(name string) bool {
	if len(name) > 253 || net.ParseIP(name) != nil {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// Require every field exactly once. Default struct decoding accepts
// case variants and silently lets a later destination replace an earlier one.
func mapObject(data []byte, fields map[string]any) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok || fields[key] == nil || dec.Decode(fields[key]) != nil {
			return false
		}
		delete(fields, key)
	}
	t, err := dec.Token()
	return err == nil && t == json.Delim('}') && len(fields) == 0 && dec.Decode(new(any)) == io.EOF
}

func loadMapExporter(path string) *mapExporter {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit || !utf8.Valid(data) {
		return nil
	}
	cfg := mapConfig{dir: filepath.Dir(path)}
	var entries []json.RawMessage
	if !mapObject(data, map[string]any{"url": &cfg.URL, "client_dns": &cfg.ClientDNS, "cameras": &entries}) || len(entries) == 0 || !mapDNS(cfg.ClientDNS) {
		return nil
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || !mapDNS(u.Hostname()) || strings.ContainsAny(cfg.URL, "?#") || strings.HasSuffix(u.Host, ":") {
		return nil
	}
	if u.Port() != "" {
		if port, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || port == 0 {
			return nil
		}
	}
	cfg.serverDNS = u.Hostname()
	aliases, names := map[string]bool{}, map[string]bool{}
	var largest []mapRow
	full := "000000000000"
	for _, entry := range entries {
		var b mapBinding
		if !mapObject(entry, map[string]any{"name": &b.Name, "nickname": &b.Nickname}) {
			return nil
		}
		normalized := (wyzeapi.CameraInfo{Nickname: b.Nickname}).NormalizedName()
		if strings.TrimSpace(b.Name) == "" || b.Name != strings.TrimSpace(b.Name) || normalized == "" || aliases[b.Name] || names[normalized] {
			return nil
		}
		aliases[b.Name], names[normalized] = true, true
		cfg.Cameras = append(cfg.Cameras, b)
		largest = append(largest, mapRow{Name: b.Name, MAC: &full})
	}
	if encoded, err := json.Marshal(largest); err != nil || len(encoded) > 1024 {
		return nil
	}
	return &mapExporter{config: cfg, changed: make(chan struct{}, 1)}
}
