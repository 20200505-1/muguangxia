package main

import (
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 手机侧的互传接口：列出清单、上传、下载、改标注、删除。和遥控共用同一个
// 端口和配对码——手机已经连上了，传个文件不该再配对一次。
//
// 上传是流式的：手机那边多大的文件都直接落到磁盘，不先进内存，几个 G 的
// 电影也不会把播放器撑爆。

type shareListPayload struct {
	Items []shareItem `json:"items"`
	// Folder 是收件目录，手机上显示「传到电脑的 D:\…\幕光匣收件」用得上。
	Folder string `json:"folder"`
	// CanUp 表示电脑这边允许上传（互传清单在、目录建得出来）。
	CanUp bool `json:"canUp"`
	// Transfer 是这会儿正在跑的那一次传输，手机页上顺带显示「电脑正在发」。
	Transfer *shareTransfer `json:"transfer,omitempty"`
}

func (s *remoteServer) shareStoreForAPI() (*shareStore, bool) {
	if s.hooks.Share == nil {
		return nil, false
	}
	return s.hooks.Share, true
}

func (s *remoteServer) shareList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeRemoteError(w, http.StatusMethodNotAllowed, "只支持 GET")
		return
	}
	store, ok := s.shareStoreForAPI()
	if !ok {
		writeRemoteError(w, http.StatusServiceUnavailable, "这台电脑没开互传")
		return
	}
	payload := shareListPayload{Items: store.snapshot(), Folder: shareIncomingDir(), CanUp: true}
	if payload.Items == nil {
		payload.Items = []shareItem{}
	}
	if tr, running := store.transferSnapshot(); running {
		payload.Transfer = &tr
	}
	writeRemoteJSON(w, payload)
}

// shareSender 记下这次是谁传的，电脑上的清单里才能看出「从哪台手机来的」。
func (s *remoteServer) shareSender(r *http.Request) string {
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	label := remoteClientLabel(r.UserAgent())
	// 扫码页是单播 HTTP，UA 里有的是机油型；记一笔，FTP 传上来时也能认出来。
	if model := parseDeviceUA(r.UserAgent()).label(); model != "" {
		noteDeviceAlias(ip, model)
	}
	if ip == "" {
		return label
	}
	return label + " · " + ip
}

func (s *remoteServer) shareUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeRemoteError(w, http.StatusMethodNotAllowed, "只支持 POST")
		return
	}
	store, ok := s.shareStoreForAPI()
	if !ok {
		writeRemoteError(w, http.StatusServiceUnavailable, "这台电脑没开互传")
		return
	}
	reader, err := r.MultipartReader()
	if err != nil {
		writeRemoteError(w, http.StatusBadRequest, "上传格式不对，换个浏览器再试")
		return
	}
	note := strings.TrimSpace(r.URL.Query().Get("note"))
	dir := shareIncomingDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeRemoteError(w, http.StatusInternalServerError, "收件目录建不出来："+err.Error())
		return
	}

	var saved shareItem
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeRemoteError(w, http.StatusBadRequest, "上传中断："+err.Error())
			return
		}
		if part.FileName() == "" {
			// 备注之类的普通字段，不去读它；备注走 query，顺序不受影响。
			_ = part.Close()
			continue
		}
		name := sanitizeDownloadName(filepath.Base(part.FileName()))
		if name == "" || name == "." || name == string(filepath.Separator) {
			name = "手机文件"
		}
		target := uniqueDownloadPath(dir, name)
		// 上传这边拿不到「文件」的长度，但整个请求体有 Content-Length，
		// 拿它当总量够用（差的就是 multipart 那点头部）。
		total := r.ContentLength
		if total < 0 {
			total = 0
		}
		store.beginTransfer("up", filepath.Base(target), total)
		// 先写 .part 再改名：传到一半断了，收件目录里不会留一个看起来正常的坏文件。
		temp := target + ".part"
		file, err := os.Create(temp)
		if err != nil {
			_ = part.Close()
			writeRemoteError(w, http.StatusInternalServerError, "写文件失败："+err.Error())
			return
		}
		size, copyErr := io.Copy(file, &shareCountingReader{r: part, store: store})
		closeErr := file.Close()
		_ = part.Close()
		store.endTransfer()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(temp)
			reason := "上传中断"
			if copyErr != nil {
				reason = copyErr.Error()
			}
			writeRemoteError(w, http.StatusInternalServerError, reason)
			return
		}
		if err := os.Rename(temp, target); err != nil {
			_ = os.Remove(temp)
			writeRemoteError(w, http.StatusInternalServerError, "保存失败："+err.Error())
			return
		}
		item := &shareItem{
			Name: filepath.Base(target),
			Size: size,
			Dir:  shareIn,
			From: s.shareSender(r),
			Note: note,
			Path: target,
			At:   time.Now(),
		}
		store.add(item)
		saved = *item
	}
	if saved.ID == "" {
		writeRemoteError(w, http.StatusBadRequest, "没收到文件")
		return
	}
	writeRemoteJSON(w, saved)
}

func (s *remoteServer) shareDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeRemoteError(w, http.StatusMethodNotAllowed, "只支持 GET")
		return
	}
	store, ok := s.shareStoreForAPI()
	if !ok {
		writeRemoteError(w, http.StatusServiceUnavailable, "这台电脑没开互传")
		return
	}
	item, found := store.find(strings.TrimSpace(r.URL.Query().Get("id")))
	if !found {
		writeRemoteError(w, http.StatusNotFound, "这个文件已经不在清单里了")
		return
	}
	file, err := os.Open(item.Path)
	if err != nil {
		writeRemoteError(w, http.StatusNotFound, "文件已经不在硬盘上了")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		writeRemoteError(w, http.StatusNotFound, "这个文件读不出来")
		return
	}
	// 中文文件名要走 RFC 5987，手机浏览器才存成原名而不是一串百分号。
	if header := mime.FormatMediaType("attachment", map[string]string{"filename": item.Name}); header != "" {
		w.Header().Set("Content-Disposition", header)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	// ServeContent 自带 Range：手机上下载能续上，也能边下边看。
	store.beginTransfer("down", item.Name, info.Size())
	http.ServeContent(&shareCountingWriter{ResponseWriter: w, store: store}, r, item.Name, info.ModTime(), file)
	store.endTransfer()
}

func (s *remoteServer) shareNote(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeRemoteError(w, http.StatusMethodNotAllowed, "只支持 POST")
		return
	}
	store, ok := s.shareStoreForAPI()
	if !ok {
		writeRemoteError(w, http.StatusServiceUnavailable, "这台电脑没开互传")
		return
	}
	var body struct {
		ID   string `json:"id"`
		Note string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeRemoteError(w, http.StatusBadRequest, "请求格式不对")
		return
	}
	if !store.setNote(body.ID, body.Note) {
		writeRemoteError(w, http.StatusNotFound, "这个文件已经不在清单里了")
		return
	}
	writeRemoteJSON(w, map[string]bool{"ok": true})
}

func (s *remoteServer) shareDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeRemoteError(w, http.StatusMethodNotAllowed, "只支持 POST")
		return
	}
	store, ok := s.shareStoreForAPI()
	if !ok {
		writeRemoteError(w, http.StatusServiceUnavailable, "这台电脑没开互传")
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeRemoteError(w, http.StatusBadRequest, "请求格式不对")
		return
	}
	if _, err := store.remove(body.ID); err != nil {
		writeRemoteError(w, http.StatusNotFound, err.Error())
		return
	}
	writeRemoteJSON(w, map[string]bool{"ok": true})
}
