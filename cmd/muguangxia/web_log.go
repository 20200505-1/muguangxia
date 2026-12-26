package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
)

// logWebPlay 把网站解析与播放的过程写进 resources/logs/web-play.log。
// 面板上的提示几秒就消失，出问题时只有这个日志能说明到底是取流失败、
// 播放器没起来，还是页面压根没调到 Go 这一侧。
func logWebPlay(format string, args ...any) {
	base, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return
	}
	dir := filepath.Join(base, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "web-play.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().Format("2006-01-02 15:04:05.000"), fmt.Sprintf(format, args...))
}