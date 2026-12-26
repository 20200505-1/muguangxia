package pan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"zhangping/internal/catalog"
)

const (
	p115APIBase       = "https://webapi.115.com"
	p115ShareSnapURL  = "https://115cdn.com/webapi/share/snap"
	p115DownURL       = "https://proapi.115.com/app/share/downurl"
	p115NavURL        = "https://my.115.com/?ct=ajax&ac=nav"
	p115UA            = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	p115ShareUA       = p115UA + " 115Browser/27.0.5.7"
	p115Referer       = "https://115.com/"
	p115MaxSnapPages  = 100
	p115MaxShareDepth = 16
)

type p115Client struct {
	mu         sync.Mutex
	httpClient *http.Client
	credsFn    func() Credentials
}

var (
	p115SharedOnce sync.Once
	p115Shared     *p115Client
)

func sharedP115Client() *p115Client {
	p115SharedOnce.Do(func() {
		p115Shared = &p115Client{
			httpClient: &http.Client{Timeout: 30 * time.Second},
			credsFn:    DefaultCredentials,
		}
	})
	return p115Shared
}

func (c *p115Client) cookie() (string, error) {
	cookie := ""
	if c.credsFn != nil {
		cookie = c.credsFn().Cookie(Provider115)
	}
	if strings.TrimSpace(cookie) == "" {
		return "", &AuthRequiredError{
			Provider: Provider115,
			Reason:   "使用 115 网盘资源需要先登录 115 账号",
		}
	}
	return cookie, nil
}

func (c *p115Client) doRequest(ctx context.Context, method, target string, form url.Values, ua string) ([]byte, *http.Response, error) {
	cookie, err := c.cookie()
	if err != nil {
		return nil, nil, err
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, nil, err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("User-Agent", firstNonEmpty(ua, p115UA))
	req.Header.Set("Referer", p115Referer)
	req.Header.Set("Cookie", cookie)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("115 网络请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, resp, &AuthRequiredError{Provider: Provider115, Reason: "115 登录已失效，请重新在设置页登录"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp, fmt.Errorf("115 请求失败（HTTP %d），请稍后重试", resp.StatusCode)
	}
	return raw, resp, nil
}

func p115ParseInt(v any) int64 {
	switch x := v.(type) {
	case nil:
		return 0
	case json.Number:
		n, _ := x.Int64()
		return n
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}

func p115String(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch x := v.(type) {
			case string:
				if s := strings.TrimSpace(x); s != "" {
					return s
				}
			case json.Number:
				if s := x.String(); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func p115Bool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case json.Number:
		return x.String() == "1" || strings.EqualFold(x.String(), "true")
	case string:
		return x == "1" || strings.EqualFold(x, "true")
	default:
		return false
	}
}

func p115DecodeMap(raw []byte) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("115 返回了空响应")
	}
	if trimmed[0] == '<' {
		return nil, fmt.Errorf("115 返回了验证页面，请在官方网页登录中完成验证后重试")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("115 返回内容无法解析：%w", err)
	}
	return doc, nil
}

var (
	p115LoginMessagePattern = regexp.MustCompile(`未登录|请.*登录|登录.*失效`)
	p115CodeErrorPattern    = regexp.MustCompile(`提取码|访问码|密码|口令`)
	p115ExpiredPattern      = regexp.MustCompile(`取消|过期|不存在|失效`)
	p115RiskPattern         = regexp.MustCompile(`频繁|验证|风控`)
)

func p115Checked(raw []byte) (map[string]any, error) {
	doc, err := p115DecodeMap(raw)
	if err != nil {
		return nil, err
	}
	code := p115ParseInt(doc["errno"])
	if code == 0 {
		code = p115ParseInt(doc["errNo"])
	}
	if code == 0 {
		code = p115ParseInt(doc["code"])
	}
	message := p115String(doc, "error", "errmsg", "message")
	state := p115Bool(doc["state"])
	if code == 99 || code == 401 || code == 990001 || (!state && p115LoginMessagePattern.MatchString(message)) {
		return nil, &AuthRequiredError{Provider: Provider115, Reason: "115 登录已失效，请重新在设置页登录"}
	}
	if !state {
		if p115CodeErrorPattern.MatchString(message) {
			return nil, fmt.Errorf("115 提取码错误或缺失，请检查分享链接后重试")
		}
		if p115ExpiredPattern.MatchString(message) {
			return nil, fmt.Errorf("115 文件或分享已失效，请重新获取分享链接")
		}
		if p115RiskPattern.MatchString(message) {
			return nil, fmt.Errorf("115 请求受限，请稍后重试或在官方网页完成验证")
		}
		if message == "" {
			message = fmt.Sprintf("错误码 %d", code)
		}
		return nil, fmt.Errorf("115 请求未成功：%s，请检查登录状态、提取码或分享链接", message)
	}
	return doc, nil
}

func (c *p115Client) snap(ctx context.Context, ref ShareRef, cid string, offset, limit int) (map[string]any, error) {
	q := url.Values{}
	q.Set("share_code", ref.ShareID)
	q.Set("receive_code", ref.Passcode)
	q.Set("cid", firstNonEmpty(cid, "0"))
	q.Set("offset", strconv.Itoa(offset))
	q.Set("limit", strconv.Itoa(limit))
	q.Set("asc", "1")
	q.Set("o", "file_name")
	raw, _, err := c.doRequest(ctx, http.MethodGet, p115ShareSnapURL+"?"+q.Encode(), nil, p115UA)
	if err != nil {
		return nil, err
	}
	doc, err := p115Checked(raw)
	if err != nil {
		return nil, err
	}
	data, ok := doc["data"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("115 分享列表格式异常，请稍后重试")
	}
	return data, nil
}

type p115ShareEntry struct {
	ID    string
	FID   string
	Token string
	Name  string
	Size  int64
	IsDir bool
}

func p115ParseShareRow(row map[string]any) p115ShareEntry {
	fid := p115String(row, "fid", "file_id")
	cid := p115String(row, "cid", "category_id")
	name := p115String(row, "n", "file_name", "category_name")
	size := p115ParseInt(row["s"])
	if size == 0 {
		size = p115ParseInt(row["file_size"])
	}
	token := p115String(row, "pc", "pick_code")
	if fid == "" {
		return p115ShareEntry{ID: cid, Name: name, Size: size, IsDir: true}
	}
	return p115ShareEntry{ID: fid, FID: fid, Token: token, Name: name, Size: size}
}

func (c *p115Client) ExpandShare(ctx context.Context, ref ShareRef) ([]FileItem, error) {
	if ref.Provider != Provider115 || strings.TrimSpace(ref.ShareID) == "" {
		return nil, fmt.Errorf("115 分享链接无效")
	}
	var out []FileItem
	visited := map[string]bool{}
	var walk func(cid string, depth int) error
	walk = func(cid string, depth int) error {
		if depth > p115MaxShareDepth {
			return nil
		}
		key := firstNonEmpty(cid, "0")
		if visited[key] {
			return nil
		}
		visited[key] = true
		offset := 0
		for page := 0; page < p115MaxSnapPages; page++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			data, err := c.snap(ctx, ref, cid, offset, 500)
			if err != nil {
				return err
			}
			rows, _ := data["list"].([]any)
			total := p115ParseInt(data["count"])
			if len(rows) == 0 {
				if total > 0 && int64(offset) < total {
					return fmt.Errorf("115 文件列表不完整，请稍后重试")
				}
				return nil
			}
			for _, rawRow := range rows {
				row, ok := rawRow.(map[string]any)
				if !ok {
					continue
				}
				entry := p115ParseShareRow(row)
				if entry.ID == "" || entry.Name == "" {
					continue
				}
				if entry.IsDir {
					if err := walk(entry.ID, depth+1); err != nil {
						return err
					}
					continue
				}
				if !IsVideoFilename(entry.Name) {
					continue
				}
				out = append(out, FileItem{
					Provider:      Provider115,
					ShareID:       ref.ShareID,
					Passcode:      ref.Passcode,
					FileID:        entry.FID,
					ShareFidToken: entry.Token,
					Name:          entry.Name,
					Size:          entry.Size,
				})
			}
			offset += len(rows)
			if total >= 0 && int64(offset) >= total {
				return nil
			}
			if len(rows) < 500 {
				return nil
			}
		}
		return fmt.Errorf("115 目录内容过多，请稍后重试")
	}
	if err := walk("0", 0); err != nil {
		return nil, err
	}
	return out, nil
}

type p115DownInfo struct {
	Fid      string        `json:"fid"`
	FileID   string        `json:"file_id"`
	FileSize p115FlexInt64 `json:"file_size"`
	FS       p115FlexInt64 `json:"fs"`
	URL      struct {
		URL string `json:"url"`
	} `json:"url"`
}

type p115FlexInt64 int64

func (n *p115FlexInt64) UnmarshalJSON(data []byte) error {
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
	*n = p115FlexInt64(v)
	return nil
}

func p115DownloadCookies(resp *http.Response) string {
	if resp == nil {
		return ""
	}
	var parts []string
	for _, ck := range resp.Cookies() {
		if ck == nil || !strings.HasPrefix(ck.Name, "acw_tc") {
			continue
		}
		value := strings.NewReplacer("\r", "", "\n", "").Replace(ck.Value)
		if value == "" {
			continue
		}
		parts = append(parts, ck.Name+"="+value)
	}
	return strings.Join(parts, "; ")
}

func (c *p115Client) ResolveDownload(ctx context.Context, item FileItem) (DownloadSpec, error) {
	if item.Provider != Provider115 || strings.TrimSpace(item.ShareID) == "" || strings.TrimSpace(item.FileID) == "" {
		return DownloadSpec{}, fmt.Errorf("115 文件信息不完整，请重新解析分享链接")
	}
	cipher, err := newP115Cipher()
	if err != nil {
		return DownloadSpec{}, err
	}
	encrypted, err := cipher.encode(map[string]any{
		"share_code":   item.ShareID,
		"receive_code": item.Passcode,
		"file_id":      item.FileID,
	})
	if err != nil {
		return DownloadSpec{}, err
	}
	target := fmt.Sprintf("%s?t=%d", p115DownURL, time.Now().Unix())
	raw, resp, err := c.doRequest(ctx, http.MethodPost, target, url.Values{"data": {encrypted}}, p115ShareUA)
	if err != nil {
		return DownloadSpec{}, err
	}
	doc, err := p115Checked(raw)
	if err != nil {
		return DownloadSpec{}, err
	}
	encodedData, _ := doc["data"].(string)
	if strings.TrimSpace(encodedData) == "" {
		return DownloadSpec{}, fmt.Errorf("115 未返回下载授权数据，请检查登录状态或稍后重试")
	}
	var info p115DownInfo
	if err := cipher.decodeInto(encodedData, &info); err != nil {
		return DownloadSpec{}, err
	}
	if got := firstNonEmpty(info.Fid, info.FileID); got != "" && got != item.FileID {
		return DownloadSpec{}, fmt.Errorf("115 返回了其他文件的下载信息，请刷新后重试")
	}
	gotSize := int64(info.FileSize)
	if gotSize == 0 {
		gotSize = int64(info.FS)
	}
	if gotSize > 0 && item.Size > 0 && gotSize != item.Size {
		return DownloadSpec{}, fmt.Errorf("115 返回的文件大小不一致（列表 %d，下载信息 %d），请刷新分享后重试", item.Size, gotSize)
	}
	urlStr := strings.TrimSpace(info.URL.URL)
	lower := strings.ToLower(urlStr)
	if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
		return DownloadSpec{}, fmt.Errorf("115 未返回可用下载地址，请检查账号登录状态或官方网页中的下载权限")
	}
	headers := map[string]string{
		"User-Agent": p115ShareUA,
		"Referer":    p115Referer,
	}
	if cookie := p115DownloadCookies(resp); cookie != "" {
		headers["Cookie"] = cookie
	}
	name := firstNonEmpty(item.Name, "115_"+item.FileID)
	size := item.Size
	if size <= 0 {
		size = gotSize
	}
	return DownloadSpec{URL: urlStr, Filename: name, Size: size, Headers: headers}, nil
}

func (c *p115Client) ResolvePlayback(ctx context.Context, item FileItem) (catalog.Playback, error) {
	spec, err := c.ResolveDownload(ctx, item)
	if err != nil {
		return catalog.Playback{}, err
	}
	name := firstNonEmpty(spec.Filename, item.Name)
	stream := catalog.Stream{
		Label:          "原画 " + ContainerLabel(name),
		Quality:        "original",
		URL:            spec.URL,
		Headers:        maps.Clone(spec.Headers),
		Filename:       name,
		NativePlayable: IsNativePlayableFilename(name),
		IsOriginal:     true,
		Size:           spec.Size,
	}
	return catalog.Playback{
		URL:      spec.URL,
		Headers:  maps.Clone(spec.Headers),
		Filename: name,
		Streams:  []catalog.Stream{stream},
	}, nil
}

func (c *p115Client) CheckAuth(ctx context.Context) (AuthStatus, error) {
	raw, _, err := c.doRequest(ctx, http.MethodGet, p115NavURL, nil, p115UA)
	if err != nil {
		return AuthStatus{Provider: Provider115}, err
	}
	doc, err := p115Checked(raw)
	if err != nil {
		return AuthStatus{Provider: Provider115}, err
	}
	data, _ := doc["data"].(map[string]any)
	uid := p115String(data, "user_id", "userid")
	if uid == "" {
		return AuthStatus{Provider: Provider115}, &AuthRequiredError{
			Provider: Provider115,
			Reason:   "115 未返回账号信息，请重新在设置页登录",
		}
	}
	nickname := p115String(data, "user_name", "nick_name")
	if nickname == "" {
		nickname = "115 用户 " + uid
	}
	return AuthStatus{
		Provider: Provider115,
		Valid:    true,
		Summary:  "115网盘已登录（" + nickname + "）",
	}, nil
}
