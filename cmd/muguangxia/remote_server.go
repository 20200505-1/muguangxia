package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// 手机遥控：只在局域网里开一个小 HTTP 服务，手机浏览器输网址就能投链接、
// 控播放。所有请求都要带配对码，没带或带错一律 403——同一个 Wi-Fi 下的
// 别人不该能遥控你的播放器。
const remoteBasePort = 17890

// remoteState 是遥控页要显示的东西：在播什么、播到哪、音量多大。
type remoteState struct {
	Playing  bool    `json:"playing"`
	Title    string  `json:"title"`
	Position float64 `json:"position"`
	Duration float64 `json:"duration"`
	Live     bool    `json:"live"`
	Volume   float64 `json:"volume"`
	Channels int     `json:"channels"`
	Error    string  `json:"error,omitempty"`
}

type remoteChannel struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	Group string `json:"group"`
}

// remoteReport 是「投一个地址」的结果：是直播还是影视、加没加进去、
// 里面有多个少站点或频道、是不是已经存在。
type remoteReport struct {
	Kind      string `json:"kind"`
	Duplicate bool   `json:"duplicate"`
	Detail    string `json:"detail"`
	Err       string `json:"err,omitempty"`
}

// remoteHooks 是服务与播放器之间的插座：服务只管解析请求，具体动作由
// 应用在主线程里做，这样 http 协程永远不碰播放器。
type remoteHooks struct {
	State       func() remoteState
	Command     func(cmd string, value float64) error
	PlayURL     func(raw string) error
	PlayChannel func(index int) error
	Channels    func() []remoteChannel
	AddSource   func(raw string) remoteReport
	// Search 在手机上搜片：用同一个片库，等不了太久，到点有多少回多少。
	Search func(query string) remoteSearchResult
	// OpenTitle 让电脑打开这部片，TitleState 报回它的线路和集数，
	// PlayEpisode 按手机点的那一集开播。
	OpenTitle   func(name, pic string) error
	TitleState  func() remoteTitleState
	PlayEpisode func(line string, index int) error
	// Share 是互传清单：手机传上来的文件落盘、手机要下载的文件从这里取。
	// 为 nil 时互传接口一律说不支持，不影响遥控本身。
	Share *shareStore
	// FavoriteList / FavoriteSet 是手机上的追剧：跟电脑那份是同一个列表，
	// 手机上收藏的电脑上也看得到。
	FavoriteList func() []mobileFavorite
	FavoriteSet  func(name, pic string, add bool) error
	// ShareList / ShareSave 让手机收发「幕光匣收件」里的文件。
	ShareList func() []mobileShareFile
	ShareSave func(name, from string, body io.Reader) (mobileShareFile, error)
	// Connected 在一台新手机连上来时回调一次（同一台机器 10 分钟内不重复报），
	// 用来在电脑上提示「谁连上了」。
	Connected func(client remoteClient)
	// LocalHit 每次请求都会回调，带上这次请求落在哪块网卡的地址上：
	// 手机能连上，就说明这个地址是对的，界面据此自动切换、不用人挑。
	LocalHit func(localIP string)
	// LiveChannels 给手机 App 用：把频道表连播放地址一起交出去，手机自己播。
	// 第二个返回值表示频道表还在加载（手机据此显示「正在同步」）。
	LiveChannels func() ([]mobileChannel, bool)
	// ResolveEpisode 把某条线路的第几集解析成手机能直接播的地址，见 mobile_api.go。
	ResolveEpisode func(line string, index int) (mobilePlayback, error)
	// ProgressSave / ProgressList 是手机端的播放进度与「继续观看」，见 mobile_api.go。
	ProgressSave func(item mobileProgressItem) error
	ProgressList func() []mobileProgressItem
}

// remoteClient 是连上来的那台手机：给电脑上显示「iPhone · 192.168.1.7」。
type remoteClient struct {
	Label string
	IP    string
	At    time.Time
}

type remoteServer struct {
	mu       sync.Mutex
	token    string
	port     int
	url      string
	srv      *http.Server
	hooks    remoteHooks
	lastErr  string
	clients  map[string]time.Time // 见过的手机（按 IP+UA），10 分钟内不重复报连接
	// recent 是每台连过的手机各自最近一次的记录：同时开两三个浏览器窗口时，
	// 界面上得把它们都列出来，不能只剩最后一个。
	recent   map[string]remoteClient
	last     remoteClient
	running  bool
	noticeMu sync.Mutex
	// hosts 是这台机器所有能给手机用的地址，host 是当前选中的那个。
	hosts []remoteHost
	host  string
	// hostsAt 是上次重扫网卡的时间：Wi-Fi 连上/断开、网线插拔之后，
	// 二维码上那串地址得跟着换，不能一直用开机时那张快照。
	hostsAt time.Time
	// skipSelf 让服务忽略本机自己发的请求（真跑起来的服务才开）。
	skipSelf bool
	// disc 是手机广播找电脑时的应答器，跟服务一起开关。
	disc *remoteDiscovery
}

func newRemoteToken() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		// 取不到随机数就退到时间戳，配对码只是防同网段误触，不是加密。
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(buf)
}

// remoteHost 是电脑上的一块网卡能给出的地址：手机得和它落在同一个网段
// 才连得上，所以界面上把「哪个是 Wi-Fi、哪个是网线」标出来，让人自己换。
type remoteHost struct {
	IP   string `json:"ip"`
	Name string `json:"name"` // 网卡名，例如「WLAN」「以太网」
	Kind string `json:"kind"` // wifi / lan / hotspot / other
}

// lanHosts 列出所有能给手机用的局域网地址，按「手机最可能在的那个网」
// 排序：Wi-Fi 在前、网线其次、手机热点垫底，虚拟网卡和蓝牙直接跳过。
func lanHosts() []remoteHost {
	addrs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var wifi, lan, hotspot, other []remoteHost
	for _, iface := range addrs {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		lower := strings.ToLower(iface.Name)
		if strings.Contains(lower, "vmware") || strings.Contains(lower, "virtualbox") ||
			strings.Contains(lower, "vethernet") || strings.Contains(lower, "hyper-v") ||
			strings.Contains(lower, "蓝牙") || strings.Contains(lower, "bluetooth") ||
			strings.Contains(lower, "loopback") || strings.Contains(lower, "tap") {
			continue
		}
		ifaceAddrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range ifaceAddrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok || ipnet.IP.IsLoopback() {
				continue
			}
			ip := ipnet.IP.To4()
			if ip == nil || !ip.IsPrivate() {
				continue
			}
			host := remoteHost{IP: ip.String(), Name: iface.Name, Kind: "other"}
			switch {
			case ip.String() == "192.168.137.1":
				// Windows 自带热点固定用这个网段，排最后。
				host.Kind = "hotspot"
				hotspot = append(hotspot, host)
			case strings.Contains(lower, "wlan") || strings.Contains(lower, "wi-fi") || strings.Contains(lower, "wifi"):
				host.Kind = "wifi"
				wifi = append(wifi, host)
			case strings.Contains(lower, "以太") || strings.Contains(lower, "ethernet") || strings.Contains(lower, "eth"):
				host.Kind = "lan"
				lan = append(lan, host)
			default:
				other = append(other, host)
			}
			break // 一块网卡只取第一个 IPv4
		}
	}
	out := make([]remoteHost, 0, 4)
	out = append(out, wifi...)
	out = append(out, lan...)
	out = append(out, other...)
	out = append(out, hotspot...)
	return out
}

// remoteHostKindLabel 把网卡类型说成人话，界面上跟着地址一起显示。
func remoteHostKindLabel(kind string) string {
	switch kind {
	case "wifi":
		return "Wi-Fi"
	case "lan":
		return "网线"
	case "hotspot":
		return "电脑热点"
	default:
		return "网卡"
	}
}

// start 在局域网地址上监听；端口被占用时往后试几个，返回手机该打开的地址。
func (s *remoteServer) start(hooks remoteHooks) (string, error) {
	s.mu.Lock()
	if s.srv != nil {
		url := s.url
		s.mu.Unlock()
		return url, nil
	}
	s.token = newRemoteToken()
	s.hooks = hooks
	s.mu.Unlock()

	var listener net.Listener
	var port int
	var err error
	for offset := 0; offset < 6; offset++ {
		port = remoteBasePort + offset
		listener, err = net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port))
		if err == nil {
			break
		}
	}
	if err != nil {
		s.mu.Lock()
		s.lastErr = err.Error()
		s.mu.Unlock()
		return "", err
	}

	hosts := lanHosts()
	host := ""
	if len(hosts) > 0 {
		host = hosts[0].IP
	}
	url := remoteURL(host, port, s.token)
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second}

	s.mu.Lock()
	s.srv, s.port, s.url, s.lastErr = srv, port, url, ""
	s.hosts, s.host = hosts, host
	s.hostsAt = time.Now()
	s.running = true
	s.skipSelf = true
	s.clients = map[string]time.Time{}
	s.mu.Unlock()

	go func() {
		if serveErr := srv.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.mu.Lock()
			s.lastErr = serveErr.Error()
			s.mu.Unlock()
		}
	}()
	s.startDiscovery()
	return url, nil
}

// remoteURL 拼手机该打开的地址；没有局域网地址就退回本机回环。
func remoteURL(host string, port int, token string) string {
	if host == "" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s:%d/?t=%s", host, port, token)
}

// useHost 换一个网卡地址做门牌：服务本身监听在 0.0.0.0，换地址只是换
// 给手机看的那串字和二维码，不用重启、配对码也不变。
func (s *remoteServer) useHost(ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ip == s.host {
		return
	}
	for _, host := range s.hosts {
		if host.IP == ip {
			s.host = ip
			s.url = remoteURL(ip, s.port, s.token)
			return
		}
	}
}

// hostsNow 返回这台机器所有能给的网卡地址，界面上一排小按钮。
func (s *remoteServer) hostsNow() []remoteHost {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.hosts) == 0 {
		return nil
	}
	out := make([]remoteHost, len(s.hosts))
	copy(out, s.hosts)
	return out
}

// remoteHostRefreshGap 是重扫网卡的间隔。扫一遍要枚举接口，不能每帧都做。
const remoteHostRefreshGap = 2 * time.Second

// refreshHosts 重扫一遍网卡：换了 Wi-Fi、插了网线之后，二维码上那串地址
// 得自己跟上，不能一直停在开机时挑的那个。prefer 是上次那台手机所在的
// /24 网段（比如 192.168.3）——手机就在那个网里，优先给它；没有偏好或者
// 偏好不在线时，当前地址还在就不动，不在了才换到最靠前那个。
func (s *remoteServer) refreshHosts(prefer string) {
	s.mu.Lock()
	if !s.running || time.Since(s.hostsAt) < remoteHostRefreshGap {
		s.mu.Unlock()
		return
	}
	s.hostsAt = time.Now()
	s.mu.Unlock()

	hosts := lanHosts()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running || len(hosts) == 0 {
		return
	}
	s.hosts = hosts
	pick := pickRemoteHost(hosts, s.host, prefer)
	if pick == "" || pick == s.host {
		return
	}
	s.host = pick
	s.url = remoteURL(s.host, s.port, s.token)
}

// pickRemoteHost 在重扫后的地址表里选一个给手机看：优先手机上次所在的
// /24 网段，其次原来那个（还在就沿用），最后才是表头（Wi-Fi 排最前）。
func pickRemoteHost(hosts []remoteHost, current, prefer string) string {
	if len(hosts) == 0 {
		return ""
	}
	if prefer != "" {
		for _, host := range hosts {
			if ipPrefix24(host.IP) == prefer {
				return host.IP
			}
		}
	}
	for _, host := range hosts {
		if host.IP == current {
			return current
		}
	}
	return hosts[0].IP
}

// currentHost 是这会儿正在用的那个地址。
func (s *remoteServer) currentHost() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.host
}

func (s *remoteServer) stop() {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.url = ""
	s.running = false
	s.mu.Unlock()
	s.stopDiscovery()
	if srv != nil {
		_ = srv.Close()
	}
}

// runningNow 报告服务这会儿开没开，界面的开关状态以它为准。
func (s *remoteServer) runningNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// lastClient 返回最近连上来的那台手机，没连过就是零值。
func (s *remoteServer) lastClient() remoteClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

// remoteMaxClients 是界面上最多列几台设备：再多也挤不下了。
const remoteMaxClients = 6

// clientsNow 列出连过的手机，最近连的排前面。同一台手机换了浏览器
// 会有两条记录（IP+UA 不同），这在界面上正好区分得开。
func (s *remoteServer) clientsNow() []remoteClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]remoteClient, 0, len(s.recent))
	for _, client := range s.recent {
		out = append(out, client)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	if len(out) > remoteMaxClients {
		out = out[:remoteMaxClients]
	}
	return out
}

// noteClient 在一台手机连上来时记一笔：同一台机器 10 分钟内只报一次，
// 免得手机上每两秒拉一次状态就在电脑上弹一次提示。
func (s *remoteServer) noteClient(r *http.Request) {
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	agent := r.UserAgent()
	key := ip + "|" + agent
	now := time.Now()

	s.mu.Lock()
	// 本机自己（或另一半 via 局域网地址）打的请求不算「手机连上」，
	// 否则排错时一刷新，卡片上的真机记录就被自己冲掉了。
	if s.isSelfLocked(ip) {
		s.mu.Unlock()
		return
	}
	if s.clients == nil {
		s.clients = map[string]time.Time{}
	}
	seen, ok := s.clients[key]
	s.clients[key] = now
	client := remoteClient{Label: remoteClientLabel(agent), IP: ip, At: now}
	s.last = client
	if s.recent == nil {
		s.recent = map[string]remoteClient{}
	}
	s.recent[key] = client
	onConnect := s.hooks.Connected
	s.mu.Unlock()

	if ok && now.Sub(seen) < 10*time.Minute {
		return
	}
	if onConnect != nil {
		onConnect(client)
	}
}

// isSelfLocked 判断这个来源是不是本机自己（回环或自己的网卡地址）。
// 调用时要已经拿着 s.mu。skipSelf 只有真正 start 起来的服务才打开，
// 单测里的假服务按普通客户端算。
func (s *remoteServer) isSelfLocked(ip string) bool {
	if !s.skipSelf {
		return false
	}
	if ip == "127.0.0.1" || ip == "::1" {
		return true
	}
	for _, host := range s.hosts {
		if host.IP == ip {
			return true
		}
	}
	return false
}

// remoteClientLabel 从 UA 里认出是哪类设备，认不出就说「手机」。
// 安卓 UA 里常常直接带着机型（ELS-AN00 / SM-S918B / 2211133C 这种），
// 能读出来就带上，两台手机同时传东西时才分得清谁是谁。
func remoteClientLabel(agent string) string {
	lower := strings.ToLower(agent)
	model := parseDeviceUA(agent).label()
	switch {
	case strings.Contains(lower, "micromessenger"):
		if model != "" {
			return "微信里的 " + model
		}
		return "微信里的手机"
	case strings.Contains(lower, "iphone"):
		return "iPhone"
	case strings.Contains(lower, "ipad"):
		return "iPad"
	case model != "":
		return model
	case strings.Contains(lower, "android"):
		return "安卓手机"
	case strings.Contains(lower, "macintosh"):
		return "Mac"
	case strings.Contains(lower, "windows"):
		return "Windows 电脑"
	case strings.Contains(lower, "curl"):
		return "命令行"
	case agent == "":
		return "手机"
	default:
		return "手机"
	}
}

func (s *remoteServer) address() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.url
}

func (s *remoteServer) failure() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// authorized 只认配对码：query 里的 t 或请求头都行，省得页面上到处拼。
func (s *remoteServer) authorized(r *http.Request) bool {
	s.mu.Lock()
	token := s.token
	s.mu.Unlock()
	if token == "" {
		return false
	}
	given := r.URL.Query().Get("t")
	if given == "" {
		given = r.Header.Get("X-Remote-Token")
	}
	return given == token
}

func (s *remoteServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if !s.authorized(r) {
			http.Error(w, "配对码不对，请用电脑上显示的地址重新打开", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(remotePage))
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		writeRemoteJSON(w, s.hooks.State())
	})
	mux.HandleFunc("/api/channels", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		var list []remoteChannel
		if s.hooks.Channels != nil {
			list = s.hooks.Channels()
		}
		if list == nil {
			list = []remoteChannel{}
		}
		writeRemoteJSON(w, list)
	})
	mux.HandleFunc("/api/command", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		if r.Method != http.MethodPost {
			writeRemoteError(w, http.StatusMethodNotAllowed, "只支持 POST")
			return
		}
		var body struct {
			Cmd   string  `json:"cmd"`
			Value float64 `json:"value"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeRemoteError(w, http.StatusBadRequest, "请求格式不对")
			return
		}
		if s.hooks.Command == nil {
			writeRemoteError(w, http.StatusServiceUnavailable, "遥控未就绪")
			return
		}
		if err := s.hooks.Command(strings.TrimSpace(body.Cmd), body.Value); err != nil {
			writeRemoteError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeRemoteJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/play", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		if r.Method != http.MethodPost {
			writeRemoteError(w, http.StatusMethodNotAllowed, "只支持 POST")
			return
		}
		var body struct {
			URL     string `json:"url"`
			Channel *int   `json:"channel"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeRemoteError(w, http.StatusBadRequest, "请求格式不对")
			return
		}
		if body.Channel != nil {
			if s.hooks.PlayChannel == nil {
				writeRemoteError(w, http.StatusServiceUnavailable, "遥控未就绪")
				return
			}
			if err := s.hooks.PlayChannel(*body.Channel); err != nil {
				writeRemoteError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeRemoteJSON(w, map[string]bool{"ok": true})
			return
		}
		raw := strings.TrimSpace(body.URL)
		if raw == "" {
			writeRemoteError(w, http.StatusBadRequest, "地址为空")
			return
		}
		if s.hooks.PlayURL == nil {
			writeRemoteError(w, http.StatusServiceUnavailable, "遥控未就绪")
			return
		}
		if err := s.hooks.PlayURL(raw); err != nil {
			writeRemoteError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeRemoteJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/source", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		if r.Method != http.MethodPost {
			writeRemoteError(w, http.StatusMethodNotAllowed, "只支持 POST")
			return
		}
		var body struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeRemoteError(w, http.StatusBadRequest, "请求格式不对")
			return
		}
		raw := strings.TrimSpace(body.URL)
		if raw == "" {
			writeRemoteError(w, http.StatusBadRequest, "地址为空")
			return
		}
		if s.hooks.AddSource == nil {
			writeRemoteError(w, http.StatusServiceUnavailable, "遥控未就绪")
			return
		}
		writeRemoteJSON(w, s.hooks.AddSource(raw))
	})
	mux.HandleFunc("/api/search", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		if s.hooks.Search == nil {
			writeRemoteError(w, http.StatusServiceUnavailable, "遥控未就绪")
			return
		}
		writeRemoteJSON(w, s.hooks.Search(r.URL.Query().Get("q")))
	})
	mux.HandleFunc("/api/title", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		if r.Method == http.MethodPost {
			var body struct {
				Name string `json:"name"`
				Pic  string `json:"pic"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeRemoteError(w, http.StatusBadRequest, "请求格式不对")
				return
			}
			if s.hooks.OpenTitle == nil {
				writeRemoteError(w, http.StatusServiceUnavailable, "遥控未就绪")
				return
			}
			if err := s.hooks.OpenTitle(body.Name, body.Pic); err != nil {
				writeRemoteError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeRemoteJSON(w, map[string]bool{"ok": true})
			return
		}
		if s.hooks.TitleState == nil {
			writeRemoteError(w, http.StatusServiceUnavailable, "遥控未就绪")
			return
		}
		writeRemoteJSON(w, s.hooks.TitleState())
	})
	mux.HandleFunc("/api/episode", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		if r.Method != http.MethodPost {
			writeRemoteError(w, http.StatusMethodNotAllowed, "只支持 POST")
			return
		}
		var body struct {
			Line  string `json:"line"`
			Index int    `json:"index"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeRemoteError(w, http.StatusBadRequest, "请求格式不对")
			return
		}
		if s.hooks.PlayEpisode == nil {
			writeRemoteError(w, http.StatusServiceUnavailable, "遥控未就绪")
			return
		}
		if err := s.hooks.PlayEpisode(strings.TrimSpace(body.Line), body.Index); err != nil {
			writeRemoteError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeRemoteJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/share", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		s.shareList(w, r)
	})
	mux.HandleFunc("/api/share/upload", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		s.shareUpload(w, r)
	})
	mux.HandleFunc("/api/share/file", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		s.shareDownload(w, r)
	})
	mux.HandleFunc("/api/share/note", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		s.shareNote(w, r)
	})
	mux.HandleFunc("/api/share/del", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		s.shareDelete(w, r)
	})
	// 手机 App 用的一组接口（频道表、解析地址、进度），见 mobile_api.go。
	s.mobileRoutes(mux)
	s.mobileShareRoutes(mux)
	// 认过码就把这台手机记下来：第一次连上要在电脑上给个提示。
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.authorized(r) {
			s.noteClient(r)
			if local := localAddrIP(r); local != "" && s.hooks.LocalHit != nil {
				s.hooks.LocalHit(local)
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// localAddrIP 取这次请求落在本机哪个地址上——手机能连过来，说明这条路通。
func localAddrIP(r *http.Request) string {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || addr == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return ""
	}
	return host
}

func writeRemoteJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func writeRemoteError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"err": msg})
}