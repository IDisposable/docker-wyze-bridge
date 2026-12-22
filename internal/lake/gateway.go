package lake

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// gatewayKey is the public key that Agora's web gateway takes media keys
// under.
const gatewayKey = "MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDCMnXAHkKIGAM+x4N22gCI+WyuSTM9ztkT3uYslTT2PuKmZfPzhH6kVdO7PTjGCOZnAsyb3oTtWat0KcxQ4jxvqQV+HvYl3iI1Yd4vl2c3qRMJPLtRDfNxa2Mcxgq7e9aEUibzdd0st+OJAy3tOj/Y0aVyxQiYDz3vqa6bP29adwIDAQAB"

// gatewayFlag marks the web gateway entry in the lookup reply.
const gatewayFlag = 4096

const lookupReplyLimit = 1 << 20

var lookupURLs = []string{
	"https://webrtc2-ap-web-1.agora.io/api/v2/transpond/webrtc?v=2",
	"https://webrtc2-ap-web-2.agora.io/api/v2/transpond/webrtc?v=2",
	"https://webrtc2-ap-web-3.agora.io/api/v2/transpond/webrtc?v=2",
}

var lookupClient = &http.Client{Timeout: 10 * time.Second}

// edge is one gateway server.
type edge struct {
	url         string
	fingerprint string
	lookup      object // the lookup reply, which the join message repeats
}

// findEdges asks Agora which gateway servers serve the channel.
func findEdges(ctx context.Context, s *wyzeapi.LakeSession) ([]edge, error) {
	var errs []error
	for _, url := range lookupURLs {
		edges, err := lookupEdges(ctx, url, s)
		if err == nil {
			return edges, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		errs = append(errs, err)
	}
	return nil, fmt.Errorf("gateway lookup: %w", errors.Join(errs...))
}

func lookupEdges(ctx context.Context, url string, s *wyzeapi.LakeSession) ([]edge, error) {
	req, err := newLookupRequest(ctx, url, s)
	if err != nil {
		return nil, err
	}
	resp, err := lookupClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var reply object
	if err := json.NewDecoder(io.LimitReader(resp.Body, lookupReplyLimit)).Decode(&reply); err != nil {
		return nil, err
	}
	edges, codes := parseEdges(reply)
	if len(edges) == 0 {
		return nil, fmt.Errorf("no gateway in the reply (codes %v)", codes)
	}
	return edges, nil
}

func newLookupRequest(ctx context.Context, url string, s *wyzeapi.LakeSession) (*http.Request, error) {
	now := time.Now()
	payload, err := json.Marshal(object{
		"appid":     s.AppID,
		"client_ts": now.UnixMilli(),
		"opid":      now.UnixNano() % 1e12,
		"sid":       newID(),
		"request_bodies": []any{object{
			"uri": 22,
			"buffer": object{
				"cname":       s.Channel,
				"detail":      object{"11": "CN,GLOBAL", "17": "1", "22": "CN,GLOBAL"},
				"key":         s.Token,
				"service_ids": []int{11, 26},
				"uid":         s.UID,
			},
		}},
	})
	if err != nil {
		return nil, err
	}

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="request"`},
		"Content-Type":        {"application/json"},
	})
	if err != nil {
		return nil, err
	}
	_, _ = part.Write(payload)
	if err := form.Close(); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	return req, nil
}

// parseEdges returns the gateway servers in a lookup reply, and the code of
// each entry.
func parseEdges(reply object) (edges []edge, codes []int64) {
	for _, v := range array(reply["response_body"]) {
		entry := obj(obj(v)["buffer"])
		codes = append(codes, num(entry["code"]))
		if num(entry["code"]) != 0 || num(entry["flag"]) != gatewayFlag {
			continue
		}

		detail := object{}
		maps.Copy(detail, obj(reply["detail"]))
		maps.Copy(detail, obj(entry["detail"]))
		// Detail 19 has the certificate fingerprints, in server order.
		fingerprints := strings.Split(str(detail["19"]), ";")

		lookup := object{
			"code": 0, "flag": gatewayFlag, "detail": detail,
			"server_ts": reply["enter_ts"], "opid": reply["opid"],
			"uid": entry["uid"], "cid": entry["cid"], "cname": entry["cname"],
			"cert": entry["cert"], "ticket": entry["cert"],
		}
		for i, v := range array(entry["edges_services"]) {
			server := obj(v)
			ip := net.ParseIP(str(server["ip"])).To4()
			port := num(server["port"])
			if ip == nil || port < 1 || port > 65535 {
				continue
			}
			e := edge{
				url:    fmt.Sprintf("wss://%s.edge.agora.io:%d", strings.ReplaceAll(ip.String(), ".", "-"), port),
				lookup: lookup,
			}
			if i < len(fingerprints) {
				e.fingerprint = strings.TrimSpace(fingerprints[i])
				if e.fingerprint != "" && !strings.Contains(e.fingerprint, " ") {
					e.fingerprint = "sha-256 " + e.fingerprint
				}
			}
			edges = append(edges, e)
		}
	}
	return edges, codes
}

// wrapKey encrypts the media key for the gateway.
func wrapKey(key string) (string, error) {
	der, err := base64.StdEncoding.DecodeString(gatewayKey)
	if err != nil {
		return "", err
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return "", err
	}
	rsaKey, ok := pub.(*rsa.PublicKey)
	if !ok {
		return "", errors.New("gateway key is not RSA")
	}
	wrapped, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, rsaKey, []byte(key), nil)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(wrapped), nil
}
