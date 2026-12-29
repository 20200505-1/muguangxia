package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"zhangping/internal/catalog"
	"zhangping/internal/config"
	"zhangping/internal/library"
	"github.com/egoist/mygo/ui"
)

const (
	historyLimit    = 200
	historySaveGap  = 15 * time.Second
	historyEndSlack = 5 // seconds from the end that count as watched
)

// historyEntry is where the viewer stopped in a title. It names the site and
// the episode, never the media address, which expires: resuming asks the
// site again.
type historyEntry struct {
	Name       string    `json:"name"`
	Pic        string    `json:"pic,omitempty"`
	ConfigURL  string    `json:"config_url"`
	EntryKey   string    `json:"entry_key"`
	SiteKey    string    `json:"site_key"`
	Kind       string    `json:"kind,omitempty"`
	NASShare   string    `json:"nas_share,omitempty"`  // share name, with the server address in Line
	MediaUser  string    `json:"media_user,omitempty"` // Emby/Jellyfin user id the entry was recorded under
	Origin     string    `json:"origin,omitempty"`
	VideoID    string    `json:"video_id"`
	Line       string    `json:"line"`
	Episode    string    `json:"episode"`
	Stream     string    `json:"stream,omitempty"` // 磁力链接，网站条目边下边播用
	Position   float64   `json:"position"`         // seconds
	Duration   float64   `json:"duration"`
	Updated    time.Time `json:"updated"`
	HomeHidden bool      `json:"home_hidden,omitempty"`

	LocalPoster    string `json:"local_poster,omitempty"`
	PosterManual   bool   `json:"poster_manual,omitempty"`
	PosterSeriesID int    `json:"poster_series_id,omitempty"`
}

// historyKindNAS marks an entry recorded from a NAS file; historyKindSite
// marks one recorded from a library site; historyKindLocal marks one recorded
// from a local file on disk; historyKindMedia marks one played from a
// user-added Emby or Jellyfin server. Kind is the only type check: a site
// whose key happens to be "nas", "local", or "media" must never be mistaken
// for one. Media entries store the server's stable history key (its own
// server id, else its address) in SiteKey, the item id in VideoID, and the
// signed-in user id in MediaUser, never the access token or a media URL.
// The user id is part of the identity: re-logging in with another account
// must not adopt the previous account's progress.
const (
	historyKindNAS   = "nas"
	historyKindSite  = "site"
	historyKindLocal = "local"
	historyKindMedia = "media"
)

func mediaHistoryKey(serverID, userID, itemID string) string {
	return "media:" + serverID + ":" + userID + ":" + itemID
}

// isNAS reports a SMB share entry. Kind is "nas" for entries written by the
// current player and by the older single-share release. Progress stays in
// this local history; nothing is written back to the share.
func (e historyEntry) isNAS() bool {
	switch e.Kind {
	case historyKindNAS:
		return true
	case historyKindSite, historyKindLocal, historyKindMedia:
		return false
	default:
		return strings.HasPrefix(e.ConfigURL, "smb://")
	}
}

func (e historyEntry) isLocal() bool {
	return e.Kind == historyKindLocal
}

func (e historyEntry) isMedia() bool {
	return e.Kind == historyKindMedia
}

func localHistoryKey(path string) string {
	clean := filepath.Clean(path)
	if clean == "" || clean == "." {
		return ""
	}
	return "local:" + clean
}

func localHistoryOrigin(path string) string {
	dir := filepath.Base(filepath.Dir(filepath.Clean(path)))
	if dir == "" || dir == "." || dir == string(filepath.Separator) {
		return "本地视频"
	}
	return "本地 · " + dir
}

// dedupKey identifies a site title by normalized name, or a local file by its
// cleaned path so distinct local files never collide with each other or with
// online titles.
func (e historyEntry) dedupKey() string {
	if e.isLocal() && e.VideoID != "" {
		return localHistoryKey(e.VideoID)
	}
	if e.isMedia() && e.SiteKey != "" && e.VideoID != "" {
		return mediaHistoryKey(e.SiteKey, e.MediaUser, e.VideoID)
	}
	if e.isNAS() && e.VideoID != "" {
		server := e.SiteKey
		if server == "" || server == historyKindNAS {
			server = e.ConfigURL
		}
		return smbHistoryKey(server, e.VideoID)
	}
	return titleKey(e.Name)
}

func (e historyEntry) finished() bool {
	return e.Duration > 0 && e.Position >= e.Duration-historyEndSlack
}

// progress is the row's second line: the episode and how far it was watched.
func (e historyEntry) progress() string {
	if e.isLocal() && e.Episode == "" {
		if e.finished() {
			return "已看完"
		}
		at := playerClock(time.Duration(e.Position * float64(time.Second)))
		if e.Duration <= 0 {
			return "看到 " + at
		}
		return fmt.Sprintf("看到 %s / %s", at, playerClock(time.Duration(e.Duration*float64(time.Second))))
	}
	episode := e.Episode
	if episode == "" {
		episode = "正片"
	}
	if e.finished() {
		return episode + " · 已看完"
	}
	at := playerClock(time.Duration(e.Position * float64(time.Second)))
	if e.Duration <= 0 {
		return episode + " · 看到 " + at
	}
	return fmt.Sprintf("%s · 看到 %s / %s", episode, at, playerClock(time.Duration(e.Duration*float64(time.Second))))
}

type historyListRow struct {
	heading string
	key     string
	label   string
	entry   int
}

// historyStore keeps the newest entry of each title first. An empty path
// keeps the history in memory only.
type historyStore struct {
	entries      []historyEntry
	path         string
	readErr      error
	dirty        bool
	noted        time.Time
	saved        time.Time
	list         ui.ListState
	byTitle      map[string]int
	byTitleHead  *historyEntry
	byTitleLen   int
	rowsCache    []historyListRow
	rowsHead     *historyEntry
	rowsLen      int
	rowsDayStart time.Time
	rowsGen      uint64
	rowsQuery    string
	// query 是历史页自己那只搜索栏的词。不跟 a.browser.query 共用：那个是片库
	// 搜索的全局词，共用的话在历史页敲完切回首页，首页搜索栏会莫名带着这个词。
	query string
}

func (h *historyStore) findByTitle(name string) (historyEntry, bool) {
	key := titleKey(name)
	if key == "" || len(h.entries) == 0 {
		return historyEntry{}, false
	}
	head := &h.entries[0]
	if h.byTitle == nil || h.byTitleLen != len(h.entries) || h.byTitleHead != head {
		h.rebuildTitleIndex()
	}
	if idx, ok := h.byTitle[key]; ok && idx < len(h.entries) {
		e := h.entries[idx]
		if !e.isNAS() && !e.isLocal() && !e.isMedia() && titleKey(e.Name) == key {
			return e, true
		}
		h.rebuildTitleIndex()
		if idx, ok := h.byTitle[key]; ok && idx < len(h.entries) {
			return h.entries[idx], true
		}
	}
	return historyEntry{}, false
}

func (h *historyStore) findLocalByPath(path string) (historyEntry, bool) {
	key := localHistoryKey(path)
	if key == "" {
		return historyEntry{}, false
	}
	for _, e := range h.entries {
		if e.isLocal() && e.dedupKey() == key {
			return e, true
		}
	}
	return historyEntry{}, false
}

func (h *historyStore) rebuildTitleIndex() {
	idx := make(map[string]int, len(h.entries))
	for i, e := range h.entries {
		if e.isNAS() || e.isLocal() || e.isMedia() {
			continue
		}
		k := titleKey(e.Name)
		if _, exists := idx[k]; !exists {
			idx[k] = i
		}
	}
	h.byTitle = idx
	h.byTitleLen = len(h.entries)
	if len(h.entries) > 0 {
		h.byTitleHead = &h.entries[0]
	} else {
		h.byTitleHead = nil
	}
}

// listRows builds the grouped history rows, skipping entries the visible
// predicate rejects (media entries of accounts that are not currently
// saved). gen must change whenever the predicate's answers may change.
func (h *historyStore) listRows(now time.Time, visible func(historyEntry) bool, gen uint64, query string) []historyListRow {
	localNow := now.Local()
	dayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, localNow.Location())
	var head *historyEntry
	if len(h.entries) > 0 {
		head = &h.entries[0]
	}
	if h.rowsHead == head && h.rowsLen == len(h.entries) && h.rowsDayStart.Equal(dayStart) && h.rowsGen == gen && h.rowsQuery == query && h.rowsCache != nil {
		return h.rowsCache
	}
	dayEnd := dayStart.AddDate(0, 0, 1)
	rows := make([]historyListRow, 0, len(h.entries)+2)
	heading := ""
	needle := strings.ToLower(strings.TrimSpace(query))
	for i, e := range h.entries {
		if visible != nil && !visible(e) {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(e.Name), needle) {
			continue
		}
		group := "更早"
		if !e.Updated.Before(dayStart) && e.Updated.Before(dayEnd) {
			group = "今天"
		}
		if group != heading {
			heading = group
			rows = append(rows, historyListRow{heading: heading, key: "heading-" + heading, label: heading, entry: -1})
		}
		rows = append(rows, historyListRow{key: e.dedupKey(), label: e.Name, entry: i})
	}
	h.rowsCache = rows
	h.rowsHead = head
	h.rowsLen = len(h.entries)
	h.rowsDayStart = dayStart
	h.rowsGen = gen
	h.rowsQuery = query
	return rows
}

// note records an entry, replacing the one with the same dedup key.
func (h *historyStore) note(e historyEntry) {
	key := e.dedupKey()
	kept := h.entries[:0:0]
	for _, old := range h.entries {
		if old.dedupKey() != key {
			kept = append(kept, old)
		} else {
			e.HomeHidden = old.HomeHidden
			if e.isLocal() && e.LocalPoster == "" {
				e.LocalPoster, e.PosterManual = old.LocalPoster, old.PosterManual
				e.PosterSeriesID = old.PosterSeriesID
			}
			if e.isNAS() && e.Pic == "" {
				e.Pic = old.Pic
			}
		}
	}
	h.entries = append([]historyEntry{e}, kept...)
	if len(h.entries) > historyLimit {
		h.entries = h.entries[:historyLimit]
	}
	h.byTitle, h.rowsCache = nil, nil
	h.dirty = true
}

func (h *historyStore) remove(i int) (historyEntry, bool) {
	if i < 0 || i >= len(h.entries) {
		return historyEntry{}, false
	}
	removed := h.entries[i]
	h.entries = append(h.entries[:i:i], h.entries[i+1:]...)
	h.byTitle, h.rowsCache = nil, nil
	h.dirty = true
	return removed, true
}

func (h *historyStore) restore(i int, e historyEntry) {
	key := e.dedupKey()
	for _, existing := range h.entries {
		if existing.dedupKey() == key {
			return
		}
	}
	if i < 0 {
		i = 0
	}
	if i > len(h.entries) {
		i = len(h.entries)
	}
	out := make([]historyEntry, 0, len(h.entries)+1)
	out = append(out, h.entries[:i]...)
	out = append(out, e)
	out = append(out, h.entries[i:]...)
	h.entries = out
	h.byTitle, h.rowsCache = nil, nil
	h.dirty = true
}

func (h *historyStore) flush() error {
	if !h.dirty || h.path == "" {
		return nil
	}
	if h.readErr != nil {
		// Preserve the original file if startup could not load it.
		return h.readErr
	}
	if err := writeJSONFile(h.path, h.entries); err != nil {
		return err
	}
	h.dirty = false
	return nil
}

func readHistory(path string) ([]historyEntry, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []historyEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("读取播放历史：%w", err)
	}
	return entries, nil
}

// restoreHistory reads the history kept beside the saved source.
func (a *app) restoreHistory() {
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	a.history.path = filepath.Join(filepath.Dir(sourcePath), "history.json")
	entries, err := readHistory(a.history.path)
	a.history.readErr = err
	if err != nil {
		a.status = err.Error()
		return
	}
	a.history.entries = entries
}

func (a *app) flushHistory() {
	if err := a.history.flush(); err != nil && !a.closed {
		a.status = "保存播放历史失败：" + err.Error()
	}
	a.history.saved = a.history.noted
}

func (a *app) localResumePosition(path string) time.Duration {
	e, ok := a.history.findLocalByPath(path)
	if !ok || e.finished() || e.Position <= 0 {
		return 0
	}
	return time.Duration(e.Position * float64(time.Second))
}

// recordHistory notes once a second where the episode or local file on show
// is, and writes it to disk now and then; leaving the player writes it too.
func (a *app) recordHistory(p mediaPlayer, now time.Time) {
	if now.Sub(a.history.noted) < time.Second {
		return
	}
	position, duration := p.Position().Seconds(), p.Duration().Seconds()
	if p.Ended() && duration > 0 {
		position = duration
	}
	switch {
	case a.playingWeb && a.playingWebPage != "":
		// 内嵌网站里播放的线路：ConfigURL 是详情页，恢复时重新打开它。
		a.history.noted = now
		a.history.note(historyEntry{
			Name:      a.playingName,
			Pic:       a.playingWebPic,
			Kind:      historyKindWeb,
			ConfigURL: a.playingWebPage,
			Origin:    a.playingWebSite,
			VideoID:   a.playingWebPage,
			Line:      a.playingWebLine,
			Episode:   a.playingWebEpisode,
			Stream:    a.playingWebStream,
			Position:  position,
			Duration:  duration,
			Updated:   now,
		})
	case a.hasEpisodes() && a.playingEpisode != "":
		t := a.title
		a.history.noted = now
		a.history.note(historyEntry{
			Name:      t.name,
			Pic:       t.detail.Pic,
			ConfigURL: configURL(t.item.Entry),
			EntryKey:  entryKey(t.item.Entry),
			SiteKey:   t.item.Entry.Site.Key,
			Kind:      historyKindSite,
			Origin:    t.item.Entry.Label(),
			VideoID:   string(t.item.Video.ID),
			Line:      a.playingSource,
			Episode:   a.playingEpisode,
			Position:  position,
			Duration:  duration,
			Updated:   now,
		})
	case a.playingMedia && a.playingMediaItem != "":
		a.noteMediaPlayback(position, duration, now)
	case a.playingSMB && a.playingSMBPath != "":
		// A failed automatic switch leaves the old player running. Keep its
		// completion until playback actually moves back before the skip point.
		if completedFrom := a.smbPlayback.completedFrom; completedFrom > 0 {
			if time.Duration(position*float64(time.Second))+time.Second >= completedFrom {
				return
			}
			a.smbPlayback.completedFrom = 0
		}
		a.noteSMBPlayback(position, duration, now)
	case a.playingFile && a.playingFilePath != "":
		a.history.noted = now
		poster, seriesID := a.takePendingLocalPoster()
		a.history.note(historyEntry{
			Name:           a.playingName,
			Kind:           historyKindLocal,
			Origin:         localHistoryOrigin(a.playingFilePath),
			VideoID:        a.playingFilePath,
			Position:       position,
			Duration:       duration,
			Updated:        now,
			LocalPoster:    poster,
			PosterSeriesID: seriesID,
		})
	default:
		return
	}
	if now.Sub(a.history.saved) >= historySaveGap {
		a.flushHistory()
	}
}

func (a *app) noteSMBPlayback(position, duration float64, now time.Time) {
	a.history.noted = now
	srv, _ := a.smbServer(a.playingSMBServer)
	a.history.note(historyEntry{
		Name:      a.playingSMBName,
		Pic:       a.playingSMBPic,
		ConfigURL: srv.server().URL(),
		SiteKey:   a.playingSMBServer,
		Kind:      historyKindNAS,
		NASShare:  srv.Share,
		Origin:    a.playingSMBOrigin,
		VideoID:   a.playingSMBPath,
		Line:      srv.Address,
		Episode:   a.playingSMBEpisode,
		Position:  position,
		Duration:  duration,
		Updated:   now,
	})
}

func (a *app) noteMediaPlayback(position, duration float64, now time.Time) {
	a.history.noted = now
	a.history.note(historyEntry{
		Name:      a.playingMediaName,
		Pic:       a.playingMediaPic,
		SiteKey:   a.playingMediaServer,
		Kind:      historyKindMedia,
		MediaUser: a.playingMediaUser,
		Origin:    a.playingMediaOrigin,
		VideoID:   a.playingMediaItem,
		Episode:   a.playingMediaEpisode,
		Position:  position,
		Duration:  duration,
		Updated:   now,
	})
}

func (a *app) recordLocalCompletion(p mediaPlayer) {
	if !a.playingFile || a.playingFilePath == "" || p == nil || p.Duration() <= 0 {
		return
	}
	now := time.Now()
	dur := p.Duration().Seconds()
	poster, seriesID := a.takePendingLocalPoster()
	a.history.note(historyEntry{
		Name:           a.playingName,
		Kind:           historyKindLocal,
		Origin:         localHistoryOrigin(a.playingFilePath),
		VideoID:        a.playingFilePath,
		Position:       dur,
		Duration:       dur,
		Updated:        now,
		LocalPoster:    poster,
		PosterSeriesID: seriesID,
	})
	a.history.noted = now
	a.flushHistory()
}

func configURL(entry library.Entry) string {
	if entry.Config == nil {
		return ""
	}
	return entry.Config.URL
}

func entryKey(entry library.Entry) string {
	if entry.Config == nil {
		return ""
	}
	return entry.Key()
}

// localFileCheckTTL bounds how often a local history entry stats its file.
// Rows and continue-watching cards ask every frame, and a file on a
// disconnected drive or network volume can make each stat slow.
const localFileCheckTTL = 5 * time.Second

type localFileCheck struct {
	ok bool
	at time.Time
}

func checkLocalFile(path string) localFileCheck {
	info, err := os.Stat(path)
	return localFileCheck{ok: err == nil && !info.IsDir(), at: time.Now()}
}

func (a *app) cacheLocalFileCheck(path string, check localFileCheck) {
	if a.localFileChecks == nil {
		a.localFileChecks = make(map[string]localFileCheck)
	}
	a.localFileChecks[path] = check
}

// The first frame must not wait for a sleeping drive or a disconnected mount.
// Keep the previous answer during refresh. A click still rechecks the file.
func (a *app) resumeAvailability(e historyEntry) (available, checking bool) {
	if !e.isLocal() || e.VideoID == "" {
		return a.historyAvailable(e), false
	}
	path := e.VideoID
	last, known := a.localFileChecks[path]
	if known && time.Since(last.at) < localFileCheckTTL {
		return last.ok, false
	}
	if a.homeResumeCheck == path && a.running(jobResumeFile) {
		return last.ok, !known
	}
	a.homeResumeCheck = path
	save := func(check localFileCheck) {
		// A history row or an explicit resume may have checked it since.
		if a.localFileChecks[path] == last {
			a.cacheLocalFileCheck(path, check)
		}
	}
	a.run(jobResumeFile, "", func(context.Context) (jobResult, error) {
		check := checkLocalFile(path)
		return jobResult{apply: func() { save(check) }}, nil
	}, func(error) { save(localFileCheck{at: time.Now()}) })
	current, known := a.localFileChecks[path]
	return current.ok, !known
}

// historyAvailable reports whether the entry's source or local file is still available.
func (a *app) historyAvailable(e historyEntry) bool {
	if e.isNAS() {
		_, ok := a.smbServerForHistory(e)
		return ok
	}
	if e.isLocal() {
		if e.VideoID == "" {
			return false
		}
		if c, ok := a.localFileChecks[e.VideoID]; ok && time.Since(c.at) < localFileCheckTTL {
			return c.ok
		}
		check := checkLocalFile(e.VideoID)
		a.cacheLocalFileCheck(e.VideoID, check)
		return check.ok
	}
	if e.isMedia() {
		_, ok := a.mediaServerForHistory(e)
		return ok
	}
	if e.Kind == historyKindWeb {
		// 网站条目指向的是外部站点，能不能播取决于站点本身，幕光匣这边没有
		// 片源配置可以核对，只要记下了详情页地址就一直允许续播。
		return strings.TrimSpace(e.ConfigURL) != ""
	}
	return a.configAvailable(e.ConfigURL)
}

func (a *app) configAvailable(raw string) bool {
	root := a.library.root
	if root == nil || raw == "" {
		return false
	}
	if root.URL == raw || a.library.cached[raw] != nil {
		return true
	}
	for _, line := range root.Lines {
		if line.URL == raw {
			return true
		}
	}
	return false
}

// findEntry locates the entry's site in its configuration: the same site as
// recorded, or after a refresh changed its address, the one with its key.
func findEntry(doc *config.Config, e historyEntry) (library.Entry, bool) {
	return findSite(doc, e.EntryKey, e.SiteKey)
}

func findSite(doc *config.Config, entryKey, siteKey string) (library.Entry, bool) {
	var byKey *library.Entry
	for _, site := range doc.Sites {
		entry := library.Entry{Site: site, Config: doc, Line: doc.Line}
		if entry.Key() == entryKey {
			return entry, true
		}
		if byKey == nil && site.Key == siteKey {
			byKey = &entry
		}
	}
	if byKey != nil {
		return *byKey, true
	}
	return library.Entry{}, false
}

// resumePoint is where to continue: the recorded episode at its position,
// or the one after it when that episode was watched to the end.
func resumePoint(detail catalog.Detail, e historyEntry) (line int, episode catalog.Episode, at time.Duration, ok bool) {
	return followingResumePoint(detail, e, true)
}

// resume plays an entry from where it stopped, straight into the player.
func (a *app) resume(e historyEntry) {
	if e.Kind == historyKindWeb {
		a.openHistoryDetail(e)
		return
	}
	if e.isNAS() {
		a.resumeSMB(e)
		return
	}
	if e.isMedia() {
		a.resumeMedia(e)
		return
	}
	if e.isLocal() {
		// A click checks the disk now, not the row's cached answer.
		delete(a.localFileChecks, e.VideoID)
		if !a.historyAvailable(e) {
			a.status = "本地文件不存在或已移动"
			return
		}
		if e.finished() {
			if files, idx := discoverSiblingVideos(e.VideoID); idx >= 0 && idx+1 < len(files) {
				a.openLocalFileAt(files[idx+1], nil, 0, false)
				return
			}
			a.openLocalFileAt(e.VideoID, nil, 0, false)
			return
		}
		at := time.Duration(e.Position * float64(time.Second))
		a.openLocalFileAt(e.VideoID, nil, at, false)
		return
	}
	preferred := a.sourceMemory.entries[titleKey(e.Name)].Preferred
	originalAvailable := a.historyAvailable(e)
	preferSaved := preferred.VideoID != "" && a.configAvailable(preferred.ConfigURL)
	if preferred.ConfigURL == e.ConfigURL && preferred.VideoID == e.VideoID && preferred.Line == e.Line && (preferred.EntryKey == e.EntryKey || preferred.SiteKey == e.SiteKey) {
		preferSaved = false
	}
	if !originalAvailable && (!preferSaved || e.finished()) {
		a.status = "这条记录的片源已移除，重新添加后可继续播放"
		return
	}
	cached := a.library.cached[e.ConfigURL]
	preferredDoc := a.library.cached[preferred.ConfigURL]
	if root := a.library.root; root != nil {
		if root.URL == e.ConfigURL {
			cached = root
		}
		if root.URL == preferred.ConfigURL {
			preferredDoc = root
		}
	}
	assets := strings.TrimSpace(a.browser.assets)
	a.cancelJob(jobTitle)
	deadline := time.Now().Add(routeWalkLimit)
	a.run(jobPlay, "继续播放", func(ctx context.Context) (jobResult, error) {
		// Match the saved episode by name or number, never by another site's
		// list position. A missing episode or failed resolution falls back.
		tryPreferred := func(name string, at time.Duration) (jobResult, bool) {
			if !preferSaved || name == "" {
				return jobResult{}, false
			}
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			doc := preferredDoc
			if doc == nil {
				var err error
				doc, err = config.Read(ctx, preferred.ConfigURL, nil)
				if err != nil {
					return jobResult{}, false
				}
			}
			entry, found := findSite(doc, preferred.EntryKey, preferred.SiteKey)
			if !found {
				return jobResult{}, false
			}
			item := library.Item{Entry: entry, Video: catalog.Video{ID: catalog.ID(preferred.VideoID), Name: e.Name, Pic: e.Pic}}
			session, detail, err := openItem(ctx, item, assets)
			if err != nil {
				return jobResult{}, false
			}
			if titleKey(detail.Name) != titleKey(e.Name) {
				session.Close()
				return jobResult{}, false
			}
			line, episode, ok := rememberedEpisode(detail, preferred.Line, name)
			if !ok {
				session.Close()
				return jobResult{}, false
			}
			from := detail.Sources[line].Name
			fromEp := episode
			play, line, episode, exhausted, err := resolvePlayableLine(ctx, session, a.newResolver(doc.Parsers), detail, line, episode)
			if err != nil {
				session.Close()
				return jobResult{}, false
			}
			t := &titlePage{name: e.Name, pic: e.Pic, item: item, session: session, detail: &detail, line: line, routeNote: noteSwitchedLine(detail, from, line), routeExhausted: exhausted, routeOriginLine: from, routeOriginEpisode: fromEp}
			return a.savedEpisodeResult(t, play, episode, at, deadline), true
		}
		if !e.finished() {
			if result, ok := tryPreferred(e.Episode, time.Duration(e.Position*float64(time.Second))); ok {
				return result, nil
			}
		}
		if !originalAvailable {
			return jobResult{}, fmt.Errorf("上次成功的来源没有对应分集，原播放记录的片源已移除")
		}
		doc := cached
		if doc == nil {
			var err error
			if doc, err = config.Read(ctx, e.ConfigURL, nil); err != nil {
				return jobResult{}, err
			}
		}
		entry, ok := findEntry(doc, e)
		if !ok {
			return jobResult{}, fmt.Errorf("片源里已经没有这个站点")
		}
		item := library.Item{Entry: entry, Video: catalog.Video{ID: catalog.ID(e.VideoID), Name: e.Name, Pic: e.Pic}}
		session, detail, err := openItem(ctx, item, assets)
		if err != nil {
			return jobResult{}, err
		}
		line, episode, at, ok := resumePoint(detail, e)
		if !ok {
			session.Close()
			return jobResult{}, fmt.Errorf("找不到原分集或暂时没有下一集，请打开详情选集")
		}
		if e.finished() {
			if result, ok := tryPreferred(episode.Name, at); ok {
				session.Close()
				return result, nil
			}
		}
		from := detail.Sources[line].Name
		fromEp := episode
		play, line, episode, exhausted, err := resolvePlayableLine(ctx, session, a.newResolver(doc.Parsers), detail, line, episode)
		if err != nil {
			session.Close()
			return jobResult{}, err
		}
		t := &titlePage{name: e.Name, pic: e.Pic, item: item, session: session, detail: &detail, line: line, routeNote: noteSwitchedLine(detail, from, line), routeExhausted: exhausted, routeOriginLine: from, routeOriginEpisode: fromEp}
		return a.savedEpisodeResult(t, play, episode, at, deadline), nil
	}, nil)
}

func (a *app) historyClearButton(c *ui.Context) bool {
	return a.armedDangerButton(c, "clear-history", "清空历史", "确认清空？")
}

// 选择模式下的一条条勾选：key 用 dedupKey，跟行的 Key 一致。
func (a *app) toggleHistoryPick(key string) {
	if a.historySelected == nil {
		a.historySelected = map[string]bool{}
	}
	if a.historySelected[key] {
		delete(a.historySelected, key)
		return
	}
	a.historySelected[key] = true
}

func (a *app) exitHistoryPicking() {
	a.historySelecting = false
	a.historySelected = nil
	a.historyHoldKey = ""
	a.historyHoldFired = false
}

// historyHoldDelay 是"按住不动多久算长按"。跟触摸端的半秒对齐，鼠标按住半秒
// 手指不会有别的意图（拖拽走的是列表滚动，两回事）。
const historyHoldDelay = 500 * time.Millisecond

// trackHistoryHold 在每一行构建时被调：这一行正被按住就起一个一次性定时器，
// 到点了把它勾上并切进多选；松手（这一帧不再是按住状态）就把计时作废。
func (a *app) trackHistoryHold(rowKey string, pressed bool) {
	if pressed {
		if a.historyHoldKey == rowKey {
			return
		}
		a.historyHoldKey = rowKey
		a.historyHoldFired = false
		key := rowKey
		time.AfterFunc(historyHoldDelay, func() { a.fireHistoryHold(key) })
		return
	}
	if a.historyHoldKey == rowKey {
		a.historyHoldKey = ""
	}
}

// fireHistoryHold 到点生效：确认这一条还按着、还没进多选，才切过去。
func (a *app) fireHistoryHold(key string) {
	if a.historyHoldKey != key || a.historySelecting {
		return
	}
	a.historySelecting = true
	if a.historySelected == nil {
		a.historySelected = map[string]bool{}
	}
	a.historySelected[key] = true
	a.historyHoldKey = ""
	a.historyHoldFired = true
	if a.window != nil {
		a.window.Invalidate()
	}
}

func (a *app) historyPickedCount() int {
	return len(a.historySelected)
}

// deletePickedHistory 按选中集合批量删，撤销时按原下标整体插回去。
func (a *app) deletePickedHistory() {
	if len(a.historySelected) == 0 {
		return
	}
	h := &a.history
	snapshot := h.entries
	var kept []historyEntry
	var removed []int
	for i, entry := range snapshot {
		if a.historySelected[entry.dedupKey()] {
			removed = append(removed, i)
		} else {
			kept = append(kept, entry)
		}
	}
	if len(removed) == 0 {
		a.exitHistoryPicking()
		return
	}
	h.entries, h.dirty = kept, true
	h.byTitle, h.rowsCache, h.list = nil, nil, ui.ListState{}
	// 先撒粒子再改数据：粒子的位置取自这些行上一帧的矩形，改完数据就找不到了。
	keys := make([]string, 0, len(removed))
	for _, i := range removed {
		keys = append(keys, snapshot[i].dedupKey())
	}
	a.spawnDebris(keys)
	a.flushHistory()
	a.exitHistoryPicking()
	a.setUndoNotice(fmt.Sprintf("已移除 %d 条记录", len(removed)), "撤销", func() {
		for _, i := range removed {
			h.restore(i, snapshot[i])
		}
		h.list = ui.ListState{}
		a.flushHistory()
	})
}

func (a *app) clearVisibleHistory() {
	h := &a.history
	snapshot := h.entries
	var kept []historyEntry
	var removed []int
	for i, entry := range snapshot {
		if a.mediaEntryCurrent(entry) {
			removed = append(removed, i)
		} else {
			kept = append(kept, entry)
		}
	}
	h.entries, h.dirty = kept, true
	h.byTitle, h.rowsCache, h.list = nil, nil, ui.ListState{}
	keys := make([]string, 0, len(removed))
	for _, i := range removed {
		keys = append(keys, snapshot[i].dedupKey())
	}
	a.spawnDebris(keys)
	a.flushHistory()
	a.setUndoNotice("已清空播放历史", "撤销", func() {
		for _, i := range removed {
			h.restore(i, snapshot[i])
		}
		h.list = ui.ListState{}
		a.flushHistory()
	})
}

func (a *app) historyView(c *ui.Context) {
	h := &a.history
	p := paletteFor(c)
	rows := h.listRows(c.Now(), a.mediaEntryCurrent, a.media.gen, a.history.query)
	if len(rows) == 0 {
		// 有搜索词但一条都没命中，跟「本来就没记录」要分开说，否则用户以为记录被清了。
		if strings.TrimSpace(a.history.query) != "" && len(h.entries) > 0 {
			ui.Column(c).Fill().Children(func() {
				ui.Row(c).FillWidth().Padding(0, scrollGutter, 0, 0).Justify(ui.End).Children(func() {
					a.localPosterSettingsButton(c)
				})
				emptyStateWithAction(c, "没有匹配的记录",
					fmt.Sprintf("历史里没有片名包含「%s」的记录，换个词试试。", strings.TrimSpace(a.history.query)),
					"清除搜索", func() { a.history.query = "" })
			})
			return
		}
		ui.Column(c).Fill().Children(func() {
			ui.Row(c).FillWidth().Padding(0, scrollGutter, 0, 0).Justify(ui.End).Children(func() {
				a.localPosterSettingsButton(c)
			})
			if a.library.root == nil {
				emptyStateWithAction(c, "还没有播放记录", "看过的影片会出现在这里，点一下从上次的进度继续。", "添加片源", a.openImportDialog)
			} else {
				emptyStateWithAction(c, "还没有播放记录", "看过的影片会出现在这里，点一下从上次的进度继续。", "去首页看看", func() {
					a.switchTab(routeHome)
				})
			}
		})
		return
	}
	ui.Column(c).Fill().Gap(12).Children(func() {
		ui.Row(c).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(10).AlignItems(ui.Center).Children(func() {
			hint := "观看记录仅保存在本机"
			if a.historySelecting {
				if n := a.historyPickedCount(); n > 0 {
					hint = fmt.Sprintf("已选 %d 条", n)
				} else {
					hint = "点一下条目选中，可批量移除"
				}
			}
			ui.Text(c, hint).FontSize(listSummaryFontSize).TextColor(p.textMuted).Grow(1).
				ContentTransition(ctMorph)
			a.localPosterSettingsButton(c)
			if a.historySelecting {
				// 「全选」只圈当前列表里看得见的条目：搜索过滤之后，看不见的那些
				// 不该跟着被勾上，否则移除数跟屏幕上的对不上。
				allPicked := true
				visibleCount := 0
				for _, row := range rows {
					if row.entry < 0 || row.entry >= len(h.entries) {
						continue
					}
					visibleCount++
					if !a.historySelected[h.entries[row.entry].dedupKey()] {
						allPicked = false
						break
					}
				}
				if visibleCount == 0 {
					allPicked = false
				}
				if historySelectAllButton(c, allPicked).Clicked() {
					if allPicked {
						a.historySelected = map[string]bool{}
					} else {
						if a.historySelected == nil {
							a.historySelected = map[string]bool{}
						}
						for _, entry := range h.entries {
							if a.mediaEntryCurrent(entry) {
								a.historySelected[entry.dedupKey()] = true
							}
						}
					}
				}
				if n := a.historyPickedCount(); n > 0 {
					if a.armedDangerButton(c, "hist-del-picked", fmt.Sprintf("移除 %d 条", n), "确认移除？") {
						a.deletePickedHistory()
						rows = nil
					}
				} else {
					glassButton(c, "移除所选").Disabled(true)
				}
				if glassButton(c, "完成").Clicked() {
					a.exitHistoryPicking()
				}
			} else {
				if glassButton(c, "选择").Tooltip("多选清理观看记录").Clicked() {
					a.historySelecting = true
					a.historySelected = map[string]bool{}
				}
				if a.historyClearButton(c) {
					a.clearVisibleHistory()
					rows = nil
				}
			}
		})
		if len(rows) == 0 {
			return
		}
		h.list.Key = func(row int) any { return rows[row].key }
		h.list.Label = func(row int) string { return rows[row].label }
		list := ui.List(c, &h.list, len(rows), func(row int) {
			r := rows[row]
			if r.entry < 0 {
				topPad := float32(2)
				if row > 0 {
					topPad = 8
				}
				ui.Text(c, r.heading).Key(r.key).FontSize(13).Bold().TextColor(p.textMuted).Padding(topPad, 0, 2, 0)
				return
			}
			if r.entry < len(h.entries) {
				a.historyRow(c, r.entry, h.entries[r.entry], row)
			}
		})
		list.Grow(1).FillWidth().MinHeight(0).Padding(0, scrollGutter, 0, 0).Gap(2).ScrollbarStyle(appScrollbar)
		// 多选态下点列表空白（记录行之外的任何地方）= 点「完成」：退出多选，
		// 已经勾的不删。记录行自己会消费点击（见 historyRow），所以这里拿到
		// 的只可能是真空白，不会出现"点了一行却退出多选"。
		if a.historySelecting && list.Clicked() {
			a.exitHistoryPicking()
		}
	})
}

// historySelectAllWidth 是全选/取消全选合一按钮的定宽。两段文案宽度不一样，
// 按钮宽度要是跟着文案走，右边「移除」「完成」会每切一次就左右挪一下。
const historySelectAllWidth float32 = 96

// historySelectAllButton 是全选与取消全选合一的那枚键。
//
// 宽度定死，文案走 ContentTransition 的 Morph：「全选」切到「取消全选」时，
// 两个词共有的「全选」二字不消失重排，而是从原位滑到新位（带轻回弹），
// 「取消」二字就地淡入——像 Keynote 的 Magic Move，也像鸿蒙里那种「内容
// 自己在变形」而不是整块换个字符串。切换时按钮外框一动不动，右边那几枚
// 键也不会左右跳。
func historySelectAllButton(c *ui.Context, allPicked bool) ui.Element {
	p := paletteFor(c)
	label := "全选"
	if allPicked {
		label = "取消全选"
	}
	btn := ui.Button(c.Key("hist-select-all"), "").Label(label).Radius(9).
		Width(historySelectAllWidth).Height(32).Padding(0).Center().
		Cursor(ui.CursorPointer).Tooltip("全选当前列表，再点一次取消")
	bg := p.controlBg
	border := p.borderControl
	if btn.Hovered() {
		bg = p.controlHover
		border = ui.RGBA(255, 255, 255, 0.20)
	}
	btn.Background(btn.AnimateColor("hsa-bg", bg, animColor))
	btn.Border(1, btn.AnimateColor("hsa-bd", border, animColor))
	btn.Children(func() {
		ui.Text(c, label).FontSize(13).TextColor(p.text).SingleLine().
			ContentTransition(ctMorph)
	})
	return applyPressPose(btn)
}

func (a *app) historyRow(c *ui.Context, i int, e historyEntry, listRow int) {
	p := paletteFor(c)
	available := a.historyAvailable(e)
	selecting := a.historySelecting
	rowKey := e.dedupKey()
	picked := selecting && a.historySelected[rowKey]
	row := ui.Row(c).Key(rowKey).FillWidth().Padding(8, 14, 8, 12).Gap(14).
		AlignItems(ui.Center)
	if picked {
		// 选中的整行铺一层淡主色，不再加描边——顶栏刚统一成零描边，
		// 列表行再浮一圈橙边就前后不一致了。
		row.Background(row.AnimateColor("hist-pick-bg", p.accentSoft, animColor)).Radius(12)
	} else {
		// 列表行不用卡片那套（材质 + 1px 描边 + hover 抬升）：三行一起看就是
		// 三个框。平时全透明，只有指针压上去才浮一层浅底，行本身不动。
		rowBg := ui.Transparent
		if row.Hovered() {
			rowBg = p.surfaceHover
		}
		row.Background(row.AnimateColor("hist-row-bg", rowBg, animColor)).Radius(10)
	}
	row.Children(func() {
		// 选择模式：行首一枚勾选圈，点上色是主色实心，没点是一圈细描边。
		if selecting {
			mark := ui.Row(c).Size(20, 20).Radius(10).AlignItems(ui.Center).Justify(ui.Center).
				Transition(transMicroBadge)
			if picked {
				mark.Background(p.accent)
				mark.DrawOver(iconPaintAuto(iconFailureCheck, p.accentText))
			} else {
				mark.Background(mark.AnimateColor("hist-mark-bg", p.surfaceSubtle, animColor)).
					Border(1.5, mark.AnimateColor("hist-mark-bd", p.textFaint, animColor))
			}
			mark.Cursor(ui.CursorPointer)
			if mark.Clicked() {
				a.toggleHistoryPick(rowKey)
			}
		}
		mainArea := ui.Row(c).Grow(1).MinWidth(0).Gap(14).AlignItems(ui.Center)
		if available || selecting {
			mainArea.Cursor(ui.CursorPointer)
		}
		// 按住一行不动半秒就进多选：鼠标不用先去找右上角那个「选择」。
		// 只在没进多选时认，多选态里再按就是普通勾选。片源已经没了的记录
		// 也认长按——那种记录本来就是删掉的对象，偏偏点不动。
		if !selecting {
			a.trackHistoryHold(rowKey, mainArea.Pressed() || row.Pressed())
		}
		mainArea.Children(func() {
			poster := a.historyPoster(c, e)
			posterBox := ui.Box(c).Size(48, 48).Radius(24).Clip().Background(p.surfaceInner)
			posterBox.Children(func() {
				if poster == nil {
					// 没有封面时别再留一个纯黑的洞：浅底 + 一枚淡播放符号，
					// 三行并排时底色统一，不会一眼就看出哪条缺图。
					ui.Row(c).Fill().AlignItems(ui.Center).Justify(ui.Center).Children(func() {
						ui.Icon(c, iconPlay).Size(15, 15).TextColor(p.textFaint).PassThrough()
					})
					return
				}
				applyPosterImage(c, posterBox, poster)
			})
			// 三段式：48 圆封面 + 主标题 + 一行副标题。原来竖版海报下面堆了
			// 进度文字、进度条、来源三段，一行里四种字号，看着比内容还重。
			// 现在把集数、进度、来源压进同一行副标题，百分比跟在后面。
			ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
				ui.Text(c, e.Name).FontSize(14).Bold().TextColor(p.text).SingleLine()
				origin := e.Origin
				subColor := p.textMuted
				if !available {
					switch {
					case e.isLocal():
						origin = "文件已移除"
					case e.isMedia():
						origin = "服务器已移除"
					case e.isNAS():
						origin = "SMB 已移除"
					default:
						origin = "片源已移除"
					}
					subColor = p.warning
				}
				sub := e.progress()
				if e.Duration > 0 && !e.finished() {
					sub += fmt.Sprintf(" · %.0f%%", max(0, min(e.Position/e.Duration, 1))*100)
				}
				if origin != "" {
					sub += " · " + origin
				}
				ui.Text(c, sub).FontSize(12).TextColor(subColor).SingleLine()
			})
		})
		if selecting {
			// 选择模式下整行都是勾选区，点了就切换，不再触发播放。
			if mainArea.Clicked() {
				if a.historyHoldFired {
					// 这一下是长按松手带出来的，长按已经把它勾上了，别再切回去。
					a.historyHoldFired = false
				} else {
					a.toggleHistoryPick(rowKey)
				}
			}
		} else if available && mainArea.Clicked() {
			a.resume(e)
		}
		ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
			if selecting {
				return
			}
			if available && e.isLocal() && glassButton(c, "匹配封面").Height(34).Padding(0, 10).FontSize(12.5).Label("匹配封面 "+e.Name).Clicked() {
				a.openLocalPosterDialog(e)
			}
			switch {
			case !available && (e.isMedia() || e.isNAS()):
				if glassButton(c, "添加服务器").Height(34).Padding(0, 14).FontSize(12.5).Label("添加服务器以恢复 " + e.Name).Clicked() {
					a.switchTab(routeSources)
					a.sourcesTab = 2
					if e.isNAS() {
						a.openAddSMB("")
					} else {
						a.openAddMediaServer("")
					}
				}
			case available:
				// 右侧这组动作改成纯图标：播放和移除同一尺寸、同一套浅底，
				// 平时安安静静，指着谁谁才亮起来。整行点击本来就是继续播放，
				// 这个键只是把动作说明白，不用再抢一块橙色。
				resumeBtn := ui.ButtonBase(c.Key("hist-resume-"+e.dedupKey())).Size(30, 30).Radius(9).Center().
					Cursor(ui.CursorPointer).Label("继续播放 " + e.Name).Tooltip("从上次的进度继续")
				bg := ui.Transparent
				fg := p.textMuted
				if resumeBtn.Hovered() {
					bg, fg = p.accentSoft, p.accent
				}
				resumeBtn.Background(resumeBtn.AnimateColor("hres-bg", bg, animColor))
				applyPressPose(resumeBtn)
				resumeBtn.DrawOver(iconPaintAuto(iconPlay, resumeBtn.AnimateColor("hres-fg", fg, animColor)))
				if resumeBtn.Clicked() {
					a.resume(e)
				}
			case !e.isLocal() && a.library.root != nil:
				if glassButton(c, "搜片库").Height(34).Padding(0, 14).FontSize(12.5).Label("搜片库 " + e.Name).Clicked() {
					a.openTitle(e.Name, e.Pic, nil)
				}
			case !e.isLocal():
				if glassButton(c, "添加片源").Height(34).Padding(0, 14).FontSize(12.5).Label("添加片源以恢复 " + e.Name).Clicked() {
					a.openImportDialog()
				}
			}
			removeBtn := ui.ButtonBase(c.Key("hist-remove-"+e.dedupKey())).Size(30, 30).Radius(9).Center().
				Cursor(ui.CursorPointer).Label("移除 " + e.Name).Tooltip("移除记录")
			rmBg := ui.Transparent
			rmFg := p.textFaint
			if removeBtn.Hovered() {
				rmBg = p.surfaceHover
				rmFg = p.text
			}
			removeBtn.Background(removeBtn.AnimateColor("hrm-bg", rmBg, animColor))
			applyPressPose(removeBtn)
			removeBtn.DrawOver(iconPaintAuto(iconClose, removeBtn.AnimateColor("hrm-fg", rmFg, animColor)))
			if removeBtn.Clicked() {
				idx := i
				a.spawnDebris([]string{e.dedupKey()})
				if removed, ok := a.history.remove(idx); ok {
					a.flushHistory()
					a.setUndoNotice("已移除「"+removed.Name+"」", "撤销", func() {
						a.history.restore(idx, removed)
						a.flushHistory()
					})
				}
			}
		})
	})
	// 多选态下整行都算"点在记录上"：行左右的 padding、行与行之间的缝，不该
	// 被当成点了空白而退出多选。这里只消费点击，勾选仍然归 mainArea。
	if selecting {
		row.Clicked()
	}
	// 记下这一行的窗口矩形与配色，删除时按它撒粒子（颜色取这一行海报的主色）。
	a.debrisTint = p.accent
	a.noteHistoryRow(rowKey, row, e.Pic)
	// 导览（P3）：一行就是一块焦点位置，确认键沿用整行点击这件事——
	// 多选态里切换勾选，否则继续播放。
	act := func() {
		if selecting {
			a.toggleHistoryPick(rowKey)
			return
		}
		if available {
			a.resume(e)
		}
	}
	a.focusStop("hist:"+rowKey, "main", row, 12, act, func() {
		a.history.list.ScrollIntoView(listRow)
	})
}
