package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"zhangping/internal/pan"
)

const (
	panAuthRetryInterval  = 4 * time.Second
	panLoginTimeoutNotice = "登录已超时，请重试"
)

type panLoginSession struct {
	mu       sync.Mutex
	provider pan.Provider
	win      *mygo.Window
	cancel   context.CancelFunc
	cleanup  func()
}

func (ls *panLoginSession) page() *mygo.Page {
	ls.mu.Lock()
	win := ls.win
	ls.mu.Unlock()
	if win == nil {
		return nil
	}
	return win.Page()
}

func (ls *panLoginSession) finishCleanup() {
	ls.mu.Lock()
	fn := ls.cleanup
	ls.cleanup = nil
	ls.mu.Unlock()
	if fn != nil {
		fn()
	}
}

type panLoginSpec struct {
	loginURL      string
	cookieDomain  string
	localAuthKind string // "" cookie login; "alipan" / "pikpak" local storage token
	readyCookie   func(cookies []mygo.Cookie) bool
}

func loginSpecFor(p pan.Provider) (panLoginSpec, bool) {
	switch p {
	case pan.ProviderQuark:
		return panLoginSpec{
			loginURL:     "https://pan.quark.cn/",
			cookieDomain: "quark.cn",
			readyCookie: func(cookies []mygo.Cookie) bool {
				return hasCookie(cookies, "__pus")
			},
		}, true
	case pan.ProviderUC:
		return panLoginSpec{
			loginURL:     "https://drive.uc.cn/",
			cookieDomain: "uc.cn",
			readyCookie: func(cookies []mygo.Cookie) bool {
				return hasCookie(cookies, "__pus") || hasCookie(cookies, "uc_session") || hasCookie(cookies, "kps")
			},
		}, true
	case pan.ProviderAli:
		return panLoginSpec{
			loginURL:      "https://www.alipan.com/",
			localAuthKind: "alipan",
		}, true
	case pan.ProviderPikPak:
		return panLoginSpec{
			loginURL:      "https://mypikpak.com/",
			localAuthKind: "pikpak",
		}, true
	case pan.ProviderBaidu:
		return panLoginSpec{
			loginURL:     "https://pan.baidu.com/",
			cookieDomain: "baidu.com",
			readyCookie: func(cookies []mygo.Cookie) bool {
				return hasCookie(cookies, "BDUSS") && hasCookieForHost(cookies, "STOKEN", "pan.baidu.com")
			},
		}, true
	case pan.Provider115:
		return panLoginSpec{
			loginURL:     "https://115.com/",
			cookieDomain: "115.com",
			readyCookie: func(cookies []mygo.Cookie) bool {
				return hasCookie(cookies, "UID") && hasCookie(cookies, "CID") && hasCookie(cookies, "SEID")
			},
		}, true
	default:
		return panLoginSpec{}, false
	}
}

func hasCookie(cookies []mygo.Cookie, name string) bool {
	for _, c := range cookies {
		if strings.EqualFold(c.Name, name) && strings.TrimSpace(c.Value) != "" {
			return true
		}
	}
	return false
}

func cookieMatchesHost(domain, host string) bool {
	d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), ".")
	h := strings.ToLower(strings.TrimSpace(host))
	if d == "" || h == "" {
		return false
	}
	return h == d || strings.HasSuffix(h, "."+d)
}

func hasCookieForHost(cookies []mygo.Cookie, name, host string) bool {
	for _, c := range cookies {
		if strings.EqualFold(c.Name, name) && strings.TrimSpace(c.Value) != "" && cookieMatchesHost(c.Domain, host) {
			return true
		}
	}
	return false
}

func cookieValue(cookies []mygo.Cookie, name string) string {
	for _, c := range cookies {
		if strings.EqualFold(c.Name, name) && strings.TrimSpace(c.Value) != "" {
			return strings.TrimSpace(c.Value)
		}
	}
	return ""
}

func hasExactHostCookie(cookies []mygo.Cookie, name, host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	for _, c := range cookies {
		if !strings.EqualFold(c.Name, name) || strings.TrimSpace(c.Value) == "" {
			continue
		}
		if strings.TrimPrefix(strings.ToLower(strings.TrimSpace(c.Domain)), ".") == h {
			return true
		}
	}
	return false
}

func panLoginUserAgentSuffix() string {
	if runtime.GOOS == "darwin" {
		return "Version/18.0 Safari/605.1.15"
	}
	return ""
}

func allowedPanLoginURL(rawURL string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if strings.EqualFold(rawURL, "about:blank") {
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "http":
		return strings.TrimSpace(u.Host) != ""
	default:
		return false
	}
}

func shouldRetryAuthCheck(candidate, lastCandidate string, lastAttempt, now time.Time) bool {
	if candidate == "" {
		return false
	}
	if candidate != lastCandidate {
		return true
	}
	return now.Sub(lastAttempt) >= panAuthRetryInterval
}

func configurePanLoginPage(page *mygo.Page, parent *mygo.Window, uaSuffix string) {
	if page == nil {
		return
	}
	// Untrusted pages block cross-origin main-frame navigations unless
	// OnWillNavigate is registered. Official cloud-drive login flows redirect
	// across subdomains and OAuth providers (for example pan.baidu.com <->
	// passport.baidu.com, www.alipan.com <-> auth.alipan.com).
	page.OnWillNavigate(func(e *mygo.NavigateEvent) {
		if !allowedPanLoginURL(e.URL) {
			e.PreventDefault()
		}
	})
	page.SetWindowOpenHandler(func(req mygo.WindowOpenRequest) *mygo.WindowOptions {
		if req.URL != "" && !allowedPanLoginURL(req.URL) {
			return nil
		}
		return &mygo.WindowOptions{
			Title:  "授权登录",
			Width:  960,
			Height: 700,
			Parent: parent,
			Page: mygo.PageOptions{
				Untrusted:       true,
				UserAgentSuffix: uaSuffix,
			},
		}
	})
}

// formatCookiesForHost serializes cookies applicable to host, giving exact-host
// cookies precedence over parent-domain cookies (critical for pan.baidu.com's
// STOKEN vs passport.baidu.com's STOKEN).
func formatCookiesForHost(cookies []mygo.Cookie, host string) string {
	seen := map[string]string{}
	specificity := map[string]int{}
	order := make([]string, 0, len(cookies))
	for _, c := range cookies {
		name := strings.TrimSpace(c.Name)
		val := strings.TrimSpace(c.Value)
		if name == "" || val == "" {
			continue
		}
		if host != "" && !cookieMatchesHost(c.Domain, host) {
			continue
		}
		spec := len(strings.TrimPrefix(strings.TrimSpace(c.Domain), "."))
		if _, ok := seen[name]; !ok {
			order = append(order, name)
			seen[name] = val
			specificity[name] = spec
			continue
		}
		if spec >= specificity[name] {
			seen[name] = val
			specificity[name] = spec
		}
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		parts = append(parts, name+"="+seen[name])
	}
	return strings.Join(parts, "; ")
}

// formatCookiesLoose 不做域名过滤，按名字去重后拼成 Cookie 头。
// 有几个站点的 cookie 只有名和值、没有 Domain，严格过滤会把整条头筛空，
// 这时用它兜底（调用方只在同一站点内使用）。
func formatCookiesLoose(cookies []mygo.Cookie) string {
	seen := map[string]string{}
	order := make([]string, 0, len(cookies))
	for _, c := range cookies {
		name := strings.TrimSpace(c.Name)
		val := strings.TrimSpace(c.Value)
		if name == "" || val == "" {
			continue
		}
		if _, ok := seen[name]; !ok {
			order = append(order, name)
		}
		seen[name] = val
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		parts = append(parts, name+"="+seen[name])
	}
	return strings.Join(parts, "; ")
}

func parseAlipanLocalStorageToken(raw string) (refreshToken, accessToken, driveID string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return "", "", "", false
	}
	var doc struct {
		RefreshToken   string `json:"refresh_token"`
		AccessToken    string `json:"access_token"`
		DefaultDriveID string `json:"default_drive_id"`
	}
	if json.Unmarshal([]byte(raw), &doc) != nil {
		return "", "", "", false
	}
	doc.RefreshToken = strings.TrimSpace(doc.RefreshToken)
	doc.AccessToken = strings.TrimSpace(doc.AccessToken)
	doc.DefaultDriveID = strings.TrimSpace(doc.DefaultDriveID)
	if doc.RefreshToken == "" && doc.AccessToken == "" {
		return "", "", "", false
	}
	return doc.RefreshToken, doc.AccessToken, doc.DefaultDriveID, true
}

// promptPanLogin shows the interactive login prompt and remembers what action
// to resume automatically once the user finishes signing in.
func (a *app) promptPanLogin(provider pan.Provider, reason string, onSuccess func()) {
	a.panUI.promptProvider = provider
	a.panUI.promptReason = strings.TrimSpace(reason)
	if a.panUI.promptReason == "" {
		a.panUI.promptReason = fmt.Sprintf("播放此%s资源需要先登录账号。", provider.Label())
	}
	a.panUI.onAuthSuccess = onSuccess
	a.panUI.promptOpen = true
}

// beginPanWebLogin opens an isolated native browser window to the cloud drive's
// official login page, polls for valid authorization, persists it locally, closes
// the login window and runs onSuccess automatically.
func (a *app) beginPanWebLogin(provider pan.Provider, onSuccess func()) {
	a.panUI.promptOpen = false
	if a.startPanLogin != nil {
		a.startPanLogin(provider, onSuccess)
		return
	}
	spec, ok := loginSpecFor(provider)
	if !ok {
		a.status = fmt.Sprintf("暂不支持 %s 一键登录", provider.Label())
		return
	}
	if a.window == nil {
		a.status = "打开登录窗口需要运行桌面界面"
		return
	}

	a.closePanLoginWindow()

	session := mygo.NewEphemeralSession()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	uaSuffix := panLoginUserAgentSuffix()
	title := "登录" + provider.Label()
	if onSuccess != nil {
		title += " · 完成后自动继续播放"
	}
	win := mygo.NewWindow(mygo.WindowOptions{
		Title:  title,
		Width:  1040,
		Height: 740,
		Parent: a.window,
		Page: mygo.PageOptions{
			Untrusted:       true,
			Session:         session,
			UserAgentSuffix: uaSuffix,
		},
	})
	if page := win.Page(); page != nil {
		configurePanLoginPage(page, win, uaSuffix)
	}
	offChild := mygo.App.OnWindowCreated(func(child *mygo.Window) {
		if child == nil || child.Parent() != win {
			return
		}
		if page := child.Page(); page != nil {
			configurePanLoginPage(page, win, uaSuffix)
		}
	})
	ls := &panLoginSession{provider: provider, win: win, cancel: cancel, cleanup: offChild}
	a.panLogin = ls
	waitMsg := fmt.Sprintf("请在弹出的%s官方页面完成登录，成功后将自动返回…", provider.Label())
	a.status = waitMsg

	win.OnClosed(func() {
		cancel()
		ls.mu.Lock()
		ls.win = nil
		ls.mu.Unlock()
		ls.finishCleanup()
		if a.dispatch != nil {
			a.dispatch(func() {
				if a.panLogin == ls {
					a.panLogin = nil
					if a.status == waitMsg {
						a.setNotice("已取消登录")
					}
				}
			})
		}
	})
	if page := win.Page(); page != nil {
		_ = page.LoadURL(spec.loginURL)
	}

	go a.watchPanLoginWindow(ctx, ls, session, spec, waitMsg, onSuccess)
}

func (a *app) watchPanLoginWindow(ctx context.Context, ls *panLoginSession, session *mygo.Session, spec panLoginSpec, waitMsg string, onSuccess func()) {
	// The deadline still owns cleanup after the watcher queues a successful check.
	context.AfterFunc(ctx, func() {
		if ctx.Err() == context.DeadlineExceeded {
			a.postPanLoginResult(ctx, ls, waitMsg, nil)
		}
	})
	ticker := time.NewTicker(1200 * time.Millisecond)
	defer ticker.Stop()
	lastCandidate := ""
	var lastAttempt time.Time
	baiduBDUSS := ""
	var baiduBDUSSSeenAt time.Time
	baiduNudgedBDUSS := ""

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if ctx.Err() != nil {
			return
		}

		var updated pan.Credentials
		var candidateKey string
		found := false

		if spec.localAuthKind != "" {
			page := ls.page()
			if page == nil {
				continue
			}
			if spec.localAuthKind == "pikpak" {
				val, err := page.EvalContext(ctx, `(function(){var out=[];for(var i=0;i<localStorage.length;i++){var k=localStorage.key(i);if(k&&k.indexOf('credentials_')===0){out.push([k,localStorage.getItem(k)||'']);}}return JSON.stringify(out);})()`)
				if err != nil {
					continue
				}
				raw, _ := val.(string)
				candidate, ok := parsePikPakLocalStorageCredentials(raw, time.Now())
				if !ok {
					continue
				}
				candidateKey = candidate.PikPakClientID + "|" + candidate.PikPakUserID + "|" + shortTokenFingerprint(candidate.PikPakAccess) + "|" + candidate.PikPakRefresh
				now := time.Now()
				if !shouldRetryAuthCheck(candidateKey, lastCandidate, lastAttempt, now) {
					continue
				}
				lastCandidate = candidateKey
				lastAttempt = now
				updated = pan.DefaultCredentials()
				updated.PikPakAccess = candidate.PikPakAccess
				updated.PikPakRefresh = candidate.PikPakRefresh
				updated.PikPakUserID = candidate.PikPakUserID
				updated.PikPakClientID = candidate.PikPakClientID
				updated.PikPakExpiresAt = candidate.PikPakExpiresAt
				checkCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
				status, rotated, checkErr := pan.CheckPikPakCredentials(checkCtx, updated)
				cancel()
				if checkErr != nil || !status.Valid {
					continue
				}
				updated = rotated
				found = true
			} else {
				val, err := page.EvalContext(ctx, "localStorage.getItem('token') || ''")
				if err != nil {
					continue
				}
				raw, _ := val.(string)
				rt, at, did, ok := parseAlipanLocalStorageToken(raw)
				if !ok {
					continue
				}
				candidateKey = rt + "|" + at
				now := time.Now()
				if !shouldRetryAuthCheck(candidateKey, lastCandidate, lastAttempt, now) {
					continue
				}
				lastCandidate = candidateKey
				lastAttempt = now
				updated = pan.DefaultCredentials()
				updated.AliToken = rt
				updated.AliAccessToken = at
				updated.AliDriveID = did
				// Validate with Alipan API before accepting.
				checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				client := pan.NewAliClient(pan.AliClientOptions{Credentials: &updated})
				_, err = client.CheckAuth(checkCtx)
				cancel()
				if err != nil {
					continue
				}
				found = true
			}
		} else {
			cookies, err := session.Cookies.List(mygo.CookieFilter{Domain: spec.cookieDomain})
			if err != nil || len(cookies) == 0 {
				continue
			}
			if ls.provider == pan.ProviderBaidu {
				if bduss := cookieValue(cookies, "BDUSS"); bduss != "" && !hasExactHostCookie(cookies, "STOKEN", "pan.baidu.com") {
					now := time.Now()
					if bduss != baiduBDUSS {
						baiduBDUSS = bduss
						baiduBDUSSSeenAt = now
					} else if baiduNudgedBDUSS != bduss && now.Sub(baiduBDUSSSeenAt) >= 3500*time.Millisecond {
						baiduNudgedBDUSS = bduss
						if page := ls.page(); page != nil {
							_ = page.LoadURL("https://pan.baidu.com/disk/main")
						}
					}
				}
			}
			if spec.readyCookie != nil && !spec.readyCookie(cookies) {
				continue
			}
			cookieHost := ""
			if ls.provider == pan.ProviderBaidu {
				cookieHost = "pan.baidu.com"
			}
			cookieStr := formatCookiesForHost(cookies, cookieHost)
			now := time.Now()
			if !shouldRetryAuthCheck(cookieStr, lastCandidate, lastAttempt, now) {
				continue
			}
			lastCandidate = cookieStr
			lastAttempt = now
			updated = pan.DefaultCredentials()
			switch ls.provider {
			case pan.ProviderQuark:
				updated.QuarkCookie = cookieStr
				checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				_, err = pan.NewQuarkClient(pan.ClientOptions{Provider: pan.ProviderQuark, Credentials: &updated}).CheckAuth(checkCtx)
				cancel()
				if err != nil {
					continue
				}
			case pan.ProviderUC:
				updated.UCCookie = cookieStr
				checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				_, err = pan.NewQuarkClient(pan.ClientOptions{Provider: pan.ProviderUC, Credentials: &updated}).CheckAuth(checkCtx)
				cancel()
				if err != nil {
					continue
				}
			case pan.ProviderBaidu:
				updated.BaiduCookie = cookieStr
				checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				_, err = pan.NewBaiduClient(pan.BaiduClientOptions{Credentials: &updated}).CheckAuth(checkCtx)
				cancel()
				if err != nil {
					continue
				}
			case pan.Provider115:
				updated.P115Cookie = cookieStr
			}
			found = true
		}

		if !found {
			continue
		}

		a.postPanLoginResult(ctx, ls, waitMsg, func() {
			a.applyAuthorizedCredentials(ls.provider, updated)
			a.closePanLoginWindow()
			if onSuccess != nil {
				onSuccess()
			}
		})
		return
	}
}

func (a *app) postPanLoginResult(ctx context.Context, ls *panLoginSession, waitMsg string, apply func()) {
	finish := func() {
		if a.closed || a.panLogin != ls {
			return
		}
		switch ctx.Err() {
		case context.DeadlineExceeded:
			a.closePanLoginWindow()
			if a.status == waitMsg {
				a.setNotice(panLoginTimeoutNotice)
			}
		case nil:
			if apply != nil {
				apply()
			}
		}
	}
	if a.dispatch != nil {
		a.dispatch(finish)
	} else {
		finish()
	}
}

func (a *app) applyAuthorizedCredentials(provider pan.Provider, updated pan.Credentials) {
	creds := &a.panUI.creds
	switch provider {
	case pan.ProviderQuark:
		creds.QuarkCookie = updated.QuarkCookie
	case pan.ProviderUC:
		// A fresh web login starts a new UC account session; drop the old TV
		// grant so playback never pairs a stale TV token with another account.
		creds.UCCookie = updated.UCCookie
		creds.UCTVDeviceID = ""
		creds.UCTVAccessToken = ""
		creds.UCTVRefreshToken = ""
		creds.UCTVExpiresAt = 0
	case pan.ProviderAli:
		creds.AliToken, creds.AliAccessToken, creds.AliDriveID = updated.AliToken, updated.AliAccessToken, updated.AliDriveID
	case pan.ProviderBaidu:
		creds.BaiduCookie = updated.BaiduCookie
	case pan.Provider115:
		creds.P115Cookie = updated.P115Cookie
	case pan.ProviderPikPak:
		creds.PikPakAccess = updated.PikPakAccess
		creds.PikPakRefresh = updated.PikPakRefresh
		creds.PikPakUserID = updated.PikPakUserID
		creds.PikPakClientID = updated.PikPakClientID
		creds.PikPakExpiresAt = updated.PikPakExpiresAt
	}
	if err := a.persistPanCredentials(); err != nil {
		a.status = fmt.Sprintf("%s登录成功，但保存到本机失败：%v", provider.Label(), err)
		return
	}
	a.playFailure = nil
	a.setNotice(provider.Label() + "已授权登录")
}

func shortTokenFingerprint(token string) string {
	token = strings.TrimSpace(token)
	if len(token) <= 12 {
		return token
	}
	return token[:12]
}

func pikpakExpiryMillis(v any) int64 {
	switch t := v.(type) {
	case float64:
		n := int64(t)
		if n <= 0 {
			return 0
		}
		if n > 1_000_000_000_000 {
			return n
		}
		return n * 1000
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			if n > 1_000_000_000_000 {
				return n
			}
			return n * 1000
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
			if parsed, err := time.Parse(layout, s); err == nil {
				return parsed.UnixMilli()
			}
		}
	}
	return 0
}

// parsePikPakLocalStorageCredentials reads the credentials_* entries that the
// official mypikpak.com page stores in localStorage after a successful login.
// It returns the best candidate (valid web token first) for API validation.
func parsePikPakLocalStorageCredentials(raw string, now time.Time) (pan.Credentials, bool) {
	var pairs [][]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &pairs); err != nil {
		return pan.Credentials{}, false
	}
	type storedCred struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		Sub          string `json:"sub"`
		ExpiresAt    any    `json:"expires_at"`
		ExpiresIn    any    `json:"expires_in"`
	}
	bestScore := -1
	var best pan.Credentials
	for _, pair := range pairs {
		if len(pair) != 2 || !strings.HasPrefix(pair[0], "credentials_") {
			continue
		}
		clientID := strings.TrimSpace(strings.TrimPrefix(pair[0], "credentials_"))
		value := strings.TrimSpace(pair[1])
		if value == "" || clientID == "" {
			continue
		}
		// Some page versions double-encode the JSON payload.
		if strings.HasPrefix(value, `"`) {
			var decoded string
			if json.Unmarshal([]byte(value), &decoded) == nil && decoded != "" {
				value = decoded
			}
		}
		var cred storedCred
		if json.Unmarshal([]byte(value), &cred) != nil {
			continue
		}
		cred.AccessToken = strings.TrimSpace(cred.AccessToken)
		cred.RefreshToken = strings.TrimSpace(cred.RefreshToken)
		if cred.AccessToken == "" && cred.RefreshToken == "" {
			continue
		}
		expiresAt := pikpakExpiryMillis(cred.ExpiresAt)
		if expiresAt == 0 {
			if expIn := pikpakExpiryMillis(cred.ExpiresIn); expIn > 0 && expIn < now.Add(10*365*24*time.Hour).UnixMilli() {
				expiresAt = now.UnixMilli() + expIn
			}
		}
		expired := expiresAt > 0 && expiresAt <= now.UnixMilli()+30_000
		score := 0
		if cred.AccessToken != "" && !expired {
			score += 4
		}
		if cred.RefreshToken != "" && (!expired || cred.AccessToken == "") {
			score += 1
		}
		if clientID == "YUMx5nI8ZU8Ap8pm" {
			score += 3
		} else if clientID == "YNxT9w7GMdWvEOKa" || clientID == "ZJV7lhbQq9r4S2Wb" {
			score += 2
		}
		if score == 0 {
			continue
		}
		if score > bestScore {
			bestScore = score
			candidate := pan.DefaultCredentials()
			candidate.PikPakAccess = cred.AccessToken
			candidate.PikPakRefresh = cred.RefreshToken
			candidate.PikPakUserID = strings.TrimSpace(cred.Sub)
			candidate.PikPakClientID = clientID
			candidate.PikPakExpiresAt = expiresAt
			best = candidate
		}
	}
	return best, bestScore >= 0
}

func (a *app) closePanLoginWindow() {
	ls := a.panLogin
	if ls == nil {
		return
	}
	a.panLogin = nil
	ls.finishCleanup()
	ls.mu.Lock()
	cancel, win := ls.cancel, ls.win
	ls.cancel, ls.win = nil, nil
	ls.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if win != nil {
		win.Close()
	}
}
