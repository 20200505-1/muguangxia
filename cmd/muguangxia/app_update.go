package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// 应用内更新（检查更新 / 只替换变化的文件）。
//
// 数据来源是 GitHub Releases：仓库里每次发版挂一个 update.json（版本号、
// 更新说明、每个文件的 sha256 与大小），以及程序文件本身。客户端只拉这个
// 清单，逐个比对本地文件的 sha256：一样的跳过，不一样的才下载，校验通过后
// 由一个批处理脚本等进程退出再覆盖同目录同名文件，然后重启。用户数据
// （resources / %APPDATA%\幕光匣 下的直播源、影视源、网址、互传文件等）不在
// 替换清单里，更新不会碰它们。

type releaseFile struct {
	Name string `json:"name"` // 安装目录里的本地文件名
	// Asset 是 GitHub Release 附件名。GitHub 会把附件名里的中文字符丢掉，
	// 所以 幕光匣.exe 在远端用 ASCII 的 muguangxia.exe，下载后再存成本地名字。
	Asset  string `json:"asset,omitempty"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func (f releaseFile) remoteName() string {
	if f.Asset != "" {
		return f.Asset
	}
	return f.Name
}

type releaseManifest struct {
	Version string        `json:"version"`
	Notes   string        `json:"notes,omitempty"`
	Files   []releaseFile `json:"files"`
}

// updateAllowedFiles 是更新清单允许覆盖的文件白名单。清单从网络来，不能
// 让它写任意路径：只认安装目录下这几个程序文件，且名字必须完全相等。
var updateAllowedFiles = map[string]bool{
	"幕光匣.exe": true,
	// 旧版（0.1.3 及以前）的文件名保留在兼容清单里：0.1.3.1 的发布清单用
	// 旧名字做过渡，旧客户端才能自动下载并覆盖成新版二进制，再由新版自己
	// 迁移成 幕光匣.exe；更早的版本也仍能被这个版本接收。
	"Zhangping.exe":           true,
	"mpv-2.dll":               true,
	"THIRD_PARTY_NOTICES.txt": true,
	"icon.png":                true,
}

// updateBaseOverride 只给测试用：替换 GitHub 地址为本地 httptest 服务。
var updateBaseOverride string

// updateHTTPClient 是检查与下载共用的客户端；测试可替换。
var updateHTTPClient = &http.Client{Timeout: 10 * time.Minute}

func updateManifestURL() string {
	if updateBaseOverride != "" {
		return strings.TrimRight(updateBaseOverride, "/") + "/update.json"
	}
	return "https://github.com/" + githubRepo + "/releases/latest/download/update.json"
}

func releaseAssetURLs(version, name string) []string {
	if updateBaseOverride != "" {
		return []string{strings.TrimRight(updateBaseOverride, "/") + "/" + name}
	}
	tag := "v" + strings.TrimPrefix(version, "v")
	return []string{
		"https://gitee.com/" + giteeRepo + "/releases/download/" + tag + "/" + name,
		"https://github.com/" + githubRepo + "/releases/download/" + tag + "/" + name,
	}
}

func releaseAssetURL(version, name string) string {
	if urls := releaseAssetURLs(version, name); len(urls) > 0 {
		return urls[0]
	}
	return ""
}

// releaseAssetURLList 只给测试替换，用来验证主源失败后是否自动换备用源。
var releaseAssetURLList = releaseAssetURLs

func updateSourceLabel(rawURL string) string {
	switch {
	case strings.Contains(rawURL, "gitee.com"):
		return "Gitee"
	case strings.Contains(rawURL, "github.com"):
		return "GitHub"
	default:
		return ""
	}
}

// versionNewer 比较两段点分版本号：latest 比 current 新返回 true。
// "v0.1.2" 与 "0.1.2" 等价；缺失的段按 0 算，非法字符止步于该段。
func versionNewer(latest, current string) bool {
	parse := func(v string) []int {
		v = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V"))
		if i := strings.IndexAny(v, "-+ "); i >= 0 {
			v = v[:i]
		}
		parts := strings.Split(v, ".")
		out := make([]int, len(parts))
		for i, p := range parts {
			n := 0
			for _, r := range p {
				if r < '0' || r > '9' {
					break
				}
				n = n*10 + int(r-'0')
			}
			out[i] = n
		}
		return out
	}
	a, b := parse(latest), parse(current)
	n := max(len(a), len(b))
	for i := 0; i < n; i++ {
		av, bv := 0, 0
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			return av > bv
		}
	}
	return false
}

// updateErrorMessage 把底层网络/超时错误转成用户看得懂的中文提示；业务类
// 错误（清单格式、校验失败等）本来就是中文，原样返回。
func updateErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "连接 GitHub 超时，请检查网络后重试"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "连接 GitHub 超时，请检查网络后重试"
	}
	var de *net.DNSError
	if errors.As(err, &de) {
		return "解析不到 GitHub 地址，请检查网络或 DNS 设置后重试"
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		return "连接 GitHub 失败，请检查网络或代理后重试"
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	for _, bad := range []string{"timeout", "timed out", "did not properly respond", "wsarecv", "connection refused", "connectex", "no such host", "network is unreachable", "eof"} {
		if strings.Contains(lower, bad) {
			return "连接 GitHub 失败，请检查网络或代理后重试"
		}
	}
	return msg
}

// fetchReleaseManifest 拉取并校验 update.json。
func fetchReleaseManifest(ctx context.Context, client *http.Client, url string) (*releaseManifest, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "muguangxia-updater")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errors.New("还没有发布可更新的版本")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("检查更新失败：HTTP %d", resp.StatusCode)
	}
	var m releaseManifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return nil, errors.New("更新清单格式不正确")
	}
	if strings.TrimSpace(m.Version) == "" {
		return nil, errors.New("更新清单缺少版本号")
	}
	if len(m.Files) == 0 {
		return nil, errors.New("更新清单没有文件")
	}
	for _, f := range m.Files {
		if !updateAllowedFiles[f.Name] {
			return nil, fmt.Errorf("更新清单包含不允许的文件：%s", f.Name)
		}
		if f.Size <= 0 || len(f.SHA256) != 64 {
			return nil, fmt.Errorf("更新清单里 %s 的校验信息不完整", f.Name)
		}
		if f.Asset != "" {
			if f.Asset == "." || f.Asset == ".." || strings.ContainsAny(f.Asset, `/\:`) {
				return nil, fmt.Errorf("更新清单里 %s 的下载文件名不合法", f.Name)
			}
		}
		if _, err := hex.DecodeString(f.SHA256); err != nil {
			return nil, fmt.Errorf("更新清单里 %s 的校验值不合法", f.Name)
		}
	}
	return &m, nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// planUpdate 逐文件比对 sha256，返回真正需要下载的文件（没变的不下）。
func planUpdate(m *releaseManifest, dir string, hash func(string) (string, error)) []releaseFile {
	var needed []releaseFile
	for _, f := range m.Files {
		local := filepath.Join(dir, f.Name)
		info, err := os.Stat(local)
		if err == nil && info.Size() == f.Size {
			if sum, err := hash(local); err == nil && strings.EqualFold(sum, f.SHA256) {
				continue
			}
		}
		needed = append(needed, f)
	}
	return needed
}

// downloadUpdateFile 把单个文件下到 dest 并边下边算 sha256，大小或校验值
// 对不上就删掉临时文件并报错。
func downloadUpdateFile(ctx context.Context, client *http.Client, url, dest string, want releaseFile, onProgress func(n int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "muguangxia-updater")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载 %s 失败：HTTP %d", want.Name, resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	h := sha256.New()
	buf := make([]byte, 64*1024)
	var done int64
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				out.Close()
				os.Remove(dest)
				return werr
			}
			h.Write(buf[:n])
			done += int64(n)
			if onProgress != nil {
				onProgress(done)
			}
			if done > want.Size {
				out.Close()
				os.Remove(dest)
				return fmt.Errorf("%s 比清单标注的更大", want.Name)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			os.Remove(dest)
			return rerr
		}
	}
	if err := out.Close(); err != nil {
		os.Remove(dest)
		return err
	}
	if done != want.Size {
		os.Remove(dest)
		return fmt.Errorf("%s 大小不符：下载 %d 字节，应为 %d", want.Name, done, want.Size)
	}
	if sum := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(sum, want.SHA256) {
		os.Remove(dest)
		return fmt.Errorf("%s 校验未通过", want.Name)
	}
	return nil
}

// downloadUpdateFileFromSources 依次尝试 Gitee、GitHub 等下载地址，任一成功
// 即返回；全部失败时把各源的原因汇总给用户。onSource 用于让界面显示当前
// 正在使用哪个下载源（例如「Gitee」）。
func downloadUpdateFileFromSources(ctx context.Context, client *http.Client, version string, want releaseFile, dest string, onProgress func(int64), onSource func(string)) error {
	urls := releaseAssetURLList(version, want.remoteName())
	if len(urls) == 0 {
		return errors.New("没有可用的更新下载地址")
	}
	var errs []string
	for _, rawURL := range urls {
		label := updateSourceLabel(rawURL)
		if onSource != nil {
			onSource(label)
		}
		err := downloadUpdateFile(ctx, client, rawURL, dest, want, onProgress)
		if err == nil {
			return nil
		}
		_ = os.Remove(dest)
		if ctx.Err() != nil {
			return err
		}
		msg := updateErrorMessage(err)
		if label != "" {
			msg = label + "：" + msg
		}
		errs = append(errs, msg)
	}
	if len(errs) == 1 {
		return errors.New(errs[0])
	}
	return fmt.Errorf("下载 %s 失败：%s", want.Name, strings.Join(errs, "；"))
}

// formatUpdateSpeed 把字节/秒格式化成下载速度。界面统一用 MB/s、KB/s。
func formatUpdateSpeed(bytesPerSec int64) string {
	if bytesPerSec <= 0 {
		return "0 B/s"
	}
	switch {
	case bytesPerSec >= 1<<20:
		return fmt.Sprintf("%.2f MB/s", float64(bytesPerSec)/(1<<20))
	case bytesPerSec >= 1<<10:
		return fmt.Sprintf("%.1f KB/s", float64(bytesPerSec)/(1<<10))
	default:
		return fmt.Sprintf("%d B/s", bytesPerSec)
	}
}

// formatUpdateDuration 把时长格式化成 01:23 或 1:02:03。
func formatUpdateDuration(d time.Duration) string {
	total := int64(d / time.Second)
	if total < 0 {
		total = 0
	}
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

// formatUpdateProgress 生成更新下载状态文字，包含进度、速度、已用时间与预计剩余时间。
func formatUpdateProgress(name, source string, progress float64, speed int64, elapsed, remaining time.Duration) string {
	if progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}
	prefix := "正在下载 " + name
	if source != "" {
		prefix += "（" + source + "）"
	}
	return fmt.Sprintf("%s… %d%% · %s · 已用 %s · 剩余 %s",
		prefix, int(progress*100+0.5), formatUpdateSpeed(speed),
		formatUpdateDuration(elapsed), formatUpdateDuration(remaining))
}

// writeApplyScript 写覆盖用的批处理：等当前进程（pid）退出后，把下好的临时
// 文件逐个复制回安装目录。带参数 restart 时复制完立即重启软件；不带动参时
// 只覆盖文件，下次启动就是新版本（供自动更新在退出时静默安装）。脚本只碰
// 清单里有的那几个文件名。
func writeApplyScript(tmpDir string, pid int, exePath string, names []string) (string, error) {
	installDir := filepath.Dir(exePath)
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	// 安装目录或 幕光匣.exe 含中文，批处理统一按 UTF-8 解析路径。
	b.WriteString("chcp 65001 >nul\r\n")
	b.WriteString("setlocal\r\n")
	b.WriteString(":wait\r\n")
	fmt.Fprintf(&b, "tasklist /FI \"PID eq %d\" 2>nul | find \"%d\" >nul\r\n", pid, pid)
	b.WriteString("if not errorlevel 1 (\r\n  ping -n 1 127.0.0.1 >nul\r\n  goto wait\r\n)\r\n")
	for _, name := range names {
		if !updateAllowedFiles[name] {
			continue
		}
		src := filepath.Join(tmpDir, name)
		dst := filepath.Join(installDir, name)
		fmt.Fprintf(&b, "copy /Y \"%s\" \"%s\" >nul\r\n", src, dst)
	}
	fmt.Fprintf(&b, "if /I \"%%~1\"==\"restart\" start \"\" \"%s\"\r\n", exePath)
	b.WriteString("del \"%~f0\" >nul 2>nul\r\n")
	script := filepath.Join(tmpDir, fmt.Sprintf("apply-%d.cmd", pid))
	if err := os.WriteFile(script, []byte(b.String()), 0o644); err != nil {
		return "", err
	}
	return script, nil
}

// appUpdateState 是设置页「检查更新」卡片读到的那份状态，只在 UI 线程读写。
type appUpdateState struct {
	busy     bool
	checked  bool
	latest   string
	notes    string
	manifest *releaseManifest
	err      string
	status   string
	progress float64
	// 下载中的实时统计：已下载/总字节、平均速度、已用与预计剩余时间、当前源。
	downloaded int64
	total      int64
	speed      int64
	elapsed    time.Duration
	remaining  time.Duration
	source     string
	ready      bool
	script     string
	exePath    string
	// auto 表示这一轮是自动更新发起的：下载完不强制打断使用，退出时
	// 静默覆盖安装；applying 防止「重启并更新」和退出安装重复启动脚本。
	auto     bool
	applying bool
}

// available 表示检查到了一个比当前新的版本。
func (s *appUpdateState) available() bool {
	return s.manifest != nil && versionNewer(s.manifest.Version, appVersion)
}

func (a *app) postUpdate(fn func()) {
	if a.dispatch != nil {
		a.dispatch(fn)
		return
	}
	fn()
}

// startUpdateCheck 在后台拉 latest/update.json（用户手动点检查更新）。
func (a *app) startUpdateCheck() {
	a.startUpdateCheckMode(false)
}

// startAutoUpdateWatcher 在启动后自动检查一次（4 秒后），之后每 6 小时再查；
// 设置里关掉自动更新就不跑。自动模式发现新版本会直接后台下载，退出软件时
// 静默覆盖安装，也可以随时点「重启并更新」立即生效。
func (a *app) startAutoUpdateWatcher() {
	if !a.persist || a.closed || a.preferences.AutoUpdateOff {
		return
	}
	time.AfterFunc(4*time.Second, func() {
		a.postUpdate(func() {
			if a.closed || a.preferences.AutoUpdateOff {
				return
			}
			if !a.update.busy && !a.update.checked && !a.update.ready {
				a.startUpdateCheckMode(true)
			}
		})
	})
	go func() {
		// 每 5 分钟醒一次：检查失败（比如开机时网络还没就绪）就下一次重试；
		// 成功过则仍按 6 小时周期再看有没有新版本。
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		last := time.Now()
		for range ticker.C {
			a.postUpdate(func() {
				if a.closed || a.preferences.AutoUpdateOff || a.update.busy || a.update.ready {
					return
				}
				if a.update.err == "" && time.Since(last) < 6*time.Hour {
					return
				}
				last = time.Now()
				a.startUpdateCheckMode(true)
			})
		}
	}()
}

func (a *app) startUpdateCheckMode(auto bool) {
	st := &a.update
	if st.busy {
		return
	}
	st.busy = true
	st.auto = auto && !a.preferences.AutoUpdateOff
	st.err = ""
	st.status = "正在检查更新…"
	url := updateManifestURL()
	client := updateHTTPClient
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		m, err := fetchReleaseManifest(ctx, client, url)
		a.postUpdate(func() {
			st.busy = false
			st.checked = true
			if err != nil {
				st.err = updateErrorMessage(err)
				st.status = ""
				return
			}
			st.manifest = m
			st.latest = m.Version
			st.notes = m.Notes
			st.ready = false
			if versionNewer(m.Version, appVersion) {
				a.availableUpdate = m.Version
				if st.auto && !a.preferences.AutoUpdateOff {
					st.status = "发现新版本 " + m.Version + "，正在自动下载…"
					a.startUpdateDownloadMode(true)
				} else {
					st.status = "发现新版本 " + m.Version + "（当前 " + appVersion + "）"
				}
			} else {
				st.status = "已是最新版本（" + appVersion + "）"
				a.availableUpdate = ""
			}
		})
	}()
}

// startUpdateDownload 只下和本地不一致的文件（手动点下载并更新）。
func (a *app) startUpdateDownload() {
	a.startUpdateDownloadMode(false)
}

func (a *app) startUpdateDownloadMode(auto bool) {
	st := &a.update
	if st.busy || !st.available() {
		return
	}
	st.auto = auto && !a.preferences.AutoUpdateOff
	m := *st.manifest
	exe, err := os.Executable()
	if err != nil {
		st.err = "找不到程序自身的位置：" + err.Error()
		return
	}
	st.busy = true
	st.err = ""
	st.status = "正在准备更新…"
	st.progress = 0
	st.downloaded = 0
	st.total = 0
	st.speed = 0
	st.elapsed = 0
	st.remaining = 0
	st.source = ""
	client := updateHTTPClient
	tmpDir := filepath.Join(os.TempDir(), "muguangxia-update-"+strings.TrimPrefix(m.Version, "v"))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		needed := planUpdate(&m, filepath.Dir(exe), sha256File)
		if len(needed) == 0 {
			a.postUpdate(func() {
				st.busy = false
				st.err = "本地文件已经是这个版本，无需下载"
			})
			return
		}
		_ = os.RemoveAll(tmpDir)
		var total int64
		for _, f := range needed {
			total += f.Size
		}
		var done int64
		started := time.Now()
		lastPost := time.Time{}
		for _, f := range needed {
			fileName := f.Name
			a.postUpdate(func() {
				st.status = "正在下载 " + fileName + "…"
			})
			base := done
			dest := filepath.Join(tmpDir, f.Name)
			currentSource := ""
			err := downloadUpdateFileFromSources(ctx, client, m.Version, f, dest, func(n int64) {
				if total <= 0 {
					return
				}
				current := base + n
				if current > total {
					current = total
				}
				p := float64(current) / float64(total)
				now := time.Now()
				if p < 1 && !lastPost.IsZero() && now.Sub(lastPost) < 300*time.Millisecond {
					return
				}
				elapsed := now.Sub(started)
				secs := elapsed.Seconds()
				if secs < 0.001 {
					secs = 0.001
				}
				speed := int64(float64(current) / secs)
				var remaining time.Duration
				if speed > 0 && current < total {
					remaining = time.Duration(float64(total-current) / float64(speed) * float64(time.Second))
				}
				lastPost = now
				status := formatUpdateProgress(fileName, currentSource, p, speed, elapsed, remaining)
				a.postUpdate(func() {
					st.progress = p
					st.downloaded = current
					st.total = total
					st.speed = speed
					st.elapsed = elapsed
					st.remaining = remaining
					st.source = currentSource
					st.status = status
				})
			}, func(source string) {
				currentSource = source
			})
			if err != nil {
				a.postUpdate(func() {
					st.busy = false
					st.err = updateErrorMessage(err)
					st.status = ""
				})
				return
			}
			done += f.Size
		}
		names := make([]string, 0, len(needed))
		for _, f := range needed {
			names = append(names, f.Name)
		}
		script, err := writeApplyScript(tmpDir, os.Getpid(), exe, names)
		a.postUpdate(func() {
			st.busy = false
			if err != nil {
				st.err = "写入更新脚本失败：" + err.Error()
				return
			}
			st.script = script
			st.exePath = exe
			st.progress = 1
			st.remaining = 0
			st.ready = true
			if st.auto && !a.preferences.AutoUpdateOff {
				st.status = "已自动下载并校验 " + m.Version + "，退出软件时会自动覆盖安装；也可点「重启并更新」。"
			} else {
				st.status = "已下载并校验 " + m.Version + "，替换 " + strings.Join(names, "、") + "；点「重启并更新」后生效。"
			}
		})
	}()
}

// applyUpdateAndRestart 启动覆盖脚本并关闭窗口；进程退出后脚本复制文件并重启。
func (a *app) applyUpdateAndRestart() {
	st := &a.update
	if !st.ready || st.script == "" || st.applying {
		return
	}
	st.applying = true
	if err := startApplyScript(st.script, true); err != nil {
		st.applying = false
		st.err = err.Error()
		return
	}
	// 这次关窗是为了退出装更新，不是收进托盘；关掉后还要更新 OnClose 放行。
	a.quitting = true
	if a.window != nil {
		a.window.Close()
	}
}

// applyPendingUpdateOnExit 在正常退出时把已经下载校验好的更新交给脚本：
// 等本进程退出后只覆盖文件不重启，下次打开就是新版本。完全静默，不打断
// 当前使用。
func (a *app) applyPendingUpdateOnExit() {
	st := &a.update
	if st.applying || !st.ready || st.script == "" {
		return
	}
	if err := startApplyScript(st.script, false); err == nil {
		st.applying = true
	}
}

// settingsUpdateCard 是设置页的「检查更新」卡片。
func (a *app) settingsUpdateCard(c *ui.Context, p appPalette) {
	st := &a.update
	settingsCard(c, p, "检查更新", "新版本只替换有变化的程序文件；直播源、影视源、网址和互传文件都不会被改动。程序文件名与用户数据目录会自动迁移到新名称。", func() {
		autoOn := !a.preferences.AutoUpdateOff
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "自动更新").FontSize(13.5).Bold()
				ui.Text(c, "启动时自动检查并在后台下载新版本，退出软件时自动覆盖安装；关闭后只能手动检查。").FontSize(11.5).TextColor(p.textFaint).Wrap()
			})
			if ui.Switch(c, &autoOn).Label("自动更新").Changed() {
				a.preferences.AutoUpdateOff = !autoOn
				if err := a.savePreferences(); err != nil {
					a.preferences.AutoUpdateOff = autoOn
					st.err = "保存自动更新设置失败：" + err.Error()
				} else {
					st.err = ""
					if autoOn && !st.busy {
						if st.available() && !st.ready {
							a.startUpdateDownloadMode(true)
						} else if !st.checked {
							a.startUpdateCheckMode(true)
						}
					}
				}
			}
		})
		ui.Divider(c).FillWidth()
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "当前版本 "+appVersion+" · "+runtime.GOOS+"/"+runtime.GOARCH).FontSize(13.5).Bold()
				hint := st.status
				if hint == "" {
					if !a.preferences.AutoUpdateOff {
						hint = "启动时会自动检查并下载更新，退出时自动覆盖安装"
					} else {
						hint = "点右边检查 GitHub 发布页有没有新版本"
					}
				}
				if st.err != "" {
					hint = st.err
				}
				if hint == "" {
					hint = " "
				}
				ui.Text(c, hint).FontSize(11.5).TextColor(p.textFaint).Wrap()
			})
			switch {
			case st.busy:
				glassButton(c, "请稍候…").Disabled(true)
			case st.ready:
				if primaryButton(c, "重启并更新").Clicked() {
					a.applyUpdateAndRestart()
				}
			case st.available():
				if primaryButton(c, "下载并更新").Clicked() {
					a.startUpdateDownload()
				}
				if glassButton(c, "稍后").Clicked() {
					st.manifest = nil
					st.status = "已跳过 " + st.latest + "，下次仍可重新检查"
					a.availableUpdate = ""
				}
				if glassButton(c, "打开官网").Clicked() {
					c.OpenURL(officialSiteURL)
				}
			default:
				if glassButton(c, "检查更新").Clicked() {
					a.startUpdateCheck()
				}
				if glassButton(c, "打开官网").Clicked() {
					c.OpenURL(officialSiteURL)
				}
			}
		})
		if st.busy && st.progress > 0 {
			ui.Progress(c, st.progress).Height(4).FillWidth().Label("更新下载进度")
		}
		if st.available() && st.notes != "" && !st.ready {
			ui.Column(c).FillWidth().Gap(4).Padding(10, 12).Radius(10).Background(p.surfaceSubtle).Children(func() {
				ui.Text(c, "更新说明").FontSize(12).Bold().TextColor(p.textMuted)
				ui.Text(c, st.notes).FontSize(12).TextColor(p.textMuted).Wrap()
			})
		}
		if runtime.GOOS == "windows" {
			ui.Divider(c).FillWidth()
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, "手动替换程序").FontSize(13.5).Bold()
					ui.Text(c, "已下载新版 幕光匣.exe？运行中直接复制会提示文件被占用；点右边选择它，幕光匣会自动退出、覆盖并重启，直播源、影视源和设置都不会丢。请选择主程序 幕光匣.exe（不是安装包）。").FontSize(11.5).TextColor(p.textFaint).Wrap()
				})
				if st.busy || st.applying {
					glassButton(c, "请稍候…").Disabled(true)
				} else if glassButton(c, "选择新版程序").Clicked() {
					a.chooseReplacementProgram()
				}
			})
		}
	})
}
