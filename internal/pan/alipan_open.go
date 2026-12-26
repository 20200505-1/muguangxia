package pan

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"zhangping/internal/catalog"
	"zhangping/internal/httpx"
)

const (
	aliOpenScope       = "user:base,file:all:read,file:all:write"
	aliOpenPlayTempPfx = "幕光匣临时播放_"
	aliOpenAPIReferer  = "https://www.aliyundrive.com/"
)

var (
	aliOpenClientPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,256}$`)
	aliOpenTokenPattern  = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]+$`)
	aliOpenCodePattern   = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,512}$`)
	aliOpenSafeCode      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)
	aliOpenControlChars  = regexp.MustCompile(`[\x00-\x20\x7f]`)
)

type aliOpenError struct {
	Code        string
	Status      int
	AuthExpired bool
}

func (e *aliOpenError) Error() string {
	switch e.Code {
	case "NotFound.FileId":
		return "阿里云盘文件已移动或删除"
	case "NotFound.DriveId":
		return "当前阿里存储空间不可访问，请重新打开文件列表"
	case "ForbiddenFileInTheRecycleBin":
		return "文件已在回收站中"
	case "QuotaExhausted.Drive":
		return "阿里云盘空间不足"
	case "TooManyRequests":
		return "阿里开放接口请求过于频繁，请稍后重试"
	}
	if e.AuthExpired {
		return "阿里开放授权需要重新确认，请稍后重试"
	}
	if e.Code != "" {
		return fmt.Sprintf("阿里开放接口返回错误：%s", e.Code)
	}
	return fmt.Sprintf("阿里开放接口请求失败（HTTP %d）", e.Status)
}

func (e *aliOpenError) fileUnavailable() bool {
	switch e.Code {
	case "NotFound.FileId", "NotFound.DriveId", "ForbiddenFileInTheRecycleBin":
		return true
	}
	return false
}

func aliOpenTokenValid(value string) bool {
	return len(value) >= 16 && len(value) <= 16384 && value != "null" && value != "undefined" &&
		aliOpenTokenPattern.MatchString(value)
}

func aliOpenMapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func aliOpenMapBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true") || strings.TrimSpace(v) == "1"
	case float64:
		return v != 0
	}
	return false
}

func aliOpenMapInt64(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	}
	return 0
}

func (c *aliClient) aliOpenNoRedirectClient() *http.Client {
	if c.httpClient == nil {
		return &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	clone := *c.httpClient
	clone.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &clone
}

func (c *aliClient) aliOpenDo(ctx context.Context, method, rawURL string, body []byte, headers map[string]string, limit int64) (int, []byte, http.Header, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, r)
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.aliOpenNoRedirectClient().Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer httpx.DrainAndClose(resp.Body)
	if limit <= 0 {
		limit = 512 << 10
	}
	raw, _, err := httpx.ReadLimit(resp.Body, resp.ContentLength, limit)
	if err != nil {
		return 0, nil, nil, err
	}
	return resp.StatusCode, raw, resp.Header, nil
}

func (c *aliClient) aliOpenParseJSON(status int, raw []byte, service string) (map[string]any, error) {
	if len(raw) > 512<<10 {
		return nil, fmt.Errorf("%s响应过大，请稍后重试", service)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		if status == http.StatusUnauthorized {
			return nil, &aliOpenError{Code: "AccessTokenInvalid", Status: status, AuthExpired: true}
		}
		return nil, &aliOpenError{Code: "InvalidResponse", Status: status}
	}
	code := ""
	if v, ok := data["code"]; ok && v != nil {
		switch cv := v.(type) {
		case string:
			code = strings.TrimSpace(cv)
		case float64:
			code = strconv.FormatInt(int64(cv), 10)
		}
	}
	if status == http.StatusUnauthorized || aliAuthCodeError(code) {
		return nil, &aliOpenError{Code: "AccessTokenInvalid", Status: status, AuthExpired: true}
	}
	success, hasSuccess := data["success"]
	successFalse := false
	if hasSuccess {
		if b, ok := success.(bool); ok {
			successFalse = !b
		}
	}
	if status >= 200 && status < 300 && (code == "" || code == "0") && !successFalse {
		return data, nil
	}
	safe := ""
	if aliOpenSafeCode.MatchString(code) {
		safe = code
	}
	return nil, &aliOpenError{Code: safe, Status: status}
}

func (c *aliClient) aliOpenIsAuthExpired(err error) bool {
	var openErr *aliOpenError
	return errors.As(err, &openErr) && openErr.AuthExpired
}

// aliOpenAccessToken returns a cached open-platform token bound to the signed-in
// Alipan account, or obtains a fresh one through the OpenList OAuth broker from
// the user's local web login token. Nothing is sent to any MuGuangXia server.
func (c *aliClient) aliOpenAccessToken(ctx context.Context, webAccessToken, userID string) (string, error) {
	if userID == "" {
		return "", fmt.Errorf("阿里云盘未返回账号标识，无法使用开放播放接口")
	}
	cached := clientIdentities.aliOpenToken(userID)
	if aliOpenTokenValid(cached.AccessToken) &&
		(cached.UserID == "" || cached.UserID == userID) &&
		cached.ExpiresAt > time.Now().Add(2*time.Minute).UnixMilli() {
		return cached.AccessToken, nil
	}
	return c.aliOpenAuthorize(ctx, webAccessToken, userID)
}

func (c *aliClient) aliOpenValidateCallback(raw string) (*url.URL, bool) {
	if len(raw) == 0 || len(raw) > 8192 || aliOpenControlChars.MatchString(raw) {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() != "api.oplist.org" ||
		(u.Port() != "" && u.Port() != "443") || u.User != nil ||
		u.Path != "/alicloud/callback" || u.Fragment != "" || u.RawQuery != "" {
		return nil, false
	}
	return u, true
}

func (c *aliClient) aliOpenAuthorizeOnce(ctx context.Context, webAccessToken, userID string) (aliOpenIdentity, error) {
	// 1. Ask OpenList for the Aliyun OAuth authorize endpoint and parameters.
	q := url.Values{}
	q.Set("driver", "alicloud")
	q.Set("driver_txt", "alicloud_go")
	q.Set("server_use", "true")
	status, raw, _, err := c.aliOpenDo(ctx, http.MethodGet, c.openOAuthBase+"/requests?"+q.Encode(), nil,
		map[string]string{"User-Agent": aliUA}, 512<<10)
	if err != nil {
		return aliOpenIdentity{}, fmt.Errorf("连接阿里开放授权服务失败：%w", err)
	}
	bootstrap, err := c.aliOpenParseJSON(status, raw, "OpenList 授权服务")
	if err != nil {
		return aliOpenIdentity{}, err
	}
	address := aliOpenMapString(bootstrap, "text")
	authURL, err := url.Parse(address)
	if len(address) == 0 || len(address) > 8192 || aliOpenControlChars.MatchString(address) ||
		err != nil || authURL.Scheme != "https" || authURL.User != nil ||
		(authURL.Hostname() != "openapi.aliyundrive.com" && authURL.Hostname() != "open.aliyundrive.com") ||
		(authURL.Port() != "" && authURL.Port() != "443") ||
		authURL.Path != "/oauth/authorize" || authURL.Fragment != "" {
		return aliOpenIdentity{}, fmt.Errorf("OpenList 未返回有效的阿里授权地址，请稍后重试")
	}
	params := authURL.Query()
	clientID := params.Get("client_id")
	redirectRaw := params.Get("redirect_uri")
	state := params.Get("state")
	callbackURL, ok := c.aliOpenValidateCallback(redirectRaw)
	if !aliOpenClientPattern.MatchString(clientID) || !ok || len(state) > 2048 ||
		strings.ContainsAny(state, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f\x7f") {
		return aliOpenIdentity{}, fmt.Errorf("OpenList 返回的阿里授权参数无效，请稍后重试")
	}

	// 2. Authorize the OpenList app with the local web login token.
	q = url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", callbackURL.String())
	q.Set("scope", aliOpenScope)
	if state != "" {
		q.Set("state", state)
	}
	q.Set("response_type", "code")
	authBody, _ := json.Marshal(map[string]any{"authorize": 1, "scope": aliOpenScope})
	status, raw, _, err = c.aliOpenDo(ctx, http.MethodPost, c.openAuthorizeURL+"?"+q.Encode(), authBody,
		map[string]string{
			"Authorization": "Bearer " + webAccessToken,
			"User-Agent":    aliUA,
			"Referer":       aliOpenAPIReferer,
			"Content-Type":  "application/json; charset=utf-8",
		}, 512<<10)
	if err != nil {
		return aliOpenIdentity{}, fmt.Errorf("阿里开放授权请求失败：%w", err)
	}
	authData, err := c.aliOpenParseJSON(status, raw, "阿里开放授权")
	if err != nil {
		return aliOpenIdentity{}, err
	}
	returnedRaw := aliOpenMapString(authData, "redirectUri")
	returnedURL, err := url.Parse(returnedRaw)
	if len(returnedRaw) == 0 || len(returnedRaw) > 8192 || aliOpenControlChars.MatchString(returnedRaw) ||
		err != nil || returnedURL.Scheme != "https" || returnedURL.Hostname() != "api.oplist.org" ||
		(returnedURL.Port() != "" && returnedURL.Port() != "443") || returnedURL.User != nil ||
		returnedURL.Path != "/alicloud/callback" || returnedURL.Fragment != "" {
		return aliOpenIdentity{}, fmt.Errorf("阿里未返回有效的开放授权结果，请稍后重试")
	}
	returnedQuery := returnedURL.Query()
	if state != "" && returnedQuery.Get("state") != state {
		return aliOpenIdentity{}, fmt.Errorf("阿里开放授权状态校验失败，请稍后重试")
	}
	code := returnedQuery.Get("code")
	if !aliOpenCodePattern.MatchString(code) {
		return aliOpenIdentity{}, fmt.Errorf("阿里未返回开放授权码，请稍后重试")
	}

	// 3. Exchange the one-time authorization code through OpenList. The response
	// redirect fragment contains the open-platform credentials; only this one
	// authorization code is sent to OpenList, and the redirect is not followed.
	q = url.Values{}
	q.Set("code", code)
	status, _, header, err := c.aliOpenDo(ctx, http.MethodGet, c.openOAuthBase+"/callback?"+q.Encode(), nil,
		map[string]string{
			"Cookie":     "server_use=true; driver_txt=alicloud_go",
			"User-Agent": aliUA,
		}, 64<<10)
	if err != nil {
		// Do not wrap the network error: its URL contains the one-time code.
		return aliOpenIdentity{}, fmt.Errorf("OpenList 授权换取失败，请稍后重试")
	}
	location := header.Get("Location")
	if status != http.StatusMovedPermanently && status != http.StatusFound && status != http.StatusSeeOther &&
		status != http.StatusTemporaryRedirect && status != http.StatusPermanentRedirect || len(location) == 0 || len(location) > 96<<10 {
		return aliOpenIdentity{}, fmt.Errorf("OpenList 授权换取失败，请稍后重试")
	}
	fragURL, err := url.Parse(location)
	if err != nil || len(fragURL.Fragment) == 0 || len(fragURL.Fragment) > 64<<10 {
		return aliOpenIdentity{}, fmt.Errorf("OpenList 未返回有效的阿里开放凭据，请稍后重试")
	}
	decoded, err := decodeAliOpenFragment(fragURL.Fragment)
	if err != nil {
		return aliOpenIdentity{}, fmt.Errorf("OpenList 未返回有效的阿里开放凭据，请稍后重试")
	}
	var tokens struct {
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		TokenType    string          `json:"token_type"`
		UserID       string          `json:"user_id"`
		ExpireTime   json.RawMessage `json:"expire_time"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(decoded, &tokens); err != nil {
		return aliOpenIdentity{}, fmt.Errorf("OpenList 未返回有效的阿里开放凭据，请稍后重试")
	}
	if tokens.TokenType == "" {
		tokens.TokenType = "Bearer"
	}
	if !aliOpenTokenValid(tokens.AccessToken) ||
		(tokens.RefreshToken != "" && !aliOpenTokenValid(tokens.RefreshToken)) ||
		!strings.EqualFold(strings.TrimSpace(tokens.TokenType), "bearer") {
		return aliOpenIdentity{}, fmt.Errorf("OpenList 返回的阿里开放凭据无效，请稍后重试")
	}
	openUserID := strings.TrimSpace(tokens.UserID)
	if openUserID != "" && openUserID != userID {
		return aliOpenIdentity{}, fmt.Errorf("阿里开放授权账号不一致，请重新登录")
	}
	expiresAt := aliOpenEpochMillis(tokens.ExpireTime)
	if expiresAt == 0 {
		seconds := int64(7200)
		if n := aliOpenRawInt(tokens.ExpiresIn); n > 0 {
			seconds = n
		}
		expiresAt = time.Now().Add(time.Duration(seconds) * time.Second).UnixMilli()
	}
	if expiresAt <= time.Now().Add(2*time.Minute).UnixMilli() {
		return aliOpenIdentity{}, fmt.Errorf("阿里开放授权已过期，请重新播放")
	}
	identity := aliOpenIdentity{
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		ExpiresAt:    expiresAt,
		UserID:       firstNonEmpty(openUserID, userID),
	}
	// Saved locally only (pan_client_state.json, 0600); never uploaded or logged.
	_ = clientIdentities.setAliOpenToken(userID, identity)
	return identity, nil
}

func decodeAliOpenFragment(fragment string) ([]byte, error) {
	// Allow optional URL-safe characters and missing padding while still
	// requiring a proper base64 JSON object.
	raw := strings.TrimSpace(fragment)
	if raw == "" {
		return nil, fmt.Errorf("empty fragment")
	}
	decoders := []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding}
	for _, enc := range decoders {
		if b, err := enc.DecodeString(raw); err == nil {
			b = bytes.TrimSpace(b)
			if len(b) > 0 && b[0] == '{' {
				return b, nil
			}
		}
	}
	return nil, fmt.Errorf("invalid base64 fragment")
}

func aliOpenRawInt(raw json.RawMessage) int64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	if strings.HasPrefix(s, `"`) {
		var v string
		if json.Unmarshal(raw, &v) == nil {
			s = strings.TrimSpace(v)
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(f)
	}
	return 0
}

func aliOpenEpochMillis(raw json.RawMessage) int64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	if strings.HasPrefix(s, `"`) {
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return 0
		}
		v = strings.TrimSpace(v)
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return aliOpenNormalizeMillis(n)
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, v); err == nil {
				return t.UnixMilli()
			}
		}
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return aliOpenNormalizeMillis(n)
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return aliOpenNormalizeMillis(int64(f))
	}
	return 0
}

func aliOpenNormalizeMillis(n int64) int64 {
	if n <= 0 {
		return 0
	}
	if n < 100000000000 {
		return n * 1000
	}
	return n
}

func (c *aliClient) aliOpenAuthorize(ctx context.Context, webAccessToken, userID string) (string, error) {
	webToken := webAccessToken
	for attempt := 0; attempt < 2; attempt++ {
		identity, err := c.aliOpenAuthorizeOnce(ctx, webToken, userID)
		if err == nil {
			return identity.AccessToken, nil
		}
		if c.aliOpenIsAuthExpired(err) && attempt == 0 {
			// Local web token may have expired between API calls; refresh once
			// from the saved refresh token, then retry the open authorization.
			if c.canRefresh() {
				c.invalidateAccessToken()
				if refreshed, _, reErr := c.ensureAccessToken(ctx); reErr == nil && refreshed != "" {
					webToken = refreshed
					continue
				}
			}
			return "", &AuthRequiredError{Provider: ProviderAli, Reason: "阿里云盘登录已过期，请重新网页登录"}
		}
		return "", err
	}
	return "", &AuthRequiredError{Provider: ProviderAli, Reason: "阿里云盘登录已过期，请重新网页登录"}
}

func (c *aliClient) aliOpenAPIRequest(ctx context.Context, webAccessToken, userID, path string, body any) (map[string]any, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	endpoint := c.openAPIBase + "/" + strings.TrimLeft(path, "/")
	currentWeb := webAccessToken
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		token, err := c.aliOpenAccessToken(ctx, currentWeb, userID)
		if err != nil {
			return nil, err
		}
		status, raw, _, err := c.aliOpenDo(ctx, http.MethodPost, endpoint, payload,
			map[string]string{
				"Authorization": "Bearer " + token,
				"User-Agent":    aliUA,
				"Referer":       aliOpenAPIReferer,
				"Content-Type":  "application/json; charset=utf-8",
			}, 512<<10)
		if err != nil {
			return nil, fmt.Errorf("阿里开放接口请求失败：%w", err)
		}
		data, err := c.aliOpenParseJSON(status, raw, "阿里开放接口")
		if err != nil {
			if c.aliOpenIsAuthExpired(err) && attempt < 2 {
				clientIdentities.clearAliOpenToken(userID)
				if attempt == 0 && c.canRefresh() {
					c.invalidateAccessToken()
					if refreshed, _, reErr := c.ensureAccessToken(ctx); reErr == nil && refreshed != "" {
						currentWeb = refreshed
					}
				}
				continue
			}
			return nil, err
		}
		return data, nil
	}
	return nil, fmt.Errorf("阿里开放授权暂不可用，请稍后重新播放")
}

func (c *aliClient) postAliShareJSON(ctx context.Context, accessToken, shareToken, endpoint string, body any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	headers := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"x-share-token": shareToken,
	}
	status, raw, err := c.doAliPost(ctx, endpoint, payload, headers)
	if err != nil {
		return err
	}
	return c.handleAliResponse(status, raw, out)
}

func aliOpenPlaybackLabel(templateID string, width int) string {
	tpl := strings.ToLower(strings.TrimSpace(templateID))
	q := ""
	switch tpl {
	case "ld":
		q = "low"
	case "sd":
		q = "normal"
	case "hd":
		q = "high"
	case "fhd", "1080p", "super":
		q = "super"
	case "qhd", "2k":
		q = "2k"
	case "uhd", "4k":
		q = "4k"
	}
	if q == "" {
		switch {
		case width >= 3600:
			q = "4k"
		case width >= 2300:
			q = "2k"
		case width >= 1700:
			q = "super"
		case width >= 1200:
			q = "high"
		case width >= 900:
			q = "normal"
		default:
			q = "low"
		}
	}
	return transcodeLabel(q, 0, 0)
}

func aliOpenTemplateWidth(task map[string]any) int {
	if w := int(aliOpenMapInt64(task, "template_width")); w > 0 {
		return w
	}
	switch strings.ToUpper(strings.TrimSpace(aliOpenMapString(task, "template_id"))) {
	case "LD":
		return 640
	case "SD":
		return 960
	case "HD":
		return 1280
	case "FHD":
		return 1920
	case "QHD":
		return 2560
	case "UHD":
		return 3840
	}
	return 0
}

func aliValidStreamURL(raw string) (string, bool) {
	if raw == "" || aliOpenControlChars.MatchString(raw) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", false
	}
	return raw, true
}

func (c *aliClient) aliOpenPlayback(ctx context.Context, webAccessToken, userID, driveID, fileID, name string, size int64) (catalog.Playback, error) {
	headers := map[string]string{
		"User-Agent": aliUA,
		"Referer":    aliDownloadReferer,
	}
	preview, previewErr := c.aliOpenAPIRequest(ctx, webAccessToken, userID, "openFile/getVideoPreviewPlayInfo", map[string]any{
		"drive_id":       driveID,
		"file_id":        fileID,
		"category":       "live_transcoding",
		"url_expire_sec": "14400",
	})
	if previewErr == nil {
		if pf := aliOpenMapString(preview, "file_id"); pf != "" && pf != fileID {
			return catalog.Playback{}, fmt.Errorf("阿里返回的视频标识不一致，请刷新列表后重试")
		}
		if pd := aliOpenMapString(preview, "drive_id"); pd != "" && pd != driveID {
			return catalog.Playback{}, fmt.Errorf("阿里返回的存储空间标识不一致，请刷新列表后重试")
		}
		var candidates []catalog.Stream
		widths := map[string]int{}
		previewInfo, _ := preview["video_preview_play_info"].(map[string]any)
		var tasks []any
		if previewInfo != nil {
			if list, ok := previewInfo["quick_video_list"].([]any); ok {
				tasks = list
			} else if list, ok := previewInfo["live_transcoding_task_list"].([]any); ok {
				tasks = list
			}
		}
		for _, rawTask := range tasks {
			task, ok := rawTask.(map[string]any)
			if !ok {
				continue
			}
			status := strings.ToLower(aliOpenMapString(task, "status"))
			if status != "" && status != "finished" {
				continue
			}
			streamURL, ok := aliValidStreamURL(aliOpenMapString(task, "url"))
			if !ok {
				continue
			}
			width := aliOpenTemplateWidth(task)
			tpl := aliOpenMapString(task, "template_id")
			label := aliOpenPlaybackLabel(tpl, width)
			quality := strings.ToLower(tpl)
			if quality == "" {
				quality = strings.ToLower(strings.TrimSuffix(strings.ToLower(label), " 转码"))
			}
			candidates = append(candidates, catalog.Stream{
				Label:          label,
				Quality:        quality,
				URL:            streamURL,
				Headers:        map[string]string{"User-Agent": aliUA, "Referer": aliDownloadReferer},
				Filename:       "stream.m3u8",
				NativePlayable: true,
				IsHLS:          true,
			})
			widths[streamURL] = width
		}
		if len(candidates) > 0 {
			sort.SliceStable(candidates, func(i, j int) bool {
				wi, wj := widths[candidates[i].URL], widths[candidates[j].URL]
				if wi != wj {
					return wi > wj
				}
				return resolutionRank(candidates[i].Quality) > resolutionRank(candidates[j].Quality)
			})
			picked := PickPreferredStream(candidates, c.credsFn().EffectiveQuality())
			primary := candidates[picked]
			return catalog.Playback{
				URL:      primary.URL,
				Headers:  mapsCloneString(primary.Headers),
				Filename: primary.Filename,
				Streams:  candidates,
			}, nil
		}
		// Empty preview list: fall through to original-file playback.
	} else {
		var openErr *aliOpenError
		if errors.As(previewErr, &openErr) && openErr.fileUnavailable() {
			return catalog.Playback{}, previewErr
		}
		// Open preview not available (e.g. unsupported template or temporary
		// error): fall back to openFile/getDownloadUrl for original quality.
	}

	original, err := c.aliOpenAPIRequest(ctx, webAccessToken, userID, "openFile/getDownloadUrl", map[string]any{
		"drive_id": driveID,
		"file_id":  fileID,
	})
	if err != nil {
		return catalog.Playback{}, err
	}
	if fid := aliOpenMapString(original, "file_id"); fid != "" && fid != fileID {
		return catalog.Playback{}, fmt.Errorf("阿里返回的原文件标识不一致，请刷新列表后重试")
	}
	if did := aliOpenMapString(original, "drive_id"); did != "" && did != driveID {
		return catalog.Playback{}, fmt.Errorf("阿里返回的存储空间标识不一致，请刷新列表后重试")
	}
	if strings.EqualFold(aliOpenMapString(original, "type"), "folder") {
		return catalog.Playback{}, fmt.Errorf("阿里返回的是文件夹，无法播放")
	}
	if osz := aliOpenMapInt64(original, "size"); osz > 0 && size > 0 && osz != size {
		return catalog.Playback{}, fmt.Errorf("阿里源文件大小已变化，请刷新列表后重试")
	}
	streamURL, ok := aliValidStreamURL(aliOpenMapString(original, "url"))
	if !ok {
		return catalog.Playback{}, fmt.Errorf("阿里开放接口未返回原画播放地址")
	}
	quality := "original"
	label := "原画"
	if name != "" {
		label = "原画 · " + ContainerLabel(name)
	}
	stream := catalog.Stream{
		Label:          label,
		Quality:        quality,
		URL:            streamURL,
		Headers:        mapsCloneString(headers),
		Filename:       name,
		NativePlayable: IsNativePlayableFilename(name),
		IsOriginal:     true,
		Size:           size,
		IsHLS:          strings.Contains(strings.ToLower(streamURL), ".m3u8"),
	}
	return catalog.Playback{
		URL:      stream.URL,
		Headers:  mapsCloneString(stream.Headers),
		Filename: stream.Filename,
		Streams:  []catalog.Stream{stream},
	}, nil
}

func mapsCloneString(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (c *aliClient) aliOpenCreateTempFolder(ctx context.Context, webAccessToken, userID, driveID string) (string, string, error) {
	name := fmt.Sprintf("%s%d", aliOpenPlayTempPfx, time.Now().UnixNano())
	data, err := c.aliOpenAPIRequest(ctx, webAccessToken, userID, "openFile/create", map[string]any{
		"drive_id":        driveID,
		"parent_file_id":  "root",
		"name":            name,
		"type":            "folder",
		"check_name_mode": "refuse",
	})
	if err != nil {
		return "", "", err
	}
	folderID := aliOpenMapString(data, "file_id")
	if folderID == "" || strings.EqualFold(aliOpenMapString(data, "type"), "file") || aliOpenMapBool(data, "exist") {
		return "", "", fmt.Errorf("阿里未创建新的播放临时目录，请稍后重试")
	}
	return folderID, name, nil
}

func (c *aliClient) aliOpenListFolder(ctx context.Context, webAccessToken, userID, driveID, parentID string) ([]map[string]any, error) {
	data, err := c.aliOpenAPIRequest(ctx, webAccessToken, userID, "openFile/list", map[string]any{
		"drive_id":       driveID,
		"parent_file_id": parentID,
		"limit":          100,
	})
	if err != nil {
		return nil, err
	}
	if aliOpenMapString(data, "next_marker") != "" {
		return nil, fmt.Errorf("阿里播放临时目录返回异常，请稍后重试")
	}
	rawItems, ok := data["items"].([]any)
	if !ok {
		return nil, fmt.Errorf("阿里播放临时目录返回异常，请稍后重试")
	}
	items := make([]map[string]any, 0, len(rawItems))
	for _, raw := range rawItems {
		if m, ok := raw.(map[string]any); ok {
			items = append(items, m)
		}
	}
	return items, nil
}

func scheduleAliPlaybackTempCleanup(c *aliClient, driveID, folderID string) {
	if c == nil || driveID == "" || folderID == "" {
		return
	}
	// The copied temp file must stay readable while HLS / original playback is
	// active, so remove it after a grace period; CleanupAliTemp also sweeps any
	// leftovers from previous sessions.
	time.AfterFunc(3*time.Hour, func() {
		c.bestEffortTrashAliFolder(driveID, folderID)
	})
}

// resolveAliSharePlaybackOpen follows the open-platform share playback route:
// copy the shared video into a temporary folder in the resource drive, then
// resolve the highest live-transcoding rendition or original download URL.
func (c *aliClient) resolveAliSharePlaybackOpen(ctx context.Context, webAccessToken, userID, shareToken string, item FileItem) (catalog.Playback, error) {
	info, err := c.aliOpenAPIRequest(ctx, webAccessToken, userID, "user/getDriveInfo", map[string]any{})
	if err != nil {
		return catalog.Playback{}, err
	}
	if infoUser := aliOpenMapString(info, "user_id"); infoUser != "" && userID != "" && infoUser != userID {
		return catalog.Playback{}, fmt.Errorf("阿里开放授权账号不一致，请重新登录")
	}
	resourceDrive := aliOpenMapString(info, "resource_drive_id")
	if resourceDrive == "" {
		return catalog.Playback{}, fmt.Errorf("阿里开放接口未返回资源库，无法转存分享视频")
	}
	folderID, _, err := c.aliOpenCreateTempFolder(ctx, webAccessToken, userID, resourceDrive)
	if err != nil {
		return catalog.Playback{}, err
	}
	cleanupNow := func() {
		c.bestEffortTrashAliFolder(resourceDrive, folderID)
	}
	if freshWeb, _, tokenErr := c.ensureAccessToken(ctx); tokenErr == nil && freshWeb != "" {
		webAccessToken = freshWeb
	}
	var copyResp struct {
		FileID      string `json:"file_id"`
		Name        string `json:"name"`
		AsyncTaskID string `json:"async_task_id"`
	}
	copyBody := map[string]any{
		"share_id":          item.ShareID,
		"file_id":           item.FileID,
		"auto_rename":       true,
		"to_parent_file_id": folderID,
		"to_drive_id":       resourceDrive,
	}
	if err := c.postAliShareJSON(ctx, webAccessToken, shareToken, "/adrive/v2/file/copy", copyBody, &copyResp); err != nil {
		cleanupNow()
		return catalog.Playback{}, err
	}
	if err := c.waitAliTask(ctx, copyResp.AsyncTaskID); err != nil {
		cleanupNow()
		return catalog.Playback{}, err
	}
	savedID := strings.TrimSpace(copyResp.FileID)
	if savedID == "" {
		cleanupNow()
		return catalog.Playback{}, fmt.Errorf("阿里未返回转存后的视频标识，请稍后重试")
	}
	var copiedID, copiedName string
	copiedSize := int64(0)
	var copiedErr error
	for attempt := 0; attempt < 30; attempt++ {
		if err := ctx.Err(); err != nil {
			copiedErr = err
			break
		}
		entries, listErr := c.aliOpenListFolder(ctx, webAccessToken, userID, resourceDrive, folderID)
		if listErr != nil {
			copiedErr = listErr
			break
		}
		matches := 0
		for _, entry := range entries {
			if strings.EqualFold(aliOpenMapString(entry, "type"), "folder") {
				continue
			}
			fid := aliOpenMapString(entry, "file_id")
			ename := firstNonEmpty(aliOpenMapString(entry, "name"), aliOpenMapString(entry, "file_name"))
			if fid == savedID {
				matches++
				copiedID = fid
				copiedName = firstNonEmpty(ename, copyResp.Name, item.Name)
				copiedSize = aliOpenMapInt64(entry, "size")
			}
		}
		if matches > 1 {
			copiedErr = fmt.Errorf("阿里临时目录出现重复文件，无法确定播放目标")
			break
		}
		if matches == 1 {
			break
		}
		select {
		case <-time.After(700 * time.Millisecond):
		case <-ctx.Done():
			copiedErr = ctx.Err()
		}
	}
	if copiedErr != nil {
		cleanupNow()
		return catalog.Playback{}, copiedErr
	}
	if copiedID == "" {
		cleanupNow()
		return catalog.Playback{}, fmt.Errorf("阿里转存已提交，目标文件暂不可见，请稍后重试")
	}
	if item.Size > 0 && copiedSize > 0 && copiedSize != item.Size {
		cleanupNow()
		return catalog.Playback{}, fmt.Errorf("阿里转存文件大小不一致")
	}
	if copiedSize <= 0 {
		copiedSize = item.Size
	}
	if copiedName == "" {
		copiedName = item.Name
	}
	pb, err := c.aliOpenPlayback(ctx, webAccessToken, userID, resourceDrive, copiedID, copiedName, copiedSize)
	if err != nil {
		cleanupNow()
		return catalog.Playback{}, err
	}
	// Keep the temporary copy readable for playback; schedule delayed cleanup.
	scheduleAliPlaybackTempCleanup(c, resourceDrive, folderID)
	return pb, nil
}

// cleanupAliOpenPlaybackTemps sweeps stale playback temp folders in the
// resource drive when a cached open-platform token is already available.
func (c *aliClient) cleanupAliOpenPlaybackTemps(ctx context.Context, webAccessToken, userID string) int {
	if userID == "" || webAccessToken == "" {
		return 0
	}
	cached := clientIdentities.aliOpenToken(userID)
	if !aliOpenTokenValid(cached.AccessToken) || cached.ExpiresAt <= time.Now().Add(2*time.Minute).UnixMilli() ||
		(cached.UserID != "" && cached.UserID != userID) {
		return 0
	}
	info, err := c.aliOpenAPIRequest(ctx, webAccessToken, userID, "user/getDriveInfo", map[string]any{})
	if err != nil {
		return 0
	}
	resourceDrive := aliOpenMapString(info, "resource_drive_id")
	if resourceDrive == "" {
		return 0
	}
	removed := 0
	marker := ""
	for page := 0; page < 50; page++ {
		req := map[string]any{
			"drive_id":       resourceDrive,
			"parent_file_id": "root",
			"limit":          100,
		}
		if marker != "" {
			req["marker"] = marker
		}
		data, err := c.aliOpenAPIRequest(ctx, webAccessToken, userID, "openFile/list", req)
		if err != nil {
			break
		}
		rawItems, _ := data["items"].([]any)
		for _, raw := range rawItems {
			entry, ok := raw.(map[string]any)
			if !ok || !strings.EqualFold(aliOpenMapString(entry, "type"), "folder") ||
				!strings.HasPrefix(aliOpenMapString(entry, "name"), aliOpenPlayTempPfx) {
				continue
			}
			fid := aliOpenMapString(entry, "file_id")
			if fid == "" {
				continue
			}
			if err := c.trashAliFolder(ctx, resourceDrive, fid); err == nil {
				removed++
			}
		}
		next := aliOpenMapString(data, "next_marker")
		if next == "" || next == marker || len(rawItems) < 100 {
			break
		}
		marker = next
	}
	return removed
}
