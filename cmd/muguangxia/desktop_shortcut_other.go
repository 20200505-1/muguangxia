//go:build !windows

package main

import "errors"

func ensureDesktopShortcut(string, string) (string, error) {
	return "", errors.New("创建桌面图标仅支持 Windows")
}

func repairCurrentDesktopShortcut() (string, error) {
	return "", errors.New("创建桌面图标仅支持 Windows")
}
