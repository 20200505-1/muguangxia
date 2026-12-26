//go:build !windows

package main

// 旧标识的注册表迁移只对 Windows 有意义；macOS/Linux 的应用标识在
// 2026-12 改名前没有写进系统设置，不需要搬。
func migrateLegacyIdentity() {}
