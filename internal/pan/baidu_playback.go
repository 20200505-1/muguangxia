package pan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Baidu Netdisk's share DLNA playback route (mirrors Wenxi's BaiduPlaybackClient):
// a signed share/list request returns the original file's dlink directly, so
// 4K originals can be streamed without temporarily saving the share into the
// user's own drive or going through the App preview transcoder.
const (
	baiduDLNADevice  = "73CED981D0F186D12BC18CAE1684FFD5|VSRCQTF6W"
	baiduDLNAVersion = "11.30.2"
	baiduDLNAUA      = "netdisk;P2SP;2.2.91.136;android-android;"
	baiduDLNAReferer = "https://pan.baidu.com/"
	baiduDLNAChannel = "android_12_zhao_bd-netdisk_1024266h"
	baiduPlaybackUA  = "Mozilla/5.0 (Linux; Android 12; 22021211RC) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36"
)

var baiduDLNASalt = "ebrcUYiuxaZv2XGu7KIYKxUrqfnOfpDF"
var baiduDLNASecret = "ae5821440fab5e1a61a025f014bd8972"

// resolveShareDLNASource resolves a private/share Baidu video through the
// DLNA share/list signature. It does not create any files in the user's drive.
func (c *baiduClient) resolveShareDLNASource(ctx context.Context, item FileItem) (string, map[string]string, error) {
	cookie, err := c.cookie()
	if err != nil {
		return "", nil, err
	}
	bduss := baiduCookieValue(cookie, "BDUSS")
	if bduss == "" {
		return "", nil, &AuthRequiredError{Provider: ProviderBaidu, Reason: "百度网盘登录已失效，请重新登录"}
	}

	randsk, err := c.verifyShare(ctx, item.ShareID, item.Passcode)
	if err != nil {
		return "", nil, err
	}
	shareID, uk := splitBaiduShareMeta(item.ShareFidToken)
	if shareID == "" || uk == "" {
		sid, uk2, _, listErr := c.listSharePage(ctx, baiduShortURL(item.ShareID), randsk, "", "", "", true, 1)
		if listErr != nil {
			return "", nil, listErr
		}
		if shareID == "" {
			shareID = sid
		}
		if uk == "" {
			uk = uk2
		}
	}
	if shareID == "" || uk == "" {
		return "", nil, errors.New("百度分享信息不完整，请刷新分享链接后重试")
	}

	uid, err := c.baiduProfileUID(ctx, cookie)
	if err != nil {
		return "", nil, err
	}
	now := strconv.FormatInt(time.Now().UnixMilli(), 10)
	rand := baiduSHA1Hex(
		baiduSHA1Hex(bduss) + uid + baiduDLNASalt + now +
			baiduDLNADevice + baiduDLNAVersion + baiduDLNASecret,
	)

	sekey := ""
	if randsk != "" {
		if decoded, decodeErr := url.PathUnescape(randsk); decodeErr == nil {
			sekey = decoded
		} else {
			sekey = randsk
		}
	}
	q := url.Values{
		"shareid":    {shareID},
		"uk":         {uk},
		"fid":        {item.FileID},
		"origin":     {"dlna"},
		"devuid":     {baiduDLNADevice},
		"clienttype": {"1"},
		"channel":    {baiduDLNAChannel},
		"version":    {baiduDLNAVersion},
		"time":       {now},
		"rand":       {rand},
	}
	if sekey != "" {
		q.Set("sekey", sekey)
	}
	extraCookie := ""
	if randsk != "" {
		extraCookie = "BDCLND=" + randsk
	}
	endpoint := c.webBase + "/share/list?" + q.Encode()
	raw, _, _, err := c.doReq(ctx, http.MethodGet, endpoint, nil, baiduDLNAReferer, baiduDLNAUA, extraCookie, true)
	if err != nil {
		return "", nil, err
	}
	dlink, err := baiduPickDLNADlink(raw, item.FileID, item.Name)
	if err != nil {
		return "", nil, err
	}
	if err := c.probeBaiduPlaybackMedia(ctx, dlink, item.Size); err != nil {
		return "", nil, err
	}
	return dlink, map[string]string{
		"User-Agent":      baiduDLNAUA,
		"Referer":         baiduDLNAReferer,
		"Accept-Encoding": "identity",
	}, nil
}

// baiduProfileUID mirrors Wenxi's mbd.baidu.com/userx/v1/info/get lookup used
// as the uid component of the DLNA share signature.
func (c *baiduClient) baiduProfileUID(ctx context.Context, cookie string) (string, error) {
	q := url.Values{
		"appname":    {"baiduboxapp"},
		"fields":     {`["uid"]`},
		"lang":       {"zh-cn"},
		"client":     {""},
		"tpl":        {""},
		"ttt":        {""},
		"clientfrom": {""},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.userBase+"/userx/v1/info/get?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", baiduPlaybackUA)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Cookie", cookie)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", &AuthRequiredError{Provider: ProviderBaidu, Reason: "百度网盘登录已失效，请重新登录"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("百度账号信息接口返回 HTTP %d", resp.StatusCode)
	}
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return "", fmt.Errorf("解析百度账号信息失败：%w", err)
	}
	if errno := baiduMapIntDefault(root, "errno"); errno == -6 || errno == -7 {
		return "", &AuthRequiredError{Provider: ProviderBaidu, Reason: "百度网盘登录已失效，请重新登录"}
	}
	data, _ := root["data"].(map[string]any)
	fields, _ := data["fields"].(map[string]any)
	uid := strings.TrimSpace(baiduMapString(fields, "uid"))
	if !isBaiduDigits(uid) {
		return "", errors.New("百度账号信息未返回有效 uid")
	}
	return uid, nil
}

func baiduMapIntDefault(m map[string]any, key string) int64 {
	if n, ok := baiduMapInt(m, key); ok {
		return n
	}
	return 0
}

func isBaiduDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func splitBaiduShareMeta(meta string) (shareID, uk string) {
	parts := strings.SplitN(strings.TrimSpace(meta), ":", 2)
	if len(parts) != 2 {
		return "", ""
	}
	shareID = strings.TrimSpace(parts[0])
	uk = strings.TrimSpace(parts[1])
	if !isBaiduDigits(shareID) {
		shareID = ""
	}
	if !isBaiduDigits(uk) {
		uk = ""
	}
	return shareID, uk
}

func baiduPickDLNADlink(raw []byte, fid, filename string) (string, error) {
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return "", fmt.Errorf("解析百度分享播放响应失败：%w", err)
	}
	if errno := baiduMapIntDefault(root, "errno"); errno != 0 {
		msg := strings.TrimSpace(baiduMapString(root, "err_msg"))
		return "", baiduShareErrno(int(errno), msg)
	}
	if errno := baiduMapIntDefault(root, "error_code"); errno != 0 {
		msg := strings.TrimSpace(baiduMapString(root, "error_msg"))
		return "", fmt.Errorf("百度分享播放接口返回错误（%d）：%s", errno, msg)
	}

	var entries []map[string]any
	for _, key := range []string{"info", "list"} {
		switch v := root[key].(type) {
		case map[string]any:
			entries = append(entries, v)
		case []any:
			for _, it := range v {
				if m, ok := it.(map[string]any); ok {
					entries = append(entries, m)
				}
			}
		}
	}
	if len(entries) == 0 {
		if dl := baiduMapString(root, "dlink"); dl != "" {
			entries = append(entries, root)
		}
	}
	if len(entries) == 0 {
		return "", errors.New("百度分享接口未返回播放地址")
	}

	var picked map[string]any
	var fallback map[string]any
	for _, entry := range entries {
		dl := strings.TrimSpace(baiduMapString(entry, "dlink"))
		if dl == "" {
			continue
		}
		if fallback == nil {
			fallback = entry
		}
		id := strings.TrimSpace(baiduMapString(entry, "fs_id"))
		if id == "" {
			id = strings.TrimSpace(baiduMapString(entry, "fid"))
		}
		if id != "" && id == strings.TrimSpace(fid) {
			picked = entry
			break
		}
	}
	if picked == nil && fallback != nil {
		// Responses that carry only one dlink and no matching id are usable.
		for _, entry := range entries {
			id := strings.TrimSpace(baiduMapString(entry, "fs_id"))
			if id == "" {
				id = strings.TrimSpace(baiduMapString(entry, "fid"))
			}
			if id == "" {
				dl := strings.TrimSpace(baiduMapString(entry, "dlink"))
				if dl != "" {
					picked = entry
					break
				}
			}
		}
	}
	if picked == nil {
		return "", errors.New("百度分享播放结果中没有找到目标文件")
	}
	dlink := strings.TrimSpace(baiduMapString(picked, "dlink"))
	if !baiduAllowedURL(dlink) {
		return "", fmt.Errorf("百度分享返回的播放地址无效（%s）", firstNonEmptyBaiduName(filename, fid))
	}
	return dlink, nil
}

func firstNonEmptyBaiduName(name, fallback string) string {
	if strings.TrimSpace(name) != "" {
		return name
	}
	return fallback
}

// probeBaiduPlaybackMedia checks the returned dlink before handing it to the
// player: Baidu sometimes answers with an HTML/JSON notice or a tiny error page
// instead of the video, so only accept a real media response and matching size.
func (c *baiduClient) probeBaiduPlaybackMedia(ctx context.Context, rawURL string, expectedSize int64) error {
	client := &http.Client{
		Transport: c.httpClient.Transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	current := rawURL
	for redirects := 0; redirects <= 5; redirects++ {
		if !baiduAllowedURL(current) {
			return errors.New("百度播放地址跳转到了不安全的域名")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, current, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", baiduDLNAUA)
		req.Header.Set("Referer", baiduDLNAReferer)
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Range", "bytes=0-1023")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1024))
		_ = resp.Body.Close()
		if readErr != nil {
			return readErr
		}
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			loc := strings.TrimSpace(resp.Header.Get("Location"))
			if loc == "" {
				return errors.New("百度播放地址跳转缺少目标地址")
			}
			base, parseErr := url.Parse(current)
			if parseErr != nil {
				return parseErr
			}
			next, parseErr := base.Parse(loc)
			if parseErr != nil {
				return parseErr
			}
			if !baiduAllowedURL(next.String()) {
				return errors.New("百度播放地址跳转到了不安全的域名")
			}
			if base.Scheme == "https" && next.Scheme != "https" {
				return errors.New("百度播放地址不允许从 HTTPS 降级到 HTTP")
			}
			current = next.String()
			continue
		case http.StatusOK, http.StatusPartialContent:
			if enc := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding"))); enc != "" && enc != "identity" {
				return fmt.Errorf("百度播放地址返回了不支持的压缩编码（%s）", enc)
			}
			ctype := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
			if strings.Contains(ctype, "text/html") || strings.Contains(ctype, "application/json") ||
				strings.Contains(ctype, "text/plain") {
				return errors.New("百度播放地址返回的是网页提示而不是视频")
			}
			if len(raw) == 0 {
				return errors.New("百度播放地址返回了空内容")
			}
			if body := strings.ToLower(strings.TrimSpace(string(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))))); strings.HasPrefix(body, "<!doctype html") || strings.HasPrefix(body, "<html") || strings.HasPrefix(body, "{") {
				return errors.New("百度播放地址返回的是网页提示而不是视频")
			}
			if expectedSize > 0 {
				if total := baiduContentRangeTotal(resp.Header.Get("Content-Range")); total > 0 && total != expectedSize {
					return fmt.Errorf("百度播放地址返回的文件大小不一致（期望 %d，实际 %d）", expectedSize, total)
				}
				if resp.StatusCode == http.StatusOK {
					if cl := strings.TrimSpace(resp.Header.Get("Content-Length")); cl != "" {
						if n, err := strconv.ParseInt(cl, 10, 64); err == nil && n > 0 && n != expectedSize {
							return fmt.Errorf("百度播放地址返回的文件大小不一致（期望 %d，实际 %d）", expectedSize, n)
						}
					}
				}
			}
			return nil
		default:
			return fmt.Errorf("百度播放地址返回 HTTP %d", resp.StatusCode)
		}
	}
	return errors.New("百度播放地址重定向次数过多")
}

func baiduContentRangeTotal(value string) int64 {
	// Expected form: bytes 0-1023/123456
	v := strings.TrimSpace(value)
	if !strings.HasPrefix(strings.ToLower(v), "bytes ") {
		return 0
	}
	_, total, ok := strings.Cut(v, "/")
	if !ok {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(total), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
