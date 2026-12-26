package pan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"zhangping/internal/catalog"
	"zhangping/internal/httpx"
)

const (
	aliAPIBase       = "https://api.aliyundrive.com"
	aliAuthBase      = "https://auth.aliyundrive.com"
	aliReferer       = "https://www.alipan.com/"
	aliUA            = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36"
	aliOpenAPIBase   = "https://open.aliyundrive.com/adrive/v1.0"
	aliOpenOAuth     = "https://api.oplist.org/alicloud"
	aliOpenAuthorize = "https://open.aliyundrive.com/oauth/users/authorize"
)

// AliClientOptions configures an Alipan (阿里云盘) client. Tests supply
// APIBase and AuthBase pointing at a local httptest.Server.
type AliClientOptions struct {
	APIBase          string
	AuthBase         string
	OpenAPIBase      string
	OpenOAuthBase    string
	OpenAuthorizeURL string
	HTTPClient       *http.Client
	Credentials      *Credentials
}

type aliClient struct {
	apiBase          string
	authBase         string
	openAPIBase      string
	openOAuthBase    string
	openAuthorizeURL string
	httpClient       *http.Client
	credsFn          func() Credentials

	mu           sync.Mutex
	refreshToken string
	accessToken  string
	driveID      string
	userID       string
	userIDKey    string
	tokenExpiry  time.Time
	shareTokens  map[string]cachedStoken

	deviceMu sync.Mutex
}

var (
	sharedAliOnce sync.Once
	sharedAli     *aliClient
)

func sharedAliClient() *aliClient {
	sharedAliOnce.Do(func() {
		sharedAli = NewAliClient(AliClientOptions{})
	})
	return sharedAli
}

// NewAliClient constructs a native Alipan protocol client.
func NewAliClient(opt AliClientOptions) *aliClient {
	apiBase := aliAPIBase
	if opt.APIBase != "" {
		apiBase = strings.TrimRight(opt.APIBase, "/")
	}
	authBase := aliAuthBase
	if opt.AuthBase != "" {
		authBase = strings.TrimRight(opt.AuthBase, "/")
	}
	openAPIBase := aliOpenAPIBase
	openOAuthBase := aliOpenOAuth
	openAuthorizeURL := aliOpenAuthorize
	if opt.APIBase != "" {
		// Test servers that only emulate the web API never touch the live
		// OpenList/OAuth endpoints; the open-platform route fails locally and
		// playback falls back to the existing web preview path.
		openAPIBase = apiBase
		openOAuthBase = apiBase
		openAuthorizeURL = apiBase + "/oauth/users/authorize"
	}
	if strings.TrimSpace(opt.OpenAPIBase) != "" {
		openAPIBase = strings.TrimRight(opt.OpenAPIBase, "/")
	}
	if strings.TrimSpace(opt.OpenOAuthBase) != "" {
		openOAuthBase = strings.TrimRight(opt.OpenOAuthBase, "/")
	}
	if strings.TrimSpace(opt.OpenAuthorizeURL) != "" {
		openAuthorizeURL = opt.OpenAuthorizeURL
	}
	hc := opt.HTTPClient
	if hc == nil {
		hc = httpx.NewClient(20 * time.Second)
	}
	credsFn := DefaultCredentials
	if opt.Credentials != nil {
		fixed := *opt.Credentials
		credsFn = func() Credentials { return fixed }
	}
	return &aliClient{
		apiBase:          apiBase,
		authBase:         authBase,
		openAPIBase:      openAPIBase,
		openOAuthBase:    openOAuthBase,
		openAuthorizeURL: openAuthorizeURL,
		httpClient:       hc,
		credsFn:          credsFn,
		shareTokens:      map[string]cachedStoken{},
	}
}

func (c *aliClient) ensureAccessToken(ctx context.Context) (accessToken, driveID string, err error) {
	creds := c.credsFn()
	rt := strings.TrimSpace(creds.AliToken)
	if rt == "" && strings.TrimSpace(creds.AliAccessToken) == "" {
		return "", "", &AuthRequiredError{
			Provider: ProviderAli,
			Reason:   "播放阿里云盘资源需要先登录阿里云盘账号",
		}
	}

	c.mu.Lock()
	if c.refreshToken == rt && c.accessToken != "" && time.Now().Before(c.tokenExpiry) {
		at, did := c.accessToken, c.driveID
		c.mu.Unlock()
		return at, did, nil
	}
	c.mu.Unlock()

	if rt == "" {
		return strings.TrimSpace(creds.AliAccessToken), strings.TrimSpace(creds.AliDriveID), nil
	}

	payload, _ := json.Marshal(map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": rt,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.authBase+"/v2/account/token", bytes.NewReader(payload))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", aliUA)
	req.Header.Set("Referer", aliReferer)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer httpx.DrainAndClose(resp.Body)
	raw, _, err := httpx.ReadLimit(resp.Body, resp.ContentLength, 2<<20)
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusBadRequest {
		return "", "", &AuthRequiredError{
			Provider: ProviderAli,
			Reason:   "阿里云盘登录授权已过期，请重新登录",
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("阿里云盘刷新授权失败：HTTP %d", resp.StatusCode)
	}
	var tokenResp struct {
		AccessToken    string `json:"access_token"`
		RefreshToken   string `json:"refresh_token"`
		DefaultDriveID string `json:"default_drive_id"`
		ExpiresIn      int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tokenResp); err != nil {
		return "", "", err
	}
	if tokenResp.AccessToken == "" {
		return "", "", &AuthRequiredError{
			Provider: ProviderAli,
			Reason:   "阿里云盘授权无效，请重新登录",
		}
	}
	ttl := time.Duration(max(tokenResp.ExpiresIn-120, 300)) * time.Second
	did := tokenResp.DefaultDriveID
	if did == "" {
		did = creds.AliDriveID
	}
	c.mu.Lock()
	c.refreshToken = rt
	c.accessToken = tokenResp.AccessToken
	c.driveID = did
	c.tokenExpiry = time.Now().Add(ttl)
	c.mu.Unlock()
	return tokenResp.AccessToken, did, nil
}

func (c *aliClient) canRefresh() bool {
	return strings.TrimSpace(c.credsFn().AliToken) != ""
}

func (c *aliClient) invalidateAccessToken() {
	c.mu.Lock()
	c.tokenExpiry = time.Time{}
	c.accessToken = ""
	c.userIDKey = ""
	c.mu.Unlock()
}

// postJSON sends an unsigned (or caller-signed) Alipan API request. Share-link
// endpoints and auth checks use this path; account actions use postSignedJSON.
func (c *aliClient) postJSON(ctx context.Context, endpoint string, body any, headers map[string]string, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	status, raw, err := c.doAliPost(ctx, endpoint, b, headers)
	if err != nil {
		return err
	}
	return c.handleAliResponse(status, raw, out)
}

func (c *aliClient) doAliPost(ctx context.Context, endpoint string, body []byte, headers map[string]string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBase+endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", aliUA)
	req.Header.Set("Referer", aliReferer)
	req.Header.Set("Origin", "https://www.alipan.com")
	req.Header.Set("X-Canary", aliWebCanary)
	hasRequestID := false
	for k, v := range headers {
		if strings.EqualFold(k, "X-Request-Id") {
			hasRequestID = true
		}
		req.Header.Set(k, v)
	}
	if !hasRequestID {
		req.Header.Set("X-Request-Id", newUUIDv4())
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer httpx.DrainAndClose(resp.Body)
	raw, _, err := httpx.ReadLimit(resp.Body, resp.ContentLength, 4<<20)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, raw, nil
}

func aliResponseCodeMessage(raw []byte) (code, message string) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return "", ""
	}
	if v, ok := doc["code"]; ok && len(v) > 0 {
		var s string
		if json.Unmarshal(v, &s) == nil {
			code = strings.TrimSpace(s)
		} else {
			var n int64
			if json.Unmarshal(v, &n) == nil {
				code = fmt.Sprintf("%d", n)
			}
		}
	}
	for _, key := range []string{"display_message", "message"} {
		if v, ok := doc[key]; ok && len(v) > 0 {
			var s string
			if json.Unmarshal(v, &s) == nil && strings.TrimSpace(s) != "" {
				message = strings.TrimSpace(s)
				break
			}
		}
	}
	return code, message
}

func aliAuthCodeError(code string) bool {
	switch strings.TrimSpace(code) {
	case "AccessTokenInvalid", "AccessTokenExpired", "InvalidAccessToken",
		"InvalidParameter.AccessToken", "InvalidToken":
		return true
	default:
		return false
	}
}

func aliDeviceCodeError(code string) bool {
	switch strings.TrimSpace(code) {
	case "DeviceSessionSignatureInvalid", "UserDeviceOffline", "DeviceSessionNotFound",
		"SignatureInvalid", "InvalidDeviceSession":
		return true
	default:
		return false
	}
}

func (c *aliClient) handleAliResponse(status int, raw []byte, out any) error {
	code, message := aliResponseCodeMessage(raw)
	if status == http.StatusUnauthorized || status == http.StatusForbidden || aliAuthCodeError(code) {
		reason := fmt.Sprintf("阿里云盘登录状态无效或权限不足（HTTP %d），请重新登录", status)
		if status >= 200 && status < 300 {
			reason = "阿里云盘登录授权已过期，请重新登录"
		}
		return &AuthRequiredError{Provider: ProviderAli, Reason: reason}
	}
	if status < 200 || status >= 300 {
		if message != "" {
			return fmt.Errorf("阿里云盘返回错误：%s", message)
		}
		return fmt.Errorf("阿里云盘返回 HTTP %d", status)
	}
	if code != "" && code != "0" {
		if message == "" {
			message = code
		}
		return fmt.Errorf("阿里云盘返回错误：%s", message)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (c *aliClient) aliSignedHeaders(accessToken, deviceID, signature, canary string, extra map[string]string) map[string]string {
	h := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"User-Agent":    aliUA,
		"Referer":       aliReferer,
		"Origin":        "https://www.alipan.com",
		"X-Canary":      firstNonEmpty(canary, aliWebCanary),
		"X-Request-Id":  newUUIDv4(),
		"X-Device-Id":   deviceID,
	}
	if signature != "" {
		h["X-Signature"] = signature
	}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

// accountInfo resolves and caches the signed-in user's ID and a usable drive
// ID. user_id is required to derive the Alipan device-session signature.
func (c *aliClient) accountInfo(ctx context.Context, accessToken, fallbackDrive string) (userID, driveID string, err error) {
	c.mu.Lock()
	if c.userIDKey == accessToken && c.userID != "" {
		uid, did := c.userID, c.driveID
		c.mu.Unlock()
		if did == "" {
			did = fallbackDrive
		}
		return uid, did, nil
	}
	c.mu.Unlock()

	var user struct {
		UserID          string `json:"user_id"`
		DefaultDriveID  string `json:"default_drive_id"`
		ResourceDriveID string `json:"resource_drive_id"`
		BackupDriveID   string `json:"backup_drive_id"`
	}
	if err := c.postJSON(ctx, "/v2/user/get", map[string]any{}, map[string]string{
		"Authorization": "Bearer " + accessToken,
	}, &user); err != nil {
		return "", "", err
	}
	userID = strings.TrimSpace(user.UserID)
	if userID == "" {
		return "", "", fmt.Errorf("阿里云盘未返回账号标识，请重新登录")
	}
	driveID = firstNonEmpty(user.DefaultDriveID, user.ResourceDriveID, user.BackupDriveID, fallbackDrive)
	c.mu.Lock()
	if c.accessToken == accessToken {
		c.userID = userID
		c.userIDKey = accessToken
		if driveID != "" {
			c.driveID = driveID
		}
	}
	c.mu.Unlock()
	return userID, driveID, nil
}

func (c *aliClient) invalidateAliDevice(userID string) {
	_ = clientIdentities.updateAliDevice(userID, func(id *aliDeviceIdentity) {
		id.SessionID = ""
		id.Signature = ""
		id.ExpiresAtUnix = 0
	})
}

// ensureDeviceSession creates (or reuses) a persistent signed web-device
// session. Alipan accepts signed account requests for ~25 minutes per session.
func (c *aliClient) ensureDeviceSession(ctx context.Context, accessToken, userID string) (deviceID, signature string, err error) {
	c.deviceMu.Lock()
	defer c.deviceMu.Unlock()

	id, err := clientIdentities.aliDevice(userID)
	if err != nil {
		return "", "", err
	}
	if id.Signature != "" && id.SessionID != "" &&
		id.ExpiresAtUnix > time.Now().Add(60*time.Second).UnixMilli() {
		return id.DeviceID, id.Signature, nil
	}
	signature, publicKey, err := aliSignDevice(id.PrivateKey, id.DeviceID, userID, 0)
	if err != nil {
		return "", "", err
	}
	payload, err := json.Marshal(map[string]any{
		"deviceName": "幕光匣",
		"modelName":  "Windows网页版",
		"pubKey":     publicKey,
	})
	if err != nil {
		return "", "", err
	}
	for attempt := 0; attempt < 2; attempt++ {
		headers := c.aliSignedHeaders(accessToken, id.DeviceID, signature, "", nil)
		status, raw, err := c.doAliPost(ctx, "/users/v1/users/device/create_session", payload, headers)
		if err != nil {
			return "", "", err
		}
		code, message := aliResponseCodeMessage(raw)
		if (status == http.StatusUnauthorized || aliAuthCodeError(code)) &&
			attempt == 0 && c.canRefresh() {
			c.invalidateAccessToken()
			accessToken, _, err = c.ensureAccessToken(ctx)
			if err != nil {
				return "", "", err
			}
			continue
		}
		if status < 200 || status >= 300 || (code != "" && code != "0") {
			if aliAuthCodeError(code) || status == http.StatusUnauthorized {
				return "", "", &AuthRequiredError{Provider: ProviderAli, Reason: "阿里云盘登录已过期，请重新登录"}
			}
			if message == "" {
				message = code
			}
			if message == "" {
				message = fmt.Sprintf("HTTP %d", status)
			}
			return "", "", fmt.Errorf("阿里云盘设备会话创建失败：%s", message)
		}
		var created struct {
			Result  bool `json:"result"`
			Success bool `json:"success"`
		}
		if err := json.Unmarshal(raw, &created); err != nil {
			return "", "", fmt.Errorf("解析阿里云盘设备会话响应失败：%w", err)
		}
		if !created.Result && !created.Success {
			return "", "", fmt.Errorf("阿里云盘设备会话创建失败，请在官网检查已登录设备后重新登录")
		}
		expires := time.Now().Add(25 * time.Minute).UnixMilli()
		_ = clientIdentities.updateAliDevice(userID, func(id *aliDeviceIdentity) {
			id.SessionID = newUUIDv4()
			id.Signature = signature
			id.ExpiresAtUnix = expires
		})
		return id.DeviceID, signature, nil
	}
	return "", "", &AuthRequiredError{Provider: ProviderAli, Reason: "阿里云盘登录已过期，请重新登录"}
}

// postSignedJSON performs an account-bound request with the persistent device
// signature, refreshing the token or device session once when the server
// explicitly rejects either one.
func (c *aliClient) postSignedJSON(ctx context.Context, endpoint string, body any, extraHeaders map[string]string, canary string, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	var tokenRenewed, deviceRenewed bool
	for attempt := 0; attempt < 3; attempt++ {
		accessToken, _, err := c.ensureAccessToken(ctx)
		if err != nil {
			return err
		}
		userID, _, err := c.accountInfo(ctx, accessToken, "")
		if err != nil {
			return err
		}
		deviceID, signature, err := c.ensureDeviceSession(ctx, accessToken, userID)
		if err != nil {
			return err
		}
		status, raw, err := c.doAliPost(ctx, endpoint, payload,
			c.aliSignedHeaders(accessToken, deviceID, signature, canary, extraHeaders))
		if err != nil {
			return err
		}
		code, message := aliResponseCodeMessage(raw)
		if (status == http.StatusUnauthorized || aliAuthCodeError(code)) && !tokenRenewed {
			tokenRenewed = true
			if c.canRefresh() {
				c.invalidateAccessToken()
				continue
			}
		}
		if aliDeviceCodeError(code) && !deviceRenewed {
			deviceRenewed = true
			c.invalidateAliDevice(userID)
			continue
		}
		if status == http.StatusUnauthorized || aliAuthCodeError(code) {
			return &AuthRequiredError{Provider: ProviderAli, Reason: "阿里云盘登录已过期，请重新登录"}
		}
		if status < 200 || status >= 300 {
			if message == "" {
				message = code
			}
			if message == "" {
				message = fmt.Sprintf("HTTP %d", status)
			}
			return fmt.Errorf("阿里云盘返回错误：%s", message)
		}
		if code != "" && code != "0" {
			if message == "" {
				message = code
			}
			return fmt.Errorf("阿里云盘返回错误：%s", message)
		}
		if out != nil {
			return json.Unmarshal(raw, out)
		}
		return nil
	}
	return &AuthRequiredError{Provider: ProviderAli, Reason: "阿里云盘会话失效，请重新登录"}
}

func (c *aliClient) CheckAuth(ctx context.Context) (AuthStatus, error) {
	_, _, err := c.ensureAccessToken(ctx)
	if err != nil {
		return AuthStatus{Provider: ProviderAli}, err
	}
	return AuthStatus{
		Provider: ProviderAli,
		Valid:    true,
		VIP:      "已登录",
		Summary:  "阿里云盘已登录",
	}, nil
}

func (c *aliClient) shareToken(ctx context.Context, shareID, passcode string) (string, error) {
	key := shareID + "\x00" + passcode
	c.mu.Lock()
	if cached, ok := c.shareTokens[key]; ok && time.Now().Before(cached.expires) {
		c.mu.Unlock()
		return cached.token, nil
	}
	c.mu.Unlock()

	var resp struct {
		ShareToken string `json:"share_token"`
	}
	err := c.postJSON(ctx, "/v2/share_link/get_share_token", map[string]string{
		"share_id":  shareID,
		"share_pwd": passcode,
	}, nil, &resp)
	if err != nil {
		return "", err
	}
	if resp.ShareToken == "" {
		return "", fmt.Errorf("未获取到阿里云盘分享令牌，分享可能已失效或需要提取码")
	}
	c.mu.Lock()
	c.shareTokens[key] = cachedStoken{token: resp.ShareToken, expires: time.Now().Add(10 * time.Minute)}
	c.mu.Unlock()
	return resp.ShareToken, nil
}

func (c *aliClient) ExpandShare(ctx context.Context, ref ShareRef) ([]FileItem, error) {
	stoken, err := c.shareToken(ctx, ref.ShareID, ref.Passcode)
	if err != nil {
		return nil, err
	}
	type dirTask struct {
		fid   string
		depth int
	}
	queue := []dirTask{{fid: "root", depth: 0}}
	visited := 0
	var files []FileItem

	for len(queue) > 0 && visited < maxShareDirs && len(files) < maxShareFiles {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cur := queue[0]
		queue = queue[1:]
		visited++

		var resp struct {
			Items []struct {
				FileID string `json:"file_id"`
				Name   string `json:"name"`
				Type   string `json:"type"`
				Size   int64  `json:"size"`
			} `json:"items"`
		}
		err := c.postJSON(ctx, "/adrive/v3/file/list", map[string]any{
			"share_id":        ref.ShareID,
			"parent_file_id":  cur.fid,
			"limit":           100,
			"order_by":        "name",
			"order_direction": "ASC",
		}, map[string]string{"x-share-token": stoken}, &resp)
		if err != nil {
			if len(files) > 0 {
				break
			}
			return nil, err
		}
		for _, item := range resp.Items {
			if item.Type == "folder" {
				if cur.depth+1 < maxShareDepth && item.FileID != "" {
					queue = append(queue, dirTask{fid: item.FileID, depth: cur.depth + 1})
				}
				continue
			}
			if !IsVideoFilename(item.Name) {
				continue
			}
			files = append(files, FileItem{
				Provider: ProviderAli,
				ShareID:  ref.ShareID,
				Passcode: ref.Passcode,
				FileID:   item.FileID,
				Name:     item.Name,
				Size:     item.Size,
			})
			if len(files) >= maxShareFiles {
				break
			}
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("此阿里云盘分享中没有找到可播放的视频文件")
	}
	sort.SliceStable(files, func(i, j int) bool {
		return NaturalLess(files[i].Name, files[j].Name)
	})
	return files, nil
}

func (c *aliClient) ResolvePlayback(ctx context.Context, item FileItem) (catalog.Playback, error) {
	accessToken, driveID, err := c.ensureAccessToken(ctx)
	if err != nil {
		return catalog.Playback{}, err
	}
	userID, driveID, err := c.accountInfo(ctx, accessToken, driveID)
	if err != nil {
		return catalog.Playback{}, err
	}
	stoken, err := c.shareToken(ctx, item.ShareID, item.Passcode)
	if err != nil {
		return catalog.Playback{}, err
	}
	// 阿里云盘开放平台路线：播放前把分享视频临时复制到资源库，再通过
	// live_transcoding / 原画下载接口取直链（可获得 4K 级原始清晰度）。
	// 开放平台或 OpenList 授权暂时不可用时，继续回退到下面的网页分享播放。
	if pb, openErr := c.resolveAliSharePlaybackOpen(ctx, accessToken, userID, stoken, item); openErr == nil {
		return pb, nil
	}
	var preview struct {
		VideoPreviewPlayInfo struct {
			LiveTranscodingTaskList []struct {
				TemplateID string `json:"template_id"`
				Status     string `json:"status"`
				URL        string `json:"url"`
			} `json:"live_transcoding_task_list"`
		} `json:"video_preview_play_info"`
	}
	err = c.postSignedJSON(ctx, "/v2/file/get_share_video_preview_play_info", map[string]any{
		"share_id":        item.ShareID,
		"file_id":         item.FileID,
		"category":        "live_transcoding",
		"template_id":     "",
		"get_preview_url": true,
	}, map[string]string{
		"x-share-token": stoken,
	}, "", &preview)
	if err != nil {
		return catalog.Playback{}, err
	}
	baseHeaders := map[string]string{
		"User-Agent": aliUA,
		"Referer":    aliReferer,
	}
	var allStreams []catalog.Stream
	var hdStreams []catalog.Stream
	for _, task := range preview.VideoPreviewPlayInfo.LiveTranscodingTaskList {
		u := strings.TrimSpace(task.URL)
		if u == "" {
			continue
		}
		q := strings.ToLower(strings.TrimSpace(task.TemplateID))
		stream := catalog.Stream{
			Label:          transcodeLabel(q, 0, 0),
			Quality:        q,
			URL:            u,
			Headers:        maps.Clone(baseHeaders),
			Filename:       "stream.m3u8",
			NativePlayable: true,
			IsHLS:          true,
		}
		allStreams = append(allStreams, stream)
		if !isLowTranscodeQuality(q) {
			hdStreams = append(hdStreams, stream)
		}
	}
	streams := hdStreams
	if len(streams) == 0 {
		streams = allStreams
	}
	sort.SliceStable(streams, func(i, j int) bool {
		return resolutionRank(streams[i].Quality) > resolutionRank(streams[j].Quality)
	})
	if len(streams) == 0 {
		return catalog.Playback{}, fmt.Errorf("未获取到阿里云盘转码播放地址，请稍后重试或确认账号权限")
	}
	picked := PickPreferredStream(streams, c.credsFn().EffectiveQuality())
	primary := streams[picked]
	return catalog.Playback{
		URL:      primary.URL,
		Headers:  maps.Clone(primary.Headers),
		Filename: primary.Filename,
		Streams:  streams,
	}, nil
}
