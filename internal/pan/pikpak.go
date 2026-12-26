package pan

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"zhangping/internal/catalog"
)

const (
	pikpakAPIBase             = "https://api-drive.mypikpak.com"
	pikpakUserBase            = "https://user.mypikpak.com"
	pikpakNonMediaMaxBytes    = 100 * 1024 * 1024
	pikpakCDNRefreshMargin    = 5 * time.Minute
	pikpakCaptchaTTL          = 280 * time.Second
	pikpakMaxFolders          = 10000
	pikpakMaxEntries          = 20000
	pikpakMaxScanDepth        = 24
	pikpakMaxPagesPerFolder   = 100
	pikpakPageLimit           = 100
	pikpakFolderThrottle      = 300 * time.Millisecond
	pikpakRequestTimeout      = 30 * time.Second
	pikpakBrowserUserAgent    = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120 Safari/537.36"
	pikpakCDNReferer          = "https://mypikpak.com/"
	pikpakAuthRequiredMessage = "PikPak 登录已失效，请重新在网盘授权区或分享助手窗口登录"
)

// PikPakClientOptions lets tests point the native client at a mock server and
// supply fixed credentials. Zero values use the real PikPak endpoints and the
// process-wide saved credentials.
type PikPakClientOptions struct {
	Credentials *Credentials
	APIBase     string
	UserBase    string
	HTTPClient  *http.Client
	DeviceID    string
	NoThrottle  bool
	Now         func() time.Time
	Sleep       func(context.Context, time.Duration) error
}

type pikpakProfile struct {
	Name          string
	ClientID      string
	ClientSecret  string
	ClientVersion string
	PackageName   string
	Salts         []string
}

// PikPak client profiles kept as protocol facts: the API rotates its captcha
// salt list from time to time, so we probe in order and lock the first one the
// server accepts. android-1.53.2 -> web-2.0.0 -> android-1.47.1.
var pikpakProfiles = []pikpakProfile{
	{
		Name:          "android-1.53.2",
		ClientID:      "YNxT9w7GMdWvEOKa",
		ClientSecret:  "dbw2OtmVEeuUvIptb1Coyg",
		ClientVersion: "1.53.2",
		PackageName:   "com.pikcloud.pikpak",
		Salts: []string{
			"SOP04dGzk0TNO7t7t9ekDbAmx+eq0OI1ovEx",
			"nVBjhYiND4hZ2NCGyV5beamIr7k6ifAsAbl",
			"Ddjpt5B/Cit6EDq2a6cXgxY9lkEIOw4yC1GDF28KrA",
			"VVCogcmSNIVvgV6U+AochorydiSymi68YVNGiz",
			"u5ujk5sM62gpJOsB/1Gu/zsfgfZO",
			"dXYIiBOAHZgzSruaQ2Nhrqc2im",
			"z5jUTBSIpBN9g4qSJGlidNAutX6",
			"KJE2oveZ34du/g1tiimm",
		},
	},
	{
		Name:          "web-2.0.0",
		ClientID:      "YUMx5nI8ZU8Ap8pm",
		ClientSecret:  "dbw2OtmVEeuUvIptb1Coyg",
		ClientVersion: "2.0.0",
		PackageName:   "mypikpak.com",
		Salts: []string{
			"C9qPpZLN8ucRTaTiUMWYS9cQvWOE",
			"+r6CQVxjzJV6LCV",
			"F",
			"pFJRC",
			"9WXYIDGrwTCz2OiVlgZa90qpECPD6olt",
			"/750aCr4lm/Sly/c",
			"RB+DT/gZCrbV",
			"",
			"CyLsf7hdkIRxRm215hl",
			"7xHvLi2tOYP0Y92b",
			"ZGTXXxu8E/MIWaEDB+Sm/",
			"1UI3",
			"E7fP5Pfijd+7K+t6Tg/NhuLq0eEUVChpJSkrKxpO",
			"ihtqpG6FMt65+Xk+tWUH2",
			"NhXXU9rg4XXdzo7u5o",
		},
	},
	{
		Name:          "android-1.47.1",
		ClientID:      "YNxT9w7GMdWvEOKa",
		ClientSecret:  "dbw2OtmVEeuUvIptb1Coyg",
		ClientVersion: "1.47.1",
		PackageName:   "com.pikcloud.pikpak",
		Salts: []string{
			"Gez0T9ijiI9WCeTsKSg3SMlx",
			"zQdbalsolyb1R/",
			"ftOjr52zt51JD68C3s",
			"yeOBMH0JkbQdEFNNwQ0RI9T3wU/v",
			"BRJrQZiTQ65WtMvwO",
			"je8fqxKPdQVJiy1DM6Bc9Nb1",
			"niV",
			"9hFCW2R1",
			"sHKHpe2i96",
			"p7c5E6AcXQ/IJUuAEC9W6",
			"",
			"aRv9hjc9P+Pbn+u3krN6",
			"BzStcgE8qVdqjEH16l4",
			"SqgeZvL5j9zoHP95xWHt",
			"zVof5yaJkPe3VFpadPof",
		},
	},
}

var pikpakMediaExts = map[string]bool{
	"3gp": true, "asf": true, "avi": true, "av1": true, "flac": true, "flv": true,
	"gif": true, "heic": true, "heif": true, "jpeg": true, "jpg": true, "m2ts": true,
	"m4a": true, "m4v": true, "mkv": true, "mov": true, "mp3": true, "mp4": true,
	"mpeg": true, "mpg": true, "ogg": true, "opus": true, "png": true, "rm": true,
	"rmvb": true, "ts": true, "webm": true, "webp": true, "wmv": true, "wav": true,
}

type pikpakCaptchaEntry struct {
	token    string
	expireAt time.Time
}

// PikPakClient is the native PikPak share client used by 幕光匣. It obtains
// temporary signed CDN links directly from PikPak official endpoints; no
// browser extension, external script manager or download helper is invoked.
type PikPakClient struct {
	httpClient *http.Client
	apiBase    string
	userBase   string
	custom     *Credentials
	deviceID   string
	noThrottle bool
	nowFn      func() time.Time
	sleepFn    func(context.Context, time.Duration) error

	mu           sync.Mutex
	captcha      map[string]pikpakCaptchaEntry
	authRejected string
}

var (
	pikpakSharedOnce sync.Once
	pikpakShared     *PikPakClient
	// PikPakClientHook is called after a client is created in tests or by the app.
	pikpakErrPasscode = regexp.MustCompile(`(?i)(pass.?code|password|extract.?code|提取码)`)
	pikpakErrExpired  = regexp.MustCompile(`(?i)(not[_\s.-]?found|expired|deleted|cancel|不存在|失效|过期|取消)`)
)

func sharedPikPakClient() *PikPakClient {
	pikpakSharedOnce.Do(func() {
		pikpakShared = NewPikPakClient(PikPakClientOptions{})
	})
	return pikpakShared
}

// NewPikPakClient builds a native PikPak client. Callers normally use the
// process-wide client via OpenPikPakShare; tests inject a mock HTTP base.
func NewPikPakClient(opts PikPakClientOptions) *PikPakClient {
	c := &PikPakClient{
		httpClient: opts.HTTPClient,
		apiBase:    strings.TrimRight(firstNonEmpty(opts.APIBase, pikpakAPIBase), "/"),
		userBase:   strings.TrimRight(firstNonEmpty(opts.UserBase, pikpakUserBase), "/"),
		custom:     opts.Credentials,
		deviceID:   strings.TrimSpace(opts.DeviceID),
		noThrottle: opts.NoThrottle,
		nowFn:      opts.Now,
		sleepFn:    opts.Sleep,
		captcha:    map[string]pikpakCaptchaEntry{},
	}
	if c.httpClient == nil {
		c.httpClient = &http.Client{Timeout: pikpakRequestTimeout}
	}
	if c.nowFn == nil {
		c.nowFn = time.Now
	}
	if c.sleepFn == nil {
		c.sleepFn = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
	if c.deviceID == "" {
		id, err := clientIdentities.pikpakDeviceID()
		if err != nil || !pikpakDeviceIDPattern.MatchString(id) {
			raw := make([]byte, 16)
			_, _ = rand.Read(raw)
			id = strings.ToLower(hex.EncodeToString(raw))
		}
		c.deviceID = id
	}
	return c
}

func (c *PikPakClient) now() time.Time { return c.nowFn() }

func (c *PikPakClient) sleep(ctx context.Context, d time.Duration) error {
	if c.noThrottle || d <= 0 {
		return nil
	}
	return c.sleepFn(ctx, d)
}

func (c *PikPakClient) credentials() Credentials {
	if c.custom != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		return *c.custom
	}
	return DefaultCredentials()
}

func (c *PikPakClient) storeRefreshed(creds Credentials) {
	if c.custom != nil {
		c.mu.Lock()
		*c.custom = creds
		c.mu.Unlock()
		return
	}
	updateDefaultCredentials(func(dst *Credentials) {
		dst.PikPakAccess = creds.PikPakAccess
		dst.PikPakRefresh = creds.PikPakRefresh
		dst.PikPakUserID = creds.PikPakUserID
		dst.PikPakClientID = creds.PikPakClientID
		dst.PikPakExpiresAt = creds.PikPakExpiresAt
	})
}

func pikpakProfileByName(name string) (pikpakProfile, bool) {
	for _, p := range pikpakProfiles {
		if p.Name == name {
			return p, true
		}
	}
	return pikpakProfile{}, false
}

func pikpakProfileForClientID(clientID string) (pikpakProfile, bool) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return pikpakProfile{}, false
	}
	for _, p := range pikpakProfiles {
		if p.ClientID == clientID {
			return p, true
		}
	}
	return pikpakProfile{}, false
}

func pikpakProfileForCreds(creds Credentials) pikpakProfile {
	if p, ok := pikpakProfileForClientID(creds.PikPakClientID); ok {
		return p
	}
	if p, ok := pikpakProfileByName("web-2.0.0"); ok {
		return p
	}
	return pikpakProfiles[0]
}

func pikpakAuthFingerprint(creds Credentials) string {
	if strings.TrimSpace(creds.PikPakAccess) == "" && strings.TrimSpace(creds.PikPakRefresh) == "" {
		return "anonymous"
	}
	token := strings.TrimSpace(creds.PikPakAccess)
	if len(token) > 12 {
		token = token[:12]
	}
	return strings.TrimSpace(creds.PikPakClientID) + "|" + strings.TrimSpace(creds.PikPakUserID) + "|" + token + "|" + strconv.FormatInt(creds.PikPakExpiresAt, 10)
}

// CaptchaSign computes the multi-round MD5 signature used by PikPak's shield
// captcha endpoint. The exact salt chain is part of the public client protocol.
func pikpakCaptchaSign(profile pikpakProfile, deviceID, ts string) string {
	sign := profile.ClientID + profile.ClientVersion + profile.PackageName + deviceID + ts
	for _, salt := range profile.Salts {
		sum := md5.Sum([]byte(sign + salt))
		sign = hex.EncodeToString(sum[:])
	}
	return "1." + sign
}

type pikpakAPIError struct {
	StatusCode  int
	ErrorCode   int64
	ErrorText   string
	Description string
	Op          string
}

func (e *pikpakAPIError) Error() string {
	desc := firstNonEmpty(e.Description, e.ErrorText)
	if desc == "" && e.ErrorCode != 0 {
		desc = fmt.Sprintf("错误码 %d", e.ErrorCode)
	}
	if desc == "" {
		desc = fmt.Sprintf("HTTP %d", e.StatusCode)
	}
	return strings.TrimSpace(e.Op + "：" + desc)
}

func (e *pikpakAPIError) authFailure() bool {
	if e == nil {
		return false
	}
	if e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusForbidden || e.ErrorCode == 16 {
		return true
	}
	all := strings.ToLower(e.ErrorText + " " + e.Description)
	return strings.Contains(all, "unauthenticated") || strings.Contains(all, "invalid auth") ||
		strings.Contains(all, "token expired") || strings.Contains(all, "invalid_grant")
}

func (e *pikpakAPIError) signFailure() bool {
	if e == nil {
		return false
	}
	if e.ErrorCode == 9 {
		return true
	}
	all := strings.ToLower(e.ErrorText + " " + e.Description)
	return strings.Contains(all, "captcha") || strings.Contains(all, "sign") ||
		strings.Contains(all, "shield") || strings.Contains(all, "invalid")
}

func (c *PikPakClient) tokenUsable(creds Credentials) bool {
	token := strings.TrimSpace(creds.PikPakAccess)
	if token == "" {
		return false
	}
	c.mu.Lock()
	rejected := c.authRejected
	c.mu.Unlock()
	if rejected != "" && rejected == pikpakAuthFingerprint(creds) {
		return false
	}
	if creds.PikPakExpiresAt > 0 && c.now().UnixMilli() >= creds.PikPakExpiresAt-30_000 {
		return false
	}
	return true
}

func (c *PikPakClient) markAuthRejected(creds Credentials) {
	c.mu.Lock()
	c.authRejected = pikpakAuthFingerprint(creds)
	c.mu.Unlock()
}

func (c *PikPakClient) clearCaptcha() {
	c.mu.Lock()
	c.captcha = map[string]pikpakCaptchaEntry{}
	c.mu.Unlock()
}

type pikpakTokenResp struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	ExpiresIn        int64  `json:"expires_in"`
	Sub              string `json:"sub"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
	ErrorCode        int64  `json:"error_code"`
}

// refreshTokens exchanges the saved refresh token for a fresh access token.
// PikPak is the only identity provider here that can renew a web session
// without reopening its login page, so this keeps desktop logins usable.
func (c *PikPakClient) refreshTokens(ctx context.Context, profile pikpakProfile, creds *Credentials) bool {
	refresh := strings.TrimSpace(creds.PikPakRefresh)
	if refresh == "" || creds == nil {
		return false
	}
	body, _ := json.Marshal(map[string]string{
		"client_id":     profile.ClientID,
		"client_secret": profile.ClientSecret,
		"grant_type":    "refresh_token",
		"refresh_token": refresh,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.userBase+"/v1/auth/token", bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("X-Device-Id", c.deviceID)
	req.Header.Set("X-Client-Id", profile.ClientID)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	var tr pikpakTokenResp
	if json.Unmarshal(raw, &tr) != nil || strings.TrimSpace(tr.AccessToken) == "" {
		return false
	}
	updated := *creds
	updated.PikPakAccess = strings.TrimSpace(tr.AccessToken)
	if strings.TrimSpace(tr.RefreshToken) != "" {
		updated.PikPakRefresh = strings.TrimSpace(tr.RefreshToken)
	}
	updated.PikPakClientID = profile.ClientID
	if strings.TrimSpace(tr.Sub) != "" {
		updated.PikPakUserID = strings.TrimSpace(tr.Sub)
	}
	if tr.ExpiresIn <= 0 {
		tr.ExpiresIn = 7200
	}
	updated.PikPakExpiresAt = c.now().Add(time.Duration(tr.ExpiresIn) * time.Second).UnixMilli()
	c.storeRefreshed(updated)
	c.mu.Lock()
	c.authRejected = ""
	c.mu.Unlock()
	*creds = updated
	return true
}

type pikpakCaptchaResp struct {
	CaptchaToken string `json:"captcha_token"`
	ExpiresIn    int64  `json:"expires_in"`
	ErrorCode    int64  `json:"error_code"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

func (c *PikPakClient) captchaToken(ctx context.Context, profile pikpakProfile, creds Credentials, action string, force bool) (string, error) {
	key := profile.Name + "|" + pikpakAuthFingerprint(creds) + "|" + action
	now := c.now()
	c.mu.Lock()
	hit, ok := c.captcha[key]
	c.mu.Unlock()
	if !force && ok && hit.token != "" && hit.expireAt.After(now) {
		return hit.token, nil
	}
	ts := strconv.FormatInt(now.UnixMilli(), 10)
	payload := map[string]any{
		"client_id": profile.ClientID,
		"action":    action,
		"device_id": c.deviceID,
		"meta": map[string]string{
			"captcha_sign":   pikpakCaptchaSign(profile, c.deviceID, ts),
			"client_version": profile.ClientVersion,
			"package_name":   profile.PackageName,
			"user_id":        strings.TrimSpace(creds.PikPakUserID),
			"timestamp":      ts,
		},
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.userBase+"/v1/shield/captcha/init", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("X-Device-Id", c.deviceID)
	req.Header.Set("X-Client-Id", profile.ClientID)
	if strings.TrimSpace(creds.PikPakAccess) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(creds.PikPakAccess))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("PikPak 验证码请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", fmt.Errorf("PikPak 验证码响应读取失败：%w", err)
	}
	var cr pikpakCaptchaResp
	if json.Unmarshal(raw, &cr) != nil {
		return "", fmt.Errorf("PikPak 验证码响应解析失败（HTTP %d）", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || strings.TrimSpace(cr.CaptchaToken) == "" {
		desc := firstNonEmpty(cr.Description, cr.Error)
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return "", &pikpakAPIError{
			StatusCode:  resp.StatusCode,
			ErrorCode:   cr.ErrorCode,
			ErrorText:   cr.Error,
			Description: desc,
			Op:          "获取 PikPak 验证码",
		}
	}
	ttl := pikpakCaptchaTTL
	if cr.ExpiresIn > 0 && time.Duration(cr.ExpiresIn)*time.Second < ttl {
		ttl = time.Duration(cr.ExpiresIn) * time.Second
	}
	c.mu.Lock()
	c.captcha[key] = pikpakCaptchaEntry{token: cr.CaptchaToken, expireAt: now.Add(ttl)}
	c.mu.Unlock()
	return cr.CaptchaToken, nil
}

type pikpakAPIErrorFields struct {
	ErrorCode   int64  `json:"error_code"`
	Error       string `json:"error"`
	Description string `json:"error_description"`
}

// apiGet performs one signed GET against PikPak's drive API with retry,
// captcha refresh and (for authenticated calls) refresh-token rotation.
// authMode: 0 = use saved login when usable and fall back to anonymous;
// 1 = anonymous only; 2 = require login and never fall back.
func (c *PikPakClient) apiGet(ctx context.Context, profile pikpakProfile, pathAndQuery string, params url.Values, action string, authMode int) ([]byte, bool, error) {
	if params != nil && len(params) > 0 {
		pathAndQuery += "?" + params.Encode()
	}
	target := c.apiBase + pathAndQuery
	refreshed := false
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		creds := c.credentials()
		if authMode != 1 && strings.TrimSpace(creds.PikPakAccess) == "" && strings.TrimSpace(creds.PikPakRefresh) == "" && authMode == 2 {
			return nil, false, &AuthRequiredError{Provider: ProviderPikPak, Reason: "请先登录 PikPak 账号"}
		}
		if authMode != 1 && !refreshed && !c.tokenUsable(creds) && strings.TrimSpace(creds.PikPakRefresh) != "" {
			if c.refreshTokens(ctx, profile, &creds) {
				refreshed = true
			}
		}
		token := ""
		if authMode != 1 && c.tokenUsable(creds) {
			token = strings.TrimSpace(creds.PikPakAccess)
		}
		if authMode == 2 && token == "" {
			return nil, false, &AuthRequiredError{Provider: ProviderPikPak, Reason: pikpakAuthRequiredMessage}
		}
		ct, err := c.captchaToken(ctx, profile, creds, action, attempt > 0)
		if err != nil {
			lastErr = err
			if attempt >= 2 {
				return nil, false, err
			}
			_ = c.sleep(ctx, 300*time.Millisecond*time.Duration(attempt+1))
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, false, err
		}
		req.Header.Set("X-Device-Id", c.deviceID)
		req.Header.Set("X-Client-Id", profile.ClientID)
		req.Header.Set("X-Captcha-Token", ct)
		req.Header.Set("User-Agent", pikpakBrowserUserAgent)
		req.Header.Set("Referer", pikpakCDNReferer)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("PikPak 网络请求失败：%w", err)
			if attempt < 2 {
				_ = c.sleep(ctx, 300*time.Millisecond*time.Duration(attempt+1))
				continue
			}
			return nil, false, lastErr
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = fmt.Errorf("PikPak 响应读取失败：%w", readErr)
			if attempt < 2 {
				_ = c.sleep(ctx, 300*time.Millisecond*time.Duration(attempt+1))
				continue
			}
			return nil, false, lastErr
		}
		var fields pikpakAPIErrorFields
		_ = json.Unmarshal(raw, &fields)
		hasError := strings.TrimSpace(fields.Error) != "" || fields.ErrorCode != 0
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && !hasError {
			return raw, token != "", nil
		}
		apiErr := &pikpakAPIError{
			StatusCode:  resp.StatusCode,
			ErrorCode:   fields.ErrorCode,
			ErrorText:   fields.Error,
			Description: firstNonEmpty(fields.Description, fields.Error),
			Op:          strings.TrimPrefix(action, "GET:"),
		}
		lastErr = apiErr
		if apiErr.authFailure() && token != "" {
			c.clearCaptcha()
			if authMode == 2 {
				if !refreshed && c.refreshTokens(ctx, profile, &creds) {
					refreshed = true
					continue
				}
				return nil, false, &AuthRequiredError{Provider: ProviderPikPak, Reason: pikpakAuthRequiredMessage}
			}
			if !refreshed && c.refreshTokens(ctx, profile, &creds) {
				refreshed = true
				continue
			}
			c.markAuthRejected(creds)
			if attempt < 2 {
				_ = c.sleep(ctx, 300*time.Millisecond*time.Duration(attempt+1))
				continue
			}
			return nil, false, apiErr
		}
		retryable := apiErr.ErrorCode == 9 || apiErr.authFailure() || resp.StatusCode == http.StatusTooManyRequests ||
			(resp.StatusCode >= 500 && resp.StatusCode <= 599)
		c.clearCaptcha()
		if !retryable || attempt >= 2 {
			return nil, false, apiErr
		}
		_ = c.sleep(ctx, 300*time.Millisecond*time.Duration(attempt+1))
	}
	return nil, false, lastErr
}

type pikpakFlexInt64 int64

func (n *pikpakFlexInt64) UnmarshalJSON(data []byte) error {
	s := strings.Trim(strings.TrimSpace(string(data)), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		f, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			return err
		}
		v = int64(f)
	}
	*n = pikpakFlexInt64(v)
	return nil
}

type pikpakLinkValue struct {
	URL string
}

func (v *pikpakLinkValue) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		return json.Unmarshal(trimmed, &v.URL)
	}
	var obj struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	v.URL = obj.URL
	return nil
}

type pikpakRawFile struct {
	ID             string                     `json:"id"`
	ShareID        string                     `json:"share_id"`
	Kind           string                     `json:"kind"`
	Name           string                     `json:"name"`
	Size           pikpakFlexInt64            `json:"size"`
	MimeType       string                     `json:"mime_type"`
	FileExtension  string                     `json:"file_extension"`
	WebContentLink string                     `json:"web_content_link"`
	Links          map[string]pikpakLinkValue `json:"links"`
	Medias         []pikpakRawMedia           `json:"medias"`
}

type pikpakRawMedia struct {
	Link           pikpakLinkValue `json:"link"`
	IsOrigin       bool            `json:"is_origin"`
	Category       string          `json:"category"`
	ResolutionName string          `json:"resolution_name"`
	Video          struct {
		Height     int    `json:"height"`
		Width      int    `json:"width"`
		Duration   int    `json:"duration"`
		VideoCodec string `json:"video_codec"`
		AudioCodec string `json:"audio_codec"`
	} `json:"video"`
}

type pikpakShareInfo struct {
	ShareStatus     string          `json:"share_status"`
	ShareStatusText string          `json:"share_status_text"`
	Title           string          `json:"title"`
	PassCodeToken   string          `json:"pass_code_token"`
	Files           []pikpakRawFile `json:"files"`
	FileInfo        pikpakRawFile   `json:"file_info"`
	NextPageToken   string          `json:"next_page_token"`
}

type pikpakListResp struct {
	Files         []pikpakRawFile `json:"files"`
	NextPageToken string          `json:"next_page_token"`
}

type pikpakFileInfoResp struct {
	FileInfo pikpakRawFile `json:"file_info"`
}

func pikpakExt(name, fileExtension string) string {
	ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(fileExtension), "."))
	if ext != "" {
		return ext
	}
	return strings.ToLower(strings.TrimPrefix(path.Ext(strings.TrimSpace(name)), "."))
}

func pikpakIsMedia(mimeType, name, fileExtension string) bool {
	mimeType = strings.ToLower(strings.TrimSpace(mimeType))
	if strings.HasPrefix(mimeType, "video/") || strings.HasPrefix(mimeType, "audio/") || strings.HasPrefix(mimeType, "image/") {
		return true
	}
	return pikpakMediaExts[pikpakExt(name, fileExtension)]
}

func pikpakIsVideo(mimeType, name, fileExtension string) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(mimeType)), "video/") {
		return true
	}
	return IsVideoFilename(name) || videoExts["."+pikpakExt(name, fileExtension)]
}

func pikpakIsFolder(raw pikpakRawFile) bool {
	return strings.EqualFold(strings.TrimSpace(raw.Kind), "drive#folder") || strings.EqualFold(strings.TrimSpace(raw.Kind), "folder")
}

func pikpakSanitizeSegment(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "untitled"
	}
	replacer := strings.NewReplacer("/", "_", "\\", "_", "\x00", "", "\r", "", "\n", "")
	name = strings.TrimSpace(replacer.Replace(name))
	name = strings.TrimRight(name, ". ")
	if name == "" || name == "." || name == ".." {
		return "untitled"
	}
	return name
}

// PikPakEntry is one file or folder shown by the PikPak share assistant.
type PikPakEntry struct {
	FileID     string `json:"file_id"`
	Name       string `json:"name"`
	RelPath    string `json:"rel_path,omitempty"`
	RelDir     string `json:"rel_dir,omitempty"`
	MimeType   string `json:"mime_type,omitempty"`
	Extension  string `json:"extension,omitempty"`
	Size       int64  `json:"size,omitempty"`
	IsFolder   bool   `json:"is_folder,omitempty"`
	IsMedia    bool   `json:"is_media,omitempty"`
	IsVideo    bool   `json:"is_video,omitempty"`
	Restricted bool   `json:"restricted,omitempty"`
}

func pikpakEntryFromRaw(raw pikpakRawFile, relDir string) PikPakEntry {
	entry := PikPakEntry{
		FileID:    strings.TrimSpace(raw.ID),
		Name:      strings.TrimSpace(raw.Name),
		RelDir:    strings.Trim(strings.TrimSpace(relDir), "/"),
		MimeType:  strings.TrimSpace(raw.MimeType),
		Extension: strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw.FileExtension)), "."),
		Size:      int64(raw.Size),
		IsFolder:  pikpakIsFolder(raw),
	}
	if !entry.IsFolder {
		entry.IsMedia = pikpakIsMedia(raw.MimeType, raw.Name, raw.FileExtension)
		entry.IsVideo = pikpakIsVideo(raw.MimeType, raw.Name, raw.FileExtension)
		entry.Restricted = !entry.IsMedia && entry.Size >= pikpakNonMediaMaxBytes
	}
	return entry
}

// PikPakLink is one resolved signed CDN URL for a PikPak file.
type PikPakLink struct {
	URL        string `json:"url"`
	Source     string `json:"source"`
	Label      string `json:"label"`
	Resolution string `json:"resolution,omitempty"`
	IsOriginal bool   `json:"is_original,omitempty"`
	IsHLS      bool   `json:"is_hls,omitempty"`
	ExpireAt   int64  `json:"expire_at,omitempty"` // Unix seconds, 0 = unknown
}

// PikPakCDNHeaders returns the headers PikPak's CDN expects for signed links.
func PikPakCDNHeaders() map[string]string {
	return map[string]string{
		"User-Agent": pikpakBrowserUserAgent,
		"Referer":    pikpakCDNReferer,
		"Accept":     "*/*",
	}
}

type pikpakCandidate struct {
	URL          string
	Source       string
	IsOriginal   bool
	IsTranscoded bool
	Resolution   string
	Codec        string
	IsHLS        bool
	ExpireAt     int64
}

func pikpakURLExpireUnix(raw string) int64 {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return 0
	}
	for _, key := range []string{"expire", "expires"} {
		if v := strings.TrimSpace(u.Query().Get(key)); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func pikpakURLHasQuery(raw, key, value string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	for k, vals := range u.Query() {
		if strings.EqualFold(k, key) {
			for _, v := range vals {
				if strings.EqualFold(strings.TrimSpace(v), value) {
					return true
				}
			}
		}
	}
	return false
}

func pikpakMediaIsOriginal(m pikpakRawMedia) bool {
	link := strings.TrimSpace(m.Link.URL)
	return m.IsOrigin || strings.EqualFold(strings.TrimSpace(m.Category), "original") ||
		pikpakURLHasQuery(link, "category", "original")
}

func pikpakMediaIsTranscoded(m pikpakRawMedia) bool {
	if pikpakMediaIsOriginal(m) {
		return false
	}
	link := strings.TrimSpace(m.Link.URL)
	return strings.EqualFold(strings.TrimSpace(m.Category), "transcoded") ||
		pikpakURLHasQuery(link, "category", "transcoded") || pikpakURLHasQuery(link, "t", "1")
}

func pikpakBuildCandidates(entry PikPakEntry, info pikpakRawFile, preferTranscoding bool) []pikpakCandidate {
	seen := map[string]bool{}
	var out []pikpakCandidate
	push := func(rawURL, source string, original, transcoded bool, resolution, codec string) {
		rawURL = strings.TrimSpace(rawURL)
		if rawURL == "" || seen[rawURL] {
			return
		}
		seen[rawURL] = true
		u, _ := url.Parse(rawURL)
		isHLS := strings.EqualFold(path.Ext(u.Path), ".m3u8") || strings.Contains(strings.ToLower(rawURL), ".m3u8")
		out = append(out, pikpakCandidate{
			URL:          rawURL,
			Source:       source,
			IsOriginal:   original,
			IsTranscoded: transcoded,
			Resolution:   strings.TrimSpace(resolution),
			Codec:        strings.TrimSpace(codec),
			IsHLS:        isHLS,
			ExpireAt:     pikpakURLExpireUnix(rawURL),
		})
	}
	infoIsMedia := pikpakIsMedia(info.MimeType, info.Name, info.FileExtension)
	nonMedia := !entry.IsMedia && !infoIsMedia
	pushWebAndLinks := func() {
		push(info.WebContentLink, "web_content_link", nonMedia, false, "", "")
		keys := make([]string, 0, len(info.Links))
		for k := range info.Links {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, mime := range keys {
			source := "link:" + mime
			if strings.EqualFold(mime, "application/octet-stream") {
				source = "octet-stream"
			}
			push(info.Links[mime].URL, source, nonMedia, false, "", "")
		}
	}
	if nonMedia {
		pushWebAndLinks()
	}
	if preferTranscoding {
		for _, m := range info.Medias {
			if pikpakMediaIsTranscoded(m) {
				push(m.Link.URL, "transcoded", false, true, m.ResolutionName, m.Video.VideoCodec)
			}
		}
	}
	for _, m := range info.Medias {
		if pikpakMediaIsOriginal(m) {
			push(m.Link.URL, "original", true, false, m.ResolutionName, m.Video.VideoCodec)
		}
	}
	if !nonMedia {
		pushWebAndLinks()
	}
	for _, m := range info.Medias {
		transcoded := pikpakMediaIsTranscoded(m)
		source := "media"
		if transcoded {
			source = "transcoded"
		}
		push(m.Link.URL, source, false, transcoded, m.ResolutionName, m.Video.VideoCodec)
	}
	return out
}

func pikpakCandidateValid(c pikpakCandidate, now time.Time, margin time.Duration) bool {
	if c.ExpireAt <= 0 {
		return true
	}
	return time.Unix(c.ExpireAt, 0).After(now.Add(margin))
}

func pikpakLinkLabel(c pikpakCandidate, filename string) string {
	if c.IsOriginal {
		return "原画 " + ContainerLabel(filename)
	}
	if c.IsTranscoded {
		label := "转码"
		if c.Resolution != "" {
			label += " " + strings.ToUpper(c.Resolution)
		}
		if c.IsHLS {
			label += " HLS"
		}
		return label
	}
	if c.Source == "web_content_link" || strings.HasPrefix(c.Source, "link:") || c.Source == "octet-stream" {
		return "直链 " + ContainerLabel(filename)
	}
	return "备用线路"
}

// PikPakSession is one established PikPak share. It performs listing, recursive
// scanning and link resolution natively against PikPak official endpoints.
type PikPakSession struct {
	client   *PikPakClient
	profile  pikpakProfile
	ref      ShareRef
	info     pikpakShareInfo
	rootID   string
	title    string
	loggedIn bool
}

func (s *PikPakSession) Title() string {
	if s.title != "" {
		return s.title
	}
	return "PikPak 分享"
}

func (s *PikPakSession) LoggedIn() bool      { return s.loggedIn }
func (s *PikPakSession) ProfileName() string { return s.profile.Name }
func (s *PikPakSession) RootID() string      { return s.rootID }
func (s *PikPakSession) Ref() ShareRef       { return s.ref }

func (c *PikPakClient) shareInfo(ctx context.Context, profile pikpakProfile, ref ShareRef, authMode int) (pikpakShareInfo, bool, error) {
	params := url.Values{}
	params.Set("share_id", ref.ShareID)
	params.Set("thumbnail_size", "SIZE_LARGE")
	params.Set("limit", "100")
	params.Set("order", "3")
	if ref.Passcode != "" {
		params.Set("pass_code", ref.Passcode)
	}
	raw, usedAuth, err := c.apiGet(ctx, profile, "/drive/v1/share", params, "GET:/drive/v1/share", authMode)
	if err != nil {
		return pikpakShareInfo{}, false, err
	}
	var info pikpakShareInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return pikpakShareInfo{}, false, fmt.Errorf("PikPak 分享信息解析失败：%w", err)
	}
	return info, usedAuth, nil
}

type pikpakPasscodeError struct {
	Wrong bool
}

func (e *pikpakPasscodeError) Error() string {
	if e != nil && e.Wrong {
		return "PikPak 提取码不正确，请检查后重试"
	}
	return "该 PikPak 分享需要提取码：请把提取码一起粘贴（例如「提取码: abcd」或链接后加 ?pwd=abcd）"
}

func pikpakValidateShareStatus(info pikpakShareInfo, passcode string) error {
	status := strings.ToUpper(strings.TrimSpace(info.ShareStatus))
	if status == "" || status == "OK" {
		return nil
	}
	all := status + " " + strings.ToUpper(strings.TrimSpace(info.ShareStatusText))
	if pikpakErrPasscode.MatchString(all) {
		return &pikpakPasscodeError{Wrong: strings.TrimSpace(passcode) != ""}
	}
	if pikpakErrExpired.MatchString(all) {
		return errors.New("PikPak 分享不存在或已失效，请重新获取分享链接")
	}
	if text := strings.TrimSpace(info.ShareStatusText); text != "" {
		return fmt.Errorf("PikPak 分享不可用：%s", text)
	}
	return fmt.Errorf("PikPak 分享不可用（%s）", status)
}

func mapPikPakError(err error, op string) error {
	if err == nil {
		return nil
	}
	var authErr *AuthRequiredError
	if errors.As(err, &authErr) {
		return authErr
	}
	var apiErr *pikpakAPIError
	if errors.As(err, &apiErr) {
		if apiErr.authFailure() {
			return &AuthRequiredError{Provider: ProviderPikPak, Reason: pikpakAuthRequiredMessage}
		}
		if apiErr.ErrorCode == 9 || apiErr.signFailure() {
			return fmt.Errorf("PikPak 客户端签名校验未通过，请稍后重试或重新登录 PikPak")
		}
		if pikpakErrExpired.MatchString(apiErr.ErrorText + " " + apiErr.Description) {
			return errors.New("PikPak 分享不存在或已失效，请重新获取分享链接")
		}
		desc := firstNonEmpty(apiErr.Description, apiErr.ErrorText)
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", apiErr.StatusCode)
		}
		return fmt.Errorf("%s失败：%s", firstNonEmpty(op, "PikPak 请求"), desc)
	}
	return err
}

// OpenShare establishes a session for one PikPak share. Anonymous mode is
// attempted first for media links when no login exists; logged-in mode uses the
// saved local token and refreshes it automatically when near expiry.
func (c *PikPakClient) OpenShare(ctx context.Context, ref ShareRef) (*PikPakSession, error) {
	if ref.Provider != ProviderPikPak || strings.TrimSpace(ref.ShareID) == "" {
		return nil, errors.New("PikPak 分享链接无效")
	}
	ref.Provider = ProviderPikPak
	if ref.RawURL == "" {
		ref.RawURL = "https://mypikpak.com/s/" + ref.ShareID
	}
	creds := c.credentials()
	hasLogin := strings.TrimSpace(creds.PikPakAccess) != "" || strings.TrimSpace(creds.PikPakRefresh) != ""
	var lastErr error
	if hasLogin {
		profile := pikpakProfileForCreds(creds)
		info, usedAuth, err := c.shareInfo(ctx, profile, ref, 0)
		if err == nil {
			clientIdentities.setPikPakProfile(profile.Name)
			if err := pikpakValidateShareStatus(info, ref.Passcode); err != nil {
				return nil, err
			}
			return newPikPakSession(c, profile, ref, info, usedAuth), nil
		}
		lastErr = err
		if !pikpakErrorRetryableForProfile(err) {
			return nil, mapPikPakError(err, "读取 PikPak 分享")
		}
	}
	saved := clientIdentities.pikpakSavedProfile()
	order := make([]pikpakProfile, 0, len(pikpakProfiles))
	for _, p := range pikpakProfiles {
		if p.Name == saved {
			order = append(order, p)
		}
	}
	for _, p := range pikpakProfiles {
		if p.Name != saved {
			order = append(order, p)
		}
	}
	for _, profile := range order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, _, err := c.shareInfo(ctx, profile, ref, 1)
		if err == nil {
			clientIdentities.setPikPakProfile(profile.Name)
			if err := pikpakValidateShareStatus(info, ref.Passcode); err != nil {
				return nil, err
			}
			return newPikPakSession(c, profile, ref, info, false), nil
		}
		lastErr = err
		if !pikpakErrorRetryableForProfile(err) {
			break
		}
	}
	return nil, mapPikPakError(lastErr, "读取 PikPak 分享")
}

func pikpakErrorRetryableForProfile(err error) bool {
	var apiErr *pikpakAPIError
	if errors.As(err, &apiErr) {
		return apiErr.signFailure() || apiErr.authFailure()
	}
	var authErr *AuthRequiredError
	if errors.As(err, &authErr) {
		return true
	}
	return false
}

func newPikPakSession(c *PikPakClient, profile pikpakProfile, ref ShareRef, info pikpakShareInfo, loggedIn bool) *PikPakSession {
	rootID := ""
	if len(info.Files) > 0 {
		rootID = strings.TrimSpace(info.Files[0].ID)
	}
	if rootID == "" {
		rootID = strings.TrimSpace(info.FileInfo.ID)
	}
	title := strings.TrimSpace(info.Title)
	if title == "" && len(info.Files) > 0 {
		title = strings.TrimSpace(info.Files[0].Name)
	}
	if title == "" {
		title = "PikPak 分享"
	}
	return &PikPakSession{
		client:   c,
		profile:  profile,
		ref:      ref,
		info:     info,
		rootID:   rootID,
		title:    title,
		loggedIn: loggedIn,
	}
}

// OpenPikPakShare opens a PikPak share with the process-wide native client.
func OpenPikPakShare(ctx context.Context, ref ShareRef) (*PikPakSession, error) {
	return sharedPikPakClient().OpenShare(ctx, ref)
}

func (s *PikPakSession) authMode() int {
	if s.loggedIn {
		return 0
	}
	return 1
}

// ListFolder returns the direct children of parentID (root when empty).
func (s *PikPakSession) ListFolder(ctx context.Context, parentID string) ([]PikPakEntry, error) {
	if s == nil || s.client == nil {
		return nil, errors.New("PikPak 会话无效")
	}
	parentID = strings.TrimSpace(parentID)
	pageToken := ""
	var out []PikPakEntry
	for page := 0; page < pikpakMaxPagesPerFolder; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		params := url.Values{}
		params.Set("share_id", s.ref.ShareID)
		if token := strings.TrimSpace(s.info.PassCodeToken); token != "" {
			params.Set("pass_code_token", token)
		}
		params.Set("limit", strconv.Itoa(pikpakPageLimit))
		params.Set("thumbnail_size", "SIZE_LARGE")
		params.Set("order", "6")
		params.Set("folders_first", "true")
		if parentID != "" {
			params.Set("parent_id", parentID)
		}
		if pageToken != "" {
			params.Set("page_token", pageToken)
		}
		raw, _, err := s.client.apiGet(ctx, s.profile, "/drive/v1/share/detail", params, "GET:/drive/v1/share/detail", s.authMode())
		if err != nil {
			return nil, mapPikPakError(err, "读取 PikPak 分享目录")
		}
		var resp pikpakListResp
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("PikPak 目录响应解析失败：%w", err)
		}
		for _, f := range resp.Files {
			entry := pikpakEntryFromRaw(f, "")
			if entry.FileID == "" || entry.Name == "" {
				continue
			}
			out = append(out, entry)
		}
		pageToken = strings.TrimSpace(resp.NextPageToken)
		if pageToken == "" {
			return out, nil
		}
	}
	return nil, errors.New("PikPak 目录页数过多，已停止读取")
}

// Scan lists the current root directory, or recursively walks all folders when
// recursive is true. Progress is reported as (foldersDone, foldersPending, filesFound).
func (s *PikPakSession) Scan(ctx context.Context, recursive bool, onProgress func(dirsDone, pending, files int)) ([]PikPakEntry, error) {
	if !recursive {
		entries, err := s.ListFolder(ctx, "")
		if err != nil {
			return nil, err
		}
		for i := range entries {
			entries[i].RelPath = "/" + pikpakSanitizeSegment(entries[i].Name)
			entries[i].RelDir = ""
		}
		if onProgress != nil {
			files := 0
			for _, e := range entries {
				if !e.IsFolder {
					files++
				}
			}
			onProgress(1, 0, files)
		}
		return entries, nil
	}
	type dirTask struct {
		id    string
		path  string
		depth int
	}
	queue := []dirTask{{id: s.rootID, path: "", depth: 0}}
	visited := map[string]bool{}
	var out []PikPakEntry
	dirsDone := 0
	for idx := 0; idx < len(queue); idx++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		task := queue[idx]
		key := firstNonEmpty(task.id, "root")
		if visited[key] {
			continue
		}
		visited[key] = true
		items, err := s.ListFolder(ctx, task.id)
		if err != nil {
			var apiErr *pikpakAPIError
			if errors.As(err, &apiErr) && (apiErr.ErrorCode == 3 || strings.Contains(strings.ToLower(apiErr.ErrorText+apiErr.Description), "file_not_found")) {
				continue
			}
			return nil, err
		}
		for _, item := range items {
			seg := pikpakSanitizeSegment(item.Name)
			relPath := task.path + "/" + seg
			item.RelPath = relPath
			item.RelDir = strings.TrimPrefix(task.path, "/")
			if item.IsFolder {
				item.RelDir = strings.TrimPrefix(task.path, "/")
				if task.depth < pikpakMaxScanDepth && len(queue) < pikpakMaxFolders && item.FileID != "" {
					queue = append(queue, dirTask{id: item.FileID, path: relPath, depth: task.depth + 1})
				}
			}
			out = append(out, item)
			if len(out) >= pikpakMaxEntries {
				return nil, fmt.Errorf("PikPak 分享内容过多（超过 %d 项），已停止扫描", pikpakMaxEntries)
			}
		}
		dirsDone++
		if onProgress != nil {
			files := 0
			for _, e := range out {
				if !e.IsFolder {
					files++
				}
			}
			onProgress(dirsDone, len(queue)-idx-1, files)
		}
		if idx+1 < len(queue) {
			if err := s.client.sleep(ctx, pikpakFolderThrottle); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func (s *PikPakSession) fetchFileInfo(ctx context.Context, entry PikPakEntry, usage bool, preferTranscoding bool) ([]pikpakCandidate, error) {
	params := url.Values{}
	params.Set("share_id", s.ref.ShareID)
	if token := strings.TrimSpace(s.info.PassCodeToken); token != "" {
		params.Set("pass_code_token", token)
	}
	params.Set("file_id", entry.FileID)
	if usage {
		params.Set("usage", "FETCH")
	}
	raw, _, err := s.client.apiGet(ctx, s.profile, "/drive/v1/share/file_info", params, "GET:/drive/v1/share/file_info", s.authMode())
	if err != nil {
		return nil, mapPikPakError(err, "获取 PikPak 文件直链")
	}
	var resp pikpakFileInfoResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("PikPak 文件信息解析失败：%w", err)
	}
	return pikpakBuildCandidates(entry, resp.FileInfo, preferTranscoding), nil
}

// ResolveLinks returns every currently valid CDN link for entry, in the order
// preferred by 幕光匣: original first (or transcoded first when requested),
// then fallback links. No login token ever leaves the API request headers.
func (s *PikPakSession) ResolveLinks(ctx context.Context, entry PikPakEntry, preferTranscoding bool) ([]PikPakLink, error) {
	if entry.FileID == "" {
		return nil, errors.New("PikPak 文件信息不完整，请重新扫描分享")
	}
	if entry.IsFolder {
		return nil, errors.New("文件夹不能直接获取下载直链")
	}
	if !entry.IsMedia && (entry.Restricted || entry.Size >= pikpakNonMediaMaxBytes) {
		return nil, fmt.Errorf("非媒体文件仅支持小于 100 MB（当前 %s）", humanizePikPakSize(entry.Size))
	}
	if !entry.IsMedia && !s.loggedIn {
		return nil, &AuthRequiredError{
			Provider: ProviderPikPak,
			Reason:   "非媒体文件需要先登录 PikPak；匿名模式只能获取视频、音频和图片直链",
		}
	}
	candidates, err := s.fetchFileInfo(ctx, entry, false, preferTranscoding)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		candidates, err = s.fetchFileInfo(ctx, entry, true, preferTranscoding)
		if err != nil {
			return nil, err
		}
	}
	now := s.client.now()
	valid := make([]pikpakCandidate, 0, len(candidates))
	seen := map[string]bool{}
	for _, c := range candidates {
		if seen[c.URL] || !pikpakCandidateValid(c, now, pikpakCDNRefreshMargin) {
			continue
		}
		seen[c.URL] = true
		valid = append(valid, c)
	}
	if len(valid) == 0 {
		return nil, errors.New("PikPak 下载直链为空或已过期；请重新获取直链")
	}
	links := make([]PikPakLink, 0, len(valid))
	for _, c := range valid {
		links = append(links, PikPakLink{
			URL:        c.URL,
			Source:     c.Source,
			Label:      pikpakLinkLabel(c, entry.Name),
			Resolution: c.Resolution,
			IsOriginal: c.IsOriginal || (!c.IsTranscoded && (c.Source == "web_content_link" || strings.HasPrefix(c.Source, "link:") || c.Source == "octet-stream")),
			IsHLS:      c.IsHLS,
			ExpireAt:   c.ExpireAt,
		})
	}
	return links, nil
}

// ResolveDirectLink returns the single best currently valid link.
func (s *PikPakSession) ResolveDirectLink(ctx context.Context, entry PikPakEntry, preferTranscoding bool) (PikPakLink, error) {
	links, err := s.ResolveLinks(ctx, entry, preferTranscoding)
	if err != nil {
		return PikPakLink{}, err
	}
	return links[0], nil
}

func humanizePikPakSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	v := float64(n)
	i := -1
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i < 0 {
		return fmt.Sprintf("%d B", n)
	}
	if v >= 100 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// ExpandShares via the normal pan flow: PikPak shares are recursively scanned
// and every video file becomes one selectable episode. Anonymous media parsing
// is allowed; only non-media files need login in the dedicated helper window.
func expandPikPakShare(ctx context.Context, ref ShareRef) ([]FileItem, error) {
	return expandPikPakShareWithClient(ctx, sharedPikPakClient(), ref)
}

func expandPikPakShareWithClient(ctx context.Context, client *PikPakClient, ref ShareRef) ([]FileItem, error) {
	session, err := client.OpenShare(ctx, ref)
	if err != nil {
		return nil, err
	}
	entries, err := session.Scan(ctx, true, nil)
	if err != nil {
		return nil, err
	}
	var out []FileItem
	for _, e := range entries {
		if e.IsFolder || !e.IsVideo || strings.TrimSpace(e.FileID) == "" {
			continue
		}
		out = append(out, PikPakFileItem(ref, e))
	}
	return out, nil
}

// PikPakFileItem converts a share entry into the app's persisted cloud file
// item, preserving folder path and media metadata for later download resume.
func PikPakFileItem(ref ShareRef, e PikPakEntry) FileItem {
	return FileItem{
		Provider: ProviderPikPak,
		ShareID:  ref.ShareID,
		Passcode: ref.Passcode,
		FileID:   e.FileID,
		Name:     e.Name,
		Size:     e.Size,
		RelDir:   strings.Trim(e.RelDir, "/"),
		MimeType: e.MimeType,
		FileExt:  e.Extension,
	}
}

func openPikPakItemSession(ctx context.Context, item FileItem) (*PikPakSession, PikPakEntry, error) {
	ref := ShareRef{
		Provider: ProviderPikPak,
		ShareID:  item.ShareID,
		Passcode: item.Passcode,
		RawURL:   "https://mypikpak.com/s/" + item.ShareID,
	}
	session, err := OpenPikPakShare(ctx, ref)
	if err != nil {
		return nil, PikPakEntry{}, err
	}
	entry := PikPakEntry{
		FileID:    item.FileID,
		Name:      item.Name,
		RelDir:    item.RelDir,
		MimeType:  item.MimeType,
		Extension: item.FileExt,
		Size:      item.Size,
	}
	entry.IsMedia = pikpakIsMedia(item.MimeType, item.Name, item.FileExt)
	entry.IsVideo = pikpakIsVideo(item.MimeType, item.Name, item.FileExt)
	entry.Restricted = !entry.IsMedia && entry.Size >= pikpakNonMediaMaxBytes
	return session, entry, nil
}

func buildPikPakDownloadSpec(item FileItem, link PikPakLink) DownloadSpec {
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(item.Name), "\\", "/"))
	if name == "" || name == "." {
		name = "pikpak_" + item.FileID
	}
	return DownloadSpec{
		URL:      link.URL,
		Filename: name,
		Size:     item.Size,
		Headers:  PikPakCDNHeaders(),
	}
}

func resolvePikPakPlaybackFromSession(ctx context.Context, session *PikPakSession, item FileItem) (catalog.Playback, error) {
	entry := PikPakEntry{
		FileID:  item.FileID,
		Name:    item.Name,
		RelDir:  item.RelDir,
		Size:    item.Size,
		IsMedia: true,
		IsVideo: true,
	}
	links, err := session.ResolveLinks(ctx, entry, false)
	if err != nil {
		return catalog.Playback{}, err
	}
	return buildPikPakPlayback(item, links), nil
}

func resolvePikPakDownloadFromSession(ctx context.Context, session *PikPakSession, item FileItem) (DownloadSpec, error) {
	entry := PikPakEntry{
		FileID:  item.FileID,
		Name:    item.Name,
		RelDir:  item.RelDir,
		Size:    item.Size,
		IsMedia: true,
		IsVideo: true,
	}
	link, err := session.ResolveDirectLink(ctx, entry, false)
	if err != nil {
		return DownloadSpec{}, err
	}
	return buildPikPakDownloadSpec(item, link), nil
}

func buildPikPakPlayback(item FileItem, links []PikPakLink) catalog.Playback {
	name := firstNonEmpty(item.Name, "PikPak 视频")
	streams := make([]catalog.Stream, 0, len(links))
	for _, link := range links {
		quality := "transcoded"
		if link.IsOriginal {
			quality = "original"
		}
		urlPath := link.URL
		if u, err := url.Parse(link.URL); err == nil && u.Path != "" {
			urlPath = u.Path
		}
		native := link.IsHLS || IsNativePlayableFilename(urlPath)
		if link.IsOriginal {
			native = link.IsHLS || IsNativePlayableFilename(name)
		}
		streams = append(streams, catalog.Stream{
			Label:          link.Label,
			Quality:        quality,
			URL:            link.URL,
			Headers:        maps.Clone(PikPakCDNHeaders()),
			Filename:       name,
			NativePlayable: native,
			IsHLS:          link.IsHLS,
			IsOriginal:     link.IsOriginal,
			Size:           item.Size,
		})
	}
	first := streams[0]
	return catalog.Playback{
		URL:      first.URL,
		Headers:  maps.Clone(first.Headers),
		Filename: name,
		Streams:  streams,
	}
}

func resolvePikPakDownload(ctx context.Context, item FileItem) (DownloadSpec, error) {
	session, _, err := openPikPakItemSession(ctx, item)
	if err != nil {
		return DownloadSpec{}, err
	}
	return resolvePikPakDownloadFromSession(ctx, session, item)
}

func resolvePikPakPlayback(ctx context.Context, item FileItem) (catalog.Playback, error) {
	session, _, err := openPikPakItemSession(ctx, item)
	if err != nil {
		return catalog.Playback{}, err
	}
	return resolvePikPakPlaybackFromSession(ctx, session, item)
}

// CheckAuth validates the saved PikPak session against the official drive API,
// rotating the access token when possible. It is called by the login watcher
// before accepting a newly captured web token.
func (c *PikPakClient) CheckAuth(ctx context.Context) (AuthStatus, error) {
	creds := c.credentials()
	if strings.TrimSpace(creds.PikPakAccess) == "" && strings.TrimSpace(creds.PikPakRefresh) == "" {
		return AuthStatus{Provider: ProviderPikPak}, &AuthRequiredError{Provider: ProviderPikPak, Reason: "请先登录 PikPak 账号"}
	}
	profile := pikpakProfileForCreds(creds)
	if _, _, err := c.apiGet(ctx, profile, "/drive/v1/about", nil, "GET:/drive/v1/about", 2); err != nil {
		return AuthStatus{Provider: ProviderPikPak}, mapPikPakError(err, "验证 PikPak 登录")
	}
	summary := "PikPak 已登录"
	if uid := strings.TrimSpace(creds.PikPakUserID); uid != "" {
		summary += "（" + uid + "）"
	}
	return AuthStatus{Provider: ProviderPikPak, Valid: true, Summary: summary}, nil
}

// CheckPikPakCredentials validates a candidate credential set without changing
// the process-wide defaults. It returns the (possibly refreshed) credentials so
// the login watcher can persist rotated tokens.
func CheckPikPakCredentials(ctx context.Context, creds Credentials) (AuthStatus, Credentials, error) {
	creds.PikPakAccess = strings.TrimSpace(creds.PikPakAccess)
	creds.PikPakRefresh = strings.TrimSpace(creds.PikPakRefresh)
	creds.PikPakClientID = strings.TrimSpace(creds.PikPakClientID)
	creds.PikPakUserID = strings.TrimSpace(creds.PikPakUserID)
	c := NewPikPakClient(PikPakClientOptions{Credentials: &creds, NoThrottle: true})
	status, err := c.CheckAuth(ctx)
	status.Summary = firstNonEmpty(status.Summary, "PikPak 已登录")
	return status, creds, err
}
