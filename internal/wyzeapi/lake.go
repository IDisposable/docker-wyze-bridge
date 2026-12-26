package wyzeapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
)

// Lake is Wyze's live view over Agora RTC. These calls get the channel, the
// token and the media key that a receiver needs to join a camera's channel.
// DOCS/LAKE_RESEARCH.md has the protocol.

const (
	// lakeAppID and lakeSigningSecret identify Wyze's public web client.
	lakeAppID         = "strv_e7f78e9e7738dc50"
	lakeSigningSecret = "gbJojEBViLklgwyyDikx5ztSvKBXI5oU"

	// The web client sends a different version to each service.
	lakeStreamsAppInfo = "wyze_web_2.3.1"
	lakeConnectAppInfo = "wyze_web_3.3.5"

	lakeProvider = "lake"

	// lakeLiveMode is the mode the web client sends for live view.
	lakeLiveMode = 3
	// lakeEncryptionMode is Agora's aes-128-gcm2.
	lakeEncryptionMode = 7

	lakeDefaultResolution = "2k"

	// LakeTokenLifetime is the lifetime asked for each Agora token.
	LakeTokenLifetime = time.Hour
)

// LakeSession is what one receiver needs to join a camera's Agora channel.
// It holds secrets: do not log it.
type LakeSession struct {
	AppID   string
	Channel string
	Token   string
	UID     int    // the receiver's Agora uid
	UserID  string // the Wyze account
	Key     string // media key, 32 characters
	Salt    []byte // media salt, 32 bytes

	Resolution string // camera::resolution value of the top resolution
	Codec      string // video codec of the channel, h264 or h265
	Sealed     bool   // the camera takes encrypted data stream commands only
	Audio      bool   // the receiver wants the camera's audio; set by the caller
	AudioUID   int    // the Agora uid of the camera's audio; 0 is the video's
}

// GetLakeSession makes a Lake session for a camera.
func (c *Client) GetLakeSession(ctx context.Context, mac, model string) (*LakeSession, error) {
	spec := ModelSpecFor(model)
	uid := 10000 + rand.IntN(90000)

	var session *LakeSession
	_, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		s, err := c.lakeSession(ctx, auth, mac, model, uid, spec.LakeWakeup)
		session = s
		return nil, err
	})
	if err != nil {
		return nil, fmt.Errorf("lake: %w", err)
	}

	session.Resolution = spec.LakeResolution
	if session.Resolution == "" {
		session.Resolution = lakeDefaultResolution
	}
	session.Codec = cmp.Or(spec.LakeCodec, "h265")
	session.Sealed = spec.LakeSealed
	session.AudioUID = spec.LakeAudioUID
	return session, nil
}

func (c *Client) lakeSession(ctx context.Context, auth *AuthState, mac, model string, uid int, wakeup bool) (*LakeSession, error) {
	userID := auth.UserID
	if userID == "" {
		userID = tokenUserID(auth.AccessToken)
	}
	if userID == "" {
		return nil, errors.New("no Wyze user id")
	}

	resp, err := c.lakePost(ctx, auth, "/v4/camera/get-streams", lakeStreamsAppInfo, map[string]any{
		"device_list": []any{map[string]any{
			"device_id":    mac,
			"device_model": model,
			"provider":     lakeProvider,
			"parameters":   map[string]any{"use_trickle": true},
		}},
	})
	if err != nil {
		return nil, err
	}
	params, err := lakeStreamParams(resp)
	if err != nil {
		return nil, err
	}
	session := &LakeSession{Channel: getString(params, "channel"), UserID: userID}
	if session.Key, err = decryptLakeSecret(getString(params, "encryption_key"), auth.AccessToken); err != nil {
		return nil, fmt.Errorf("media key: %w", err)
	}
	salt, err := decryptLakeSecret(getString(params, "encryption_salt"), auth.AccessToken)
	if err != nil {
		return nil, fmt.Errorf("media salt: %w", err)
	}
	if session.Salt, err = base64.StdEncoding.DecodeString(salt); err != nil || len(session.Salt) != 32 {
		return nil, errors.New("media salt is not 32 bytes of base64")
	}

	if wakeup {
		_, err = c.lakePost(ctx, auth, "/v4/device/wakeup", lakeConnectAppInfo, map[string]any{
			"device_id":    mac,
			"device_model": model,
			"params":       map[string]any{"mode": lakeLiveMode, "user_id": userID, "rtc_client_uid": uid},
		})
		if isAccessTokenExpired(err) {
			return nil, err
		}
		if err != nil {
			// The camera can be awake already.
			c.log.Warn().Err(err).Str("mac", mac).Msg("lake: camera wakeup failed")
		}
	}

	resp, err = c.lakePost(ctx, auth, "/v4/wcsa/create-connection", lakeConnectAppInfo, map[string]any{
		"device_id":    mac,
		"device_model": model,
		"mode":         lakeLiveMode,
		"uid":          uid,
		"expire_time":  int(LakeTokenLifetime.Seconds()),
		"resolution":   2,
	})
	if err != nil {
		return nil, err
	}
	conn, _ := resp["data"].(map[string]any)
	session.AppID = getString(conn, "app_id")
	session.Token = getString(conn, "rtc_token")
	session.UID = getInt(conn, "uid")
	if session.UID == 0 {
		session.UID = uid
	}
	if session.AppID == "" || session.Token == "" || session.Channel == "" || session.Key == "" {
		return nil, errors.New("incomplete session in the Wyze reply")
	}
	return session, nil
}

// RenewLakeToken gets a new Agora token for a session's uid.
func (c *Client) RenewLakeToken(ctx context.Context, mac, model string, uid int) (string, error) {
	resp, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		return c.lakePost(ctx, auth, "/v4/wcsa/renew-token", lakeConnectAppInfo, map[string]any{
			"device_id":    mac,
			"device_model": model,
			"uid":          uid,
			"expire_time":  int(LakeTokenLifetime.Seconds()),
		})
	})
	if err != nil {
		return "", fmt.Errorf("lake: renew token: %w", err)
	}
	data, _ := resp["data"].(map[string]any)
	token := getString(data, "rtc_token")
	if token == "" {
		return "", errors.New("lake: renew token: no token in the Wyze reply")
	}
	return token, nil
}

// lakeStreamParams returns the params of the one stream in a get-streams
// reply.
func lakeStreamParams(resp map[string]any) (map[string]any, error) {
	list, _ := resp["data"].([]any)
	if len(list) == 0 {
		return nil, errors.New("get-streams: no stream for the camera")
	}
	stream, _ := list[0].(map[string]any)
	if p := getString(stream, "provider"); p != lakeProvider {
		return nil, fmt.Errorf("get-streams: provider %q, not lake", p)
	}
	// A sleeping battery camera reports iot-state 0, so only iot-power
	// says that the camera is off.
	property, _ := stream["property"].(map[string]any)
	if on := optBool(property["iot-device::iot-power"]); on != nil && !*on {
		return nil, errors.New("the camera is off; turn it on first")
	}
	params, _ := stream["params"].(map[string]any)
	if mode := getInt(params, "encryption_mode"); mode != lakeEncryptionMode {
		return nil, fmt.Errorf("get-streams: encryption mode %d is not supported", mode)
	}
	return params, nil
}

// lakePost sends one signed web client request and returns the whole reply.
// It does not log the bodies, which hold the token and the media key.
func (c *Client) lakePost(ctx context.Context, auth *AuthState, path, appInfo string, payload map[string]any) (map[string]any, error) {
	nonce := time.Now().UnixMilli()
	payload["nonce"] = nonce
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	url := c.NewWyzeURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for k, v := range map[string]string{
		"Content-Type":  "application/json",
		"appid":         lakeAppID,
		"appinfo":       appInfo,
		"access_token":  auth.AccessToken,
		"Authorization": auth.AccessToken,
		"requestid":     md5HexOf(md5HexOf(fmt.Sprint(nonce))),
		"signature2":    signLakeBody(auth.AccessToken, body),
		"User-Agent":    "Mozilla/5.0",
		"Origin":        "https://my.wyze.com",
		"Referer":       "https://my.wyze.com/",
	} {
		req.Header.Set(k, v)
	}

	start := time.Now()
	resp, err := c.send(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer resp.Body.Close()

	var result map[string]any
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result)
	code := fmt.Sprint(result["code"])
	failed := err != nil || resp.StatusCode != http.StatusOK || code != "1"
	if c.metrics != nil {
		c.metrics.record(url, resp.StatusCode, time.Since(start), failed)
	}
	switch {
	case err == nil && result["code"] != nil && code != "1":
		return nil, &WyzeAPIError{Code: code, Message: getString(result, "msg"), Method: http.MethodPost, Path: path}
	case failed:
		return nil, fmt.Errorf("%s: HTTP %d with no usable reply", path, resp.StatusCode)
	}
	return result, nil
}

// tokenUserID reads the user_id claim of an access token.
func tokenUserID(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var claims struct {
		UserID string `json:"user_id"`
	}
	_ = json.Unmarshal(raw, &claims)
	return claims.UserID
}

// decryptLakeSecret decrypts a base64 XXTEA value in the xxtea-js layout: the
// last word of the plaintext is its length. The key is the first 16 bytes of
// the access token.
func decryptLakeSecret(encoded, token string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("not base64")
	}
	if len(raw) < 8 || len(raw)%4 != 0 {
		return "", fmt.Errorf("bad length %d", len(raw))
	}

	var key [16]byte
	copy(key[:], token)
	var k [4]uint32
	for i := range k {
		k[i] = binary.LittleEndian.Uint32(key[i*4:])
	}
	v := make([]uint32, len(raw)/4)
	for i := range v {
		v[i] = binary.LittleEndian.Uint32(raw[i*4:])
	}

	xxteaDecrypt(v, k)

	size := int(v[len(v)-1])
	if size > len(raw)-4 || size < len(raw)-7 {
		return "", errors.New("wrong key")
	}
	for i := range v {
		binary.LittleEndian.PutUint32(raw[i*4:], v[i])
	}
	return string(raw[:size]), nil
}

const xxteaDelta uint32 = 0x9e3779b9

// xxteaDecrypt decrypts v, of two words or more, in place.
func xxteaDecrypt(v []uint32, k [4]uint32) {
	n := len(v)
	y := v[0]
	for sum := uint32(6+52/n) * xxteaDelta; sum != 0; sum -= xxteaDelta {
		e := sum >> 2 & 3
		for p := n - 1; p >= 0; p-- {
			z := v[(p+n-1)%n]
			v[p] -= xxteaMix(sum, y, z, k[uint32(p)&3^e])
			y = v[p]
		}
	}
}

func xxteaMix(sum, y, z, k uint32) uint32 {
	return ((z>>5 ^ y<<2) + (y>>3 ^ z<<4)) ^ ((sum ^ y) + (k ^ z))
}
