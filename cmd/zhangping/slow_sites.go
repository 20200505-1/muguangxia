package main

import (
	"maps"
	"path/filepath"
	"time"
)

const (
	slowSiteStoreLimit = 512
	// slowSiteTTL 只是别让记录永不过期：站点变快了会在快答时自动移除。
	slowSiteTTL = 6 * time.Hour
	// slowSiteAnswer 是「答得慢」的门槛。一次搜索的共享预算只有 8 秒，超过它
	// 一半的站点下次就该拿到更长的时间，否则永远进不了结果页。
	slowSiteAnswer = 1500 * time.Millisecond
	// slowSiteFail：失败前耗了这么久，说明它慢（或线路抖），而不是站点已死。
	// 快速失败（连接被拒、DNS、404）才是真坏了。
	slowSiteFail = 6 * time.Second
)

// slowSiteStore 记住「答得慢但还在活着」的站点：一次搜索里所有站点共享 8 秒
// 预算，魔都资源这类 10–30 秒才回话的点播站会在开口之前就被判不可用，卡片上
// 的高画质（它实测有 3840×2024）永远落不下来。慢站下次单独拿 30 秒。
type slowSiteStore struct {
	slowed map[string]time.Time
	path   string
}

func readSlowSites(path string) (map[string]time.Time, error) {
	return readJSONFile[map[string]time.Time](path, "读取慢速站点记录")
}

func (a *app) restoreSlowSites() {
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	a.slowSites.path = filepath.Join(filepath.Dir(sourcePath), "slow-sites.json")
	entries, err := readSlowSites(a.slowSites.path)
	if err != nil {
		a.status = err.Error()
		return
	}
	a.slowSites.slowed = entries
}

// snapshot 给出仍在有效期内的慢站集合，供一次搜索复制使用。
func (s *slowSiteStore) snapshot() map[string]bool {
	if len(s.slowed) == 0 {
		return nil
	}
	now := time.Now()
	out := make(map[string]bool, len(s.slowed))
	for key, at := range s.slowed {
		if !at.IsZero() && now.Sub(at) >= slowSiteTTL {
			continue
		}
		out[key] = true
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *slowSiteStore) isSlow(key string) bool {
	if key == "" || s.slowed == nil {
		return false
	}
	at, ok := s.slowed[key]
	if !ok {
		return false
	}
	return at.IsZero() || time.Since(at) < slowSiteTTL
}

func (s *slowSiteStore) mark(key string) {
	if key == "" {
		return
	}
	if s.slowed == nil {
		s.slowed = map[string]time.Time{}
	}
	if _, known := s.slowed[key]; !known && len(s.slowed) >= slowSiteStoreLimit {
		oldest, at := "", time.Time{}
		for k, v := range s.slowed {
			if at.IsZero() || v.Before(at) {
				oldest, at = k, v
			}
		}
		delete(s.slowed, oldest)
	}
	s.slowed[key] = time.Now()
	s.save()
}

func (s *slowSiteStore) heal(key string) {
	if key == "" || s.slowed == nil {
		return
	}
	if _, known := s.slowed[key]; !known {
		return
	}
	delete(s.slowed, key)
	s.save()
}

func (s *slowSiteStore) save() {
	if s.path == "" {
		return
	}
	snap := maps.Clone(s.slowed)
	if snap == nil {
		snap = map[string]time.Time{}
	}
	_ = writeJSONFile(s.path, snap)
}