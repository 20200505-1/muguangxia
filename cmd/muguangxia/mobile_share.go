package main

// 手机端的第二拨接口：收藏（追剧）、互传取件、本地缓存要用的画质信息。
//
// 跟 mobile_api.go 分开是为了让「片源」和「收藏/文件」两件事各自好读：
// 前者是手机看片要的东西，后者是手机跟电脑之间的账本。

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// mobileFavorite 是手机上能看到的一条追剧：只带片名和海报，
// 手机点开时按片名去电脑搜同一部片，跟电脑上「继续观看」那套一个思路。
type mobileFavorite struct {
	Name          string    `json:"name"`
	Pic           string    `json:"pic,omitempty"`
	EpisodeCount  int       `json:"episodes,omitempty"`
	LatestEpisode string    `json:"latest,omitempty"`
	Added         time.Time `json:"added"`
}

// mobileFavorites 把电脑上的追剧列表交给手机：跟电脑上「我的追剧」同一份，
// 手机上标记的也会出现在电脑那边。
func (a *app) mobileFavorites() []mobileFavorite {
	out := make([]mobileFavorite, 0, 32)
	_ = a.onRemote(func() {
		for _, e := range a.favorites.entries {
			out = append(out, mobileFavorite{
				Name:          e.Name,
				Pic:           e.Pic,
				EpisodeCount:  e.EpisodeCount,
				LatestEpisode: e.LatestEpisode,
				Added:         e.Added,
			})
		}
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Added.After(out[j].Added) })
	return out
}

// mobileSetFavorite 加/取消一条追剧。加的时候如果电脑上正开着同一部片，
// 就把站点、配置这些身份一起抄过去（电脑上点开能直接跑到那一集）；
// 否则只记片名和海报，点开时按片名重搜。
func (a *app) mobileSetFavorite(name, pic string, add bool) error {
	name = strings.TrimSpace(name)
	if titleKey(name) == "" {
		return errors.New("片名为空")
	}
	var inner error
	if err := a.onRemote(func() {
		if !add {
			if !a.favorites.contains(name) {
				return
			}
			kept := make([]favoriteEntry, 0, len(a.favorites.entries))
			for _, e := range a.favorites.entries {
				if titleKey(e.Name) != titleKey(name) {
					kept = append(kept, e)
				}
			}
			inner = a.favorites.replace(kept)
			return
		}
		if a.favorites.contains(name) {
			return
		}
		e := favoriteEntry{Name: name, Pic: strings.TrimSpace(pic), Added: time.Now()}
		if t := a.title; t != nil && titleKey(t.name) == titleKey(name) {
			if t.pic != "" {
				e.Pic = t.pic
			}
			item := t.item
			if t.detail != nil {
				e.Pic = t.detail.Pic
			} else if len(t.seeds) > 0 {
				item = t.seeds[0]
			}
			if item.Entry.Config != nil {
				e.ConfigURL = configURL(item.Entry)
				e.EntryKey = entryKey(item.Entry)
				e.SiteKey = item.Entry.Site.Key
				e.VideoID = string(item.Video.ID)
			}
			if t.detail != nil {
				e.EpisodeCount, e.LatestEpisode = followingEpisodes(*t.detail)
				e.Checked = time.Now()
			}
		}
		entries := append([]favoriteEntry{e}, a.favorites.entries...)
		inner = a.favorites.replace(entries)
	}); err != nil {
		return err
	}
	return inner
}

// mobileShareFile 是互传页上的一条文件：手机能下载电脑收件箱里的东西，
// 也能把自己选的文件传上来。
type mobileShareFile struct {
	Name string    `json:"name"`
	Size int64     `json:"size"`
	At   time.Time `json:"at"`
	Note string    `json:"note,omitempty"`
}

// mobileShareList 列出「幕光匣收件」里的文件：跟电脑互传页上那一栏是同一批。
func (a *app) mobileShareList() []mobileShareFile {
	out := make([]mobileShareFile, 0, 32)
	dir := shareIncomingDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		out = append(out, mobileShareFile{Name: entry.Name(), Size: info.Size(), At: info.ModTime()})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

// mobileSharePath 把手机给的文件名收在收件目录里：只认文件名，
// 不许带路径，免得「../../」这种东西把文件写到别处去。
func mobileSharePath(name string) (string, error) {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "" || name == "." || name == string(filepath.Separator) {
		return "", errors.New("文件名为空")
	}
	dir := shareIncomingDir()
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("找不到收件目录")
	}
	return filepath.Join(dir, name), nil
}

// mobileShareSave 把手机传上来的文件写进收件目录，并记进电脑的互传清单，
// 电脑互传页上马上能看到「手机传来的」。
func (a *app) mobileShareSave(name, from string, body io.Reader) (mobileShareFile, error) {
	path, err := mobileSharePath(name)
	if err != nil {
		return mobileShareFile{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return mobileShareFile{}, err
	}
	file, err := os.Create(path)
	if err != nil {
		return mobileShareFile{}, err
	}
	n, copyErr := io.Copy(file, body)
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(path)
		return mobileShareFile{}, copyErr
	}
	if closeErr != nil {
		return mobileShareFile{}, closeErr
	}
	_ = a.onRemote(func() {
		a.share.add(&shareItem{
			Name: filepath.Base(path),
			Size: n,
			Dir:  shareIn,
			From: "幕光匣手机 · " + strings.TrimSpace(from),
			Path: path,
			At:   time.Now(),
		})
	})
	return mobileShareFile{Name: filepath.Base(path), Size: n, At: time.Now()}, nil
}

// mobileShareRoutes 挂上收藏和互传两条接口。配对码校验由外层统一做。
func (s *remoteServer) mobileShareRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/m/favorites", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		switch r.Method {
		case http.MethodPost:
			if s.hooks.FavoriteSet == nil {
				writeRemoteError(w, http.StatusServiceUnavailable, "收藏还没就绪")
				return
			}
			var body struct {
				Name string `json:"name"`
				Pic  string `json:"pic"`
				Add  bool   `json:"add"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeRemoteError(w, http.StatusBadRequest, "请求格式不对")
				return
			}
			if err := s.hooks.FavoriteSet(body.Name, body.Pic, body.Add); err != nil {
				writeRemoteError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeRemoteJSON(w, map[string]bool{"ok": true, "following": body.Add})
		default:
			items := []mobileFavorite{}
			if s.hooks.FavoriteList != nil {
				if got := s.hooks.FavoriteList(); got != nil {
					items = got
				}
			}
			writeRemoteJSON(w, map[string]any{"items": items})
		}
	})
	mux.HandleFunc("/api/m/share", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		switch r.Method {
		case http.MethodPost:
			if s.hooks.ShareSave == nil {
				writeRemoteError(w, http.StatusServiceUnavailable, "互传还没就绪")
				return
			}
			name := strings.TrimSpace(r.URL.Query().Get("name"))
			item, err := s.hooks.ShareSave(name, r.Header.Get("X-ZP-From"), r.Body)
			if err != nil {
				writeRemoteError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeRemoteJSON(w, item)
		default:
			items := []mobileShareFile{}
			if s.hooks.ShareList != nil {
				if got := s.hooks.ShareList(); got != nil {
					items = got
				}
			}
			writeRemoteJSON(w, map[string]any{"items": items})
		}
	})
	mux.HandleFunc("/api/m/share/file", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		path, err := mobileSharePath(r.URL.Query().Get("name"))
		if err != nil {
			writeRemoteError(w, http.StatusBadRequest, err.Error())
			return
		}
		file, err := os.Open(path)
		if err != nil {
			writeRemoteError(w, http.StatusNotFound, "电脑上没有这个文件")
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || info.IsDir() {
			writeRemoteError(w, http.StatusNotFound, "电脑上没有这个文件")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", urlEscapeName(info.Name())))
		_, _ = io.Copy(w, file)
	})
}

// urlEscapeName 给下载头转义文件名：中文名直接塞进头里会被某些客户端截断。
func urlEscapeName(name string) string {
	var sb strings.Builder
	for _, b := range []byte(name) {
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9', b == '.', b == '-', b == '_', b == '*':
			sb.WriteByte(b)
		default:
			sb.WriteString(fmt.Sprintf("%%%02X", b))
		}
	}
	return sb.String()
}