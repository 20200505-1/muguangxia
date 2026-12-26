package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	mpvplayer "github.com/arixbit/mygo-player"
)

// playbackDiagEnabled reports whether playback telemetry should be sampled.
// It is off unless ZHANGPING_DIAG is set, so release runs write nothing.
func playbackDiagEnabled() bool {
	return os.Getenv("ZHANGPING_DIAG") != ""
}

// startPlaybackDiag samples decoder state every 3s into <resources>/playback-diag.log
// so a stutter can be told apart: dropped frames, empty cache, or a stalled clock.
func startPlaybackDiag(p *mpvplayer.Player) {
	base := os.Getenv("APPDATA")
	if base == "" {
		return
	}
	path := filepath.Join(base, "zhangping", "playback-diag.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	go func() {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		for {
			time.Sleep(3 * time.Second)
			snap := p.Snapshot()
			st, err := p.Stats()
			if err != nil {
				fmt.Fprintf(f, "%s state=%v stats_err=%v\n", time.Now().Format("15:04:05"), snap.State, err)
				continue
			}
			fmt.Fprintf(f, "%s state=%v pos=%s buf=%s speed=%dKB/s fps=%.1f srcfps=%.1f drop=%d decdrop=%d avsync=%s bitrate=%dkbps hwdec=%s codec=%s %dx%d\n",
				time.Now().Format("15:04:05"), snap.State, snap.Position.Round(time.Millisecond),
				st.CacheDuration.Round(100*time.Millisecond), st.CacheSpeed/1024,
				st.EstimatedFPS, st.VideoFPS, st.DroppedFrames, st.DecoderDrops,
				st.AVSync.Round(10*time.Millisecond), st.VideoBitrate/1000,
				st.HWDec, st.VideoCodec, st.VideoWidth, st.VideoHeight)
		}
	}()
}
