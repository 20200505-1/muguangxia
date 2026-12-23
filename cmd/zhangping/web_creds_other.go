//go:build !windows

package main

import "errors"

// Saved site logins use Windows DPAPI, so other platforms keep none.

type webCredential struct {
	Host   string `json:"host"`
	User   string `json:"user"`
	Secret string `json:"secret"`
}

type webCredStore struct {
	path  string
	items []webCredential
}

func newWebCredStore(path string) *webCredStore { return &webCredStore{path: path} }

func (s *webCredStore) load() {}

func (s *webCredStore) set(host, user, pass string) error {
	return errors.New("记住账号密码仅支持 Windows")
}

func (s *webCredStore) get(host string) (string, string, bool) { return "", "", false }

func (s *webCredStore) remove(host string) {}

func (s *webCredStore) list() []webCredential { return nil }
