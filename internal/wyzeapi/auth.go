package wyzeapi

import (
	"crypto/hmac"
	"crypto/md5"
	cryptoRand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// Default Wyze API base URLs (production).
const (
	DefaultAuthAPI  = "https://auth-prod.api.wyze.com"
	DefaultWyzeAPI  = "https://api.wyzecam.com/app"
	DefaultCloudAPI = "https://app-core.cloud.wyze.com/app"
	// DefaultNewWyzeAPI is the "v4" app host used for modern endpoints
	// like /v4/camera/get_streams which mints KVS/WebRTC signaling URLs
	// per camera. Distinct from DefaultWyzeAPI (legacy v2 host) and
	// DefaultCloudAPI (app-core host used for /v4/device/get_event_list).
	DefaultNewWyzeAPI = "https://app.wyzecam.com/app"

	appVersion = "3.6.5.5"
	iosVersion = "17.7.2"

	scaleUserAgent = "Wyze/" + appVersion + " (iPhone; iOS " + iosVersion + "; Scale/3.00)"
	wyzeAppAPIKey  = "WMXHYf79Nr5gIlt3r0r7p9Tcw5bvs6BB4U8O8nGJ"
)

// Endpoint-specific sc/sv values for Wyze API.
var scSV = map[string][2]string{
	"default":         {"9f275790cab94a72bd206c8876429f3c", "e1fe392906d54888a9b99b88de4162d7"},
	"run_action":      {"01dd431d098546f9baf5233724fa2ee2", "2c0edc06d4c5465b8c55af207144f0d9"},
	"get_device_Info": {"01dd431d098546f9baf5233724fa2ee2", "0bc2c3bedf6c4be688754c9ad42bbf2e"},
	"get_event_list":  {"9f275790cab94a72bd206c8876429f3c", "782ced6909a44d92a1f70d582bbe88be"},
	"set_device_Info": {"01dd431d098546f9baf5233724fa2ee2", "e8e1db44128f4e31a2047a8f5f80b2bd"},
	// get_property_list: the pair wyzeapy base_service.py sends.
	"get_property_list": {"9f275790cab94a72bd206c8876429f3c", "9d74946e652647e9b6c9d59326aef104"},
}

// Known app_id → secret mappings.
var appKeys = map[string]string{
	"9319141212m2ik": "wyze_app_secret_key_132",
}

// Credentials holds the Wyze account credentials needed for login.
type Credentials struct {
	Email    string
	Password string // plain or "md5:"-prefixed triple-hash
	APIID    string
	APIKey   string
	TOTPKey  string
}

// IsSet returns true if all required credentials are present.
func (c Credentials) IsSet() bool {
	return c.Email != "" && c.Password != "" && c.APIID != "" && c.APIKey != ""
}

// AuthState holds the current authentication tokens.
type AuthState struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	UserID       string    `json:"user_id"`
	PhoneID      string    `json:"phone_id"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// WyzeAccount holds user profile information.
type WyzeAccount struct {
	PhoneID    string `json:"phone_id"`
	Email      string `json:"email"`
	Nickname   string `json:"nickname"`
	UserCode   string `json:"user_code"`
	OpenUserID string `json:"open_user_id"`
	Logo       string `json:"logo"`
}

// Client is the Wyze API client.
type Client struct {
	log        zerolog.Logger
	httpClient *http.Client
	creds      Credentials
	// auth is replaced, never changed in place, so a snapshot from
	// Auth() stays consistent. authMu guards the pointer only and is
	// never held across an HTTP call.
	auth      *AuthState
	authMu    sync.RWMutex
	reloginMu sync.Mutex // serializes login, refresh, and forced re-login
	pause     loginPause // guarded by reloginMu
	limits    rateLimits
	refused   refusedProps
	// garageMoved is the time of the last door trigger by MAC. garageMu is
	// held across the state read and the trigger.
	garageMoved map[string]time.Time
	garageMu    sync.Mutex
	bridgeVer   string
	// warnedMissingP2P holds the devices already logged at warn as
	// missing P2P params, so the periodic discovery logs them at debug.
	warnedMissingP2P map[string]bool
	missingP2PMu     sync.Mutex
	metrics          *apiMetrics
	onAuthFailure    func(error) // optional; fires when EnsureAuth exhausts retries
	onAuthRecover    func()      // optional; fires when EnsureAuth succeeds after a prior failure
	AuthURL          string      // base URL for auth endpoints (default: DefaultAuthAPI)
	WyzeURL          string      // base URL for wyze app endpoints (default: DefaultWyzeAPI)
	CloudURL         string      // base URL for cloud endpoints (default: DefaultCloudAPI)
	NewWyzeURL       string      // base URL for "v4" app endpoints incl. get_streams (default: DefaultNewWyzeAPI)
	DeviceMgmtURL    string      // base URL for the devicemgmt service (default: DefaultDeviceMgmtAPI)
	ToggleURL        string      // base URL for the settings toggles (default: DefaultToggleAPI)
}

// SetAuthObserver attaches callbacks for auth lifecycle events.
// Either may be nil.
func (c *Client) SetAuthObserver(onFailure func(error), onRecover func()) {
	c.onAuthFailure = onFailure
	c.onAuthRecover = onRecover
}

// NewClient creates a new Wyze API client.
func NewClient(creds Credentials, bridgeVersion string, log zerolog.Logger) *Client {
	return &Client{
		log:        log,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		creds:      creds,
		bridgeVer:  bridgeVersion,
		metrics:    newAPIMetrics(),
		AuthURL:    DefaultAuthAPI,
		WyzeURL:    DefaultWyzeAPI,
		CloudURL:   DefaultCloudAPI,
		NewWyzeURL: DefaultNewWyzeAPI,

		DeviceMgmtURL: DefaultDeviceMgmtAPI,
		ToggleURL:     DefaultToggleAPI,
	}
}

// Auth returns a copy of the current auth state (may be nil).
func (c *Client) Auth() *AuthState {
	c.authMu.RLock()
	defer c.authMu.RUnlock()
	if c.auth == nil {
		return nil
	}
	cp := *c.auth
	return &cp
}

// SetAuth sets the auth state (e.g., restored from state file).
func (c *Client) SetAuth(auth *AuthState) {
	if auth != nil {
		cp := *auth
		auth = &cp
	}
	c.authMu.Lock()
	c.auth = auth
	c.authMu.Unlock()
}

// Login authenticates with the Wyze API.
func (c *Client) Login() (*AuthState, error) {
	c.log.Info().Msg("logging in to Wyze API")

	headers := c.loginHeaders()
	body := map[string]any{
		"email":    strings.TrimSpace(c.creds.Email),
		"password": hashPassword(c.creds.Password),
	}

	resp, err := c.postJSON(c.AuthURL+"/api/user/login", headers, body)
	if err != nil {
		return nil, fmt.Errorf("login: %w", err)
	}

	auth := &AuthState{
		PhoneID: headers["phone-id"],
	}
	if at, ok := resp["access_token"].(string); ok {
		auth.AccessToken = at
	}
	if rt, ok := resp["refresh_token"].(string); ok {
		auth.RefreshToken = rt
	}
	if uid, ok := resp["user_id"].(string); ok {
		auth.UserID = uid
	}

	// Check for MFA requirement
	if auth.AccessToken == "" {
		mfaOpts, _ := resp["mfa_options"].([]any)
		if len(mfaOpts) > 0 && c.creds.TOTPKey != "" {
			c.log.Info().Msg("MFA required, attempting TOTP verification")
			mfaDetails, _ := resp["mfa_details"].(map[string]any)
			return c.completeMFA(auth, mfaDetails)
		}
		if len(mfaOpts) > 0 {
			return nil, fmt.Errorf("MFA required but no TOTP key configured — set WYZE_TOTP_KEY env var")
		}
	}

	// Token usually valid for ~24h; we'll refresh at ExpiresAt - 5min
	auth.ExpiresAt = time.Now().Add(23 * time.Hour)

	c.SetAuth(auth)
	c.log.Info().Msg("login successful")
	return c.Auth(), nil
}

// completeMFA completes MFA login using TOTP.
func (c *Client) completeMFA(auth *AuthState, mfaDetails map[string]any) (*AuthState, error) {
	totpCode, err := generateTOTP(c.creds.TOTPKey)
	if err != nil {
		return nil, fmt.Errorf("generate TOTP: %w", err)
	}

	appID := ""
	if mfaDetails != nil {
		appID, _ = mfaDetails["totp_apps"].(string)
		if appID == "" {
			appID, _ = mfaDetails["app_id"].(string)
		}
	}

	body := map[string]any{
		"email":             strings.TrimSpace(c.creds.Email),
		"password":          hashPassword(c.creds.Password),
		"mfa_type":          "TotpVerificationCode",
		"verification_id":   appID,
		"verification_code": totpCode,
	}

	headers := map[string]string{
		"X-API-Key":  wyzeAppAPIKey,
		"phone-id":   auth.PhoneID,
		"user-agent": "wyze_ios_" + appVersion,
	}

	resp, err := c.postJSON(c.AuthURL+"/user/login", headers, body)
	if err != nil {
		return nil, fmt.Errorf("mfa login: %w", err)
	}

	if at, ok := resp["access_token"].(string); ok {
		auth.AccessToken = at
	}
	if rt, ok := resp["refresh_token"].(string); ok {
		auth.RefreshToken = rt
	}
	if uid, ok := resp["user_id"].(string); ok {
		auth.UserID = uid
	}

	auth.ExpiresAt = time.Now().Add(23 * time.Hour)
	c.SetAuth(auth)
	c.log.Info().Msg("MFA login successful")
	return c.Auth(), nil
}

// RefreshToken refreshes the access token.
func (c *Client) RefreshToken() (*AuthState, error) {
	auth := c.Auth()
	if auth == nil {
		return nil, fmt.Errorf("no auth state to refresh")
	}

	c.log.Info().Msg("refreshing access token")

	payload := authenticatedPayload(auth, "default")
	payload["refresh_token"] = auth.RefreshToken

	resp, err := c.postJSON(c.WyzeURL+"/user/refresh_token", c.defaultHeaders(), payload)
	if err != nil {
		return nil, fmt.Errorf("refresh_token: %w", err)
	}

	at, _ := resp["access_token"].(string)
	if at == "" {
		return nil, fmt.Errorf("refresh_token: no access_token in response")
	}
	auth.AccessToken = at
	if rt, _ := resp["refresh_token"].(string); rt != "" {
		auth.RefreshToken = rt
	}
	auth.ExpiresAt = time.Now().Add(23 * time.Hour)

	c.SetAuth(auth)
	c.log.Info().Msg("token refreshed")
	return c.Auth(), nil
}

// NeedsRefresh returns true if the token should be refreshed.
func (c *Client) NeedsRefresh() bool {
	auth := c.Auth()
	if auth == nil {
		return true
	}
	return time.Now().After(auth.ExpiresAt.Add(-5 * time.Minute))
}

// EnsureAuth ensures we have a valid token, refreshing if needed.
// Fires the auth observer on failure / recovery.
func (c *Client) EnsureAuth() error {
	c.reloginMu.Lock()
	defer c.reloginMu.Unlock()
	return c.ensureAuthLocked()
}

func (c *Client) ensureAuthLocked() error {
	auth := c.Auth()
	if auth != nil && !c.NeedsRefresh() {
		return nil
	}
	if err := c.pause.check(time.Now()); err != nil {
		return err
	}
	if auth == nil || auth.RefreshToken == "" {
		c.log.Debug().Msg("no refresh token, initiating login")
		_, err := c.Login()
		return c.loginDone("login", err)
	}
	c.log.Debug().Time("expires_at", auth.ExpiresAt).Msg("token nearing expiry, refreshing")
	_, err := c.RefreshToken()
	if _, limited := errors.AsType[*RateLimitError](err); limited {
		// A login goes to the same rate limit.
		return c.loginDone("token refresh", err)
	}
	if err != nil {
		// Login keeps the phone id of the current state, so the
		// next login stays the same device.
		c.log.Warn().Err(err).Msg("token refresh failed, re-logging in")
		_, err = c.Login()
	}
	return c.loginDone("token refresh and login", err)
}

// loginDone records the result of a login or refresh: a failure pauses the
// next attempt and fires the auth observer. It returns err. The caller
// holds reloginMu.
func (c *Client) loginDone(what string, err error) error {
	if err == nil {
		c.pause = loginPause{}
		c.notifyAuthRecover()
		return nil
	}
	if wait := c.pause.failed(time.Now(), err); wait > 0 {
		c.log.Warn().Err(err).Int("failures", c.pause.fails).Dur("wait", wait).
			Time("next_attempt", c.pause.until).Msg("Wyze login failed; waiting before the next attempt")
	}
	c.notifyAuthFailure(fmt.Errorf("%s: %w", what, err))
	return err
}

// forceRelogin drops a token Wyze has rejected and logs in again.
// staleToken is the access token that just failed. If another caller
// already replaced it, this returns nil and the caller retries.
func (c *Client) forceRelogin(staleToken string) error {
	c.reloginMu.Lock()
	defer c.reloginMu.Unlock()
	auth := c.Auth()
	if auth != nil && auth.AccessToken != "" && auth.AccessToken != staleToken {
		return nil
	}
	phoneID := ""
	if auth != nil {
		phoneID = auth.PhoneID
	}
	err := c.pause.check(time.Now())
	if err == nil {
		// Login keeps the phone id of the current state, so the next
		// login stays the same device.
		_, err = c.Login()
		err = c.loginDone("re-login after expired access token", err)
	}
	if err != nil {
		c.SetAuth(&AuthState{PhoneID: phoneID, ExpiresAt: time.Now().Add(-time.Hour)})
	}
	return err
}

func (c *Client) notifyAuthFailure(err error) {
	if c.onAuthFailure != nil {
		c.onAuthFailure(err)
	}
}

func (c *Client) notifyAuthRecover() {
	if c.onAuthRecover != nil {
		c.onAuthRecover()
	}
}

// GetUserInfo retrieves the authenticated user's profile.
func (c *Client) GetUserInfo() (*WyzeAccount, error) {
	var phoneID string
	resp, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		phoneID = auth.PhoneID
		return c.postJSON(c.WyzeURL+"/user/get_user_info", c.defaultHeaders(), authenticatedPayload(auth, "default"))
	})
	if err != nil {
		return nil, fmt.Errorf("get_user_info: %w", err)
	}

	account := &WyzeAccount{
		PhoneID: phoneID,
	}
	if v, ok := resp["email"].(string); ok {
		account.Email = v
	}
	if v, ok := resp["nickname"].(string); ok {
		account.Nickname = v
	}
	if v, ok := resp["user_code"].(string); ok {
		account.UserCode = v
	}
	if v, ok := resp["open_user_id"].(string); ok {
		account.OpenUserID = v
	}
	if v, ok := resp["logo"].(string); ok {
		account.Logo = v
	}

	return account, nil
}

// loginHeaders returns headers for the login endpoint specifically.
func (c *Client) loginHeaders() map[string]string {
	var phoneID string
	if auth := c.Auth(); auth != nil {
		phoneID = auth.PhoneID
	}
	if phoneID == "" {
		phoneID = generatePhoneID()
	}
	return map[string]string{
		"apikey":     c.creds.APIKey,
		"keyid":      c.creds.APIID,
		"user-agent": fmt.Sprintf("docker-wyze-bridge/%s", c.bridgeVer),
		"phone-id":   phoneID,
	}
}

// defaultHeaders returns standard headers for authenticated API calls.
func (c *Client) defaultHeaders() map[string]string {
	return map[string]string{
		"user-agent": scaleUserAgent,
		"appversion": appVersion,
		"env":        "prod",
	}
}

// authenticatedPayload returns the standard payload fields for authenticated endpoints.
func authenticatedPayload(auth *AuthState, endpoint string) map[string]any {
	sv := scSV["default"]
	if v, ok := scSV[endpoint]; ok {
		sv = v
	}
	return map[string]any{
		"sc":                sv[0],
		"sv":                sv[1],
		"app_ver":           "com.hualai.WyzeCam___" + appVersion,
		"app_version":       appVersion,
		"app_name":          "com.hualai.WyzeCam",
		"phone_system_type": 1,
		"ts":                time.Now().UnixMilli(),
		"access_token":      auth.AccessToken,
		"phone_id":          auth.PhoneID,
	}
}

// signPayloadHeaders returns headers with HMAC signature for v4 API calls.
func signPayloadHeaders(auth *AuthState, appID string, payload string) map[string]string {
	return map[string]string{
		"content-type": "application/json",
		"phoneid":      auth.PhoneID,
		"user-agent":   "wyze_ios_" + appVersion,
		"appinfo":      "wyze_ios_" + appVersion,
		"appversion":   appVersion,
		"access_token": auth.AccessToken,
		"appid":        appID,
		"env":          "prod",
		"signature2":   signMsg(appID, payload, auth.AccessToken),
	}
}

// hashPassword performs triple MD5 hashing of the password.
// Supports "md5:" or "hashed:" prefix to skip hashing.
func hashPassword(password string) string {
	password = strings.TrimSpace(password)
	for _, prefix := range []string{"hashed:", "md5:"} {
		if strings.HasPrefix(strings.ToLower(password), prefix) {
			return password[len(prefix):]
		}
	}
	encoded := password
	for range 3 {
		h := md5.Sum([]byte(encoded))
		encoded = hex.EncodeToString(h[:])
	}
	return encoded
}

// signMsg computes the HMAC-MD5 signature used by Wyze API v4.
//
//	key = MD5(token + secret)
//	sig = HMAC-MD5(key, msg)
func signMsg(appID, msg, token string) string {
	secret := os.Getenv(appID)
	if secret == "" {
		if s, ok := appKeys[appID]; ok {
			secret = s
		} else {
			secret = appID
		}
	}
	keySource := token + secret
	keyHash := md5.Sum([]byte(keySource))
	key := []byte(hex.EncodeToString(keyHash[:]))

	mac := hmac.New(md5.New, key)
	mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}

// sortDict produces a deterministic JSON string with sorted keys.
func sortDict(payload map[string]any) string {
	// Collect keys and sort
	keys := make([]string, 0, len(payload))
	for k := range payload {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	// Build JSON manually to match Python's separators=(",", ":")
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		vb, _ := json.Marshal(payload[k])
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.String()
}

func generatePhoneID() string {
	b := make([]byte, 16)
	cryptoRand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40 // Version 4
	b[8] = (b[8] & 0x3f) | 0x80 // Variant 10
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
