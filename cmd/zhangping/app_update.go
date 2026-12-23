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
// （resources / %APPDATA%\zhangping 下的直播源、影视源、网址、互传文件等）不在
// 替换清单里，更新不会碰它们。

type releaseFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type releaseManifest struct {
	Version string        `json:"version"`
	Notes   string        `json:"notes,omitempty"`
	Files   []releaseFile `json:"files"`
}

// updateAllowedFiles 是更新清单允许覆盖的文件白名单。清单从网络来，不能
// 让它写任意路径：只认安装目录下这几个程序文件，且名字必须完全相等。
var updateAllowedFiles = map[string]bool{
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

func releaseAssetURL(version, name string) string {
	if updateBaseOverride != "" {
		return strings.TrimRight(updateBaseOverride, "/") + "/" + name
	}
	return "https://github.com/" + githubRepo + "/releases/download/v" + strings.TrimPrefix(version, "v") + "/" + name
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
	req.Header.Set("User-Agent", "zhangping-updater")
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
	req.Header.Set("User-Agent", "zhangping-updater")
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

// writeApplyScript 写覆盖用的批处理：等当前进程（pid）退出后，把下好的临时
// 文件逐个复制回安装目录并重启软件。脚本只碰清单里有的那几个文件名。
func writeApplyScript(tmpDir string, pid int, exePath string, names []string) (string, error) {
	installDir := filepath.Dir(exePath)
	var b strings.Builder
	b.WriteString("@echo off\r\n")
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
	fmt.Fprintf(&b, "start \"\" \"%s\"\r\n", exePath)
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
	ready    bool
	script   string
	exePath  string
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

// startUpdateCheck 在后台拉 latest/update.json。
func (a *app) startUpdateCheck() {
	st := &a.update
	if st.busy {
		return
	}
	st.busy = true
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
				st.status = "发现新版本 " + m.Version + "（当前 " + appVersion + "）"
				a.availableUpdate = m.Version
			} else {
				st.status = "已是最新版本（" + appVersion + "）"
				a.availableUpdate = ""
			}
		})
	}()
}

// startUpdateDownload 只下和本地不一致的文件，校验通过后进入「重启并更新」。
func (a *app) startUpdateDownload() {
	st := &a.update
	if st.busy || !st.available() {
		return
	}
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
	client := updateHTTPClient
	tmpDir := filepath.Join(os.TempDir(), "zhangping-update-"+strings.TrimPrefix(m.Version, "v"))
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
		for _, f := range needed {
			a.postUpdate(func() {
				st.status = "正在下载 " + f.Name + "…"
			})
			base := done
			url := releaseAssetURL(m.Version, f.Name)
			dest := filepath.Join(tmpDir, f.Name)
			err := downloadUpdateFile(ctx, client, url, dest, f, func(n int64) {
				if total <= 0 {
					return
				}
				p := float64(base+n) / float64(total)
				if p > 1 {
					p = 1
				}
				// 进度每变 2% 才回主线程一次，别让下载把 UI 线程喂饱。
				if p-st.progress >= 0.02 || p >= 1 {
					a.postUpdate(func() { st.progress = p })
				}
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
			st.ready = true
			st.status = "已下载并校验 " + m.Version + "，替换 " + strings.Join(names, "、") + "；点「重启并更新」后生效。"
		})
	}()
}

// applyUpdateAndRestart 启动覆盖脚本并关闭窗口；进程退出后脚本复制文件并重启。
func (a *app) applyUpdateAndRestart() {
	st := &a.update
	if !st.ready || st.script == "" {
		return
	}
	if err := startApplyScript(st.script); err != nil {
		st.err = err.Error()
		return
	}
	if a.window != nil {
		a.window.Close()
	}
}

// settingsUpdateCard 是设置页的「检查更新」卡片。
func (a *app) settingsUpdateCard(c *ui.Context, p appPalette) {
	st := &a.update
	settingsCard(c, p, "检查更新", "新版本只替换有变化的程序文件；直播源、影视源、网址和互传文件都不会被改动。", func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "当前版本 "+appVersion+" · "+runtime.GOOS+"/"+runtime.GOARCH).FontSize(13.5).Bold()
				hint := st.status
				if hint == "" {
					hint = "点右边检查 GitHub 发布页有没有新版本"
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
			default:
				if glassButton(c, "检查更新").Clicked() {
					a.startUpdateCheck()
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
	})
}
