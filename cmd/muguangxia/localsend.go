package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
)

// 附近的设备：本机和极光妙传、LocalSend 官方客户端、手机上各种「互传」
// 说同一套话（LocalSend v2）。这边当一个小型节点——组播报到、互相登记、
// 收文件前先问一句、发文件时按令牌上传。协议结构在 localsend_wire.go。

// lsPeer 是扫到的一台设备。
type lsPeer struct {
	Alias       string
	Model       string
	Kind        string
	Fingerprint string
	IP          string
	Port        int
	Seen        time.Time
	// Pinned 是手动填地址连上的那台：不走组播，也不会因为两分钟没消息就消失。
	Pinned bool
}

// lsPendingView 是「有人要发东西过来」这件事，界面上画成一张卡片。
type lsPendingView struct {
	ID    string
	Alias string
	Model string
	Kind  string
	IP    string
	Files int
	Total int64
	At    time.Time
}

// lsPending 是一次等用户点头的接收请求。
type lsPending struct {
	view      lsPendingView
	sessionID string
	tokens    map[string]string
	files     map[string]lsFile
	alias     string
	ip        string
	decide    chan bool
}

// lsSession 是点头之后的一次会话：哪个文件用哪个令牌，还剩几个没传。
type lsSession struct {
	alias  string
	ip     string
	tokens map[string]string
	files  map[string]lsFile
	left   int
}

type localSendHooks struct {
	// Share 是互传清单：收下来的文件要进「手机传过来的」那一栏。
	Share *shareStore
	// Request 在收到一次传输请求时回调一次，界面据此弹卡片。
	Request func(lsPendingView)
	// Done 在那次请求被处理完（接受/拒绝/超时）后回调，界面收起卡片。
	// 带上那次请求的 ID：同一台设备重试顶掉旧请求时，旧请求收尾不能把新
	// 请求的弹窗一起收掉。
	Done func(id string)
}

type localSend struct {
	mu          sync.Mutex
	dir         string
	fingerprint string
	alias       string
	port        int
	srv         *http.Server
	ln          net.Listener
	mcast       *net.UDPConn
	peers       map[string]lsPeer
	pending     *lsPending
	sessions    map[string]*lsSession
	lastErr     string
	running     bool
	hooks       localSendHooks

	// skipDiscovery 让测试不去碰 53317 的组播端口（真机上多个实例会抢）。
	skipDiscovery bool

	control *http.Client
	upload  *http.Client
}

type lsIdentity struct {
	Fingerprint string `json:"fingerprint"`
	Alias       string `json:"alias"`
}

// localSendBindHost 是 LocalSend 的 TLS 服务监听在哪张网卡上。正常要局域网
// 可访问，所以是 0.0.0.0；测试里改成回环，免得 go test 编出来的测试程序监听
// 全网，被 Windows 防火墙弹窗拦一下。
var localSendBindHost = "0.0.0.0"

// lsDataDir 是身份和证书放的地方，跟别的状态文件一样在用户数据目录下。
func (s *localSend) start(dir string) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	s.dir = dir
	s.mu.Unlock()

	if err := s.loadIdentity(dir); err != nil {
		s.setError("准备设备身份失败：" + err.Error())
		return err
	}
	cert, err := s.loadCert(dir)
	if err != nil {
		s.setError("准备证书失败：" + err.Error())
		return err
	}
	s.control = &http.Client{
		Timeout:   20 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}
	s.upload = &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/localsend/v2/info", s.handleInfo)
	mux.HandleFunc("/api/localsend/v1/info", s.handleInfo)
	mux.HandleFunc("/api/localsend/v2/register", s.handleRegister)
	mux.HandleFunc("/api/localsend/v1/register", s.handleRegister)
	mux.HandleFunc("/api/localsend/v2/prepare-upload", s.handlePrepare)
	mux.HandleFunc("/api/localsend/v2/upload", s.handleUpload)
	mux.HandleFunc("/api/localsend/v2/cancel", s.handleCancel)
	mux.HandleFunc("/api/localsend/v1/cancel", s.handleCancel)

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ln, err := net.Listen("tcp4", fmt.Sprintf("%s:%d", localSendBindHost, lsPort))
	if err != nil {
		// 53317 被极光妙传之类占了也不打紧：换个空闲端口，名片里报出去的
		// 就是真实端口，对方照样找得到我们。
		ln, err = net.Listen("tcp4", fmt.Sprintf("%s:0", localSendBindHost))
		if err != nil {
			s.setError("互传端口开不起来：" + err.Error())
			return err
		}
	}
	port := ln.Addr().(*net.TCPAddr).Port
	tlsLn := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})

	s.mu.Lock()
	s.srv = srv
	s.ln = ln
	s.port = port
	s.running = true
	s.peers = map[string]lsPeer{}
	s.sessions = map[string]*lsSession{}
	s.mu.Unlock()

	go func() {
		if err := srv.Serve(tlsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.setError("互传服务停了：" + err.Error())
		}
	}()
	if !s.skipDiscovery {
		go s.listenMulticast()
		s.scanAsync()
	}
	return nil
}

// stop 关掉监听，退出时调用。
func (s *localSend) stop() {
	s.mu.Lock()
	srv, ln, mcast := s.srv, s.ln, s.mcast
	s.running = false
	s.srv, s.ln, s.mcast = nil, nil, nil
	// 停了就把设备列表清空：界面上不该还留着上次扫到的那几台。
	for key := range s.peers {
		delete(s.peers, key)
	}
	s.mu.Unlock()
	if mcast != nil {
		_ = mcast.Close()
	}
	if srv != nil {
		_ = srv.Close()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

func (s *localSend) setError(msg string) {
	s.mu.Lock()
	s.lastErr = msg
	s.mu.Unlock()
}

// failure 给界面用：端口被占、证书坏了之类的原因。
func (s *localSend) failure() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

func (s *localSend) runningNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (s *localSend) portNow() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.port
}

// loadIdentity 读回上次的身份；第一次跑就现造一个，顺手把别名定成
// 「幕光匣 · 电脑名」，别人手机上一眼知道是谁。
func (s *localSend) loadIdentity(dir string) error {
	path := filepath.Join(dir, "localsend.json")
	saved, err := readJSONFile[lsIdentity](path, "读取互传身份")
	if err != nil {
		return err
	}
	if saved.Fingerprint == "" {
		saved.Fingerprint = lsRandomID(16)
	}
	if saved.Alias == "" {
		host, _ := os.Hostname()
		host = strings.TrimSpace(host)
		if host == "" {
			host = "电脑"
		}
		saved.Alias = "幕光匣 · " + host
	}
	// 旧版把别名存成了「掌屏 · 电脑名」，改名后顺手迁到新品牌，免得手机端还显示旧名。
	if strings.HasPrefix(saved.Alias, "掌屏") {
		saved.Alias = "幕光匣" + strings.TrimPrefix(saved.Alias, "掌屏")
	}
	if err := writeJSONFile(path, saved); err != nil {
		return err
	}
	s.mu.Lock()
	s.fingerprint = saved.Fingerprint
	s.alias = saved.Alias
	s.mu.Unlock()
	return nil
}

// loadCert 读回自签证书；没有就现生成一份存下来，别每次启动都换身份。
func (s *localSend) loadCert(dir string) (tls.Certificate, error) {
	certPath := filepath.Join(dir, "localsend-cert.pem")
	keyPath := filepath.Join(dir, "localsend-key.pem")
	if _, err := os.Stat(certPath); err == nil {
		if cert, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
			return cert, nil
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, err
	}
	template := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "Zhangping LocalSend"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(certPEM, keyPEM)
}

// info 是自己那张名片；announce 为 true 就是「我在这儿」的组播版本。
func (s *localSend) info(announce bool) lsDeviceInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	port := s.port
	if port == 0 {
		port = lsPort
	}
	return lsDeviceInfo{
		Alias:       s.alias,
		Version:     lsVersion,
		DeviceModel: lsDeviceModel,
		DeviceType:  "desktop",
		Fingerprint: s.fingerprint,
		Port:        port,
		Protocol:    "https",
		Announce:    announce,
	}
}

func (s *localSend) handleInfo(w http.ResponseWriter, r *http.Request) {
	lsWriteJSON(w, http.StatusOK, s.info(false))
}

// handleRegister 双向登记：对方组播报到会走这里，我们回帖对方也会走这里。
func (s *localSend) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		lsWriteError(w, http.StatusMethodNotAllowed, "只支持 POST")
		return
	}
	var info lsDeviceInfo
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&info); err != nil {
		lsWriteError(w, http.StatusBadRequest, "名片读不出来")
		return
	}
	ip := lsHostOnly(r.RemoteAddr)
	if info.Fingerprint != "" && info.Fingerprint != s.fingerprint {
		s.notePeer(info, ip)
		if info.Announce {
			go s.replyRegister(ip, info.Port)
		}
	}
	lsWriteJSON(w, http.StatusOK, s.info(false))
}

// replyRegister 是我们收到组播后回帖：对方从这条请求里认识我们。
func (s *localSend) replyRegister(ip string, port int) {
	if ip == "" {
		return
	}
	if port <= 0 {
		port = lsPort
	}
	body, err := json.Marshal(s.info(false))
	if err != nil {
		return
	}
	url := fmt.Sprintf("https://%s/api/localsend/v2/register", net.JoinHostPort(ip, strconv.Itoa(port)))
	client := s.control
	if client == nil {
		// 测试和「刚关掉又收到一条」的情况：control 可能还没建或已经没了。
		client = &http.Client{
			Timeout:   6 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		}
	}
	resp, err := client.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var info lsDeviceInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return
	}
	if info.Fingerprint != "" && info.Fingerprint != s.fingerprint {
		s.notePeer(info, ip)
	}
}

func (s *localSend) notePeer(info lsDeviceInfo, ip string) {
	s.notePeerPinned(info, ip, false)
}

// notePeerPinned 登记一台设备；pinned 是手动填地址连上的，列表里不会自己过期。
func (s *localSend) notePeerPinned(info lsDeviceInfo, ip string, pinned bool) {
	if info.Fingerprint == "" || info.Fingerprint == s.fingerprint {
		return
	}
	// 同一台电脑上又开了一个幕光匣、或者本机还跑着别的互传，它的名片会被当成
	// 「附近的一台设备」列出来：地址是本机网卡的一律不认。手动填地址连上的
	// 例外——那是用户自己点的名，照连。
	if !pinned && isLocalIP(ip) {
		return
	}
	peer := lsPeer{
		Alias:       strings.TrimSpace(info.Alias),
		Model:       info.DeviceModel,
		Kind:        info.DeviceType,
		Fingerprint: info.Fingerprint,
		IP:          ip,
		Port:        info.Port,
		Seen:        time.Now(),
		Pinned:      pinned,
	}
	if peer.Alias == "" {
		peer.Alias = "附近的设备"
	}
	if peer.Port <= 0 {
		peer.Port = lsPort
	}
	s.mu.Lock()
	if s.peers == nil {
		s.peers = map[string]lsPeer{}
	}
	if old, ok := s.peers[peer.Fingerprint]; ok && old.Pinned {
		peer.Pinned = true
	}
	s.peers[peer.Fingerprint] = peer
	s.mu.Unlock()
}

// isLocalIP 判断这个地址是不是本机某块网卡上的：手机不可能和电脑共用一个地址，
// 撞上就是本机另一个进程在报到自己。
func isLocalIP(ip string) bool {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return false
	}
	if parsed.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok && network.IP.Equal(parsed) {
			return true
		}
	}
	return false
}

// probePeer 是「直连」那条路：不用组播，直接问一个地址要名片。
// 家里路由器把组播挡住、或者手机在别的网段时，靠这个也能连上。
func (s *localSend) probePeer(host string, port int) (lsPeer, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return lsPeer{}, fmt.Errorf("地址是空的")
	}
	if port <= 0 {
		port = lsPort
	}
	client := s.control
	if client == nil {
		client = &http.Client{
			Timeout:   6 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		}
	}
	url := fmt.Sprintf("https://%s/api/localsend/v2/info", net.JoinHostPort(host, strconv.Itoa(port)))
	resp, err := client.Get(url)
	if err != nil {
		return lsPeer{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return lsPeer{}, fmt.Errorf("对面回了 %d", resp.StatusCode)
	}
	var info lsDeviceInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return lsPeer{}, err
	}
	if info.Fingerprint == "" {
		return lsPeer{}, fmt.Errorf("对面没报身份，可能不是 LocalSend")
	}
	if info.Fingerprint == s.fingerprint {
		return lsPeer{}, fmt.Errorf("这是这台电脑自己")
	}
	s.notePeerPinned(info, host, true)
	peer := lsPeer{
		Alias:       strings.TrimSpace(info.Alias),
		Model:       info.DeviceModel,
		Kind:        info.DeviceType,
		Fingerprint: info.Fingerprint,
		IP:          host,
		Port:        info.Port,
		Seen:        time.Now(),
		Pinned:      true,
	}
	if peer.Alias == "" {
		peer.Alias = "直连设备"
	}
	if peer.Port <= 0 {
		peer.Port = port
	}
	return peer, nil
}

// peersNow 给出还活着的设备：两分钟没消息的就不显示了，免得列表越攒越长。
func (s *localSend) peersNow() []lsPeer {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := time.Now().Add(-2 * time.Minute)
	out := make([]lsPeer, 0, len(s.peers))
	for key, peer := range s.peers {
		// 手动连上的那几台一直留着：它们不发组播，两分钟没人说话是正常的。
		if peer.Pinned {
			out = append(out, peer)
			continue
		}
		if peer.Seen.Before(cut) {
			if time.Since(peer.Seen) > 10*time.Minute {
				delete(s.peers, key)
			}
			continue
		}
		out = append(out, peer)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seen.After(out[j].Seen) })
	return out
}

// scanAsync 连发几轮组播：UDP 丢包常见，一次不够稳。
func (s *localSend) scanAsync() {
	go func() {
		for i := 0; i < 3; i++ {
			s.announceAll()
			time.Sleep(350 * time.Millisecond)
		}
	}()
}

// announceAll 往每块能组播的网卡各扔一条报到。只按默认路由发的话，
// 接网线又连 Wi-Fi 的机器常常把包发错网卡，别的设备就看不到我们。
func (s *localSend) announceAll() {
	payload, err := json.Marshal(s.info(true))
	if err != nil {
		return
	}
	msg := fmt.Sprintf("POST /api/localsend/v2/register HTTP/1.1\r\nHost: %s:%d\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		lsGroup, lsPort, len(payload), payload)
	group := &net.UDPAddr{IP: net.ParseIP(lsGroup), Port: lsPort}
	ifaces, err := net.Interfaces()
	if err != nil || len(ifaces) == 0 {
		s.announce()
		return
	}
	sent := 0
	for i := range ifaces {
		iface := ifaces[i]
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
		if err != nil {
			continue
		}
		packet := ipv4.NewPacketConn(conn)
		if err := packet.SetMulticastInterface(&iface); err != nil {
			_ = conn.Close()
			continue
		}
		_ = packet.SetMulticastTTL(1)
		_ = packet.SetMulticastLoopback(true)
		if _, err := conn.WriteToUDP([]byte(msg), group); err == nil {
			sent++
			// 发完别急着关：有的客户端不往组播回，直接回给「发件人地址」，
			// 端口就是我们这次的临时端口，关早了对方就白回了。
			go s.awaitReplies(conn)
			continue
		}
		_ = conn.Close()
	}
	if sent == 0 {
		s.announce()
	}
}

// announce 只在默认路由上发一条，作为逐网卡发送都失败时的兜底。
func (s *localSend) announce() {
	payload, err := json.Marshal(s.info(true))
	if err != nil {
		return
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		s.setError("组播发不出去：" + err.Error())
		return
	}
	msg := fmt.Sprintf("POST /api/localsend/v2/register HTTP/1.1\r\nHost: %s:%d\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		lsGroup, lsPort, len(payload), payload)
	if _, err := conn.WriteToUDP([]byte(msg), &net.UDPAddr{IP: net.ParseIP(lsGroup), Port: lsPort}); err != nil {
		s.setError("组播发不出去：" + err.Error())
		_ = conn.Close()
		return
	}
	go s.awaitReplies(conn)
}

// awaitReplies 在报到发完之后多听几秒这一条 socket：LocalSend 系的客户端
// 有的把回复发回组播，有的直接回给发件人地址（也就是这里的临时端口）。
// 只听不收名字的客户端就靠这一步才被看见。
func (s *localSend) awaitReplies(conn *net.UDPConn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	buf := make([]byte, 32<<10)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		s.lsTakePacket(buf[:n], src)
	}
}

// lsTakePacket 收下一条报到：记进设备表，需要的话回一条 register。
func (s *localSend) lsTakePacket(data []byte, src *net.UDPAddr) {
	info, ok := lsParseRequest(data)
	if !ok || info.Fingerprint == "" || info.Fingerprint == s.fingerprint {
		return
	}
	ip := src.IP.String()
	s.notePeer(info, ip)
	if info.Announce {
		go s.replyRegister(ip, info.Port)
	}
}

// listenMulticast 收附近的报到。Windows 上 net.ListenMulticastUDP 只按
// 默认网卡加入组播，多网卡机器常常一个包都收不到；这里每块网卡各加一次，
// 并且给 socket 打开端口复用（别的互传客户端也开着 53317 时各收一份）。
func (s *localSend) listenMulticast() {
	lc := net.ListenConfig{Control: lsReuseControl}
	conn, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf(":%d", lsPort))
	if err != nil {
		s.setError("收不到附近的组播（53317 的 UDP 被别的互传占了）：" + err.Error())
		return
	}
	group := &net.UDPAddr{IP: net.ParseIP(lsGroup)}
	packet := ipv4.NewPacketConn(conn)
	ifaces, _ := net.Interfaces()
	joined := 0
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		if err := packet.JoinGroup(&iface, group); err == nil {
			joined++
		}
	}
	if joined == 0 {
		_ = conn.Close()
		s.setError("没有能加入组播的网卡，附近设备搜不到")
		return
	}
	_ = packet.SetMulticastLoopback(true)
	udp, ok := conn.(*net.UDPConn)
	if !ok {
		_ = conn.Close()
		return
	}
	s.mu.Lock()
	s.mcast = udp
	s.mu.Unlock()
	buf := make([]byte, 64<<10)
	for {
		n, src, err := udp.ReadFromUDP(buf)
		if err != nil {
			return
		}
		s.lsTakePacket(buf[:n], src)
	}
}

// lsParseRequest 把 UDP 里的 HTTP 报文拆成名片。
func lsParseRequest(data []byte) (lsDeviceInfo, bool) {
	req, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(data)))
	if err != nil || req.Body == nil {
		return lsDeviceInfo{}, false
	}
	defer req.Body.Close()
	if !strings.Contains(req.URL.Path, "/register") {
		return lsDeviceInfo{}, false
	}
	var info lsDeviceInfo
	if err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&info); err != nil {
		return lsDeviceInfo{}, false
	}
	return info, true
}

// handlePrepare 是「我要发这几个文件」：先摆到界面上等用户点头。
func (s *localSend) handlePrepare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		lsWriteError(w, http.StatusMethodNotAllowed, "只支持 POST")
		return
	}
	var req lsPrepareRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		lsWriteError(w, http.StatusBadRequest, "文件清单读不出来")
		return
	}
	if len(req.Files) == 0 {
		lsWriteError(w, http.StatusBadRequest, "没有文件")
		return
	}
	ip := lsHostOnly(r.RemoteAddr)
	alias := strings.TrimSpace(req.Info.Alias)
	if alias == "" {
		alias = "附近的设备"
	}
	view := lsPendingView{
		ID:    lsRandomID(6),
		Alias: alias,
		Model: req.Info.DeviceModel,
		Kind:  req.Info.DeviceType,
		IP:    ip,
		Files: len(req.Files),
		At:    time.Now(),
	}
	tokens := map[string]string{}
	for id, file := range req.Files {
		view.Total += file.Size
		tokens[id] = lsRandomID(12)
	}
	pending := &lsPending{
		view:      view,
		sessionID: lsRandomID(8),
		tokens:    tokens,
		files:     req.Files,
		alias:     alias,
		ip:        ip,
		decide:    make(chan bool, 1),
	}
	s.mu.Lock()
	// 同一台设备重试（上一条请求它那边已经等不及放弃、我们这边还在等确
	// 认）：让新来的顶掉旧的，不然会回它「正在处理另一个传输请求」，用户
	// 却根本没机会点确认。两台设备同时发才真的算冲突。
	if old := s.pending; old != nil {
		if old.ip != ip || time.Since(old.view.At) < 1200*time.Millisecond {
			s.mu.Unlock()
			lsWriteError(w, http.StatusConflict, "这边正在处理另一个传输请求")
			return
		}
		s.pending = pending
		s.mu.Unlock()
		select {
		case old.decide <- false:
		default:
		}
	} else {
		s.pending = pending
		s.mu.Unlock()
	}

	if s.hooks.Request != nil {
		s.hooks.Request(view)
	}
	defer func() {
		s.mu.Lock()
		if s.pending == pending {
			s.pending = nil
		}
		s.mu.Unlock()
		if s.hooks.Done != nil {
			s.hooks.Done(view.ID)
		}
	}()

	select {
	case ok := <-pending.decide:
		if !ok {
			lsWriteError(w, http.StatusForbidden, "对方拒绝了这次传输")
			return
		}
	case <-r.Context().Done():
		// 发送方已经不等了（自己取消或超时断开）：确认框别继续挂着，
		// 否则它会留到 90 秒超时，期间对方再发只会收到「正在处理另一个请求」。
		return
	case <-time.After(90 * time.Second):
		lsWriteError(w, http.StatusRequestTimeout, "没人点确认")
		return
	}

	session := &lsSession{alias: alias, ip: ip, tokens: tokens, files: req.Files, left: len(tokens)}
	s.mu.Lock()
	if s.sessions == nil {
		s.sessions = map[string]*lsSession{}
	}
	s.sessions[pending.sessionID] = session
	s.mu.Unlock()
	lsWriteJSON(w, http.StatusOK, lsPrepareResponse{SessionID: pending.sessionID, Files: tokens})
}

// Answer 是界面上点「接受/拒绝」的那一下。
func (s *localSend) Answer(accept bool) bool {
	s.mu.Lock()
	pending := s.pending
	s.mu.Unlock()
	if pending == nil {
		return false
	}
	select {
	case pending.decide <- accept:
		return true
	default:
		return false
	}
}

// Pending 给界面用：现在有没有等确认的请求。
func (s *localSend) Pending() (lsPendingView, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		return lsPendingView{}, false
	}
	return s.pending.view, true
}

func (s *localSend) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		lsWriteError(w, http.StatusMethodNotAllowed, "只支持 POST")
		return
	}
	query := r.URL.Query()
	sessionID := query.Get("sessionId")
	fileID := query.Get("fileId")
	token := query.Get("token")
	s.mu.Lock()
	session := s.sessions[sessionID]
	s.mu.Unlock()
	if session == nil {
		lsWriteError(w, http.StatusForbidden, "这次会话已经结束了")
		return
	}
	file, ok := session.files[fileID]
	if !ok || session.tokens[fileID] != token || token == "" {
		lsWriteError(w, http.StatusForbidden, "令牌不对")
		return
	}

	dir := shareIncomingDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		lsWriteError(w, http.StatusInternalServerError, "收件目录建不出来："+err.Error())
		return
	}
	name := sanitizeDownloadName(filepath.Base(file.FileName))
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "附近设备文件"
	}
	target := uniqueDownloadPath(dir, name)
	temp := target + ".part"
	out, err := os.Create(temp)
	if err != nil {
		lsWriteError(w, http.StatusInternalServerError, "写文件失败："+err.Error())
		return
	}
	total := file.Size
	if total <= 0 {
		total = r.ContentLength
	}
	store := s.hooks.Share
	if store != nil {
		store.beginPeerTransfer("ls-recv", session.alias, filepath.Base(target), total)
	}
	var reader io.Reader = r.Body
	if store != nil {
		reader = &lsProgressReader{r: r.Body, store: store}
	}
	written, copyErr := io.Copy(out, reader)
	closeErr := out.Close()
	if store != nil {
		store.endTransfer()
	}
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(temp)
		lsWriteError(w, http.StatusInternalServerError, "接收中断")
		return
	}
	if err := os.Rename(temp, target); err != nil {
		_ = os.Remove(temp)
		lsWriteError(w, http.StatusInternalServerError, "保存失败："+err.Error())
		return
	}
	if store != nil {
		from := session.alias
		if session.ip != "" {
			from += " · " + session.ip
		}
		store.add(&shareItem{
			Name: filepath.Base(target),
			Size: written,
			Dir:  shareIn,
			From: from,
			Path: target,
			At:   time.Now(),
		})
	}

	s.mu.Lock()
	if session.left > 0 {
		session.left--
	}
	done := session.left == 0
	if done {
		delete(s.sessions, sessionID)
	}
	s.mu.Unlock()
	lsWriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *localSend) handleCancel(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("sessionId")
	s.mu.Lock()
	delete(s.sessions, sessionID)
	s.mu.Unlock()
	lsWriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// Send 往一台设备发文件：先报清单拿令牌，再一个个传。
func (s *localSend) Send(peer lsPeer, paths []string) error {
	if len(paths) == 0 {
		return errors.New("没选文件")
	}
	ids := make([]string, 0, len(paths))
	files := map[string]lsFile{}
	total := int64(0)
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			return fmt.Errorf("读不了 %s", filepath.Base(path))
		}
		id := lsRandomID(6)
		ids = append(ids, id)
		files[id] = lsFile{
			ID:       id,
			FileName: filepath.Base(path),
			Size:     info.Size(),
			FileType: filepath.Ext(path),
		}
		total += info.Size()
	}
	store := s.hooks.Share
	if store != nil {
		store.beginPeerTransfer("ls-send", peer.Alias, filepath.Base(paths[0]), total)
		defer store.endTransfer()
	}
	base := fmt.Sprintf("https://%s", net.JoinHostPort(peer.IP, strconv.Itoa(peer.Port)))
	body, err := json.Marshal(lsPrepareRequest{Info: s.info(false), Files: files})
	if err != nil {
		return err
	}
	resp, err := s.control.Post(base+"/api/localsend/v2/prepare-upload", "application/json", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("连不上「%s」：%w", peer.Alias, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("「%s」拒绝了这次传输", peer.Alias)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("「%s」没准备好：%s", peer.Alias, resp.Status)
	}
	var prepared lsPrepareResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&prepared); err != nil {
		return errors.New("对方的回应看不懂")
	}
	for i, id := range ids {
		token := prepared.Files[id]
		if token == "" {
			return fmt.Errorf("「%s」没给 %s 的令牌", peer.Alias, files[id].FileName)
		}
		if err := s.uploadFile(base, prepared.SessionID, id, token, paths[i], store); err != nil {
			return err
		}
	}
	return nil
}

func (s *localSend) uploadFile(base, sessionID, fileID, token, path string, store *shareStore) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打不开 %s", filepath.Base(path))
	}
	defer file.Close()
	url := fmt.Sprintf("%s/api/localsend/v2/upload?sessionId=%s&fileId=%s&token=%s",
		base, sessionID, fileID, token)
	var body io.Reader = file
	if store != nil {
		body = &lsProgressReader{r: file, store: store}
	}
	req, err := http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := s.upload.Do(req)
	if err != nil {
		return fmt.Errorf("传到一半断了：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("对方拒收 %s：%s", filepath.Base(path), resp.Status)
	}
	return nil
}

// lsProgressReader 把读过的字节喂给互传清单，进度条和速度就是活的。
type lsProgressReader struct {
	r     io.Reader
	store *shareStore
}

func (p *lsProgressReader) Read(buf []byte) (int, error) {
	n, err := p.r.Read(buf)
	if n > 0 {
		p.store.advanceTransfer(int64(n))
	}
	return n, err
}

func lsRandomID(bytesLen int) string {
	buf := make([]byte, bytesLen)
	if _, err := rand.Read(buf); err != nil {
		return strings.ToLower(hex.EncodeToString([]byte(time.Now().Format("150405.000000"))))[:bytesLen*2]
	}
	return hex.EncodeToString(buf)
}

func lsHostOnly(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return strings.Trim(addr, "[]")
}

func lsWriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func lsWriteError(w http.ResponseWriter, status int, msg string) {
	lsWriteJSON(w, status, map[string]string{"message": msg})
}
