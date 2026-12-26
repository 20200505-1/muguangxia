//go:build !windows

package main

import "syscall"

// lsReuseControl 在非 Windows 上不用额外处理：Go 自己会给 UDP socket 打开
// 端口复用，多个互传客户端一起听 53317 是常态。
func lsReuseControl(_, _ string, _ syscall.RawConn) error {
	return nil
}
