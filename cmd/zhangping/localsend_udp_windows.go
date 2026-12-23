//go:build windows

package main

import "syscall"

// lsReuseControl 让组播 socket 允许端口复用：极光妙传、其它 LocalSend 客户端
// 也开着 53317 时，大家各收一份组播，不用谁先占谁后占。
func lsReuseControl(_, _ string, c syscall.RawConn) error {
	var sockErr error
	if err := c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	}); err != nil {
		return err
	}
	return sockErr
}
