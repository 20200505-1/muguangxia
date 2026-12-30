package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
)

// 网络测速参考「全球网测」这类工具的做法：
//  1. 先用小包请求/TCP 握手测延迟和抖动；
//  2. 再用多路并发连接把下行带宽跑满，取稳定段速度；
//  3. 最后多路并发上传同样取稳定段速度；
//  4. 整个过程按固定间隔采样，画出实时曲线，并尽量避开 TCP 慢启动阶段。
//
// 默认接入中国信通院「全球网测」官方测速节点（netspeed_caict.go）；
// 官方节点接口不可用时回退到公开的 Cloudflare Speed Test 接口。
// 所有测速流量都不经过幕光匣服务器，也不会上传账号或本地文件。
const (
	netSpeedProviderCAICT      = "caict"
	netSpeedProviderCloudflare = "cloudflare"

	netSpeedDownloadURL        = "https://speed.cloudflare.com/__down"
	netSpeedUploadURL          = "https://speed.cloudflare.com/__up"
	netSpeedTraceURL           = "https://speed.cloudflare.com/cdn-cgi/trace"
	netSpeedIPInfoURL          = "https://myip.ipip.net/json"
	netSpeedDefaultServerName  = "Cloudflare 全球节点"
	netSpeedOfficialServerName = "中国信通院全球网测节点"
	netSpeedHistoryName        = "netspeed-history.json"
	netSpeedHistoryLimit       = 12
	netSpeedLatencyRequests    = 7
	netSpeedDownloadStreams    = 4
	netSpeedUploadStreams      = 3
	netSpeedDownloadRequestLen = 25 << 20
	netSpeedUploadRequestLen   = 4 << 20
)

type netSpeedPhase int

const (
	netSpeedIdle netSpeedPhase = iota
	netSpeedLatency
	netSpeedDownload
	netSpeedUpload
	netSpeedDone
	netSpeedCanceled
	netSpeedFailed
)

func (p netSpeedPhase) label() string {
	switch p {
	case netSpeedLatency:
		return "正在测量延迟"
	case netSpeedDownload:
		return "正在测试下载"
	case netSpeedUpload:
		return "正在测试上传"
	case netSpeedDone:
		return "测速完成"
	case netSpeedCanceled:
		return "已取消"
	case netSpeedFailed:
		return "测速失败"
	default:
		return "等待测速"
	}
}

type netSpeedConfig struct {
	Provider                  string
	CAICTMatchURL             string
	CAICTBandwidth            int
	DisableCloudflareFallback bool
	DownloadBaseURL           string
	UploadURL                 string
	TraceURL                  string
	IPInfoURL                 string
	LatencyRequests           int
	DownloadDuration          time.Duration
	UploadDuration            time.Duration
	SampleInterval            time.Duration
	DownloadStreams           int
	UploadStreams             int
	DownloadRequestBytes      int64
	UploadRequestBytes        int64
}

// newNetSpeedConfig 留给测试替换成本地测速节点；正常运行时使用默认配置。
var newNetSpeedConfig = defaultNetSpeedConfig

func defaultNetSpeedConfig() netSpeedConfig {
	return netSpeedConfig{
		Provider:             netSpeedProviderCAICT,
		CAICTMatchURL:        caictDefaultMatchURL,
		CAICTBandwidth:       caictDefaultBandwidth,
		DownloadBaseURL:      netSpeedDownloadURL,
		UploadURL:            netSpeedUploadURL,
		TraceURL:             netSpeedTraceURL,
		IPInfoURL:            netSpeedIPInfoURL,
		LatencyRequests:      netSpeedLatencyRequests,
		DownloadDuration:     9 * time.Second,
		UploadDuration:       9 * time.Second,
		SampleInterval:       200 * time.Millisecond,
		DownloadStreams:      netSpeedDownloadStreams,
		UploadStreams:        netSpeedUploadStreams,
		DownloadRequestBytes: netSpeedDownloadRequestLen,
		UploadRequestBytes:   netSpeedUploadRequestLen,
	}
}

func (c netSpeedConfig) normalized() netSpeedConfig {
	d := defaultNetSpeedConfig()
	if strings.TrimSpace(c.Provider) == "" {
		// 只填了 Cloudflare 接口的旧配置/测试配置继续走 Cloudflare，其余默认走信通院官方节点。
		if strings.TrimSpace(c.DownloadBaseURL) != "" || strings.TrimSpace(c.UploadURL) != "" {
			c.Provider = netSpeedProviderCloudflare
		} else {
			c.Provider = d.Provider
		}
	}
	if c.Provider != netSpeedProviderCloudflare {
		c.Provider = netSpeedProviderCAICT
	}
	if strings.TrimSpace(c.CAICTMatchURL) == "" {
		c.CAICTMatchURL = d.CAICTMatchURL
	}
	if c.CAICTBandwidth <= 0 {
		c.CAICTBandwidth = d.CAICTBandwidth
	}
	if strings.TrimSpace(c.DownloadBaseURL) == "" {
		c.DownloadBaseURL = d.DownloadBaseURL
	}
	if strings.TrimSpace(c.UploadURL) == "" {
		c.UploadURL = d.UploadURL
	}
	if strings.TrimSpace(c.TraceURL) == "" {
		c.TraceURL = d.TraceURL
	}
	if strings.TrimSpace(c.IPInfoURL) == "" {
		c.IPInfoURL = d.IPInfoURL
	}
	if c.LatencyRequests <= 0 {
		c.LatencyRequests = d.LatencyRequests
	}
	if c.DownloadDuration <= 0 {
		c.DownloadDuration = d.DownloadDuration
	}
	if c.UploadDuration <= 0 {
		c.UploadDuration = d.UploadDuration
	}
	if c.SampleInterval <= 0 {
		c.SampleInterval = d.SampleInterval
	}
	if c.DownloadStreams <= 0 {
		c.DownloadStreams = d.DownloadStreams
	}
	if c.UploadStreams <= 0 {
		c.UploadStreams = d.UploadStreams
	}
	if c.DownloadRequestBytes <= 0 {
		c.DownloadRequestBytes = d.DownloadRequestBytes
	}
	if c.UploadRequestBytes <= 0 {
		c.UploadRequestBytes = d.UploadRequestBytes
	}
	return c
}

type netSpeedUpdate struct {
	Phase           netSpeedPhase
	PhaseProgress   float64
	OverallProgress float64
	CurrentMbps     float64
	PingMs          float64
	JitterMs        float64
	LossPct         float64
	DownloadMbps    float64
	UploadMbps      float64
	DownSamples     []float64
	UpSamples       []float64
	Status          string
}

type netSpeedInfo struct {
	IP       string `json:"ip,omitempty"`
	Location string `json:"location,omitempty"`
	ISP      string `json:"isp,omitempty"`
	Server   string `json:"server,omitempty"`
}

type netSpeedResult struct {
	At           time.Time `json:"at"`
	PingMs       float64   `json:"ping_ms"`
	JitterMs     float64   `json:"jitter_ms"`
	LossPct      float64   `json:"loss_pct,omitempty"`
	DownloadMbps float64   `json:"download_mbps"`
	UploadMbps   float64   `json:"upload_mbps"`
	Location     string    `json:"location,omitempty"`
	ISP          string    `json:"isp,omitempty"`
	Server       string    `json:"server,omitempty"`
}

type netSpeedCallbacks struct {
	OnUpdate func(netSpeedUpdate)
	OnInfo   func(netSpeedInfo)
}

func newNetSpeedClient() (*http.Client, *http.Transport) {
	tr := &http.Transport{
		// 测速应当走本机真实出口，而不是系统代理；代理会掩盖宽带的实际能力。
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		// 多路并发需要多条独立的 TCP 连接；禁用 HTTP/2 复用，避免全部挤在一条连接上。
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(string, *tls.Conn) http.RoundTripper),
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true,
	}
	return &http.Client{Transport: tr}, tr
}

func runCloudflareNetSpeedTest(ctx context.Context, cfg netSpeedConfig, cb netSpeedCallbacks) (netSpeedResult, error) {
	cfg = cfg.normalized()
	res := netSpeedResult{At: time.Now(), Server: netSpeedDefaultServerName}

	// 网络信息与测速并行获取，晚到也不影响测速本身。
	go func() {
		infoCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		info := fetchNetSpeedInfo(infoCtx, cfg)
		if cb.OnInfo != nil && info != (netSpeedInfo{}) {
			cb.OnInfo(info)
		}
	}()

	client, tr := newNetSpeedClient()
	defer tr.CloseIdleConnections()

	emit := func(u netSpeedUpdate) {
		if cb.OnUpdate != nil {
			cb.OnUpdate(u)
		}
	}

	emit(netSpeedUpdate{
		Phase:  netSpeedLatency,
		Status: "正在测量延迟与抖动…",
	})
	latencyCtx, latencyCancel := context.WithTimeout(ctx, 15*time.Second)
	ping, jitter, err := measureNetSpeedLatency(latencyCtx, client, cfg)
	latencyCancel()
	if err != nil {
		return res, err
	}
	res.PingMs, res.JitterMs = ping, jitter
	emit(netSpeedUpdate{
		Phase:           netSpeedLatency,
		PhaseProgress:   1,
		OverallProgress: 0.10,
		PingMs:          ping,
		JitterMs:        jitter,
		Status:          fmt.Sprintf("延迟 %.1f ms · 抖动 %.1f ms，开始测试下载…", ping, jitter),
	})

	var downSamples []float64
	var downMbps float64
	downSamples, downMbps, err = runNetSpeedDownload(ctx, client, cfg, func(cur, steady, frac float64, samples []float64) {
		emit(netSpeedUpdate{
			Phase:           netSpeedDownload,
			PhaseProgress:   frac,
			OverallProgress: 0.10 + 0.45*frac,
			CurrentMbps:     cur,
			PingMs:          ping,
			JitterMs:        jitter,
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
		DownloadMbps:    downMbps,
		DownSamples:     append([]float64(nil), downSamples...),
		Status:          fmt.Sprintf("下载 %.1f Mbps，开始测试上传…", downMbps),
	})

	var upSamples []float64
	var upMbps float64
	upSamples, upMbps, err = runNetSpeedUpload(ctx, client, cfg, func(cur, steady, frac float64, samples []float64) {
		emit(netSpeedUpdate{
			Phase:           netSpeedUpload,
			PhaseProgress:   frac,
			OverallProgress: 0.55 + 0.45*frac,
			CurrentMbps:     cur,
			PingMs:          ping,
			JitterMs:        jitter,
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
	emit(netSpeedUpdate{
		Phase:           netSpeedDone,
		PhaseProgress:   1,
		OverallProgress: 1,
		CurrentMbps:     downMbps,
		PingMs:          ping,
		JitterMs:        jitter,
		DownloadMbps:    downMbps,
		UploadMbps:      upMbps,
		DownSamples:     append([]float64(nil), downSamples...),
		UpSamples:       append([]float64(nil), upSamples...),
		Status:          netSpeedSummaryText(downMbps, upMbps, ping, jitter),
	})
	return res, nil
}

func measureNetSpeedLatency(parent context.Context, client *http.Client, cfg netSpeedConfig) (float64, float64, error) {
	values := make([]float64, 0, cfg.LatencyRequests)
	for i := 0; i < cfg.LatencyRequests+1; i++ {
		if err := parent.Err(); err != nil {
			return 0, 0, err
		}
		reqCtx, cancel := context.WithTimeout(parent, 8*time.Second)
		url := fmt.Sprintf("%s?bytes=0&r=%d", cfg.DownloadBaseURL, time.Now().UnixNano())
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
		if err != nil {
			cancel()
			return 0, 0, err
		}
		req.Header.Set("Cache-Control", "no-cache")
		req.Header.Set("User-Agent", "Muguangxia-NetSpeed/1.0")
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			if parent.Err() != nil {
				return 0, 0, parent.Err()
			}
			return 0, 0, fmt.Errorf("延迟测试失败：%w", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		took := time.Since(start)
		cancel()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return 0, 0, fmt.Errorf("延迟测试节点返回 HTTP %d", resp.StatusCode)
		}
		if i == 0 {
			continue // 第一包包含 TLS 握手，只用来预热连接。
		}
		ms := float64(took) / float64(time.Millisecond)
		if ms < 0.01 {
			// Windows 的计时器精度有限，本机回环请求可能量到 0；保留一个下限避免显示成无效值。
			ms = 0.01
		}
		values = append(values, ms)
	}
	if len(values) == 0 {
		return 0, 0, errors.New("没有拿到有效的延迟样本")
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	ping := sorted[len(sorted)/2]
	var jitter float64
	if len(values) > 1 {
		var sum float64
		for i := 1; i < len(values); i++ {
			sum += math.Abs(values[i] - values[i-1])
		}
		jitter = sum / float64(len(values)-1)
	}
	return ping, jitter, nil
}

func runNetSpeedDownload(ctx context.Context, client *http.Client, cfg netSpeedConfig, onSample func(cur, steady, frac float64, samples []float64)) ([]float64, float64, error) {
	var total atomic.Int64
	launch := func(workerCtx context.Context, id int, total *atomic.Int64) error {
		return netSpeedDownloadWorker(workerCtx, client, cfg.DownloadBaseURL, cfg.DownloadRequestBytes, total, id)
	}
	return runNetSpeedThroughput(ctx, cfg, cfg.DownloadDuration, cfg.DownloadStreams, &total, launch, onSample)
}

func runNetSpeedUpload(ctx context.Context, client *http.Client, cfg netSpeedConfig, onSample func(cur, steady, frac float64, samples []float64)) ([]float64, float64, error) {
	var total atomic.Int64
	payload := netSpeedUploadPayload()
	launch := func(workerCtx context.Context, _ int, total *atomic.Int64) error {
		return netSpeedUploadWorker(workerCtx, client, cfg.UploadURL, cfg.UploadRequestBytes, payload, total)
	}
	return runNetSpeedThroughput(ctx, cfg, cfg.UploadDuration, cfg.UploadStreams, &total, launch, onSample)
}

func runNetSpeedThroughput(parent context.Context, cfg netSpeedConfig, duration time.Duration, streams int, total *atomic.Int64, launch func(context.Context, int, *atomic.Int64) error, onSample func(cur, steady, frac float64, samples []float64)) ([]float64, float64, error) {
	runCtx, cancel := context.WithCancel(parent)
	defer cancel()
	timer := time.AfterFunc(duration, cancel)
	defer timer.Stop()

	var wg sync.WaitGroup
	errCh := make(chan error, streams)
	for i := 0; i < streams; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			if err := launch(runCtx, id, total); err != nil && runCtx.Err() == nil {
				errCh <- err
			}
		}(i)
	}

	allDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(allDone)
	}()

	start := time.Now()
	prevBytes := total.Load()
	prevAt := start
	ticker := time.NewTicker(cfg.SampleInterval)
	defer ticker.Stop()
	samples := make([]float64, 0, int(duration/cfg.SampleInterval)+2)

loop:
	for {
		select {
		case <-allDone:
			break loop
		case <-runCtx.Done():
			break loop
		case now := <-ticker.C:
			curBytes := total.Load()
			dt := now.Sub(prevAt).Seconds()
			if dt <= 0 {
				continue
			}
			inst := float64(curBytes-prevBytes) * 8 / dt / 1e6
			if inst < 0 {
				inst = 0
			}
			samples = append(samples, inst)
			prevBytes, prevAt = curBytes, now
			frac := clampUnit(float32(now.Sub(start).Seconds() / duration.Seconds()))
			steady := netSpeedSteadyAverage(samples)
			if onSample != nil {
				onSample(inst, steady, float64(frac), append([]float64(nil), samples...))
			}
		}
	}

	<-allDone
	if parent.Err() != nil {
		return samples, 0, parent.Err()
	}
	if err := drainNetSpeedError(errCh); err != nil && total.Load() == 0 {
		return samples, 0, err
	}
	// 把最后一个不完整采样周期的数据补进去，短时间测速时更准确。
	if tail := total.Load() - prevBytes; tail > 0 {
		if dt := time.Since(prevAt).Seconds(); dt > 0 {
			samples = append(samples, float64(tail)*8/dt/1e6)
		}
	}
	if total.Load() <= 0 {
		return samples, 0, errors.New("测速节点没有返回数据")
	}
	if len(samples) == 0 {
		elapsed := time.Since(start).Seconds()
		if elapsed <= 0 {
			return samples, 0, errors.New("测速时间过短")
		}
		samples = append(samples, float64(total.Load())*8/elapsed/1e6)
	}
	return samples, netSpeedSteadyAverage(samples), nil
}

func drainNetSpeedError(ch chan error) error {
	select {
	case err := <-ch:
		return err
	default:
		return nil
	}
}

// netSpeedSteadyAverage 去掉前 20% 的慢启动采样，再取平均；样本太少时直接平均。
func netSpeedSteadyAverage(samples []float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	skip := len(samples) / 5
	if len(samples) >= 8 && skip < 2 {
		skip = 2
	}
	if skip >= len(samples) {
		skip = len(samples) - 1
	}
	var sum float64
	n := 0
	for _, v := range samples[skip:] {
		if v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
			sum += v
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

func netSpeedDownloadWorker(ctx context.Context, client *http.Client, baseURL string, reqBytes int64, total *atomic.Int64, id int) error {
	buf := make([]byte, 128<<10)
	fails := 0
	seq := 0
	for ctx.Err() == nil {
		seq++
		url := fmt.Sprintf("%s?bytes=%d&s=%d&n=%d&r=%d", baseURL, reqBytes, id, seq, time.Now().UnixNano())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Cache-Control", "no-cache")
		req.Header.Set("User-Agent", "Muguangxia-NetSpeed/1.0")
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			fails++
			if fails >= 3 {
				return fmt.Errorf("下载节点连接失败：%w", err)
			}
			if !netSpeedSleep(ctx, 150*time.Millisecond) {
				return nil
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			fails++
			if fails >= 3 {
				return fmt.Errorf("下载节点返回 HTTP %d", resp.StatusCode)
			}
			if !netSpeedSleep(ctx, 150*time.Millisecond) {
				return nil
			}
			continue
		}
		fails = 0
		for {
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				total.Add(int64(n))
			}
			if readErr != nil {
				break
			}
		}
		_ = resp.Body.Close()
	}
	return nil
}

func netSpeedUploadWorker(ctx context.Context, client *http.Client, uploadURL string, reqBytes int64, payload []byte, total *atomic.Int64) error {
	fails := 0
	for ctx.Err() == nil {
		body := &netSpeedRepeatReader{data: payload, remaining: reqBytes, total: total}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, body)
		if err != nil {
			return err
		}
		req.ContentLength = reqBytes
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Cache-Control", "no-cache")
		req.Header.Set("User-Agent", "Muguangxia-NetSpeed/1.0")
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			fails++
			if fails >= 3 {
				return fmt.Errorf("上传节点连接失败：%w", err)
			}
			if !netSpeedSleep(ctx, 150*time.Millisecond) {
				return nil
			}
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			fails++
			if fails >= 3 {
				return fmt.Errorf("上传节点返回 HTTP %d", resp.StatusCode)
			}
			if !netSpeedSleep(ctx, 150*time.Millisecond) {
				return nil
			}
			continue
		}
		fails = 0
	}
	return nil
}

type netSpeedRepeatReader struct {
	data      []byte
	remaining int64
	total     *atomic.Int64
}

func (r *netSpeedRepeatReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	limit := int64(len(p))
	if limit > r.remaining {
		limit = r.remaining
	}
	copied := 0
	for int64(copied) < limit {
		chunk := limit - int64(copied)
		if chunk > int64(len(r.data)) {
			chunk = int64(len(r.data))
		}
		n := copy(p[copied:int64(copied)+chunk], r.data[:chunk])
		copied += n
		if n == 0 {
			break
		}
	}
	r.remaining -= int64(copied)
	if r.total != nil && copied > 0 {
		r.total.Add(int64(copied))
	}
	return copied, nil
}

func netSpeedUploadPayload() []byte {
	// 1 MiB 可重复数据，避免整包分配；用非零内容防止中间设备做奇怪的压缩或去重。
	buf := make([]byte, 1<<20)
	copy(buf, []byte("Muguangxia-NetSpeed-Upload-Payload:"))
	for i := 0; i < len(buf); i += 4 {
		v := uint32(i)*2654435761 + 0x9e3779b9
		buf[i] = byte(v >> 24)
		if i+1 < len(buf) {
			buf[i+1] = byte(v >> 16)
		}
		if i+2 < len(buf) {
			buf[i+2] = byte(v >> 8)
		}
		if i+3 < len(buf) {
			buf[i+3] = byte(v)
		}
	}
	return buf
}

func netSpeedSleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func fetchNetSpeedInfo(ctx context.Context, cfg netSpeedConfig) netSpeedInfo {
	var trace netSpeedTraceInfo
	var ipip netSpeedIPIPInfo
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		trace = fetchNetSpeedTrace(ctx, cfg.TraceURL)
	}()
	go func() {
		defer wg.Done()
		ipip = fetchNetSpeedIPInfo(ctx, cfg.IPInfoURL)
	}()
	wg.Wait()

	info := netSpeedInfo{Server: netSpeedDefaultServerName, IP: ipip.IP, Location: ipip.Location, ISP: ipip.ISP}
	if trace.Colo != "" {
		info.Server = netSpeedDefaultServerName + " · " + netSpeedColoLabel(trace.Colo)
	}
	if info.IP == "" {
		info.IP = trace.IP
	}
	if info.Location == "" && trace.Loc != "" {
		info.Location = trace.Loc
	}
	return info
}

type netSpeedTraceInfo struct {
	IP   string
	Loc  string
	Colo string
}

func fetchNetSpeedTrace(ctx context.Context, url string) netSpeedTraceInfo {
	var out netSpeedTraceInfo
	if strings.TrimSpace(url) == "" {
		return out
	}
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return out
	}
	req.Header.Set("User-Agent", "Muguangxia-NetSpeed/1.0")
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil, ForceAttemptHTTP2: true}}).Do(req)
	if err != nil {
		return out
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "ip":
			out.IP = strings.TrimSpace(v)
		case "loc":
			out.Loc = strings.TrimSpace(v)
		case "colo":
			out.Colo = strings.TrimSpace(v)
		}
	}
	return out
}

type netSpeedIPIPInfo struct {
	IP       string
	Location string
	ISP      string
}

type netSpeedLocation struct {
	IP       string
	Country  string
	Province string
	City     string
	District string
	ISP      string
	Display  string
}

type netSpeedIPIPResponse struct {
	Ret  string `json:"ret"`
	Data struct {
		IP       string   `json:"ip"`
		Location []string `json:"location"`
	} `json:"data"`
}

func parseNetSpeedLocation(parsed netSpeedIPIPResponse) netSpeedLocation {
	out := netSpeedLocation{IP: strings.TrimSpace(parsed.Data.IP)}
	raw := parsed.Data.Location
	if len(raw) > 0 {
		out.Country = strings.TrimSpace(raw[0])
	}
	if len(raw) > 1 {
		out.Province = strings.TrimSpace(raw[1])
	}
	if len(raw) > 2 {
		out.City = strings.TrimSpace(raw[2])
	}
	if len(raw) > 3 {
		out.District = strings.TrimSpace(raw[3])
	}
	loc := make([]string, 0, len(raw))
	for _, part := range raw {
		part = strings.TrimSpace(part)
		if part != "" {
			loc = append(loc, part)
		}
	}
	if len(loc) > 0 {
		// location 通常是 [国家, 省份, 城市, "", 运营商]；运营商单独展示更清楚。
		if len(loc) >= 4 {
			out.ISP = loc[len(loc)-1]
			loc = loc[:len(loc)-1]
		}
		if len(loc) > 3 {
			loc = loc[:3]
		}
		out.Display = strings.Join(loc, " · ")
	}
	return out
}

func fetchNetSpeedLocation(ctx context.Context, url string) netSpeedLocation {
	var out netSpeedLocation
	if strings.TrimSpace(url) == "" {
		return out
	}
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return out
	}
	req.Header.Set("User-Agent", "Muguangxia-NetSpeed/1.0")
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil, ForceAttemptHTTP2: true}}).Do(req)
	if err != nil {
		return out
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if err != nil {
		return out
	}
	var parsed netSpeedIPIPResponse
	if err := json.Unmarshal(bytes.TrimSpace(data), &parsed); err != nil {
		return out
	}
	return parseNetSpeedLocation(parsed)
}

func fetchNetSpeedIPInfo(ctx context.Context, url string) netSpeedIPIPInfo {
	loc := fetchNetSpeedLocation(ctx, url)
	return netSpeedIPIPInfo{IP: loc.IP, Location: loc.Display, ISP: loc.ISP}
}

var netSpeedColoNames = map[string]string{
	"LAX": "洛杉矶", "SJC": "圣何塞", "SFO": "旧金山", "SEA": "西雅图", "DFW": "达拉斯",
	"ORD": "芝加哥", "IAD": "华盛顿", "EWR": "纽瓦克", "ATL": "亚特兰大", "MIA": "迈阿密",
	"HKG": "香港", "TPE": "台北", "NRT": "东京", "KIX": "大阪", "ICN": "首尔", "SIN": "新加坡",
	"BKK": "曼谷", "KUL": "吉隆坡", "MNL": "马尼拉", "SYD": "悉尼", "MEL": "墨尔本",
	"FRA": "法兰克福", "AMS": "阿姆斯特丹", "LHR": "伦敦", "CDG": "巴黎", "ZRH": "苏黎世",
	"MXP": "米兰", "MAD": "马德里", "ARN": "斯德哥尔摩", "WAW": "华沙", "DXB": "迪拜",
}

func netSpeedColoLabel(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return ""
	}
	if name, ok := netSpeedColoNames[code]; ok {
		return code + " · " + name
	}
	return code
}

func formatNetSpeedValue(mbps float64) string {
	if math.IsNaN(mbps) || math.IsInf(mbps, 0) || mbps < 0 {
		return "0.0"
	}
	switch {
	case mbps >= 1000:
		return fmt.Sprintf("%.0f", mbps)
	case mbps >= 100:
		return fmt.Sprintf("%.0f", mbps)
	default:
		return fmt.Sprintf("%.1f", mbps)
	}
}

func formatNetSpeedMBps(mbps float64) string {
	if math.IsNaN(mbps) || math.IsInf(mbps, 0) || mbps <= 0 {
		return "0.0 MB/s"
	}
	mb := mbps / 8
	if mb >= 100 {
		return fmt.Sprintf("%.0f MB/s", mb)
	}
	return fmt.Sprintf("%.1f MB/s", mb)
}

func formatNetSpeedMs(ms float64) string {
	if math.IsNaN(ms) || math.IsInf(ms, 0) || ms <= 0 {
		return "—"
	}
	if ms >= 100 {
		return fmt.Sprintf("%.0f", ms)
	}
	return fmt.Sprintf("%.1f", ms)
}

func netSpeedBroadbandTier(downMbps float64) int {
	tiers := []int{10, 20, 30, 50, 100, 200, 300, 500, 1000, 2000}
	for _, tier := range tiers {
		if downMbps > 0 && downMbps <= float64(tier) {
			return tier
		}
	}
	return 2000
}

func netSpeedSummaryText(down, up, ping, jitter float64) string {
	tier := netSpeedBroadbandTier(down)
	desc := "可流畅播放 4K 超清视频"
	switch {
	case down >= 500:
		desc = "4K/8K 超清播放与多设备并发都很轻松"
	case down >= 200:
		desc = "4K 超清与多设备同时使用都很流畅"
	case down >= 100:
		desc = "4K 超清播放流畅，多人同时使用也够用"
	case down >= 50:
		desc = "1080P 流畅，4K 播放基本流畅"
	case down >= 20:
		desc = "1080P 高清播放流畅"
	case down > 0:
		desc = "日常标清/高清播放够用"
	}
	if tier > 0 && down > 0 {
		return fmt.Sprintf("相当于约 %dM 宽带 · %s", tier, desc)
	}
	return desc
}

func netSpeedGaugeMax(values ...float64) float64 {
	peak := 0.0
	for _, v := range values {
		if v > peak {
			peak = v
		}
	}
	switch {
	case peak <= 100:
		return 100
	case peak <= 200:
		return 200
	case peak <= 500:
		return 500
	case peak <= 1000:
		return 1000
	default:
		return math.Ceil(peak/500) * 500
	}
}

func netSpeedFriendlyError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "已取消测速"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "测速超时，请检查网络后重试"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "no such host"), strings.Contains(msg, "Name or service not known"):
		return "测速节点域名解析失败，请检查网络连接"
	case strings.Contains(msg, "connection refused"):
		return "测速节点拒绝连接，请稍后重试"
	case strings.Contains(msg, "i/o timeout"), strings.Contains(msg, "Client.Timeout"):
		return "连接测速节点超时，请检查网络或稍后重试"
	}
	return msg
}

func netSpeedHistoryPath(a *app) string {
	if a.preferencesPath != "" {
		return filepath.Join(filepath.Dir(a.preferencesPath), netSpeedHistoryName)
	}
	if dir, err := mygo.App.Path(mygo.PathUserData); err == nil && dir != "" {
		return filepath.Join(dir, netSpeedHistoryName)
	}
	return ""
}

func (a *app) loadNetSpeedHistory() {
	a.netSpeed.historyLoaded = true
	path := netSpeedHistoryPath(a)
	if path == "" {
		return
	}
	records, legacy, err := loadNetSpeedHistoryEncrypted(path)
	if err != nil {
		return
	}
	if len(records) > netSpeedHistoryLimit {
		records = records[:netSpeedHistoryLimit]
	}
	a.netSpeed.history = records
	if legacy {
		// 旧版明文历史一经读取立即改写为 AES-256-GCM 加密格式。
		_ = saveNetSpeedHistoryEncrypted(path, records)
	}
}

func (a *app) saveNetSpeedHistory() {
	path := netSpeedHistoryPath(a)
	if path == "" {
		return
	}
	_ = saveNetSpeedHistoryEncrypted(path, a.netSpeed.history)
}
