package pan

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rc4"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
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

	"zhangping/internal/httpx"
)

const (
	baiduAppVersion   = "13.15.4"
	baiduAppModel     = "Muguangxia"
	baiduAppRelease   = "13"
	baiduSAPIKey      = "0c2d71b9d3aee3947c59a7480df05e85"
	baiduPassportBase = "https://passport.baidu.com"
)

var baiduNumericIDPattern = regexp.MustCompile(`^\d{1,32}$`)

type baiduResolvedLink struct {
	URL         string
	UserAgent   string
	FromAppSAPI bool
}

type baiduAppProfile struct {
	DeviceID string
	Model    string
	Release  string
	Version  string
}

func newBaiduAppProfile(deviceID string) baiduAppProfile {
	return baiduAppProfile{
		DeviceID: deviceID,
		Model:    baiduAppModel,
		Release:  baiduAppRelease,
		Version:  baiduAppVersion,
	}
}

func (p baiduAppProfile) userAgent() string {
	return fmt.Sprintf("netdisk;%s;%s;android-android;%s;JSbridge4.4.0;jointBridge;1.1.0;",
		p.Version, url.QueryEscape(p.Model), url.QueryEscape(p.Release))
}

func (p baiduAppProfile) channel() string {
	return "android_" + p.Release + "_" + p.Model + "_bd-netdisk_1"
}

func (p baiduAppProfile) baseParams(bduss string) url.Values {
	q := url.Values{
		"devuid":     {p.DeviceID},
		"cuid":       {p.DeviceID},
		"freeisp":    {"0"},
		"queryfree":  {"2"},
		"apn_id":     {"0_0"},
		"app_id":     {baiduWebAppID},
		"clienttype": {"1"},
		"version":    {p.Version},
		"channel":    {""},
		"bdstoken":   {baiduMD5Hex(bduss)},
	}
	return q
}

func baiduMD5Hex(text string) string {
	sum := md5.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

func baiduSHA1Hex(text string) string {
	sum := sha1.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

func baiduCookieValue(cookie, name string) string {
	for _, part := range strings.Split(cookie, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.TrimSpace(k) == name {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// baiduSortedForm mirrors the App's sorted query/form encoding. Dart's
// Uri.encodeQueryComponent encodes spaces as %20, so normalize Go's '+'.
func baiduSortedForm(values url.Values) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		for j, v := range values[k] {
			if j > 0 {
				b.WriteByte('&')
			}
			b.WriteString(baiduQueryEscape(k))
			b.WriteByte('=')
			b.WriteString(baiduQueryEscape(v))
		}
	}
	return b.String()
}

func baiduQueryEscape(v string) string {
	return strings.ReplaceAll(url.QueryEscape(v), "+", "%20")
}

func baiduAppSAPISignature(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, baiduQueryEscape(k)+"="+baiduQueryEscape(values[k]))
	}
	return baiduMD5Hex(strings.Join(parts, "&") + "&sign_key=" + baiduSAPIKey)
}

func baiduMapString(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatInt(int64(t), 10)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	default:
		return fmt.Sprint(t)
	}
}

func baiduMapInt(m map[string]any, key string) (int64, bool) {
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
	case int64:
		return t, true
	case int:
		return int64(t), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func baiduAllowedURL(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f\x7f \\") {
		return false
	}
	u, err := url.Parse(value)
	if err != nil || u.User != nil || u.Fragment != "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	for _, allowed := range []string{"baidu.com", "baidupcs.com", "baidubce.com"} {
		if host == allowed || strings.HasSuffix(host, "."+allowed) {
			return true
		}
	}
	return false
}

type baiduAppSession struct {
	client   *baiduClient
	cookie   string
	bduss    string
	deviceID string
	profile  baiduAppProfile
}

func (c *baiduClient) newBaiduAppSession(ctx context.Context) (*baiduAppSession, error) {
	cookie, err := c.cookie()
	if err != nil {
		return nil, err
	}
	bduss := strings.TrimSpace(baiduCookieValue(cookie, "BDUSS"))
	if bduss == "" {
		return nil, &AuthRequiredError{Provider: ProviderBaidu, Reason: "百度登录信息缺少 BDUSS，请重新登录"}
	}
	deviceID, err := clientIdentities.baiduDeviceID()
	if err != nil {
		return nil, err
	}
	return &baiduAppSession{
		client:   c,
		cookie:   cookie,
		bduss:    bduss,
		deviceID: deviceID,
		profile:  newBaiduAppProfile(deviceID),
	}, nil
}

func (s *baiduAppSession) request(ctx context.Context, method, endpoint string, query, form url.Values, ua string, allowMissingCode bool) (map[string]any, error) {
	target := endpoint
	if len(query) > 0 {
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		target += sep + baiduSortedForm(query)
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(baiduSortedForm(form))
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cookie", s.cookie)
	req.Header.Set("User-Agent", firstNonEmpty(ua, s.profile.userAgent()))
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	}
	resp, err := s.client.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer httpx.DrainAndClose(resp.Body)
	raw, _, err := httpx.ReadLimit(resp.Body, resp.ContentLength, 2<<20)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, &AuthRequiredError{Provider: ProviderBaidu, Reason: "百度登录已失效，请重新网页登录"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("百度 App 接口返回 HTTP %d", resp.StatusCode)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, &AuthRequiredError{Provider: ProviderBaidu, Reason: "百度登录状态无效或已过期，请重新登录"}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var data map[string]any
	if err := dec.Decode(&data); err != nil {
		return nil, fmt.Errorf("解析百度 App 响应失败：%w", err)
	}
	var rawCode any
	var hasCode bool
	if v, ok := data["errno"]; ok {
		rawCode, hasCode = v, true
	} else if v, ok := data["error_code"]; ok {
		rawCode, hasCode = v, true
	}
	if !hasCode {
		if allowMissingCode {
			return data, nil
		}
		return nil, fmt.Errorf("百度本地取链响应缺少状态")
	}
	code, ok := baiduMapInt(map[string]any{"code": rawCode}, "code")
	if !ok {
		return nil, fmt.Errorf("百度本地取链响应状态无效")
	}
	if code == -6 {
		return nil, &AuthRequiredError{Provider: ProviderBaidu, Reason: "百度登录已失效，请重新网页登录"}
	}
	if code != 0 {
		return nil, fmt.Errorf("百度本地取链失败，请稍后重试（%d）", code)
	}
	return data, nil
}

// resolveBaiduAppLink first tries the App SAPI preview flow, then plain app
// locatedownload and finally app filemetas. All requests share one persisted
// installation device ID and the official Android client fingerprint.
func (c *baiduClient) resolveBaiduAppLink(ctx context.Context, savedPath, savedFsID string) (baiduResolvedLink, error) {
	s, err := c.newBaiduAppSession(ctx)
	if err != nil {
		return baiduResolvedLink{}, err
	}
	vip := ""
	if member, err := s.request(ctx, http.MethodGet, c.webBase+"/rest/2.0/xpan/nas",
		baiduMergeValues(s.profile.baseParams(s.bduss), url.Values{"method": {"uinfo"}}),
		nil, s.profile.userAgent(), false); err == nil {
		if t := baiduMapString(member, "vip_type"); t == "0" || t == "1" || t == "2" {
			vip = t
		}
	} else if _, auth := AuthRequiredProvider(err); auth {
		return baiduResolvedLink{}, err
	}

	if savedPath != "" {
		if extra, err := s.previewSignature(ctx, vip); err == nil {
			if u, err := s.locate(ctx, savedPath, vip, extra); err == nil {
				return baiduResolvedLink{URL: u, UserAgent: s.profile.userAgent(), FromAppSAPI: true}, nil
			} else if _, auth := AuthRequiredProvider(err); auth {
				return baiduResolvedLink{}, err
			}
		} else if _, auth := AuthRequiredProvider(err); auth {
			return baiduResolvedLink{}, err
		}
		if u, err := s.locate(ctx, savedPath, vip, nil); err == nil {
			return baiduResolvedLink{URL: u, UserAgent: s.profile.userAgent()}, nil
		} else if _, auth := AuthRequiredProvider(err); auth {
			return baiduResolvedLink{}, err
		}
	}
	if baiduNumericIDPattern.MatchString(savedFsID) {
		if u, err := s.filemetasDlink(ctx, savedFsID); err == nil {
			return baiduResolvedLink{URL: u, UserAgent: s.profile.userAgent()}, nil
		} else if _, auth := AuthRequiredProvider(err); auth {
			return baiduResolvedLink{}, err
		}
	}
	return baiduResolvedLink{}, fmt.Errorf("百度 App 方式未返回可用下载链接")
}

func baiduMergeValues(base url.Values, extra url.Values) url.Values {
	out := url.Values{}
	for k, values := range base {
		out[k] = append([]string(nil), values...)
	}
	for k, values := range extra {
		out[k] = append([]string(nil), values...)
	}
	return out
}

func (s *baiduAppSession) previewSignature(ctx context.Context, vip string) (url.Values, error) {
	identityForm := url.Values{
		"bduss":       {s.bduss},
		"client":      {"android"},
		"tpl":         {"netdisk"},
		"appid":       {"1"},
		"app_version": {s.profile.Version},
		"sdk_version": {"9.0.0.0.3"},
		"sdkversion":  {"9.0.0.0.3"},
		"clientid":    {s.deviceID},
		"cuid":        {s.deviceID},
	}
	sigValues := map[string]string{}
	for k := range identityForm {
		sigValues[k] = identityForm.Get(k)
	}
	identityForm.Set("sig", baiduAppSAPISignature(sigValues))

	identity, err := s.request(ctx, http.MethodPost, s.client.passportBase+"/v2/sapi/center/getuinfo",
		nil, identityForm, "tpl:netdisk;android_sapi_v9.0.0.0.3", false)
	if err != nil {
		return nil, err
	}
	uid := firstNonEmpty(baiduMapString(identity, "uid"), baiduMapString(identity, "userid"))
	if !baiduNumericIDPattern.MatchString(uid) {
		return nil, fmt.Errorf("百度预览会话未返回账号标识")
	}

	activeQuery := baiduMergeValues(s.profile.baseParams(s.bduss), url.Values{
		"channel":   {s.profile.channel()},
		"action":    {"ANDROID_ACTIVE_FRONTDESK"},
		"timestamp": {strconv.FormatInt(time.Now().UnixMilli(), 10)},
	})
	if vip != "" {
		activeQuery.Set("vip", vip)
	}
	activation, err := s.request(ctx, http.MethodGet, s.client.webBase+"/api/report/user",
		activeQuery, nil, s.profile.userAgent(), false)
	if err != nil {
		return nil, err
	}
	secret, err := baiduRC4Unwrap(uid, baiduMapString(activation, "uinfo"))
	if err != nil {
		return nil, err
	}
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	hash := baiduSHA1Hex(s.bduss)
	rand := baiduSHA1Hex(hash + uid + secret + stamp + s.deviceID)
	return url.Values{
		"channel": {s.profile.channel()},
		"time":    {stamp},
		"rand":    {rand},
		"use":     {"1"},
	}, nil
}

func baiduRC4Unwrap(uid, encoded string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(raw) == 0 {
		return "", fmt.Errorf("百度预览会话数据无效")
	}
	cipher, err := rc4.NewCipher([]byte(uid))
	if err != nil {
		return "", err
	}
	out := make([]byte, len(raw))
	cipher.XORKeyStream(out, raw)
	secret := strings.TrimSpace(strings.ReplaceAll(string(out), "\x00", ""))
	if secret == "" {
		return "", fmt.Errorf("百度预览会话数据为空")
	}
	return secret, nil
}

func (s *baiduAppSession) locate(ctx context.Context, savedPath, vip string, preview url.Values) (string, error) {
	query := baiduMergeValues(s.profile.baseParams(s.bduss), url.Values{
		"method":     {"locatedownload"},
		"ver":        {"2.0"},
		"check_blue": {"1"},
		"esl":        {"1"},
		"dtype":      {"0"},
		"ehps":       {"1"},
		"path":       {savedPath},
	})
	for k, values := range preview {
		query[k] = append([]string(nil), values...)
	}
	if vip != "" {
		query.Set("vip", vip)
	}
	data, err := s.request(ctx, http.MethodGet, s.client.pcsBase+"/rest/2.0/pcs/file",
		query, nil, s.profile.userAgent(), true)
	if err != nil {
		return "", err
	}
	rawURLs, _ := data["urls"].([]any)
	var fallback string
	for _, entry := range rawURLs {
		item, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if enc := baiduMapString(item, "encrypt"); enc != "" && enc != "0" {
			continue
		}
		u := strings.TrimSpace(baiduMapString(item, "url"))
		if !baiduAllowedURL(u) {
			continue
		}
		if strings.HasPrefix(strings.ToLower(u), "https://") {
			return u, nil
		}
		if fallback == "" {
			fallback = u
		}
	}
	if fallback != "" {
		return fallback, nil
	}
	return "", fmt.Errorf("百度没有返回可用下载链接")
}

func (s *baiduAppSession) filemetasDlink(ctx context.Context, fsID string) (string, error) {
	query := baiduMergeValues(s.profile.baseParams(s.bduss), url.Values{
		"dlink": {"1"},
		"fsids": {"[" + fsID + "]"},
	})
	data, err := s.request(ctx, http.MethodGet, s.client.webBase+"/api/filemetas",
		query, nil, s.profile.userAgent(), false)
	if err != nil {
		return "", err
	}
	list, _ := data["info"].([]any)
	for _, entry := range list {
		item, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if got := strings.TrimSpace(baiduMapString(item, "fs_id")); got != "" && got != fsID {
			continue
		}
		if u := strings.TrimSpace(baiduMapString(item, "dlink")); baiduAllowedURL(u) {
			return u, nil
		}
	}
	if len(list) == 1 {
		if item, ok := list[0].(map[string]any); ok {
			if u := strings.TrimSpace(baiduMapString(item, "dlink")); baiduAllowedURL(u) {
				return u, nil
			}
		}
	}
	return "", fmt.Errorf("百度没有返回可用下载链接")
}

// resolveBaiduDownloadLink tries the official-app route first and retains the
// legacy locate/filemetas fallbacks for compatibility.
func (c *baiduClient) resolveBaiduDownloadLink(ctx context.Context, savedPath, savedFsID string) (url, ua string, err error) {
	if link, appErr := c.resolveBaiduAppLink(ctx, savedPath, savedFsID); appErr == nil {
		return link.URL, link.UserAgent, nil
	} else if _, auth := AuthRequiredProvider(appErr); auth {
		return "", "", appErr
	} else {
		err = appErr
	}
	if u, locateErr := c.locateDownload(ctx, savedPath); locateErr == nil {
		return u, baiduLocateUA, nil
	} else if _, auth := AuthRequiredProvider(locateErr); auth {
		return "", "", locateErr
	}
	if dlink, _, _, metaErr := c.filemetasDlink(ctx, savedPath, savedFsID); metaErr == nil {
		return dlink, baiduDlinkUA, nil
	} else if _, auth := AuthRequiredProvider(metaErr); auth {
		return "", "", metaErr
	} else if err == nil {
		err = metaErr
	}
	if err == nil {
		err = errors.New("百度网盘未返回原文件下载地址")
	}
	return "", "", err
}
