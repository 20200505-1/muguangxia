package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"github.com/klauspost/compress/zstd"
	"io"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// 站点守卫：有些站（比如 星际穿越）在正文前面挡一层 JS 人机验证 —— 先给一段
// “浏览器安全验证”页，页面里的脚本拿一道 VDF 难题（x 连续平方 t 次），算对了
// 才发 cookie 放行；放行之后还可能要求登录。
//
// 内嵌 WebView 里这些都由真浏览器自己跑完，但幕光匣取流、测速走的是 Go 的 HTTP
// 客户端，拿到的永远是那张验证页，于是“线路全打不开”。这里补两件事：
//   1. 复用 WebView 会话里的 cookie（登录态、验证后的通行证都在那儿）；
//   2. 真拿到验证页时自己把难题算出来（就是一个大整数反复平方，本地几十毫秒）。

// webSiteJar 保存直读站点时自己换来的 cookie（验证通过后的通行证）。
var webSiteJar http.CookieJar

// webSiteClient 是站点直读专用的客户端，独立连接池，cookie 只在这里累积。
var webSiteClient *http.Client

// webCookieHeader 由 app 注入，用来把内嵌浏览器的登录 cookie 借给直读请求。
var webCookieHeader func(host string) string

// webCredLookup 由 app 注入：按域名查保存的账号密码（密码是 DPAPI 解出来的）。
var webCredLookup func(host string) (string, string, bool)

var (
	// 已经借过的域名，cookie 只塞进 jar 一次，之后由 jar 自己滚动更新。
	webBorrowed sync.Map
	// 每个域名上次尝试 native 登录的时间，失败后别一分钟登录十次。
	webLoginAt sync.Map
	// 同域名的验证/登录并发只跑一次：面板一次解析会同时打十几个请求，
	// 各算各的 VDF 就是十几份「1.5 秒」，这里让它们共用一次结果。
	webPoWFlight   sync.Map
	webLoginFlight sync.Map
)

// webFlight 是一次进行中的域名级操作，后来的请求等它的结果。
type webFlight struct {
	done chan struct{}
	err  error
}

// webFlightDo 让同一域名的同名操作串行共用：第一个进来的真去跑，其余等待。
func webFlightDo(slots *sync.Map, host string, ctx context.Context, run func() error) error {
	flight := &webFlight{done: make(chan struct{})}
	if actual, loaded := slots.LoadOrStore(host, flight); loaded {
		inflight := actual.(*webFlight)
		select {
		case <-inflight.done:
			return inflight.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	flight.err = run()
	close(flight.done)
	slots.Delete(host)
	return flight.err
}

func init() {
	webSiteJar, _ = cookiejar.New(nil)
	webSiteClient = &http.Client{Jar: webSiteJar, Timeout: 30 * time.Second}
}

var (
	// webPoWID 匹配验证页里内联的挑战 ID。
	webPoWID = regexp.MustCompile(`powChallengeId\s*=\s*"([0-9a-fA-F]+)"`)
	// webPoWMark 用来判断一段 HTML 是不是那张验证页（而不是真内容）。
	webPoWMark = regexp.MustCompile(`/static/cache/js/pow|浏览器安全验证`)
	// webLoginMark 用来判断是不是“未登录”页。
	webLoginMark = regexp.MustCompile(`未登录|nologin`)
)

// webIsPoWPage 判断响应是不是人机验证页，是的话顺带给出挑战 ID。
func webIsPoWPage(body string) (string, bool) {
	if len(body) > 4096 || !webPoWMark.MatchString(body) {
		return "", false
	}
	if m := webPoWID.FindStringSubmatch(body); len(m) > 1 {
		return m[1], true
	}
	return "", true
}

// webIsLoginPage 判断响应是不是“请先登录”。
func webIsLoginPage(body string) bool {
	return len(body) < 4096 && webLoginMark.MatchString(body)
}

// webBorrowCookies 把内嵌浏览器的登录 cookie 塞进直读用的 jar，只塞一次。
// 只借登录态（app_auth 这类），人机验证通行证（browser_verified）留给自己算：
// 通行证是和发起验证的那个会话绑的，把浏览器的搬过来反而对不上号。
func webBorrowCookies(u *url.URL, header string) {
	if u == nil || u.Hostname() == "" || header == "" {
		return
	}
	if _, loaded := webBorrowed.LoadOrStore(u.Hostname(), true); loaded {
		return
	}
	cookies := make([]*http.Cookie, 0, 4)
	for _, part := range strings.Split(header, ";") {
		name, val, ok := strings.Cut(strings.TrimSpace(part), "=")
		name = strings.TrimSpace(name)
		val = strings.TrimSpace(val)
		if !ok || name == "" || val == "" || name == "browser_verified" {
			continue
		}
		cookies = append(cookies, &http.Cookie{
			Name:    name,
			Value:   val,
			Path:    "/",
			Domain:  u.Hostname(),
			Expires: time.Now().Add(30 * 24 * time.Hour),
		})
	}
	if len(cookies) > 0 {
		webSiteJar.SetCookies(u, cookies)
	}
}

// webIsLoginJSON 判断接口返回是不是“请先登录”（这类站给的是 {"code":-1,...}）。
func webIsLoginJSON(body string) bool {
	t := strings.TrimSpace(body)
	if !strings.HasPrefix(t, "{") || len(t) > 2048 {
		return false
	}
	return strings.Contains(t, `"code":-1`) || strings.Contains(t, `"code": -1`) ||
		strings.Contains(t, "未登录") || strings.Contains(t, "请先登录")
}

// webSiteHasCookie 看直读的 jar 里有没有某个 cookie（用来判断是不是已经登录）。
func webSiteHasCookie(rawURL, name string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return false
	}
	for _, c := range webSiteJar.Cookies(u) {
		if c.Name == name && strings.TrimSpace(c.Value) != "" {
			return true
		}
	}
	return false
}

// webSiteLogin 用保存的账号密码直接登一次站点，把登录态放进 jar。
// 页面里登录过当然更好，但取流/测速是 Go 直读，jar 里没登录 cookie 就永远
// 只能拿到“未登录，访问受限”。
func webSiteLogin(ctx context.Context, origin, host string) error {
	if webCredLookup == nil {
		return errors.New("这个站点要先登录")
	}
	user, pass, ok := webCredLookup(host)
	if !ok || user == "" || pass == "" {
		return errors.New("这个站点要先登录：在“账号密码”里存一次账号密码，幕光匣就会自动登录")
	}
	if last, ok := webLoginAt.Load(host); ok {
		if t, _ := last.(time.Time); time.Since(t) < 3*time.Minute {
			return errors.New("站点登录没成功：账号密码可能不对，或者站点要求验证码")
		}
	}
	if webSiteHasCookie(origin, "app_auth") {
		// 已经登过了，别重复登 —— 同一个会话再登一次站点会直接拒。
		return nil
	}
	form := url.Values{}
	form.Set("username", user)
	form.Set("password", pass)
	form.Set("siteid", "1")
	form.Set("dosubmit", "1")
	form.Set("cookietime", "10506240")
	form.Set("code", "")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/user/login",
		strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("地址无效")
	}
	req.Header.Set("User-Agent", webUserAgent)
	req.Header.Set("Accept", "application/json, text/javascript, */*; q=0.01")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", origin+"/")
	resp, err := webSiteClient.Do(req)
	if err != nil {
		return errors.New("登录请求发不出去：" + err.Error())
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	resp.Body.Close()
	webLoginAt.Store(host, time.Now())
	if !strings.Contains(string(body), `"code":200`) && !strings.Contains(string(body), `"code": 200`) {
		return errors.New("站点不认这组账号密码")
	}
	logWebPlay("站点自动登录成功：%s", host)
	webLoginAt.Delete(host)
	return nil
}

// webSiteGetText 直读一个页面：遇到验证页先算一次难题，遇到 403/登录墙先用
// 保存的账号密码自己登一次，然后重读。两条路各自只走一遍，避免死循环。
func webSiteGetText(ctx context.Context, raw, referer string) (string, error) {
	u, _ := url.Parse(raw)
	origin, host := "", ""
	if u != nil && u.Host != "" {
		origin = u.Scheme + "://" + u.Host
		host = u.Hostname()
	}
	// 站点在一次请求链里会反复挑战：第一次进站一次，登录后可能再换一张通行证。
	// 按「先解验证 → 再登录 → 还挑战就再解一次」的顺序补救，每条只走一遍。
	remedies := []string{"pow", "login", "pow"}
	step := 0
	for attempt := 0; attempt < 6; attempt++ {
		text, status, err := webSiteGetResp(ctx, raw, referer)
		if err != nil {
			return "", err
		}
		_, isPoW := webIsPoWPage(text)
		// 这类站对没验证/没登录的请求直接给 403 空正文，不看内容只看状态码。
		blocked := status == http.StatusForbidden || status == http.StatusUnauthorized ||
			(status == http.StatusOK && strings.TrimSpace(text) == "")
		if !isPoW && !blocked && !webIsLoginPage(text) && !webIsLoginJSON(text) {
			return text, nil
		}
		if step >= len(remedies) {
			if isPoW {
				return "", errors.New("站点的人机验证没过：在页面里刷新一次让它自己验证，再试")
			}
			return "", errors.New("站点拒绝了请求：可能没登录，或者这个站的登录态过期了")
		}
		switch remedies[step] {
		case "pow":
			step++
			if err := webSolvePoWOnce(ctx, raw); err != nil {
				return "", err
			}
			// 刚算完站点偶尔要缓半拍才认那张通行证，等一下就重读。
			time.Sleep(300 * time.Millisecond)
		case "login":
			step++
			if origin == "" {
				return "", errors.New("这个站点要先登录")
			}
			time.Sleep(200 * time.Millisecond)
			if err := webLoginOnce(ctx, origin, host); err != nil {
				return "", err
			}
		}
	}
	return "", errors.New("站点的人机验证没过：在页面里刷新一次让它自己验证，再试")
}

func webSiteGetOnce(ctx context.Context, raw, referer string) (string, error) {
	text, _, err := webSiteGetResp(ctx, raw, referer)
	return text, err
}

// webSiteGetResp 发一次 GET，把状态码也带回来：这类站用 403 空正文表示
// “没验证/没登录”，只看正文分不清是打不开还是没权限。
func webSiteGetResp(ctx context.Context, raw, referer string) (string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", 0, errors.New("地址无效")
	}
	req.Header.Set("User-Agent", webUserAgent)
	// 只要 gzip：爱美剧这类站会把没写 Accept-Encoding 的请求回成 zstd，
	// 而 Go 只自动解 gzip，zstd 原样进正文，解析出来全是乱码。
	req.Header.Set("Accept-Encoding", "gzip")
	// 别加 Accept-Language：这个站把带这条头的请求一律当“可疑客户端”，
	// 每次都塞验证页（实测同一个 cookie，去掉就正常出正文）。
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	if u, err := url.Parse(raw); err == nil && webCookieHeader != nil {
		webBorrowCookies(u, webCookieHeader(u.Hostname()))
	}
	resp, err := webSiteClient.Do(req)
	if err != nil {
		return "", 0, errors.New("页面打不开，网络不通或站点太慢：" + err.Error())
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", resp.StatusCode, errors.New("读取页面失败")
	}
	body = webSiteDecompress(resp.Header.Get("Content-Encoding"), body)
	return string(body), resp.StatusCode, nil
}

// webSiteDecompress 自己解压缩：请求里显式写了 Accept-Encoding，
// Go 就不再自动解 gzip 了；另外有的站不看这个头，硬塞 zstd，也得兜一下。
func webSiteDecompress(encoding string, body []byte) []byte {
	encoding = strings.ToLower(strings.TrimSpace(encoding))
	isGzip := encoding == "gzip" ||
		(len(body) > 2 && body[0] == 0x1f && body[1] == 0x8b)
	if isGzip {
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return body
		}
		defer zr.Close()
		if out, err := io.ReadAll(io.LimitReader(zr, 8<<20)); err == nil && len(out) > 0 {
			return out
		}
		return body
	}
	isZstd := encoding == "zstd" ||
		(len(body) > 4 && body[0] == 0x28 && body[1] == 0xb5 && body[2] == 0x2f && body[3] == 0xfd)
	if !isZstd {
		return body
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return body
	}
	defer dec.Close()
	out, err := dec.DecodeAll(body, nil)
	if err != nil || len(out) == 0 {
		return body
	}
	return out
}

// webSolvePoWOnce 同一域名的验证计算只跑一次：面板解析会并发打十几个请求，
// 每个都自己算一遍 VDF 既慢又占 CPU。
func webSolvePoWOnce(ctx context.Context, pageURL string) error {
	u, err := url.Parse(pageURL)
	if err != nil || u.Hostname() == "" {
		return solveWebPoW(ctx, pageURL)
	}
	return webFlightDo(&webPoWFlight, u.Hostname(), ctx, func() error {
		return solveWebPoW(ctx, pageURL)
	})
}

// webLoginOnce 同一域名同一时间只登一次：会话连着登录两次站点会直接拒。
func webLoginOnce(ctx context.Context, origin, host string) error {
	if host == "" {
		return webSiteLogin(ctx, origin, host)
	}
	return webFlightDo(&webLoginFlight, host, ctx, func() error {
		return webSiteLogin(ctx, origin, host)
	})
}

// solveWebPoW 走一遍站点的人机验证：要难题 → 连续平方 → 交答案。
// 难题本身是 x^(2^t) mod N，2048 位整数平方二十万次，本机零点几秒。
func solveWebPoW(ctx context.Context, pageURL string) error {
	u, err := url.Parse(pageURL)
	if err != nil || u.Host == "" {
		return errors.New("地址无效")
	}
	origin := u.Scheme + "://" + u.Host

	// 先踩一次首页：站点在这一步发 PHPSESSID，人机验证的通行证是挂在这个会话
	// 上的。只要验证页不给会话 cookie，后面算出来的 browser_verified 就是孤儿，
	// 文档页永远被重新挑战（接口页却能过，很容易误判）。
	id := ""
	if home, err := webSiteGetOnce(ctx, origin+"/", origin+"/"); err == nil {
		if m := webPoWID.FindStringSubmatch(home); len(m) > 1 {
			id = m[1]
		}
	}
	if id == "" {
		if page, err := webSiteGetOnce(ctx, pageURL, ""); err == nil {
			if m := webPoWID.FindStringSubmatch(page); len(m) > 1 {
				id = m[1]
			}
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/res/pow", nil)
	if err != nil {
		return errors.New("地址无效")
	}
	req.Header.Set("User-Agent", webUserAgent)
	req.Header.Set("Referer", origin+"/")
	if id != "" {
		req.Header.Set("X-Pow-Id", id)
	}
	resp, err := webSiteClient.Do(req)
	if err != nil {
		return errors.New("拿不到验证题目：" + err.Error())
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if err != nil {
		return errors.New("拿不到验证题目")
	}
	var ch struct {
		N  string `json:"N"`
		X  string `json:"x"`
		T  int    `json:"t"`
		ID string `json:"challenge_id"`
	}
	if err := json.Unmarshal(body, &ch); err != nil || ch.N == "" || ch.X == "" || ch.T <= 0 {
		return errors.New("验证题目格式不对")
	}

	n := new(big.Int)
	if _, ok := n.SetString(strings.TrimPrefix(ch.N, "0x"), 16); !ok {
		return errors.New("验证题目无效")
	}
	y := new(big.Int)
	if _, ok := y.SetString(strings.TrimPrefix(ch.X, "0x"), 16); !ok {
		return errors.New("验证题目无效")
	}
	if ch.T > 5_000_000 { // 题目异常就别把界面卡死
		return errors.New("验证题目太大，放弃")
	}
	started := time.Now()
	for i := 0; i < ch.T; i++ {
		y.Mul(y, y)
		y.Mod(y, n)
	}
	// 站点会盯着“算出答案用了多久”，太快反而被当成脚本（实测 0.7 秒提交会被
	// 判“没认这道答案”，1.2 秒才稳定通过），所以这里不能省。
	if d := time.Since(started); d < 1200*time.Millisecond {
		time.Sleep(1200*time.Millisecond - d)
	}

	form := url.Values{}
	form.Set("y", y.Text(16))
	form.Set("id", ch.ID)
	preq, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/res/pow",
		strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("地址无效")
	}
	preq.Header.Set("User-Agent", webUserAgent)
	preq.Header.Set("Referer", origin+"/")
	preq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	presp, err := webSiteClient.Do(preq)
	if err != nil {
		return errors.New("提交验证失败：" + err.Error())
	}
	pbody, _ := io.ReadAll(io.LimitReader(presp.Body, 4096))
	presp.Body.Close()
	if !strings.Contains(string(pbody), `"success":true`) {
		return errors.New("站点没认这道验证答案")
	}
	logWebPlay("站点人机验证通过：%s（用时 %s）", origin, time.Since(started).Round(time.Millisecond))
	return nil
}
