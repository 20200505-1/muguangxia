package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// 局域网互传：电脑和手机在同一个 Wi-Fi 下互相扔文件。
//
// 清单只记「哪个文件、从哪来、给谁、备注是什么」，文件本身不动：要发给
// 手机的文件留在原来的目录里，手机传上来的落在收件目录里。这样删清单不会
// 误删手机刚传的东西——只有收件目录里的文件才跟着删。
const (
	shareIn  = "in"  // 手机 → 电脑
	shareOut = "out" // 电脑 → 手机

	// shareFolderName 是收件目录名：默认建在幕光匣软件所在文件夹下面，
	// 收到的文件跟软件待在一起，不用去下载盘里翻。
	shareFolderName = "互传文件"
)

// shareInboxOverride 只给测试用：把收件根目录指到临时目录，别写进真实软件目录。
var shareInboxOverride string

type shareItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Dir  string `json:"dir"`
	// From 是来源设备，例如「微信里的手机 · 192.168.3.4」。
	From string `json:"from,omitempty"`
	// Note 是用户自己写的标注，手机上跟着文件名一起显示。
	Note string    `json:"note,omitempty"`
	Path string    `json:"path"`
	At   time.Time `json:"at"`
}

func (item shareItem) sizeLabel() string {
	if item.Size <= 0 {
		return "—"
	}
	return humanBytes(item.Size)
}

// shareWhen 把时间说成「刚刚 / 12:30 / 12-13 12:30」，卡片上一眼能看懂。
func shareWhen(at time.Time) string {
	if at.IsZero() {
		return "—"
	}
	if d := time.Since(at); d >= 0 && d < time.Minute {
		return "刚刚"
	}
	if at.Year() == time.Now().Year() && at.YearDay() == time.Now().YearDay() {
		return at.Format("15:04")
	}
	return at.Format("01-02 15:04")
}

// shareIncomingDir 是手机、附近设备传上来的文件放哪儿：默认是软件所在
// 文件夹里的「互传文件」；跟着软件走，换了下载位置也不影响收件。
func shareIncomingDir() string {
	if shareInboxOverride != "" {
		return filepath.Join(shareInboxOverride, shareFolderName)
	}
	dir := ""
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		dir = filepath.Dir(exe)
	}
	if dir == "" {
		dir = downloadRoot
	}
	return filepath.Join(dir, shareFolderName)
}

// newShareID 给每个条目一个短号，手机上的下载地址用它找文件。
func newShareID() string {
	buf := make([]byte, 5)
	if _, err := rand.Read(buf); err != nil {
		return strings.ToLower(hex.EncodeToString([]byte(time.Now().Format("150405.000"))))[:10]
	}
	return hex.EncodeToString(buf)
}

// shareStore 是互传清单本身：一个 json 文件加一把锁，界面和 HTTP 协程
// 都从这里读写，谁也别直接碰 items。
type shareStore struct {
	mu   sync.Mutex
	path string
	// items 按加入顺序存，读的时候再按时间倒序给出去。
	items []*shareItem
	// transfer 是这会儿正在跑的那一次传输，没有就是 nil。界面靠它显示速度。
	transfer *shareTransfer
	// onChange 在清单变了之后回调一次，用来让界面重画、顺手弹个提示。
	onChange func(change string, item shareItem)
}

// shareTransfer 是一次正在进行的传输：手机传上来，或者手机在下电脑上的文件。
// 速度用滑动平均算，别让单个进度事件的抖动把数字抖成一团。
type shareTransfer struct {
	Kind    string    `json:"kind"` // up = 手机传上来，down = 手机在下载，ls-send/ls-recv = 附近设备
	Name    string    `json:"name"`
	Peer    string    `json:"peer,omitempty"` // 附近设备那一头叫什么
	Total   int64     `json:"total"`
	Done    int64     `json:"done"`
	Started time.Time `json:"started"`
	Speed   float64   `json:"speed"` // 字节/秒

	lastAt   time.Time
	lastDone int64
}

// beginTransfer 开始记一次传输；total 未知（上传拿不到长度）就传 0。
func (s *shareStore) beginTransfer(kind, name string, total int64) {
	s.beginPeerTransfer(kind, "", name, total)
}

// beginPeerTransfer 是「附近的设备」那一套：多带一个对方名字，卡片上
// 就能写「正在发给 小明的手机」。
func (s *shareStore) beginPeerTransfer(kind, peer, name string, total int64) {
	now := time.Now()
	s.mu.Lock()
	s.transfer = &shareTransfer{Kind: kind, Peer: peer, Name: name, Total: total, Started: now, lastAt: now}
	s.mu.Unlock()
}

// advanceTransfer 累加已传字节，顺手更新速度：每 250ms 取一次瞬时速度，
// 和上次的做 0.6/0.4 混合。
func (s *shareStore) advanceTransfer(n int64) {
	if n <= 0 {
		return
	}
	s.mu.Lock()
	t := s.transfer
	if t != nil {
		t.Done += n
		now := time.Now()
		if dt := now.Sub(t.lastAt); dt >= 250*time.Millisecond {
			inst := float64(t.Done-t.lastDone) / dt.Seconds()
			if t.Speed <= 0 {
				t.Speed = inst
			} else {
				t.Speed = 0.6*inst + 0.4*t.Speed
			}
			t.lastAt, t.lastDone = now, t.Done
		}
	}
	s.mu.Unlock()
}

func (s *shareStore) endTransfer() {
	s.mu.Lock()
	s.transfer = nil
	s.mu.Unlock()
}

// transferSnapshot 给界面一份当前传输的副本；没有传输就返回 false。
func (s *shareStore) transferSnapshot() (shareTransfer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.transfer == nil {
		return shareTransfer{}, false
	}
	return *s.transfer, true
}

// shareCountingReader 边读边报进度：上传是流式的，这样不用攒文件也能算速度。
type shareCountingReader struct {
	r     io.Reader
	store *shareStore
}

func (c *shareCountingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.store.advanceTransfer(int64(n))
	}
	return n, err
}

// shareCountingWriter 是下载方向的同一件事，接在 http.ResponseWriter 外面。
type shareCountingWriter struct {
	http.ResponseWriter
	store *shareStore
}

func (w *shareCountingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 {
		w.store.advanceTransfer(int64(n))
	}
	return n, err
}

// restoreShare 开机把清单读回来，顺便清掉已经不在硬盘上的条目。
func (a *app) restoreShare() {
	// 回调先挂上：手机传上来东西要能立刻提示，跟有没有落盘无关。
	a.share.onChange = a.shareChanged
	if !a.persist {
		return
	}
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	a.share.path = filepath.Join(filepath.Dir(sourcePath), "share.json")
	items, err := readJSONFile[[]*shareItem](a.share.path, "读取互传清单")
	if err != nil {
		return
	}
	a.share.mu.Lock()
	a.share.items = items
	a.share.pruneLocked()
	a.share.saveLocked()
	a.share.mu.Unlock()
}

// pruneLocked 扔掉文件已经没了的条目：手动删了源文件，清单里留个死链
// 只会让人点了没反应。
func (s *shareStore) pruneLocked() {
	kept := s.items[:0]
	for _, item := range s.items {
		if item == nil || item.Path == "" {
			continue
		}
		if _, err := os.Stat(item.Path); err != nil {
			continue
		}
		kept = append(kept, item)
	}
	s.items = kept
}

func (s *shareStore) saveLocked() {
	if s.path == "" {
		return
	}
	_ = writeJSONFile(s.path, s.items)
}

// snapshot 返回一份按时间倒序的副本：界面拿去画，不持有锁。
func (s *shareStore) snapshot() []shareItem {
	s.mu.Lock()
	out := make([]shareItem, 0, len(s.items))
	for _, item := range s.items {
		if item != nil {
			out = append(out, *item)
		}
	}
	s.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out
}

// listByDir 只要一个方向的条目：in 是手机传上来的，out 是要发给手机的。
func (s *shareStore) listByDir(dir string) []shareItem {
	all := s.snapshot()
	out := make([]shareItem, 0, len(all))
	for _, item := range all {
		if item.Dir == dir {
			out = append(out, item)
		}
	}
	return out
}

func (s *shareStore) add(item *shareItem) {
	if item == nil || item.Path == "" {
		return
	}
	if item.ID == "" {
		item.ID = newShareID()
	}
	if item.At.IsZero() {
		item.At = time.Now()
	}
	s.mu.Lock()
	s.items = append(s.items, item)
	s.saveLocked()
	s.mu.Unlock()
	s.changed("add:"+item.Dir, *item)
}

func (s *shareStore) changed(change string, item shareItem) {
	if s.onChange != nil {
		s.onChange(change, item)
	}
}

// find 按短号取条目，取不到就是文件已经删了。
func (s *shareStore) find(id string) (shareItem, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.items {
		if item != nil && item.ID == id {
			return *item, true
		}
	}
	return shareItem{}, false
}

// setNote 改标注：手机上跟着文件名显示，改完立刻落盘。
func (s *shareStore) setNote(id, note string) bool {
	note = strings.TrimSpace(note)
	s.mu.Lock()
	ok := false
	var hit shareItem
	for _, item := range s.items {
		if item != nil && item.ID == id {
			item.Note = note
			hit = *item
			ok = true
			break
		}
	}
	if ok {
		s.saveLocked()
	}
	s.mu.Unlock()
	if ok {
		s.changed("note", hit)
	}
	return ok
}

// remove 删条目。只有收件目录里的文件才真删——要发给手机的文件是用户自己的
// 东西，删清单不该动它。
func (s *shareStore) remove(id string) (shareItem, error) {
	s.mu.Lock()
	var found *shareItem
	kept := s.items[:0]
	for _, item := range s.items {
		if item != nil && item.ID == id {
			found = item
			continue
		}
		kept = append(kept, item)
	}
	if found == nil {
		s.mu.Unlock()
		return shareItem{}, errors.New("这个文件已经不在清单里了")
	}
	s.items = kept
	s.saveLocked()
	s.mu.Unlock()

	removed := *found
	if removed.Dir == shareIn {
		if err := os.Remove(removed.Path); err != nil && !os.IsNotExist(err) {
			s.changed("remove:"+removed.Dir, removed)
			return removed, err
		}
	}
	s.changed("remove:"+removed.Dir, removed)
	return removed, nil
}

// hasPath 判断同一个文件是不是已经在清单里了：同一份文件反复「添加」，
// 手机上就会出现一串一模一样的条目。
func (s *shareStore) hasPath(path, dir string) (shareItem, bool) {
	path = filepath.Clean(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.items {
		if item != nil && item.Dir == dir && filepath.Clean(item.Path) == path {
			return *item, true
		}
	}
	return shareItem{}, false
}

// addOutgoing 把电脑上的文件挂进「发给手机」的清单：文件留在原地，
// 手机上点下载时再按需读。
func (s *shareStore) addOutgoing(path, note string) (shareItem, error) {
	info, err := os.Stat(path)
	if err != nil {
		return shareItem{}, err
	}
	if info.IsDir() {
		return shareItem{}, errors.New("文件夹还不能直接传，先压缩成一个包再发")
	}
	if existing, ok := s.hasPath(path, shareOut); ok {
		return existing, nil
	}
	item := &shareItem{
		Name: filepath.Base(path),
		Size: info.Size(),
		Dir:  shareOut,
		Note: strings.TrimSpace(note),
		Path: path,
		At:   time.Now(),
	}
	s.add(item)
	return *item, nil
}
