package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/webdav"
)

// 局域网共享：不装任何 App 也能跟手机换文件。
//
// 手机自带文件管理器（安卓的「文件管理」、ES、MT、MiXplorer、iOS 的「文件」）
// 大多能直接加一个 FTP 或 WebDAV 服务器，地址就是下面这两个。共享的就是
// 「幕光匣收件」这一个目录——手机传上来的、LocalSend 收的、遥控页收的，全落这儿，
// 互传页上那份列表也跟着更新，不用维护第二套目录。

const (
	// lanShareFTPPort / lanShareHTTPPort 是默认端口，被占了往后顺延。
	lanShareFTPPort  = 2121
	lanShareHTTPPort = 2122
	// lanShareDAVPrefix 是 WebDAV 的路径前缀，手机上加服务器时填这个。
	lanShareDAVPrefix = "/dav"
)

// lanShareStatus 是界面画卡片要的全部状态，一次取走，别在 UI 线程里摸锁。
type lanShareStatus struct {
	Running  bool
	Writable bool
	Root     string
	FTPPort  int
	HTTPPort int
	Err      string
}

type lanShare struct {
	mu       sync.Mutex
	root     string
	write    bool
	ftpLn    net.Listener
	httpLn   net.Listener
	httpSrv  *http.Server
	ftpPort  int
	httpPort int
	running  bool
	lastErr  string

	// store 是互传清单：手机通过 FTP/WebDAV 传上来的文件也记进去，
	// 这样「手机传过来的」那一栏和别的通道是一份数据。
	store *shareStore
}

// start 起两个监听：FTP 和 WebDAV。已经起着就只更新「能不能写」。
func (s *lanShare) start(root string, write bool, store *shareStore) error {
	return s.startOn(root, write, store, lanShareFTPPort, lanShareHTTPPort)
}

// startOn 是 start 的实体，端口可以指定：测试里传 0，让系统挑空闲端口。
func (s *lanShare) startOn(root string, write bool, store *shareStore, ftpBase, httpBase int) error {
	s.mu.Lock()
	if s.running && s.root == root {
		s.write = write
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if s.running {
		s.stop()
	}
	if root == "" {
		return errors.New("共享目录还没定下来")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		s.fail("共享目录建不出来：" + err.Error())
		return err
	}

	ftpLn, ftpPort, err := lanListen(ftpBase)
	if err != nil {
		s.fail("FTP 端口开不起来：" + err.Error())
		return err
	}
	httpLn, httpPort, err := lanListen(httpBase)
	if err != nil {
		_ = ftpLn.Close()
		s.fail("WebDAV 端口开不起来：" + err.Error())
		return err
	}

	// 先把目录和开关落进结构体，再拼 handler：WebDAV 的根目录是拼
	// handler 那一刻定下来的，顺序反了它会落在进程的工作目录里。
	s.mu.Lock()
	s.root, s.write, s.store = root, write, store
	s.mu.Unlock()

	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 15 * time.Second}
	s.mu.Lock()
	s.ftpLn, s.httpLn, s.httpSrv = ftpLn, httpLn, srv
	s.ftpPort, s.httpPort = ftpPort, httpPort
	s.running, s.lastErr = true, ""
	s.mu.Unlock()

	go s.serveFTP(ftpLn)
	go func() {
		if serveErr := srv.Serve(httpLn); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.fail("WebDAV 停了：" + serveErr.Error())
		}
	}()
	return nil
}

// stop 关掉两个监听；退出应用时调。
func (s *lanShare) stop() {
	s.mu.Lock()
	ftpLn, httpSrv, httpLn := s.ftpLn, s.httpSrv, s.httpLn
	s.ftpLn, s.httpSrv, s.httpLn = nil, nil, nil
	s.running = false
	s.mu.Unlock()
	if ftpLn != nil {
		_ = ftpLn.Close()
	}
	if httpSrv != nil {
		_ = httpSrv.Close()
	}
	if httpLn != nil {
		_ = httpLn.Close()
	}
}

// setWritable 改「手机能不能传上来」，不用重启服务。
func (s *lanShare) setWritable(write bool) {
	s.mu.Lock()
	s.write = write
	s.mu.Unlock()
}

func (s *lanShare) writable() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.write
}

func (s *lanShare) rootNow() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.root
}

// status 给界面一次性取状态。
func (s *lanShare) status() lanShareStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return lanShareStatus{
		Running:  s.running,
		Writable: s.write,
		Root:     s.root,
		FTPPort:  s.ftpPort,
		HTTPPort: s.httpPort,
		Err:      s.lastErr,
	}
}

func (s *lanShare) fail(msg string) {
	s.mu.Lock()
	s.lastErr = msg
	s.mu.Unlock()
}

// lanShareBindHost 是互传监听在哪张网卡上。正常跑要局域网可访问，所以是 0.0.0.0；
// 测试里改成 127.0.0.1，免得 go test 生成的 zhangping.test.exe 去监听全网被防火墙拦一下。
var lanShareBindHost = "0.0.0.0"

// lanListen 先试默认端口，被占了往后挪几个，全不行就让系统挑一个。
func lanListen(port int) (net.Listener, int, error) {
	var lastErr error
	for offset := 0; offset < 8; offset++ {
		ln, err := net.Listen("tcp4", fmt.Sprintf("%s:%d", lanShareBindHost, port+offset))
		if err == nil {
			// 回来的是真实端口：base 传 0 时系统挑的那个只有从监听器上问得到。
			return ln, ln.Addr().(*net.TCPAddr).Port, nil
		}
		lastErr = err
	}
	ln, err := net.Listen("tcp4", lanShareBindHost+":0")
	if err != nil {
		return nil, 0, lastErr
	}
	return ln, ln.Addr().(*net.TCPAddr).Port, nil
}

// handler 是 WebDAV 那半边：写请求先看开关，PUT 顺手记进度。
func (s *lanShare) handler() http.Handler {
	mux := http.NewServeMux()
	dav := &webdav.Handler{
		Prefix:     lanShareDAVPrefix,
		FileSystem: webdav.Dir(s.root),
		LockSystem: webdav.NewMemLS(),
	}
	mux.HandleFunc(lanShareDAVPrefix+"/", func(w http.ResponseWriter, r *http.Request) {
		if lanShareWrites(r.Method) && !s.writable() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "共享现在是只读的，在电脑上打开「允许手机传上来」再试")
			return
		}
		if r.Method == http.MethodPut {
			s.trackDavUpload(w, r, dav)
			return
		}
		dav.ServeHTTP(w, r)
	})
	// 根路径给个说明页：手机上直接输 IP:port 也能看懂要填什么。
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><meta name="viewport" content="width=device-width,initial-scale=1"><body style="font-family:system-ui;padding:24px;line-height:1.7;background:#1b1b2b;color:#eee"><h2>幕光匣 · 局域网共享</h2><p>这是一个 WebDAV 目录。手机上用支持 WebDAV 的文件管理器添加服务器：</p><ul><li>地址：<code>`+lanShareDAVPrefix+`/</code>（就是本页地址后面加 `+lanShareDAVPrefix+`/）</li><li>账号密码随便填，留空也行</li></ul><p>传上来的文件会落在电脑的「`+shareFolderName+`」里。</p></body>`)
	})
	return mux
}

// lanShareWrites 判断一个 WebDAV 方法会不会改动磁盘。
func lanShareWrites(method string) bool {
	switch method {
	case http.MethodPut, "DELETE", "MKCOL", "MOVE", "COPY", "PROPPATCH", "LOCK":
		return true
	}
	return false
}

// trackDavUpload 给一次 PUT 挂上进度和「传完了记进清单」。
func (s *lanShare) trackDavUpload(w http.ResponseWriter, r *http.Request, dav *webdav.Handler) {
	root := s.rootNow()
	target := lanShareReal(root, strings.TrimPrefix(r.URL.Path, lanShareDAVPrefix))
	total := r.ContentLength
	// WebDAV 有 UA 可读，手机文件管理器常常直接报机型；读不出来就退回「WebDAV」。
	from := "WebDAV"
	if model := parseDeviceUA(r.UserAgent()).label(); model != "" {
		from = model
	}
	if ip := lsHostOnly(r.RemoteAddr); ip != "" {
		from += " · " + ip
		if model := parseDeviceUA(r.UserAgent()).label(); model != "" {
			noteDeviceAlias(ip, model)
		}
	}
	if s.store != nil {
		s.store.beginPeerTransfer("share", from, filepath.Base(target), total)
	}
	recorder := &lanStatusRecorder{ResponseWriter: w, status: http.StatusOK}
	if s.store != nil && r.Body != nil {
		r.Body = struct {
			io.Reader
			io.Closer
		}{&shareCountingReader{r: r.Body, store: s.store}, r.Body}
	}
	dav.ServeHTTP(recorder, r)
	if s.store != nil {
		s.store.endTransfer()
	}
	if recorder.status/100 == 2 {
		if info, err := os.Stat(target); err == nil && !info.IsDir() {
			s.noteUpload(target, info.Size(), from)
		}
	}
}

// lanStatusRecorder 记下状态码，PUT 成功后才知道要不要进清单。
type lanStatusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *lanStatusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// lanShareReal 把手机给的路径拼成磁盘路径，且不许跑出共享目录。
func lanShareReal(root, urlPath string) string {
	clean := strings.TrimPrefix(filepath.FromSlash(strings.TrimPrefix(urlPath, "/")), string(filepath.Separator))
	return filepath.Join(root, clean)
}

// noteUpload 把手机传上来的文件记进互传清单：界面上和 LocalSend 收的在同一栏。
func (s *lanShare) noteUpload(path string, size int64, from string) {
	if s.store == nil {
		return
	}
	s.store.add(&shareItem{
		Name: filepath.Base(path),
		Size: size,
		Dir:  shareIn,
		From: from,
		Path: path,
		At:   time.Now(),
	})
}

// lanShareURL 拼出手机该填的地址。
func lanShareURL(ip string, port int, dav bool) string {
	if ip == "" {
		return ""
	}
	host := net.JoinHostPort(ip, strconv.Itoa(port))
	if dav {
		return "http://" + host + lanShareDAVPrefix + "/"
	}
	return "ftp://" + host + "/"
}
