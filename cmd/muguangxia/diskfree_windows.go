//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// diskFreeBytes 返回 root 所在卷的可用字节数。取不到就返回 ok=false，
// 上层据此跳过「盘快满了」的提示，不猜。
func diskFreeBytes(root string) (int64, bool) {
	if root == "" {
		return 0, false
	}
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	proc := kernel32.NewProc("GetDiskFreeSpaceExW")
	path, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return 0, false
	}
	var free, total, totalFree uint64
	ret, _, _ := proc.Call(
		uintptr(unsafe.Pointer(path)),
		uintptr(unsafe.Pointer(&free)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if ret == 0 {
		return 0, false
	}
	return int64(free), true
}