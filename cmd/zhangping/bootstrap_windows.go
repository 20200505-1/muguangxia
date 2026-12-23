//go:build windows

package main

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/egoist/mygo"
)

// bootstrapInstall makes the app self-installing: launching the exe of a
// portable folder (one that ships a resources directory with a live playlist)
// points the user data directory at that resources directory, rewrites the
// file:// paths of the source configuration to the new location, and adds a
// desktop shortcut. It runs once, before any state is read, and does nothing
// when the data directory already resolves to the shipped resources.
func bootstrapInstall() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	exe = filepath.Clean(exe)
	appDir := filepath.Dir(exe)
	res := filepath.Join(appDir, "resources")
	if !isPortableResources(res) {
		return
	}
	dataDir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil || dataDir == "" {
		return
	}
	dataDir = filepath.Clean(dataDir)
	if dataDir == res || sameDir(dataDir, res) {
		// 已经是指向 resources 的联接：每次启动顺手刷新桌面快捷方式，保证
		// 程序改名成 幕光匣.exe 后旧快捷方式也会跟着换到新文件名。
		ensureDesktopShortcut(exe, appDir)
		return
	}

	// Clear whatever occupies the data directory: a stale link goes away, an
	// empty directory goes away, a populated one is kept as a backup.
	if fi, err := os.Lstat(dataDir); err == nil {
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			if err := os.Remove(dataDir); err != nil {
				_ = exec.Command("cmd", "/c", "rmdir", dataDir).Run()
			}
		case fi.IsDir():
			entries, _ := os.ReadDir(dataDir)
			if len(entries) == 0 {
				_ = os.Remove(dataDir)
			} else {
				_ = os.Rename(dataDir, dataDir+".bak_"+time.Now().Format("20060102_150405"))
			}
		default:
			_ = os.Remove(dataDir)
		}
	}
	_ = os.MkdirAll(filepath.Dir(dataDir), 0o755)

	// Link the data directory to the shipped resources; copy when linking is
	// not allowed (FAT32 volumes, some network shares).
	ready := false
	linked := false
	if err := linkDir(dataDir, res); err == nil {
		if dataReady(dataDir) {
			ready = true
			linked = true
		}
	}
	if !ready {
		if sameDir(dataDir, res) {
			ready = true
		} else if err := os.MkdirAll(dataDir, 0o755); err == nil {
			if err := copyTree(res, dataDir); err == nil {
				ready = dataReady(dataDir)
			}
		}
	}
	if !ready {
		return
	}

	// Point the configuration at the shipped resources when they are linked,
	// at the data directory when they were copied.
	sources := dataDir
	if linked {
		sources = res
	}
	rewriteSourcePaths(sources)
	for _, f := range []string{"source-playback.json", "source-health.json", "updater.json"} {
		_ = os.Remove(filepath.Join(dataDir, f))
	}
	ensureDesktopShortcut(exe, appDir)
}

// dataReady reports whether dir serves the source configuration and playlist.
func dataReady(dir string) bool {
	for _, f := range []string{"channels.m3u", "source.json"} {
		if fi, err := os.Stat(filepath.Join(dir, f)); err != nil || fi.IsDir() {
			return false
		}
	}
	return true
}

// isPortableResources reports whether dir looks like the resources directory
// of a portable build rather than an unrelated folder.
func isPortableResources(dir string) bool {
	if fi, err := os.Stat(filepath.Join(dir, "channels.m3u")); err != nil || fi.IsDir() {
		return false
	}
	if fi, err := os.Stat(filepath.Join(dir, "source.json")); err != nil || fi.IsDir() {
		return false
	}
	return true
}

// sameDir reports whether two paths resolve to the same directory.
func sameDir(a, b string) bool {
	ea, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	eb, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(ea), filepath.Clean(eb))
}

// linkDir makes link a junction pointing at target.
func linkDir(link, target string) error {
	_ = os.Remove(link)
	cmd := exec.Command("cmd", "/c", "mklink", "/J", link, target)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if _, err := cmd.CombinedOutput(); err != nil {
		return err
	}
	if !dataReady(link) {
		return os.ErrInvalid
	}
	return nil
}

// copyTree copies the contents of src into dst.
func copyTree(src, dst string) error {
	return os.CopyFS(dst, os.DirFS(src))
}

// rewriteSourcePaths points the file:// entries of the source configuration at
// dir, leaving every other byte of the JSON alone.
func rewriteSourcePaths(dir string) {
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != "" {
		dir = real
	}
	srcURI := fileURI(filepath.Join(dir, "zhangping-sources.json"))
	liveURI := fileURI(filepath.Join(dir, "channels.m3u"))
	pairs := map[string]string{
		"zhangping-sources.json": srcURI,
		"channels.m3u":        liveURI,
	}
	re := regexp.MustCompile(`file:/{2,3}[^"\\]*?(zhangping-sources\.json|channels\.m3u)`)
	for _, name := range []string{"source.json", "source-config.json", "source-live.json"} {
		p := filepath.Join(dir, name)
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		text := re.ReplaceAllStringFunc(string(data), func(m string) string {
			for suffix, uri := range pairs {
				if strings.HasSuffix(m, suffix) {
					return uri
				}
			}
			return m
		})
		if text != string(data) {
			_ = os.WriteFile(p, []byte(text), 0o644)
		}
	}
}

// fileURI renders p as a file:/// URL the app's source loader accepts.
func fileURI(p string) string {
	slash := filepath.ToSlash(filepath.Clean(p))
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := url.URL{Scheme: "file", Path: slash}
	return u.String()
}

// ensureDesktopShortcut creates (or refreshes) 幕光匣.lnk on the desktop so the
// portable folder behaves like an installed app.
func ensureDesktopShortcut(exe, appDir string) {
	script := `$d=(Get-ItemProperty 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders').Desktop;` +
		`$d=[Environment]::ExpandEnvironmentVariables($d);` +
		`$ws=New-Object -ComObject WScript.Shell;` +
		`$l=$ws.CreateShortcut((Join-Path $d '幕光匣.lnk'));` +
		`$l.TargetPath='` + strings.ReplaceAll(exe, "'", "''") + `';` +
		`$l.WorkingDirectory='` + strings.ReplaceAll(appDir, "'", "''") + `';` +
		`$l.IconLocation='` + strings.ReplaceAll(exe, "'", "''") + `,0';` +
		`$l.Save();` +
		`foreach($n in @('掌屏.lnk','幕汐.lnk')){ $old=Join-Path $d $n; if(Test-Path -LiteralPath $old){Remove-Item -LiteralPath $old -Force} }`
	cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Run()
}
