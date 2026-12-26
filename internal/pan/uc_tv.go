package pan

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"zhangping/internal/catalog"
)

// UC's TV playback protocol (mirrors Wenxi's UcTvProtocol) lives on a separate
// device grant: after scanning the QR code with the UC app, streaming/download
// endpoints return the highest available quality without sending web cookies or
// TV tokens to the media CDN.
const (
	ucTVAPIBase       = "https://open-api-drive.uc.cn"
	ucTVTokenAPI      = "https://api.extscreen.com/ucdrive/token"
	ucTVClientID      = "5acf882d27b74502b7040b0c65519aa7"
	ucTVSignKey       = "l3srvtd7p42l0d0x1u8d7yc8ye9kki4d"
	ucTVUserAgent     = "Mozilla/5.0 (Linux; U; Android 13; zh-cn; M2004J7AC Build/UKQ1.231108.001) AppleWebKit/533.1 (KHTML, like Gecko) Mobile Safari/533.1"
	ucTVMaxResponse   = 2 << 20
	ucTVMaxSecretSize = 16384
)

var (
	// Package-level endpoints/client so tests can point them at a local server.
	ucTVAPIBaseURL  = ucTVAPIBase
	ucTVTokenAPIURL = ucTVTokenAPI
	ucTVHTTPClient  = &http.Client{Timeout: 20 * time.Second}

	errUCTVAuthorizationRequired = errors.New("UC TV 播放授权已失效，请重新扫码")
)

// UCTVQR is one pending UC TV QR authorization challenge.
type UCTVQR struct {
	DeviceID   string
	QueryToken string
	Image      []byte
	ExpiresAt  time.Time
}

type ucTVTokens struct {
	Access    string
	Refresh   string
	ExpiresAt int64 // Unix milliseconds
}

func ucTVValidSecret(value string) bool {
	if value == "" || len(value) > ucTVMaxSecretSize {
		return false
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func ucTVValidDevice(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, r := range value {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func newUCTVDeviceID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成 UC TV 设备标识失败：%w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func ucTVDeviceParameters(device string, timestamp int64) url.Values {
	ts := fmt.Sprintf("%d", timestamp)
	sum := md5.Sum([]byte(device + ts))
	return url.Values{
		"req_id":        {hex.EncodeToString(sum[:])},
		"app_ver":       {"1.7.2.2"},
		"device_id":     {device},
		"device_brand":  {"Xiaomi"},
		"platform":      {"tv"},
		"device_name":   {"M2004J7AC"},
		"device_model":  {"M2004J7AC"},
		"build_device":  {"M2004J7AC"},
		"build_product": {"M2004J7AC"},
		"device_gpu":    {"Adreno (TM) 550"},
		"activity_rect": {"{}"},
		"channel":       {"UCTVOFFICIALWEB"},
	}
}

func ucTVNoRedirectClient() *http.Client {
	hc := &http.Client{
		Transport: ucTVHTTPClient.Transport,
		Timeout:   ucTVHTTPClient.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if hc.Timeout <= 0 {
		hc.Timeout = 20 * time.Second
	}
	if hc.Transport == nil {
		hc.Transport = http.DefaultTransport
	}
	return hc
}

func ucTVGetJSON(ctx context.Context, device, path string, access string, extra url.Values) (int, map[string]any, error) {
	if !ucTVValidDevice(device) {
		return 0, nil, errors.New("UC TV 设备信息无效，请重新扫码")
	}
	timestamp := time.Now().UnixMilli()
	params := ucTVDeviceParameters(device, timestamp)
	if access != "" {
		params.Set("access_token", access)
	}
	for key, values := range extra {
		params[key] = values
	}
	endpoint := ucTVAPIBaseURL + path + "?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", ucTVUserAgent)
	req.Header.Set("x-pan-tm", fmt.Sprintf("%d", timestamp))
	sign := sha256.Sum256([]byte(fmt.Sprintf("GET&%s&%d&%s", path, timestamp, ucTVSignKey)))
	req.Header.Set("x-pan-token", hex.EncodeToString(sign[:]))
	req.Header.Set("x-pan-client-id", ucTVClientID)
	resp, err := ucTVNoRedirectClient().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, ucTVMaxResponse))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	var data map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&data); err != nil {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return resp.StatusCode, nil, fmt.Errorf("UC TV 接口返回 HTTP %d", resp.StatusCode)
		}
		return resp.StatusCode, nil, fmt.Errorf("解析 UC TV 响应失败：%w", err)
	}
	return resp.StatusCode, data, nil
}

func ucTVIntValue(m map[string]any, key string) (int64, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch t := v.(type) {
	case json.Number:
		n, err := t.Int64()
		return n, err == nil
	case float64:
		return int64(t), true
	case string:
		var n int64
		_, err := fmt.Sscanf(strings.TrimSpace(t), "%d", &n)
		return n, err == nil
	default:
		return 0, false
	}
}

func ucTVStringValue(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	default:
		return ""
	}
}

func ucTVObjectValue(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	obj, _ := m[key].(map[string]any)
	return obj
}

func ucTVIsExpired(status int, data map[string]any) bool {
	if status == http.StatusUnauthorized {
		return true
	}
	errno, _ := ucTVIntValue(data, "errno")
	return errno == 10001 || errno == 11001
}

func ucTVCheckSuccess(status int, data map[string]any, message string) error {
	if ucTVIsExpired(status, data) {
		return fmt.Errorf("%w：%s", errUCTVAuthorizationRequired, message)
	}
	errno, hasErrno := ucTVIntValue(data, "errno")
	if status < 200 || status >= 300 || (hasErrno && errno != 0) {
		return errors.New(message)
	}
	if st, ok := ucTVIntValue(data, "status"); ok && st != 0 && st != 200 {
		return errors.New(message)
	}
	return nil
}

// BeginUCTVAuthorization creates a QR challenge the user scans in the UC app.
func BeginUCTVAuthorization(ctx context.Context, creds Credentials) (UCTVQR, error) {
	if strings.TrimSpace(creds.UCCookie) == "" {
		return UCTVQR{}, &AuthRequiredError{
			Provider: ProviderUC,
			Reason:   "请先完成 UC 网页登录，再授权 TV 播放",
		}
	}
	device := strings.TrimSpace(creds.UCTVDeviceID)
	if !ucTVValidDevice(device) {
		var err error
		device, err = newUCTVDeviceID()
		if err != nil {
			return UCTVQR{}, err
		}
	}
	extra := url.Values{
		"auth_type": {"code"},
		"client_id": {ucTVClientID},
		"scope":     {"netdisk"},
		"qrcode":    {"1"},
		"qr_width":  {"460"},
		"qr_height": {"460"},
	}
	status, data, err := ucTVGetJSON(ctx, device, "/oauth/authorize", "", extra)
	if err != nil {
		return UCTVQR{}, err
	}
	if err := ucTVCheckSuccess(status, data, "获取 UC TV 授权二维码失败，请重试"); err != nil {
		return UCTVQR{}, err
	}
	queryToken := strings.TrimSpace(ucTVStringValue(data, "query_token"))
	if !ucTVValidSecret(queryToken) {
		return UCTVQR{}, errors.New("UC 未返回有效授权凭据，请重新获取二维码")
	}
	raw := strings.TrimSpace(ucTVStringValue(data, "qr_data"))
	if len(raw) > 512*1024 {
		return UCTVQR{}, errors.New("UC 返回的二维码数据过大，请重试")
	}
	if strings.HasPrefix(strings.ToLower(raw), "data:") {
		lower := strings.ToLower(raw)
		validPrefix := strings.HasPrefix(lower, "data:image/png;base64,") ||
			strings.HasPrefix(lower, "data:image/jpg;base64,") ||
			strings.HasPrefix(lower, "data:image/jpeg;base64,")
		if !validPrefix {
			return UCTVQR{}, errors.New("UC 返回的二维码格式无效，请重试")
		}
		if idx := strings.Index(raw, ","); idx >= 0 {
			raw = raw[idx+1:]
		}
	}
	var compact strings.Builder
	compact.Grow(len(raw))
	for _, r := range raw {
		if !unicode.IsSpace(r) {
			compact.WriteRune(r)
		}
	}
	image, err := base64.StdEncoding.DecodeString(compact.String())
	if err != nil {
		return UCTVQR{}, errors.New("UC 返回的二维码数据无效，请重试")
	}
	pngOK := len(image) > 24 && bytes.Equal(image[:8], []byte{137, 80, 78, 71, 13, 10, 26, 10})
	jpegOK := len(image) > 4 && image[0] == 0xff && image[1] == 0xd8 && image[2] == 0xff
	if !pngOK && !jpegOK {
		return UCTVQR{}, errors.New("UC 返回的二维码图片无效，请重试")
	}
	lifetime, ok := ucTVIntValue(data, "expires_in")
	if !ok || lifetime <= 0 {
		lifetime = 300
	}
	if lifetime < 1 {
		lifetime = 1
	}
	if lifetime > 600 {
		lifetime = 600
	}
	return UCTVQR{
		DeviceID:   device,
		QueryToken: queryToken,
		Image:      image,
		ExpiresAt:  time.Now().Add(time.Duration(lifetime) * time.Second),
	}, nil
}

// PollUCTVAuthorization asks UC whether the QR challenge has been confirmed.
// done is false while the user has not finished scanning yet.
func PollUCTVAuthorization(ctx context.Context, creds Credentials, device, queryToken string) (Credentials, bool, error) {
	if !ucTVValidSecret(queryToken) {
		return creds, false, errors.New("二维码已失效，请重新获取")
	}
	if !ucTVValidDevice(device) {
		return creds, false, errors.New("UC TV 设备信息无效，请重新扫码")
	}
	extra := url.Values{
		"client_id":   {ucTVClientID},
		"scope":       {"netdisk"},
		"query_token": {queryToken},
	}
	status, data, err := ucTVGetJSON(ctx, device, "/oauth/code", "", extra)
	if err != nil {
		return creds, false, err
	}
	errno, _ := ucTVIntValue(data, "errno")
	if errno == 11003 {
		return creds, false, nil
	}
	if err := ucTVCheckSuccess(status, data, "二维码已失效或授权未完成，请重新获取"); err != nil {
		return creds, false, err
	}
	code := strings.TrimSpace(ucTVStringValue(data, "code"))
	if code == "" {
		return creds, false, nil
	}
	if !ucTVValidSecret(code) {
		return creds, false, errors.New("UC 返回的授权码无效，请重新扫码")
	}
	tokens, err := ucTVExchange(ctx, device, code, "")
	if err != nil {
		return creds, false, err
	}
	if err := ucTVCheckUser(ctx, device, tokens.Access); err != nil {
		return creds, false, err
	}
	updated := creds
	updated.UCTVDeviceID = device
	updated.UCTVAccessToken = tokens.Access
	updated.UCTVRefreshToken = tokens.Refresh
	updated.UCTVExpiresAt = tokens.ExpiresAt
	return updated, true, nil
}

func ucTVExchange(ctx context.Context, device, code, refresh string) (ucTVTokens, error) {
	if !ucTVValidDevice(device) {
		return ucTVTokens{}, errors.New("UC TV 设备信息无效，请重新扫码")
	}
	if (code == "") == (refresh == "") {
		return ucTVTokens{}, errors.New("UC TV 授权信息不完整，请重新扫码")
	}
	if code != "" && !ucTVValidSecret(code) {
		return ucTVTokens{}, errors.New("UC TV 授权信息不完整，请重新扫码")
	}
	if refresh != "" && !ucTVValidSecret(refresh) {
		return ucTVTokens{}, errors.New("UC TV 播放授权已失效，请重新扫码")
	}
	body := map[string]any{}
	for key, values := range ucTVDeviceParameters(device, time.Now().UnixMilli()) {
		if len(values) > 0 {
			body[key] = values[0]
		}
	}
	if code != "" {
		body["code"] = code
	} else {
		body["refresh_token"] = refresh
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return ucTVTokens{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ucTVTokenAPIURL, bytes.NewReader(payload))
	if err != nil {
		return ucTVTokens{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ucTVUserAgent)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := ucTVNoRedirectClient().Do(req)
	if err != nil {
		return ucTVTokens{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, ucTVMaxResponse))
	if err != nil {
		return ucTVTokens{}, err
	}
	var outer map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&outer); err != nil {
		return ucTVTokens{}, fmt.Errorf("解析 UC TV 授权响应失败：%w", err)
	}
	data := ucTVObjectValue(outer, "data")
	outerCode, _ := ucTVIntValue(outer, "code")
	if refresh != "" {
		if ucTVIsExpired(resp.StatusCode, data) || outerCode == 401 {
			return ucTVTokens{}, errUCTVAuthorizationRequired
		}
		if errno, _ := ucTVIntValue(data, "errno"); errno == 11000 {
			return ucTVTokens{}, errUCTVAuthorizationRequired
		}
	}
	hasErrno := false
	errno, ok := ucTVIntValue(data, "errno")
	if ok {
		hasErrno = true
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || outerCode != 200 ||
		(hasErrno && errno != 0) {
		if code != "" {
			return ucTVTokens{}, errors.New("UC TV 授权交换失败，请重新扫码；若持续失败，请稍后重试")
		}
		return ucTVTokens{}, errors.New("UC TV 授权续期失败，请稍后重试或重新扫码")
	}
	if st, ok := ucTVIntValue(data, "status"); ok && st != 0 && st != 200 {
		if code != "" {
			return ucTVTokens{}, errors.New("UC TV 授权交换失败，请重新扫码；若持续失败，请稍后重试")
		}
		return ucTVTokens{}, errors.New("UC TV 授权续期失败，请稍后重试或重新扫码")
	}
	access := ucTVStringValue(data, "access_token")
	renewed := ucTVStringValue(data, "refresh_token")
	if renewed == "" {
		renewed = refresh
	}
	lifetime, ok := ucTVIntValue(data, "expires_in")
	if !ucTVValidSecret(access) || !ucTVValidSecret(renewed) || !ok || lifetime <= 0 || lifetime > 366*24*60*60 {
		return ucTVTokens{}, errors.New("UC TV 返回的授权信息不完整，请重新扫码")
	}
	return ucTVTokens{
		Access:    access,
		Refresh:   renewed,
		ExpiresAt: time.Now().Add(time.Duration(lifetime) * time.Second).UnixMilli(),
	}, nil
}

func ucTVCheckUser(ctx context.Context, device, access string) error {
	if !ucTVValidSecret(access) {
		return errors.New("UC TV 授权信息无效")
	}
	status, data, err := ucTVGetJSON(ctx, device, "/user", access, url.Values{"method": {"user_info"}})
	if err != nil {
		return err
	}
	return ucTVCheckSuccess(status, data, "UC TV 账号验证失败，请重新扫码")
}

type ucTVStream struct {
	URL        string
	Resolution string
	Width      int64
	Height     int64
	Bitrate    float64
	Size       int64
	FID        string
}

func ucTVStreaming(ctx context.Context, device, access, fid string) ([]ucTVStream, error) {
	if !ucTVValidSecret(access) || strings.TrimSpace(fid) == "" {
		return nil, errors.New("UC TV 播放信息不完整")
	}
	status, data, err := ucTVGetJSON(ctx, device, "/file", access, url.Values{
		"method":     {"streaming"},
		"group_by":   {"source"},
		"fid":        {fid},
		"resolution": {"low,normal,high,super,2k,4k"},
		"support":    {"dolby_vision"},
	})
	if err != nil {
		return nil, err
	}
	if err := ucTVCheckSuccess(status, data, "UC TV 无法读取此视频，请确认扫码账号与网页登录一致，并在 UC 中检查视频是否可播放"); err != nil {
		return nil, err
	}
	payload := ucTVObjectValue(data, "data")
	if payload == nil {
		return nil, errors.New("UC TV 无法读取此视频，请确认扫码账号与网页登录一致，并在 UC 中检查视频是否可播放")
	}
	if pfid := strings.TrimSpace(ucTVStringValue(payload, "fid")); pfid != "" && pfid != fid {
		return nil, errors.New("UC TV 返回的视频与所选文件不一致，请刷新列表")
	}
	rawList, ok := payload["video_info"].([]any)
	if !ok {
		return nil, errors.New("UC TV 尚未返回视频画质，请稍后重试")
	}
	var available []ucTVStream
	for _, it := range rawList {
		item, ok := it.(map[string]any)
		if !ok {
			continue
		}
		rawURL := strings.TrimSpace(ucTVStringValue(item, "url"))
		u, err := url.Parse(rawURL)
		if rawURL == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			continue
		}
		if acc, ok := ucTVIntValue(item, "accessable"); ok && acc != 1 {
			continue
		}
		itemFID := strings.TrimSpace(ucTVStringValue(item, "fid"))
		if itemFID != "" && itemFID != fid {
			continue
		}
		width, _ := ucTVIntValue(item, "width")
		height, _ := ucTVIntValue(item, "height")
		size, _ := ucTVIntValue(item, "size")
		bitrate := 0.0
		if b, ok := item["bitrate"]; ok {
			switch t := b.(type) {
			case json.Number:
				bitrate, _ = t.Float64()
			case float64:
				bitrate = t
			}
		}
		res := strings.ToLower(strings.TrimSpace(ucTVStringValue(item, "resolution")))
		if res == "" {
			res = strings.ToLower(strings.TrimSpace(ucTVStringValue(item, "quality")))
		}
		available = append(available, ucTVStream{
			URL: rawURL, Resolution: res, Width: width, Height: height,
			Bitrate: bitrate, Size: size, FID: itemFID,
		})
	}
	if len(available) == 0 {
		return nil, errors.New("UC TV 暂无可播放画质，请在 UC 中确认转码进度和播放权限")
	}
	ucTVSortStreams(available)
	return available, nil
}

func ucTVResolutionRank(res string) int {
	switch strings.ToLower(strings.TrimSpace(res)) {
	case "4k":
		return 6
	case "2k":
		return 5
	case "super":
		return 4
	case "high":
		return 3
	case "normal":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

func ucTVSortStreams(items []ucTVStream) {
	// insertion sort keeps the package free of extra imports and is enough for
	// the handful of resolutions UC returns.
	for i := 1; i < len(items); i++ {
		for j := i; j > 0; j-- {
			a, b := items[j-1], items[j]
			ra, rb := ucTVResolutionRank(a.Resolution), ucTVResolutionRank(b.Resolution)
			if ra > rb {
				break
			}
			if ra == rb {
				pa, pb := a.Width*a.Height, b.Width*b.Height
				if pa > pb || (pa == pb && a.Bitrate >= b.Bitrate) {
					break
				}
			}
			items[j-1], items[j] = items[j], items[j-1]
		}
	}
}

func ucTVQualityKey(res string) string {
	switch strings.ToLower(strings.TrimSpace(res)) {
	case "4k":
		return "4k"
	case "2k":
		return "2k"
	case "super":
		return "1080p"
	case "high":
		return "720p"
	case "normal":
		return "480p"
	case "low":
		return "360p"
	default:
		return "auto"
	}
}

func ucTVStreamLabel(q string, w, h int) string {
	switch q {
	case "4k":
		return "4K 超清"
	case "2k":
		return "2K 超清"
	case "1080p":
		return "1080P 高清"
	case "720p":
		return "720P"
	case "480p":
		return "480P"
	case "360p":
		return "360P 流畅"
	default:
		if w > 0 && h > 0 {
			return fmt.Sprintf("%dP", h)
		}
		return "自动画质"
	}
}

func (c *quarkClient) uctvStreams(ctx context.Context, fid, filename string) ([]catalog.Stream, error) {
	creds := c.credsFn()
	if creds.UCCookie == "" {
		return nil, &AuthRequiredError{Provider: ProviderUC, Reason: "播放 UC 网盘资源需要先登录账号"}
	}
	device := strings.TrimSpace(creds.UCTVDeviceID)
	if !ucTVValidDevice(device) {
		return nil, errUCTVAuthorizationRequired
	}
	access := strings.TrimSpace(creds.UCTVAccessToken)
	refresh := strings.TrimSpace(creds.UCTVRefreshToken)
	now := time.Now().UnixMilli()
	refreshed := false
	if !ucTVValidSecret(access) || (creds.UCTVExpiresAt > 0 && creds.UCTVExpiresAt <= now+60_000) {
		if !ucTVValidSecret(refresh) {
			return nil, errUCTVAuthorizationRequired
		}
		tokens, err := ucTVExchange(ctx, device, "", refresh)
		if err != nil {
			return nil, err
		}
		access = tokens.Access
		refreshed = true
	}
	items, err := ucTVStreaming(ctx, device, access, fid)
	if err != nil && !refreshed && ucTVValidSecret(refresh) && errors.Is(err, errUCTVAuthorizationRequired) {
		tokens, refreshErr := ucTVExchange(ctx, device, "", refresh)
		if refreshErr != nil {
			return nil, refreshErr
		}
		items, err = ucTVStreaming(ctx, device, tokens.Access, fid)
	}
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, errors.New("UC TV 暂无可播放画质")
	}
	streams := make([]catalog.Stream, 0, len(items))
	for _, item := range items {
		q := ucTVQualityKey(item.Resolution)
		w, h := int(item.Width), int(item.Height)
		streamURL := item.URL
		u, _ := url.Parse(streamURL)
		isHLS := u != nil && strings.Contains(strings.ToLower(u.Path), ".m3u8")
		streams = append(streams, catalog.Stream{
			Label:          ucTVStreamLabel(q, w, h),
			Quality:        q,
			URL:            streamURL,
			Headers:        map[string]string{},
			Filename:       filename,
			NativePlayable: true,
			IsHLS:          isHLS,
			IsOriginal:     false,
			Size:           item.Size,
		})
	}
	return streams, nil
}
