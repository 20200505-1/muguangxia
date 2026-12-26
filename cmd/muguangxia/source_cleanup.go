package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// 失效站点清理：健康表（source_health.go）只负责「临时隐藏 30 分钟」，
// 关掉软件再打开，同一个死站还会被重新扫一遍、重新测速一遍。
// 这里单独记一份「失败次数 + 清理名单」：
//   - 每次被判失效就累加一次；站点恢复成可用就清零；
//   - 手动「清理失效站点」把当前仍失效的全部移进清理名单；
//   - 自动清理在失败次数达到阈值时把站点移进名单，每 6 小时最多跑一次；
//   - 清理只影响幕光匣自己（片源配置是远端拉下来的脚本，改不了也不敢改），
//     被清理的站点从此不参与搜索、不进站点列表、不参与测速，随时可撤销。
const (
	siteCleanupFileName  = "source-cleanup.json"
	// 连抓 3 次都失败才自动移出：站点偶发抖动、本机断网、DNS 抽风都会让单次
	// 探测失败，而自动清理是真删列表项，错杀的代价比漏杀大得多。手动按钮
	// 仍是失败 1 次就能清——人按下按钮时已经自己做过判断。
	siteCleanupAutoFails = 3
	siteCleanupAutoEvery = 6 * time.Hour
	siteCleanupLimit     = 512
	siteCleanupUndoDepth = 8
)

type siteFailureRecord struct {
	Fails int       `json:"fails"`
	Last  time.Time `json:"last"`
}

type siteCleanupRecord struct {
	Key  string    `json:"key"`
	At   time.Time `json:"at"`
	Auto bool      `json:"auto"`
}

type siteCleanupState struct {
	Auto      bool                         `json:"auto"`
	CheckedAt time.Time                    `json:"checked_at"`
	Failures  map[string]siteFailureRecord `json:"failures,omitempty"`
	Cleaned   []siteCleanupRecord          `json:"cleaned,omitempty"`
}

type siteCleanupStore struct {
	path    string
	state   siteCleanupState
	cleaned map[string]bool
	// undo 是「撤销」用的批记录：一次清理算一批，按批回滚。
	undo [][]siteCleanupRecord
	mu   sync.Mutex
}

func (a *app) restoreSiteCleanup() {
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	s := &a.siteCleanup
	s.path = filepath.Join(filepath.Dir(sourcePath), siteCleanupFileName)
	if _, statErr := os.Stat(s.path); os.IsNotExist(statErr) {
		// 第一次运行：默认开着自动清理，等真检测到失效站点才动手。
		s.state.Auto = true
		return
	}
	state, err := readJSONFile[siteCleanupState](s.path, "读取失效站点清理记录")
	if err != nil {
		a.status = err.Error()
		s.state.Auto = true
		return
	}
	if state.Failures == nil {
		state.Failures = map[string]siteFailureRecord{}
	}
	s.state = state
	s.rebuildCleanedSet()
}

func (s *siteCleanupStore) rebuildCleanedSet() {
	if len(s.state.Cleaned) == 0 {
		s.cleaned = nil
		return
	}
	s.cleaned = make(map[string]bool, len(s.state.Cleaned))
	for _, rec := range s.state.Cleaned {
		s.cleaned[rec.Key] = true
	}
}

// siteIsCleaned 判断某个站点是否已被清理（清理后不再出现在站点列表里）。
func (a *app) siteIsCleaned(key string) bool {
	if key == "" {
		return false
	}
	return a.siteCleanup.cleaned[key]
}

func (a *app) cleanedSiteCount() int {
	return len(a.siteCleanup.state.Cleaned)
}

// noteSiteFailure 记一次站点失效。同一个站点累计失败次数用于自动清理。
func (a *app) noteSiteFailure(key string) {
	s := &a.siteCleanup
	if key == "" || s.path == "" || a.siteIsCleaned(key) {
		return
	}
	s.mu.Lock()
	if s.state.Failures == nil {
		s.state.Failures = map[string]siteFailureRecord{}
	}
	rec := s.state.Failures[key]
	rec.Fails++
	rec.Last = time.Now()
	s.state.Failures[key] = rec
	if len(s.state.Failures) > siteCleanupLimit {
		var oldestKey string
		var oldest time.Time
		for k, v := range s.state.Failures {
			if oldestKey == "" || v.Last.Before(oldest) {
				oldestKey, oldest = k, v.Last
			}
		}
		delete(s.state.Failures, oldestKey)
	}
	s.mu.Unlock()
	a.saveSiteCleanup()
}

func (a *app) noteSiteHealthy(key string) {
	s := &a.siteCleanup
	if key == "" || s.path == "" {
		return
	}
	s.mu.Lock()
	_, ok := s.state.Failures[key]
	if ok {
		delete(s.state.Failures, key)
	}
	s.mu.Unlock()
	if ok {
		a.saveSiteCleanup()
	}
}

func (a *app) saveSiteCleanup() {
	s := &a.siteCleanup
	if s.path == "" {
		return
	}
	s.mu.Lock()
	state := s.state
	s.mu.Unlock()
	if err := writeJSONFile(s.path, state); err != nil {
		a.setBackgroundError("保存失效站点清理记录失败：" + err.Error())
	}
}

// pruneFailedSites 把当前仍处在失效状态、且失败次数达标的站点移进清理名单。
// auto 为 true 时要求累计失败 ≥ siteCleanupAutoFails，手动清理则一次清干净。
func (a *app) pruneFailedSites(auto bool) int {
	s := &a.siteCleanup
	if s.path == "" {
		return 0
	}
	threshold := 1
	if auto {
		threshold = siteCleanupAutoFails
	}
	now := time.Now()
	var pruned []siteCleanupRecord
	s.mu.Lock()
	for key, rec := range s.state.Failures {
		if rec.Fails < threshold || s.cleaned[key] || !a.isSiteFailed(key) {
			continue
		}
		pruned = append(pruned, siteCleanupRecord{Key: key, At: now, Auto: auto})
	}
	for _, rec := range pruned {
		delete(s.state.Failures, rec.Key)
		s.state.Cleaned = append(s.state.Cleaned, rec)
		if s.cleaned == nil {
			s.cleaned = map[string]bool{}
		}
		s.cleaned[rec.Key] = true
	}
	if len(s.state.Cleaned) > siteCleanupLimit {
		s.state.Cleaned = s.state.Cleaned[len(s.state.Cleaned)-siteCleanupLimit:]
		s.rebuildCleanedSet()
	}
	s.mu.Unlock()
	if len(pruned) == 0 {
		return 0
	}
	// 从健康表里摘掉，页脚的「失效站点」统计不再重复计一遍。
	for _, rec := range pruned {
		a.markSiteHealthy(rec.Key)
	}
	s.undo = append(s.undo, pruned)
	if len(s.undo) > siteCleanupUndoDepth {
		s.undo = s.undo[len(s.undo)-siteCleanupUndoDepth:]
	}
	a.saveSiteCleanup()
	return len(pruned)
}

// undoLastSiteCleanup 回滚最近一批清理，返回恢复的站点数。
func (a *app) undoLastSiteCleanup() int {
	s := &a.siteCleanup
	if len(s.undo) == 0 {
		return 0
	}
	batch := s.undo[len(s.undo)-1]
	s.undo = s.undo[:len(s.undo)-1]
	return a.restoreCleanupRecords(batch)
}

// restoreAllCleanedSites 恢复全部被清理的站点，返回恢复数量。
func (a *app) restoreAllCleanedSites() int {
	s := &a.siteCleanup
	s.mu.Lock()
	batch := append([]siteCleanupRecord(nil), s.state.Cleaned...)
	s.mu.Unlock()
	s.undo = nil
	return a.restoreCleanupRecords(batch)
}

func (a *app) restoreCleanupRecords(batch []siteCleanupRecord) int {
	s := &a.siteCleanup
	if len(batch) == 0 {
		return 0
	}
	drop := make(map[string]bool, len(batch))
	for _, rec := range batch {
		drop[rec.Key] = true
	}
	s.mu.Lock()
	kept := make([]siteCleanupRecord, 0, len(s.state.Cleaned))
	for _, rec := range s.state.Cleaned {
		if drop[rec.Key] {
			continue
		}
		kept = append(kept, rec)
	}
	s.state.Cleaned = kept
	for key := range drop {
		delete(s.state.Failures, key)
		delete(s.cleaned, key)
	}
	s.mu.Unlock()
	a.saveSiteCleanup()
	return len(batch)
}

// cleanFailedSitesNow 是「清理失效站点」按钮：一次把当前失效的站点全清掉，
// 提示里带「撤销」，误点也能退回来。
func (a *app) cleanFailedSitesNow() {
	n := a.pruneFailedSites(false)
	if n == 0 {
		a.setNotice("当前没有可清理的失效站点")
		return
	}
	a.setUndoNotice(fmt.Sprintf("已清理 %d 个失效站点", n), "撤销", func() {
		if restored := a.undoLastSiteCleanup(); restored > 0 {
			a.setNotice(autoCleanupRestoredNotice(restored))
		}
	})
}

// maybeAutoCleanSites 自动清理入口：默认每 6 小时最多跑一次，
// 启动后第一次调用会立刻检查一遍（记录来自上次运行）。
func (a *app) maybeAutoCleanSites(notify bool) int {
	s := &a.siteCleanup
	if s.path == "" || !s.state.Auto {
		return 0
	}
	if !s.state.CheckedAt.IsZero() && time.Since(s.state.CheckedAt) < siteCleanupAutoEvery {
		return 0
	}
	s.state.CheckedAt = time.Now()
	a.saveSiteCleanup()
	n := a.pruneFailedSites(true)
	if n > 0 && notify {
		a.setUndoNotice(autoCleanupNotice(n), "撤销", func() {
			if restored := a.undoLastSiteCleanup(); restored > 0 {
				a.setNotice(autoCleanupRestoredNotice(restored))
			}
		})
	}
	return n
}

func autoCleanupNotice(n int) string {
	return fmt.Sprintf("自动清理了 %d 个失效站点", n)
}

func autoCleanupRestoredNotice(n int) string {
	return fmt.Sprintf("已恢复 %d 个站点", n)
}

func (a *app) setAutoCleanSites(on bool) {
	s := &a.siteCleanup
	if s.state.Auto == on {
		return
	}
	s.state.Auto = on
	a.saveSiteCleanup()
	if on {
		s.state.CheckedAt = time.Time{}
		a.setNotice("已开启自动清理失效站点")
	} else {
		a.setNotice("已关闭自动清理失效站点")
	}
}

// withCleanedSites 把清理名单并进搜索的跳过表，被清理的站点不再参与搜索。
func (a *app) withCleanedSites(skip map[string]bool) map[string]bool {
	s := &a.siteCleanup
	if len(s.cleaned) == 0 {
		return skip
	}
	if skip == nil {
		skip = make(map[string]bool, len(s.cleaned))
	}
	for key := range s.cleaned {
		skip[key] = true
	}
	return skip
}

