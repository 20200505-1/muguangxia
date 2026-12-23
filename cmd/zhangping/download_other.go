//go:build !windows

package main

import "errors"

// 文析助手 is a Windows app; other platforms get a clear message instead of a
// broken button.
func openInAsterLink(string) error {
	return errors.New("调用文析助手下载仅支持 Windows")
}
