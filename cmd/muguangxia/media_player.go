package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	mpvplayer "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo/ui"
)

// mediaPlayer is the common playback contract between Zhangping's UI and the
// active video engine: mygo-player (libmpv zero-copy Metal on macOS;
// double-buffered ui.Bitmap + D3D11VA on Windows amd64/arm64), with automatic
// fallback to MyGo's built-in system ui.VideoPlayer on other platforms and in
// headless unit tests.
type mediaPlayer interface {
	Play()
	Pause()
	Playing() bool
	Ended() bool
	Ready() bool
	Buffering() bool
	Size() (w, h int)
	Duration() time.Duration
	Position() time.Duration
	Seek(time.Duration)
	Rate() float64
	SetRate(float64)
	Volume() float64
	SetVolume(float64)
	SetMuted(bool)
	Err() error
	Close()
	View(c *ui.Context) ui.Element
}

// mediaTrack describes one video, audio, or subtitle stream exposed by
// track-capable playback engines such as mygo-player.
type mediaTrack struct {
	ID               int64
	Title            string
	Lang             string
	Codec            string
	Width            int
	Height           int
	FPS              float64
	Channels         int
	SampleRate       int
	Selected         bool
	Default          bool
	Forced           bool
	External         bool
	ExternalFilename string
}

// trackCapablePlayer is optionally implemented by mediaPlayer backends that
// support live audio track switching, embedded/external subtitles, and hwdec
// introspection.
type trackCapablePlayer interface {
	AudioTracks() []mediaTrack
	SelectAudioTrack(id int64) error
	SubtitleTracks() []mediaTrack
	SubtitleVisible() bool
	SelectSubtitleTrack(id int64) error
	DisableSubtitleTrack() error
	AddSubtitleFile(path string) error
	CurrentHWDec() string
}

// seekableMediaPlayer is optionally implemented by mediaPlayer backends that
// report runtime seekability (for example libmpv's seekable property on live
// catchup vs VOD streams).
type seekableMediaPlayer interface {
	Seekable() bool
}

// bufferedRange is a contiguous span of the timeline that is already in the
// demuxer cache, i.e. it can be played or seeked to without waiting on the
// network (or on the local torrent streamer).
type bufferedRange struct {
	Start time.Duration
	End   time.Duration
}

// bufferedRangesPlayer is optionally implemented by mediaPlayer backends that
// can report which parts of the timeline are already cached.
type bufferedRangesPlayer interface {
	BufferedRanges() []bufferedRange
}

// cacheRangeMediaPlayer is optionally implemented by mediaPlayer backends (such
// as mygo-player / libmpv) that expose contiguous buffered time spans in the
// demuxer cache so the seek bar can render buffered progress.
type cacheRangeMediaPlayer interface {
	CachedRanges() []mpvplayer.CacheRange
}

// advancedMediaPlayer is optionally implemented by mediaPlayer backends (such
// as mygo-player / libmpv) that expose loop control, typed subtitle/video
// fine-tuning, arbitrary property getters/setters, and video track metadata.
type advancedMediaPlayer interface {
	SetLoop(loop bool) error
	SetSubtitleDelay(d time.Duration) error
	SetSubtitleScale(scale float64) error
	SetSubtitlePos(pos int) error
	SetVideoRotate(deg int) error
	SetPanscan(v float64) error
	SetPropertyString(name, value string) error
	GetPropertyString(name string) (string, error)
	VideoTracks() []mediaTrack
}

func mpvBackendSupported() bool {
	return mpvBackendSupportedFor(runtime.GOOS, runtime.GOARCH)
}

func mpvBackendSupportedFor(goos, goarch string) bool {
	return goos == "darwin" || (goos == "windows" && (goarch == "amd64" || goarch == "arm64"))
}

// systemMediaPlayer adapts MyGo's built-in *ui.VideoPlayer to mediaPlayer.
type systemMediaPlayer struct {
	p *ui.VideoPlayer
}

func wrapSystemPlayer(p *ui.VideoPlayer) mediaPlayer {
	if p == nil {
		return nil
	}
	return &systemMediaPlayer{p: p}
}

func (s *systemMediaPlayer) Play()                   { s.p.Play() }
func (s *systemMediaPlayer) Pause()                  { s.p.Pause() }
func (s *systemMediaPlayer) Playing() bool           { return s.p.Playing() }
func (s *systemMediaPlayer) Ended() bool             { return s.p.Ended() }
func (s *systemMediaPlayer) Ready() bool             { return s.p.Ready() }
func (s *systemMediaPlayer) Buffering() bool         { return s.p.Buffering() }
func (s *systemMediaPlayer) Size() (int, int)        { return s.p.Size() }
func (s *systemMediaPlayer) Duration() time.Duration { return s.p.Duration() }
func (s *systemMediaPlayer) Position() time.Duration { return s.p.Position() }
func (s *systemMediaPlayer) Seek(d time.Duration)    { s.p.Seek(d) }
func (s *systemMediaPlayer) Rate() float64           { return s.p.Rate() }
func (s *systemMediaPlayer) SetRate(r float64)       { s.p.SetRate(r) }
func (s *systemMediaPlayer) Volume() float64         { return s.p.Volume() }
func (s *systemMediaPlayer) SetVolume(v float64)     { s.p.SetVolume(v) }
func (s *systemMediaPlayer) SetMuted(m bool)         { s.p.SetMuted(m) }
func (s *systemMediaPlayer) Err() error              { return s.p.Err() }
func (s *systemMediaPlayer) Close()                  { s.p.Close() }
func (s *systemMediaPlayer) View(c *ui.Context) ui.Element {
	return ui.Video(c, s.p)
}

// mpvMediaPlayer adapts github.com/arixbit/mygo-player (*mpvplayer.Player) to
// mediaPlayer and trackCapablePlayer.
type mpvMediaPlayer struct {
	p *mpvplayer.Player

	mu     sync.Mutex
	paused bool
	volume float64 // normalized [0, 1]
	rate   float64
	closed bool

	// health 统计 libmpv 的解码错误，供画面数据坏了时自救。
	health *decodeHealth
}

func (m *mpvMediaPlayer) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

func mpvMainPlayerOptions() mpvplayer.Options {
	preventSleep := false
	pauseOnLock := false
	hwdec := mpvplayer.HWDecAutoCopy
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("ZHANGPING_HWDEC"))); v != "" {
		hwdec = mpvplayer.HWDecMode(v)
	}
	// 默认仍是 QualityDefault（mpv 原生 lanczos/hermite）。ZHANGPING_QUALITY
	// 可以切到 fast/balanced/high 对比缩放与降噪档位——Balanced 的下采样
	// 从 hermite 换成 mitchell，低码率片源的细纹会少一些。
	quality := mpvplayer.QualityDefault
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ZHANGPING_QUALITY"))) {
	case "fast":
		quality = mpvplayer.QualityFast
	case "balanced":
		quality = mpvplayer.QualityBalanced
	case "high":
		quality = mpvplayer.QualityHigh
	}
	// Leave HWDec empty so mygo-player chooses its platform-optimal default
	// (HWDecAutoSafe / VideoToolbox on macOS, HWDecAutoCopy / D3D11VA on Windows).
	// Disable mygo-player's built-in power hooks: Zhangping's playbackPower owns
	// display wake assertions (including HLS near-EOF release), and an external
	// pause bypassing mpvMediaPlayer.Pause() would desync Playing() state.
	return mpvplayer.Options{
		Volume:            100,
		PreventSleep:      &preventSleep,
		PauseOnLockScreen: &pauseOnLock,
		HWDec:             hwdec,
		Quality:           quality,
		// Live HLS from third-party relays stalls whenever one segment comes back
		// slower than its nominal duration; keep a few seconds of demuxer cache so
		// a slow segment is absorbed instead of showing up as a freeze.
		ExtraOptions: extraMPVOptions(),
	}
}

// extraMPVOptions 返回主播放器的附加 mpv 选项。ZHANGPING_MPV_LOG 指向一个
// 文件时把 mpv 全量日志写进去，供排查花屏这类解码/渲染问题。
func extraMPVOptions() map[string]string {
	opts := map[string]string{
		"cache":                  "yes",
		"cache-secs":             "8",
		"cache-pause-wait":       "2",
		"demuxer-readahead-secs": "20",
		"demuxer-max-bytes":      "256MiB",
		// 回看缓存留 64 MiB：短距离往回拖不用重新拉流。直播侧靠 cache-secs
		// 压着，不会因为这块变大而增加延迟。
		"demuxer-max-back-bytes": "64MiB",
	}
	if path := strings.TrimSpace(os.Getenv("ZHANGPING_MPV_LOG")); path != "" {
		opts["log-file"] = path
		opts["msg-level"] = "all=v"
	}
	return opts
}

func openMPVPlayer(target string, opts mpvplayer.OpenOptions) (*mpvMediaPlayer, error) {
	popts := mpvMainPlayerOptions()
	health := newDecodeHealth()
	// 只收 error 级日志：画面数据坏掉时 ffmpeg 会在这里吐解码错误，
	// 拿它来触发"跳过损坏片段 / 重新拉流"。
	popts.LogLevel = "error"
	popts.OnLog = health.note
	p, err := mpvplayer.New(popts)
	if err != nil {
		return nil, err
	}
	if err := p.Open(target, opts); err != nil {
		_ = p.Close()
		return nil, err
	}
	if playbackDiagEnabled() {
		startPlaybackDiag(p)
	}
	return &mpvMediaPlayer{
		p:      p,
		paused: opts.Paused,
		volume: 1,
		rate:   1,
		health: health,
	}, nil
}

func (m *mpvMediaPlayer) Play() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.paused = false
	m.mu.Unlock()
	_ = m.p.Play()
}

func (m *mpvMediaPlayer) Pause() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.paused = true
	m.mu.Unlock()
	_ = m.p.Pause()
}

func (m *mpvMediaPlayer) Playing() bool {
	m.mu.Lock()
	closed, paused := m.closed, m.paused
	m.mu.Unlock()
	if closed || paused {
		return false
	}
	snap := m.p.Snapshot()
	return !snap.EOF && snap.Err == nil && snap.State != mpvplayer.StateError
}

func (m *mpvMediaPlayer) Ended() bool {
	snap := m.p.Snapshot()
	return snap.EOF || snap.State == mpvplayer.StateEnded
}

func (m *mpvMediaPlayer) Ready() bool {
	return m.readyForSnapshot(m.p.Snapshot())
}

func (m *mpvMediaPlayer) readyForSnapshot(snap mpvplayer.Snapshot) bool {
	switch snap.State {
	case mpvplayer.StatePlaying, mpvplayer.StatePaused, mpvplayer.StateEnded:
		return true
	case mpvplayer.StateBuffering:
		return snap.VideoWidth > 0 || m.p.FramesRendered() > 0
	default:
		return false
	}
}

// Snapshot clones tracks, chapters and cache ranges. Read it once per
// overlay frame so the clock and geometry also refer to the same sample.
func danmakuPlayback(p mediaPlayer) (w, h int, pos time.Duration, moving, ready bool) {
	if m, ok := p.(*mpvMediaPlayer); ok {
		snap := m.p.Snapshot()
		m.mu.Lock()
		running := !m.closed && !m.paused
		m.mu.Unlock()
		moving = running && !snap.EOF && snap.State == mpvplayer.StatePlaying
		ready = snap.Err == nil && m.readyForSnapshot(snap)
		return snap.VideoWidth, snap.VideoHeight, snap.Position, moving, ready
	}
	if !p.Ready() || p.Err() != nil {
		return
	}
	w, h = p.Size()
	return w, h, p.Position(), p.Playing() && !p.Buffering(), true
}

func (m *mpvMediaPlayer) firstFrameReady() bool {
	if m.p.FramesRendered() > 0 {
		return true
	}
	snap := m.p.Snapshot()
	if snap.VideoWidth > 0 || len(snap.Tracks) == 0 {
		return false
	}
	for _, track := range snap.Tracks {
		if track.Type == mpvplayer.TrackVideo && track.Selected {
			return false
		}
	}
	return true // Audio-only media has no video frame to wait for.
}

func (m *mpvMediaPlayer) Buffering() bool {
	return m.p.Snapshot().State == mpvplayer.StateBuffering
}

func (m *mpvMediaPlayer) Size() (int, int) {
	snap := m.p.Snapshot()
	return snap.VideoWidth, snap.VideoHeight
}

func (m *mpvMediaPlayer) Duration() time.Duration {
	return m.p.Snapshot().Duration
}

func (m *mpvMediaPlayer) Position() time.Duration {
	return m.p.Snapshot().Position
}

func (m *mpvMediaPlayer) Seek(d time.Duration) {
	if d < 0 {
		d = 0
	}
	_ = m.p.Seek(d)
}

func (m *mpvMediaPlayer) Seekable() bool {
	return m.p.Snapshot().Seekable
}

// BufferedRanges reports libmpv's demuxer cache spans so the seek bar can paint
// the part of the timeline that is already downloaded.
func (m *mpvMediaPlayer) BufferedRanges() []bufferedRange {
	if m == nil || m.p == nil {
		return nil
	}
	cached := m.p.Snapshot().CachedRanges
	if len(cached) == 0 {
		return nil
	}
	out := make([]bufferedRange, 0, len(cached))
	for _, r := range cached {
		if r.End <= r.Start {
			continue
		}
		out = append(out, bufferedRange{Start: r.Start, End: r.End})
	}
	return out
}

func (m *mpvMediaPlayer) CachedRanges() []mpvplayer.CacheRange {
	if m == nil || m.p == nil {
		return nil
	}
	return m.p.Snapshot().CachedRanges
}

func (m *mpvMediaPlayer) Rate() float64 {
	m.mu.Lock()
	r := m.rate
	m.mu.Unlock()
	if r <= 0 {
		return 1
	}
	return r
}

func (m *mpvMediaPlayer) SetRate(r float64) {
	if r <= 0 {
		r = 1
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.rate = r
	m.mu.Unlock()
	_ = m.p.SetSpeed(r)
}

func (m *mpvMediaPlayer) Volume() float64 {
	m.mu.Lock()
	v := m.volume
	m.mu.Unlock()
	return v
}

func (m *mpvMediaPlayer) SetVolume(v float64) {
	v = min(max(v, 0), 1)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.volume = v
	m.mu.Unlock()
	_ = m.p.SetVolume(v * 100)
}

func (m *mpvMediaPlayer) SetMuted(muted bool) {
	_ = m.p.SetMuted(muted)
}

func (m *mpvMediaPlayer) Err() error {
	return m.p.Snapshot().Err
}

func (m *mpvMediaPlayer) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.mu.Unlock()
	_ = m.p.Close()
}

func (m *mpvMediaPlayer) View(c *ui.Context) ui.Element {
	return mpvplayer.View(c, m.p)
}

func (m *mpvMediaPlayer) AudioTracks() []mediaTrack {
	return convertMPVTracks(m.p.AudioTracks())
}

func (m *mpvMediaPlayer) SelectAudioTrack(id int64) error {
	return m.p.SelectAudioTrack(id)
}

func (m *mpvMediaPlayer) SubtitleTracks() []mediaTrack {
	return convertMPVTracks(m.p.SubtitleTracks())
}

func (m *mpvMediaPlayer) SubtitleVisible() bool {
	return m.p.Snapshot().SubVisible
}

func (m *mpvMediaPlayer) SelectSubtitleTrack(id int64) error {
	return m.p.SelectSubtitleTrack(id)
}

func (m *mpvMediaPlayer) DisableSubtitleTrack() error {
	return m.p.DisableSubtitleTrack()
}

func (m *mpvMediaPlayer) AddSubtitleFile(path string) error {
	return m.p.AddSubtitleFile(path, mpvplayer.SubtitleSelect)
}

func (m *mpvMediaPlayer) CurrentHWDec() string {
	return m.p.CurrentHWDec()
}

func (m *mpvMediaPlayer) SetLoop(loop bool) error {
	return m.p.SetLoop(loop)
}

func (m *mpvMediaPlayer) SetSubtitleDelay(d time.Duration) error {
	return m.p.SetSubtitleDelay(d)
}

func (m *mpvMediaPlayer) SetSubtitleScale(scale float64) error {
	return m.p.SetSubtitleScale(scale)
}

func (m *mpvMediaPlayer) SetSubtitlePos(pos int) error {
	return m.p.SetSubtitlePos(pos)
}

func (m *mpvMediaPlayer) SetVideoRotate(deg int) error {
	return m.p.SetVideoRotate(deg)
}

func (m *mpvMediaPlayer) SetPanscan(v float64) error {
	return m.p.SetPanscan(v)
}

func (m *mpvMediaPlayer) SetPropertyString(name, value string) error {
	return m.p.SetPropertyString(name, value)
}

func (m *mpvMediaPlayer) GetPropertyString(name string) (string, error) {
	return m.p.GetPropertyString(name)
}

func (m *mpvMediaPlayer) VideoTracks() []mediaTrack {
	return convertMPVTracks(m.p.VideoTracks())
}

var (
	_ mediaPlayer          = (*mpvMediaPlayer)(nil)
	_ trackCapablePlayer   = (*mpvMediaPlayer)(nil)
	_ advancedMediaPlayer  = (*mpvMediaPlayer)(nil)
	_ seekableMediaPlayer  = (*mpvMediaPlayer)(nil)
	_ bufferedRangesPlayer = (*mpvMediaPlayer)(nil)
)

func convertMPVTracks(in []mpvplayer.Track) []mediaTrack {
	if len(in) == 0 {
		return nil
	}
	out := make([]mediaTrack, len(in))
	for i, tr := range in {
		out[i] = mediaTrack{
			ID:               tr.ID,
			Title:            tr.Title,
			Lang:             tr.Lang,
			Codec:            tr.Codec,
			Width:            tr.Width,
			Height:           tr.Height,
			FPS:              tr.FPS,
			Channels:         tr.Channels,
			SampleRate:       tr.SampleRate,
			Selected:         tr.Selected,
			Default:          tr.Default,
			Forced:           tr.Forced,
			External:         tr.External,
			ExternalFilename: tr.ExternalFilename,
		}
	}
	return out
}

// openMediaWithFallback tries mygo-player first on supported platforms, then
// gracefully falls back to the system player when mygo-player is unsupported
// (such as Windows before v0.2).
func openMediaWithFallback(target string, opts mpvplayer.OpenOptions, fallback func(string) (*ui.VideoPlayer, error)) (mediaPlayer, error) {
	mpv, err := openMPVPlayer(target, opts)
	if err == nil {
		return mpv, nil
	}
	if errors.Is(err, errors.ErrUnsupported) {
		vp, ferr := fallback(target)
		if ferr != nil {
			return nil, ferr
		}
		return wrapSystemPlayer(vp), nil
	}
	// If libmpv failed to load in an unpackaged environment for a container the
	// system decoder handles natively, fall back cleanly instead of blocking playback.
	if isSystemContainer(target) {
		if vp, ferr := fallback(target); ferr == nil {
			return wrapSystemPlayer(vp), nil
		}
	}
	return nil, err
}

func isSystemContainer(target string) bool {
	lower := strings.ToLower(strings.TrimSpace(target))
	if i := strings.IndexAny(lower, "?#"); i >= 0 {
		lower = lower[:i]
	}
	for _, ext := range []string{".mp4", ".mov", ".m4v", ".m3u8"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func trackDisplayTitle(t mediaTrack) string {
	if t.External && t.ExternalFilename != "" {
		// Reuse mygo-player's external track title cleanup so libmpv's noisy
		// suffix titles ("srt", "en.srt") and URL query credentials collapse to
		// the clean basename while preserving explicit titles.
		return (mpvplayer.Track{
			ID:               t.ID,
			Title:            t.Title,
			External:         true,
			ExternalFilename: t.ExternalFilename,
		}).DisplayName()
	}
	return strings.TrimSpace(t.Title)
}

func formatAudioTrackLabel(t mediaTrack, idx int) string {
	var parts []string
	lang := displayTrackLang(t.Lang)
	if title := trackDisplayTitle(t); title != "" && !(lang != "" && strings.EqualFold(title, t.Lang)) {
		parts = append(parts, title)
	}
	if lang != "" && (len(parts) == 0 || !strings.Contains(strings.ToLower(parts[0]), strings.ToLower(lang))) {
		parts = append(parts, lang)
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("音轨 %d", idx+1))
	}
	codec := formatTrackCodec(t.Codec)
	ch := formatTrackChannels(t.Channels)
	if codec != "" && ch != "" {
		parts = append(parts, codec+" "+ch)
	} else if codec != "" {
		parts = append(parts, codec)
	} else if ch != "" {
		parts = append(parts, ch)
	}
	return strings.Join(parts, " · ")
}

func formatSubtitleTrackLabel(t mediaTrack, idx int) string {
	var parts []string
	lang := displayTrackLang(t.Lang)
	if title := trackDisplayTitle(t); title != "" && !(lang != "" && strings.EqualFold(title, t.Lang)) {
		parts = append(parts, title)
	}
	if lang != "" && (len(parts) == 0 || !strings.Contains(strings.ToLower(parts[0]), strings.ToLower(lang))) {
		parts = append(parts, lang)
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("字幕 %d", idx+1))
	}
	if t.Forced {
		parts = append(parts, "强制")
	}
	if codec := formatTrackCodec(t.Codec); codec != "" {
		parts = append(parts, codec)
	}
	if t.External {
		parts = append(parts, "外挂")
	}
	return strings.Join(parts, " · ")
}

func displayTrackLang(code string) string {
	c := strings.ToLower(strings.TrimSpace(code))
	switch c {
	case "", "und", "unk", "mis", "zxx", "mul":
		return ""
	case "zh", "zho", "chi", "zh-cn", "zh-hans", "chs", "sc", "cmn":
		return "中文"
	case "zh-tw", "zh-hk", "zh-hant", "cht", "tc":
		return "繁体中文"
	case "yue", "cantonese":
		return "粤语"
	}
	base := c
	if i := strings.IndexAny(base, "-_"); i > 0 {
		base = base[:i]
	}
	switch base {
	case "en", "eng":
		return "English"
	case "ja", "jpn":
		return "日语"
	case "ko", "kor":
		return "韩语"
	case "fr", "fra", "fre":
		return "法语"
	case "de", "deu", "ger":
		return "德语"
	case "es", "spa":
		return "西班牙语"
	case "ru", "rus":
		return "俄语"
	case "yue":
		return "粤语"
	case "zh", "zho", "chi", "cmn":
		return "中文"
	default:
		return mpvplayer.LanguageName(code)
	}
}

func formatTrackCodec(codec string) string {
	c := strings.ToLower(strings.TrimSpace(codec))
	switch c {
	case "":
		return ""
	case "eac3":
		return "E-AC-3"
	case "ac3":
		return "AC-3"
	case "truehd":
		return "TrueHD"
	case "dts":
		return "DTS"
	case "aac":
		return "AAC"
	case "flac":
		return "FLAC"
	case "opus":
		return "Opus"
	case "subrip":
		return "SRT"
	case "hdmv_pgs_subtitle":
		return "PGS"
	case "webvtt":
		return "VTT"
	default:
		return strings.ToUpper(c)
	}
}

func formatTrackChannels(ch int) string {
	switch ch {
	case 1:
		return "1.0"
	case 2:
		return "2.0"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	default:
		if ch > 0 {
			return fmt.Sprintf("%dch", ch)
		}
		return ""
	}
}
