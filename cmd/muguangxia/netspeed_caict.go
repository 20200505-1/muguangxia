package main

import (
	"bufio"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 信通院「全球网测」官方节点接入实现。
//
// 流程：
//  1. 通过公开 IP 归属地接口识别省市与运营商，再调用官方节点匹配接口拿到附近候选节点；
//  2. 并发做 TCP 握手探测，选出延迟最低的可达节点；
//  3. 按官方协议申请测速会话（/speed/dovalid），以多路 TCP 并发下载、上传并采样；
//  4. 测速结束后释放会话（POST /speed/dovalid?key=...）。
//
// 官方节点接口不可用时，由 runNetSpeedTest 回退到 Cloudflare 备用节点。
const (
	caictDefaultMatchURL  = "https://dlcv2.cnspeedtest.cn:8443/dataServer/mobilematch_many.php"
	caictDefaultBandwidth = 200
	caictDefaultPort      = "65499"
	caictDeviceID         = "TS4D5547584D473038"
	caictModel            = "Android"
	caictAppName          = "globalspeed"
	caictPackage          = "com.cnspeedtest.globalspeed"
	caictTokenSalt        = "12345555"
	caictDownloadUA       = "Mozilla/5.0 (Windows NT 10.0; WOW64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/100.0.4896.60 Safari/537.36"
	caictUploadUA         = "Dalvik/1.6.0 (Linux; U; Android 4.2.2; GT-I9505 Build/JDQ39)"
	caictMaxCandidates    = 8
	caictUploadBlockSize  = 64 << 10
	caictUploadTotalBytes = 900000000
)

type caictNode struct {
	HostID   string `json:"hostid"`
	Pname    string `json:"pname"`
	City     string `json:"city"`
	Port     string `json:"port"`
	Hostname string `json:"hostname"`
	HostIP   string `json:"hostip"`
}

func (n caictNode) port() string {
	p := strings.TrimSpace(n.Port)
	if p == "" {
		return caictDefaultPort
	}
	return p
}

func (n caictNode) addr() string {
	return net.JoinHostPort(strings.TrimSpace(n.HostIP), n.port())
}

func (n caictNode) displayName() string {
	name := strings.TrimSpace(n.Hostname)
	if name != "" {
		return name
	}
	name = strings.TrimSpace(n.City)
	if name == "" {
		name = strings.TrimSpace(n.HostIP)
	}
	return name
}

func caictNodeServerLabel(n caictNode) string {
	return "信通院全球网测 · " + n.displayName()
}

type caictUnavailableError struct {
	err error
}

func (e *caictUnavailableError) Error() string { return e.err.Error() }
func (e *caictUnavailableError) Unwrap() error { return e.err }

// runNetSpeedTest 默认使用信通院官方节点；只有官方节点入口不可用时才回退到 Cloudflare。
func runNetSpeedTest(ctx context.Context, cfg netSpeedConfig, cb netSpeedCallbacks) (netSpeedResult, error) {
	cfg = cfg.normalized()
	if cfg.Provider == netSpeedProviderCloudflare {
		return runCloudflareNetSpeedTest(ctx, cfg, cb)
	}
	res, err := runCAICTNetSpeedTest(ctx, cfg, cb)
	if err != nil && ctx.Err() == nil && !cfg.DisableCloudflareFallback {
		var unavailable *caictUnavailableError
		if errors.As(err, &unavailable) {
			if cb.OnUpdate != nil {
				cb.OnUpdate(netSpeedUpdate{
					Phase:  netSpeedLatency,
					Status: "信通院官方节点暂不可用，切换到 Cloudflare 备用节点…",
				})
			}
			return runCloudflareNetSpeedTest(ctx, cfg, cb)
		}
	}
	return res, err
}

func md5Hex(text string) string {
	sum := md5.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

func caictToken(imei string, unixTime int64, bandwidth int) string {
	partA := md5Hex(fmt.Sprintf("model=%s&imei=%s", caictModel, imei))
	partB := md5Hex(fmt.Sprintf("stime=%d&band=%d&rand=%s", unixTime, bandwidth, caictTokenSalt))
	return md5Hex(partA + partB)
}

func cleanCAICTRegion(s string) string {
	s = strings.TrimSpace(s)
	for _, suffix := range []string{
		"壮族自治区", "回族自治区", "维吾尔自治区", "特别行政区", "自治区", "省", "市",
	} {
		if strings.HasSuffix(s, suffix) && len(s) > len(suffix) {
			return strings.TrimSuffix(s, suffix)
		}
	}
	return s
}

func normalizeCAICTOperator(isp string) string {
	s := strings.ReplaceAll(strings.TrimSpace(isp), " ", "")
	switch {
	case strings.Contains(s, "电信"):
		return "电信"
	case strings.Contains(s, "联通"), strings.Contains(s, "网通"):
		return "联通"
	case strings.Contains(s, "移动"):
		return "移动"
	case strings.Contains(s, "教育"), strings.Contains(strings.ToUpper(s), "CERNET"):
		return "教育网"
	case strings.Contains(s, "广电"):
		return "广电网"
	default:
		return strings.TrimSpace(isp)
	}
}

func dialCAICTNode(ctx context.Context, addr string, timeout time.Duration) (net.Conn, error) {
	d := net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	return conn, nil
}

func matchCAICTNodes(ctx context.Context, cfg netSpeedConfig, loc netSpeedLocation) ([]caictNode, error) {
	client, tr := newNetSpeedClient()
	defer tr.CloseIdleConnections()

	q := url.Values{}
	q.Set("ip", "")
	q.Set("network", "5")
	q.Set("province", cleanCAICTRegion(loc.Province))
	q.Set("city", cleanCAICTRegion(loc.City))
	q.Set("wifioper", normalizeCAICTOperator(loc.ISP))
	q.Set("mobileoperid", "0")
	q.Set("ipv6", "0")
	q.Set("model", caictModel)
	q.Set("pkg", caictPackage)

	endpoint := cfg.CAICTMatchURL
	sep := "?"
	if strings.Contains(endpoint, "?") {
		sep = "&"
	}
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint+sep+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Muguangxia-NetSpeed/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("节点匹配接口返回 HTTP %d", resp.StatusCode)
	}
	var raw []caictNode
	if err := json.Unmarshal(bytesTrimSpace(data), &raw); err != nil {
		return nil, fmt.Errorf("解析官方节点列表失败：%w", err)
	}
	nodes := make([]caictNode, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, n := range raw {
		n.HostIP = strings.TrimSpace(n.HostIP)
		n.Hostname = strings.TrimSpace(n.Hostname)
		n.Port = strings.TrimSpace(n.Port)
		if n.HostIP == "" {
			continue
		}
		if _, err := strconv.Atoi(n.port()); err != nil {
			continue
		}
		key := n.addr()
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		nodes = append(nodes, n)
	}
	if len(nodes) == 0 {
		return nil, errors.New("官方节点列表为空")
	}
	if len(nodes) > caictMaxCandidates {
		nodes = nodes[:caictMaxCandidates]
	}
	return nodes, nil
}

func bytesTrimSpace(data []byte) []byte {
	return []byte(strings.TrimSpace(string(data)))
}

type caictProbeResult struct {
	node caictNode
	rtt  float64
}

func probeCAICTNode(ctx context.Context, node caictNode, timeout time.Duration, attempts int) (float64, bool) {
	if attempts <= 0 {
		attempts = 1
	}
	var sum float64
	ok := 0
	for i := 0; i < attempts; i++ {
		if ctx.Err() != nil {
			break
		}
		start := time.Now()
		conn, err := dialCAICTNode(ctx, node.addr(), timeout)
		if err != nil {
			continue
		}
		rtt := time.Since(start)
		_ = conn.Close()
		ms := float64(rtt) / float64(time.Millisecond)
		if ms < 0.01 {
			ms = 0.01
		}
		sum += ms
		ok++
		if i+1 < attempts && !netSpeedSleep(ctx, 35*time.Millisecond) {
			break
		}
	}
	if ok == 0 {
		return 0, false
	}
	return sum / float64(ok), true
}

func probeCAICTNodes(ctx context.Context, nodes []caictNode, timeout time.Duration, attempts int) []caictProbeResult {
	results := make([]caictProbeResult, len(nodes))
	ok := make([]bool, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Add(1)
		go func(i int, n caictNode) {
			defer wg.Done()
			if rtt, reachable := probeCAICTNode(ctx, n, timeout, attempts); reachable {
				results[i] = caictProbeResult{node: n, rtt: rtt}
				ok[i] = true
			}
		}(i, n)
	}
	wg.Wait()
	out := make([]caictProbeResult, 0, len(nodes))
	for i, r := range results {
		if ok[i] {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].rtt < out[j].rtt })
	return out
}

func measureCAICTLatency(parent context.Context, node caictNode, requests int) (ping, jitter, lossPct float64, err error) {
	if requests <= 0 {
		requests = netSpeedLatencyRequests
	}
	values := make([]float64, 0, requests)
	total, failed := 0, 0
	for i := 0; i < requests+1; i++ {
		if err := parent.Err(); err != nil {
			return 0, 0, 0, err
		}
		start := time.Now()
		conn, dialErr := dialCAICTNode(parent, node.addr(), 2*time.Second)
		if dialErr != nil {
			if parent.Err() != nil {
				return 0, 0, 0, parent.Err()
			}
			if i > 0 {
				total++
				failed++
			}
			continue
		}
		ms := float64(time.Since(start)) / float64(time.Millisecond)
		_ = conn.Close()
		if i == 0 {
			continue // 第一次握手用来预热，不计入结果。
		}
		total++
		if ms < 0.01 {
			ms = 0.01
		}
		values = append(values, ms)
		if !netSpeedSleep(parent, 20*time.Millisecond) {
			return 0, 0, 0, parent.Err()
		}
	}
	if total == 0 {
		return 0, 0, 0, errors.New("无法连接到信通院测速节点")
	}
	lossPct = float64(failed) * 100 / float64(total)
	if len(values) == 0 {
		return 0, 0, lossPct, errors.New("延迟测试全部丢包，请检查网络后重试")
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	ping = sorted[len(sorted)/2]
	if len(values) > 1 {
		var sum float64
		for i := 1; i < len(values); i++ {
			sum += math.Abs(values[i] - values[i-1])
		}
		jitter = sum / float64(len(values)-1)
	}
	return ping, jitter, lossPct, nil
}

func caictSessionOpen(ctx context.Context, client *http.Client, node caictNode, cfg netSpeedConfig) (string, error) {
	bandwidth := cfg.CAICTBandwidth
	if bandwidth <= 0 {
		bandwidth = caictDefaultBandwidth
	}
	now := time.Now().Unix()
	token := caictToken(caictDeviceID, now, bandwidth)
	path := fmt.Sprintf("/speed/dovalid?key=&flag=true&bandwidth=%d&model=%s&imei=%s&time=%d&app=%s&token=%s&pkg=%s",
		bandwidth, caictModel, caictDeviceID, now, caictAppName, token, caictPackage)
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://"+node.addr()+path, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", caictDownloadUA)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(body))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("节点返回 HTTP %d", resp.StatusCode)
	}
	if len(text) > 2 && strings.HasPrefix(text, "1-") {
		return strings.TrimSpace(text[2:]), nil
	}
	if len(text) > 90 {
		text = text[:90]
	}
	return "", fmt.Errorf("节点拒绝测速会话：%s", text)
}

func caictSessionClose(client *http.Client, node caictNode, sessionID string) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+node.addr()+"/speed/dovalid?key="+url.QueryEscape(sessionID), nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", caictDownloadUA)
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	_ = resp.Body.Close()
}

const caictQuickSelectCount = 3

type caictSessionChoice struct {
	node      caictNode
	uid       string
	tcpRtt    float64
	sessionMs float64
	score     float64
}

// selectBestCAICTSession 参考华为「就近候选 → 轻量探测 → 选最优」的思路：
// TCP 延迟最低的前三个候选节点并行申请测速会话，用「TCP 延迟 + 会话响应时间」综合评分，
// 选分数最低且真正可用（未拒绝会话）的节点；其余候选的会话立即释放。
func selectBestCAICTSession(ctx context.Context, client *http.Client, candidates []caictProbeResult, cfg netSpeedConfig) (caictSessionChoice, error) {
	var zero caictSessionChoice
	n := len(candidates)
	if n > caictQuickSelectCount {
		n = caictQuickSelectCount
	}
	if n == 0 {
		return zero, errors.New("没有候选节点")
	}
	slots := make([]*caictSessionChoice, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cand := candidates[i]
			openCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			start := time.Now()
			uid, errOpen := caictSessionOpen(openCtx, client, cand.node, cfg)
			elapsed := float64(time.Since(start)) / float64(time.Millisecond)
			if errOpen != nil || strings.TrimSpace(uid) == "" {
				return
			}
			score := cand.rtt*0.5 + elapsed*0.5
			slots[i] = &caictSessionChoice{
				node:      cand.node,
				uid:       uid,
				tcpRtt:    cand.rtt,
				sessionMs: elapsed,
				score:     score,
			}
		}(i)
	}
	wg.Wait()
	if ctx.Err() != nil {
		for _, s := range slots {
			if s != nil {
				caictSessionClose(client, s.node, s.uid)
			}
		}
		return zero, ctx.Err()
	}
	var best *caictSessionChoice
	for _, s := range slots {
		if s == nil {
			continue
		}
		if best == nil || s.score < best.score-0.001 ||
			(math.Abs(s.score-best.score) <= 0.001 && s.tcpRtt < best.tcpRtt) {
			best = s
		}
	}
	if best == nil {
		return zero, errors.New("候选节点均无法建立测速会话")
	}
	for _, s := range slots {
		if s != nil && s != best {
			caictSessionClose(client, s.node, s.uid)
		}
	}
	return *best, nil
}

func caictDownloadWorker(ctx context.Context, node caictNode, sessionID string, total *atomic.Int64) error {
	addr := node.addr()
	buf := make([]byte, 256<<10)
	fails := 0
	for ctx.Err() == nil {
		conn, err := dialCAICTNode(ctx, addr, 4*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			fails++
			if fails >= 3 {
				return fmt.Errorf("下载节点连接失败：%w", err)
			}
			if !netSpeedSleep(ctx, 120*time.Millisecond) {
				return nil
			}
			continue
		}
		stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
		path := fmt.Sprintf("/speed/File(1G).dl?r=%d&key=%s", time.Now().Unix(), url.QueryEscape(sessionID))
		request := fmt.Sprintf("GET %s HTTP/1.1\r\nAccept: */*\r\nConnection: close\r\nUser-Agent: %s\r\nHost: %s\r\n\r\n",
			path, caictDownloadUA, addr)
		_ = conn.SetWriteDeadline(time.Now().Add(4 * time.Second))
		_, werr := io.WriteString(conn, request)
		_ = conn.SetWriteDeadline(time.Time{})
		if werr != nil {
			stopClose()
			_ = conn.Close()
			if ctx.Err() != nil {
				return nil
			}
			fails++
			if fails >= 3 {
				return fmt.Errorf("下载请求发送失败：%w", werr)
			}
			if !netSpeedSleep(ctx, 120*time.Millisecond) {
				return nil
			}
			continue
		}

		br := bufio.NewReaderSize(conn, 256<<10)
		resp, rerr := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
		if rerr != nil {
			stopClose()
			_ = conn.Close()
			if ctx.Err() != nil {
				return nil
			}
			fails++
			if fails >= 3 {
				return fmt.Errorf("读取下载响应失败：%w", rerr)
			}
			if !netSpeedSleep(ctx, 120*time.Millisecond) {
				return nil
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			stopClose()
			_ = conn.Close()
			if ctx.Err() != nil {
				return nil
			}
			fails++
			if fails >= 3 {
				return fmt.Errorf("下载节点返回 HTTP %d", resp.StatusCode)
			}
			if !netSpeedSleep(ctx, 120*time.Millisecond) {
				return nil
			}
			continue
		}
		fails = 0
		for ctx.Err() == nil {
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				total.Add(int64(n))
			}
			if readErr != nil {
				break
			}
		}
		_ = resp.Body.Close()
		stopClose()
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil
		}
		// 单文件（1G）提前读完时，在测速时间内重新发起下一轮下载。
		if !netSpeedSleep(ctx, 10*time.Millisecond) {
			return nil
		}
	}
	return nil
}

func caictUploadWorker(ctx context.Context, node caictNode, sessionID string, payload []byte, total *atomic.Int64) error {
	if len(payload) < caictUploadBlockSize {
		return errors.New("上传测试数据块过小")
	}
	block := payload[:caictUploadBlockSize]
	addr := node.addr()
	fails := 0
	for ctx.Err() == nil {
		conn, err := dialCAICTNode(ctx, addr, 4*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			fails++
			if fails >= 3 {
				return fmt.Errorf("上传节点连接失败：%w", err)
			}
			if !netSpeedSleep(ctx, 120*time.Millisecond) {
				return nil
			}
			continue
		}
		stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
		head := fmt.Sprintf("POST /speed/doAnalsLoad.do HTTP/1.1\r\nConnection: close\r\nCache-Control: no-cache\r\nCharset: UTF-8\r\nKey: %s\r\nContent-Type: multipart/form-data;boundary=00content0boundary00\r\nUser-Agent: %s\r\nHost: %s\r\nAccept-Encoding: gzip\r\nContent-Length: %d\r\n\r\n--00content0boundary00\r\nContent-Disposition: form-data; name=\"upload\";filename=\"SPEED_%d\"\r\n\r\n",
			sessionID, caictUploadUA, addr, caictUploadTotalBytes, time.Now().Unix())
		_ = conn.SetWriteDeadline(time.Now().Add(4 * time.Second))
		_, werr := io.WriteString(conn, head)
		_ = conn.SetWriteDeadline(time.Time{})
		if werr != nil {
			stopClose()
			_ = conn.Close()
			if ctx.Err() != nil {
				return nil
			}
			fails++
			if fails >= 3 {
				return fmt.Errorf("上传请求发送失败：%w", werr)
			}
			if !netSpeedSleep(ctx, 120*time.Millisecond) {
				return nil
			}
			continue
		}
		fails = 0
		for ctx.Err() == nil {
			n, writeErr := conn.Write(block)
			if n > 0 {
				total.Add(int64(n))
			}
			if writeErr != nil {
				break
			}
		}
		stopClose()
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil
		}
		fails++
		if fails >= 3 {
			return errors.New("上传连接中断")
		}
		if !netSpeedSleep(ctx, 100*time.Millisecond) {
			return nil
		}
	}
	return nil
}

func runCAICTDownload(ctx context.Context, cfg netSpeedConfig, node caictNode, sessionID string, onSample func(cur, steady, frac float64, samples []float64)) ([]float64, float64, error) {
	var total atomic.Int64
	launch := func(workerCtx context.Context, _ int, total *atomic.Int64) error {
		return caictDownloadWorker(workerCtx, node, sessionID, total)
	}
	return runNetSpeedThroughput(ctx, cfg, cfg.DownloadDuration, cfg.DownloadStreams, &total, launch, onSample)
}

func runCAICTUpload(ctx context.Context, cfg netSpeedConfig, node caictNode, sessionID string, onSample func(cur, steady, frac float64, samples []float64)) ([]float64, float64, error) {
	var total atomic.Int64
	payload := netSpeedUploadPayload()
	launch := func(workerCtx context.Context, _ int, total *atomic.Int64) error {
		return caictUploadWorker(workerCtx, node, sessionID, payload, total)
	}
	return runNetSpeedThroughput(ctx, cfg, cfg.UploadDuration, cfg.UploadStreams, &total, launch, onSample)
}

func runCAICTNetSpeedTest(ctx context.Context, cfg netSpeedConfig, cb netSpeedCallbacks) (netSpeedResult, error) {
	cfg = cfg.normalized()
	res := netSpeedResult{At: time.Now(), Server: netSpeedOfficialServerName}
	emit := func(u netSpeedUpdate) {
		if cb.OnUpdate != nil {
			cb.OnUpdate(u)
		}
	}
	emitInfo := func(info netSpeedInfo) {
		if cb.OnInfo != nil {
			cb.OnInfo(info)
		}
	}

	emit(netSpeedUpdate{
		Phase:  netSpeedLatency,
		Status: "正在匹配信通院官方测速节点…",
	})

	loc := fetchNetSpeedLocation(ctx, cfg.IPInfoURL)
	info := netSpeedInfo{
		Server:   netSpeedOfficialServerName,
		IP:       loc.IP,
		Location: loc.Display,
		ISP:      loc.ISP,
	}
	emitInfo(info)

	matchCtx, matchCancel := context.WithTimeout(ctx, 8*time.Second)
	nodes, err := matchCAICTNodes(matchCtx, cfg, loc)
	matchCancel()
	if err != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		return res, &caictUnavailableError{err: fmt.Errorf("获取信通院官方节点失败：%w", err)}
	}

	emit(netSpeedUpdate{
		Phase:  netSpeedLatency,
		Status: fmt.Sprintf("已匹配 %d 个官方候选节点，正在探测延迟…", len(nodes)),
	})
	probeCtx, probeCancel := context.WithTimeout(ctx, 6*time.Second)
	ranked := probeCAICTNodes(probeCtx, nodes, 1500*time.Millisecond, 2)
	probeCancel()
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if len(ranked) == 0 {
		return res, &caictUnavailableError{err: errors.New("没有可连接的信通院官方测速节点")}
	}

	client, tr := newNetSpeedClient()
	defer tr.CloseIdleConnections()

	quickCount := len(ranked)
	if quickCount > caictQuickSelectCount {
		quickCount = caictQuickSelectCount
	}
	emit(netSpeedUpdate{
		Phase:  netSpeedLatency,
		Status: fmt.Sprintf("正在对 %d 个候选节点做快速响应测试，自动选择最优节点…", quickCount),
	})
	choice, errSelect := selectBestCAICTSession(ctx, client, ranked, cfg)
	if errSelect != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		return res, &caictUnavailableError{err: fmt.Errorf("无法在信通院官方节点建立测速会话：%w", errSelect)}
	}
	node := choice.node
	sessionID := choice.uid
	closed := false
	closeSession := func() {
		if closed {
			return
		}
		closed = true
		caictSessionClose(client, node, sessionID)
	}
	defer closeSession()

	res.Server = caictNodeServerLabel(node)
	res.Location = loc.Display
	res.ISP = loc.ISP
	info.Server = res.Server
	emitInfo(info)
	emit(netSpeedUpdate{
		Phase:  netSpeedLatency,
		Status: fmt.Sprintf("已自动选择最优节点：%s（TCP %.1f ms · 会话 %.1f ms）", node.displayName(), choice.tcpRtt, choice.sessionMs),
	})

	pingCtx, pingCancel := context.WithTimeout(ctx, 4*time.Second)
	ping, jitter, lossPct, err := measureCAICTLatency(pingCtx, node, cfg.LatencyRequests)
	pingCancel()
	if err != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		return res, err
	}
	res.PingMs, res.JitterMs, res.LossPct = ping, jitter, lossPct
	emit(netSpeedUpdate{
		Phase:           netSpeedLatency,
		PhaseProgress:   1,
		OverallProgress: 0.10,
		PingMs:          ping,
		JitterMs:        jitter,
		LossPct:         lossPct,
		Status:          fmt.Sprintf("%s 延迟 %.1f ms · 抖动 %.1f ms · 丢包 %.1f%%，开始测试下载…", node.displayName(), ping, jitter, lossPct),
	})

	var downSamples []float64
	var downMbps float64
	downSamples, downMbps, err = runCAICTDownload(ctx, cfg, node, sessionID, func(cur, steady, frac float64, samples []float64) {
		emit(netSpeedUpdate{
			Phase:           netSpeedDownload,
			PhaseProgress:   frac,
			OverallProgress: 0.10 + 0.45*frac,
			CurrentMbps:     cur,
			PingMs:          ping,
			JitterMs:        jitter,
			LossPct:         lossPct,
			DownloadMbps:    steady,
			DownSamples:     samples,
			Status:          fmt.Sprintf("正在测试下载 %.1f Mbps…", steady),
		})
	})
	if err != nil {
		return res, err
	}
	res.DownloadMbps = downMbps
	emit(netSpeedUpdate{
		Phase:           netSpeedDownload,
		PhaseProgress:   1,
		OverallProgress: 0.55,
		CurrentMbps:     downMbps,
		PingMs:          ping,
		JitterMs:        jitter,
		LossPct:         lossPct,
		DownloadMbps:    downMbps,
		DownSamples:     append([]float64(nil), downSamples...),
		Status:          fmt.Sprintf("下载 %.1f Mbps，开始测试上传…", downMbps),
	})

	var upSamples []float64
	var upMbps float64
	upSamples, upMbps, err = runCAICTUpload(ctx, cfg, node, sessionID, func(cur, steady, frac float64, samples []float64) {
		emit(netSpeedUpdate{
			Phase:           netSpeedUpload,
			PhaseProgress:   frac,
			OverallProgress: 0.55 + 0.45*frac,
			CurrentMbps:     cur,
			PingMs:          ping,
			JitterMs:        jitter,
			LossPct:         lossPct,
			DownloadMbps:    downMbps,
			UploadMbps:      steady,
			DownSamples:     append([]float64(nil), downSamples...),
			UpSamples:       samples,
			Status:          fmt.Sprintf("正在测试上传 %.1f Mbps…", steady),
		})
	})
	if err != nil {
		return res, err
	}
	res.UploadMbps = upMbps
	res.At = time.Now()
	closeSession()

	emit(netSpeedUpdate{
		Phase:           netSpeedDone,
		PhaseProgress:   1,
		OverallProgress: 1,
		CurrentMbps:     downMbps,
		PingMs:          ping,
		JitterMs:        jitter,
		LossPct:         lossPct,
		DownloadMbps:    downMbps,
		UploadMbps:      upMbps,
		DownSamples:     append([]float64(nil), downSamples...),
		UpSamples:       append([]float64(nil), upSamples...),
		Status:          netSpeedSummaryText(downMbps, upMbps, ping, jitter),
	})
	return res, nil
}
