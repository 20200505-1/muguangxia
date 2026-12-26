//go:build windows

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// webCredential is one site's saved login. The password is a DPAPI blob, so it
// can only be read by this Windows account; the file never holds plain text.
type webCredential struct {
	Host   string `json:"host"`
	User   string `json:"user"`
	Secret string `json:"secret"`
}

type webCredStore struct {
	mu    sync.Mutex
	path  string
	items []webCredential
}

func newWebCredStore(path string) *webCredStore { return &webCredStore{path: path} }

func (s *webCredStore) load() {
	if s.path == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = json.Unmarshal(data, &s.items)
	// 老版本按完整主机名存（www.xxx.com），统一收敛到主域名，顺便合并重复项。
	if len(s.items) == 0 {
		return
	}
	merged := make([]webCredential, 0, len(s.items))
	seen := map[string]int{}
	for _, item := range s.items {
		key := webCredKey(item.Host)
		if key == "" {
			key = item.Host
		}
		if i, ok := seen[key]; ok {
			merged[i] = webCredential{Host: key, User: item.User, Secret: item.Secret}
			continue
		}
		seen[key] = len(merged)
		merged = append(merged, webCredential{Host: key, User: item.User, Secret: item.Secret})
	}
	s.items = merged
	_ = s.saveLocked()
}

// saveLocked writes the file; the caller holds s.mu.
func (s *webCredStore) saveLocked() error {
	data, err := json.MarshalIndent(s.items, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o600)
}

func (s *webCredStore) set(host, user, pass string) error {
	if s.path == "" {
		return errors.New("没有可用的保存位置")
	}
	blob, err := dpapiProtect([]byte(pass))
	if err != nil {
		return err
	}
	secret := base64.StdEncoding.EncodeToString(blob)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].Host == host {
			s.items[i].User, s.items[i].Secret = user, secret
			return s.saveLocked()
		}
	}
	s.items = append(s.items, webCredential{Host: host, User: user, Secret: secret})
	return s.saveLocked()
}

func (s *webCredStore) get(host string) (string, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.items {
		if item.Host != host {
			continue
		}
		blob, err := base64.StdEncoding.DecodeString(item.Secret)
		if err != nil {
			return "", "", false
		}
		plain, err := dpapiUnprotect(blob)
		if err != nil {
			return "", "", false
		}
		return item.User, string(plain), true
	}
	return "", "", false
}

func (s *webCredStore) remove(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.items[:0]
	for _, item := range s.items {
		if item.Host != host {
			kept = append(kept, item)
		}
	}
	s.items = kept
	_ = s.saveLocked()
}

// list 返回已保存的站点账号（只给 host 和账号，密码不出这个文件的内存副本）。
func (s *webCredStore) list() []webCredential {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]webCredential, 0, len(s.items))
	for _, item := range s.items {
		out = append(out, webCredential{Host: item.Host, User: item.User})
	}
	return out
}

func dpapiProtect(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("密码为空")
	}
	in := windows.DataBlob{Size: uint32(len(plain)), Data: &plain[0]}
	var out windows.DataBlob
	const uiForbidden = 0x1
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, uiForbidden, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, int(out.Size))...), nil
}

func dpapiUnprotect(blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errors.New("没有保存的密码")
	}
	in := windows.DataBlob{Size: uint32(len(blob)), Data: &blob[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, 0, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, int(out.Size))...), nil
}
