//go:build !windows

package main

// diskFreeBytes 在非 Windows 上不做磁盘体检，返回 ok=false。
func diskFreeBytes(string) (int64, bool) { return 0, false }