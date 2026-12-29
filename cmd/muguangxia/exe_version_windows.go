//go:build windows

package main

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

type peVersionInfo struct {
	ProductName     string
	FileDescription string
	FileVersion     string
}

var (
	versionDLL                  = syscall.NewLazyDLL("version.dll")
	procGetFileVersionInfoSizeW = versionDLL.NewProc("GetFileVersionInfoSizeW")
	procGetFileVersionInfoW     = versionDLL.NewProc("GetFileVersionInfoW")
	procVerQueryValueW          = versionDLL.NewProc("VerQueryValueW")
)

// readPEVersionInfo 读取 Windows PE 文件的版本资源，用来确认用户选中的确实是
// 幕光匣主程序（安装包、其它 exe 通常没有同样的产品名）。
func readPEVersionInfo(path string) (*peVersionInfo, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	var handle uint32
	size, _, sizeErr := procGetFileVersionInfoSizeW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&handle)))
	if size == 0 {
		if sizeErr != syscall.Errno(0) {
			return nil, sizeErr
		}
		return nil, fmt.Errorf("没有版本信息")
	}
	buf := make([]byte, size)
	ok, _, queryErr := procGetFileVersionInfoW.Call(uintptr(unsafe.Pointer(p)), 0, size, uintptr(unsafe.Pointer(&buf[0])))
	if ok == 0 {
		return nil, queryErr
	}
	// VerQueryValue 返回的指针都指向 buf 内部；用基址+偏移取回，避免把
	// uintptr 直接转回 unsafe.Pointer（go vet 会报 possible misuse）。
	base := uintptr(unsafe.Pointer(&buf[0]))
	at := func(ptr uintptr) unsafe.Pointer {
		return unsafe.Add(unsafe.Pointer(&buf[0]), ptr-base)
	}
	lang, codepage := uint16(0x0409), uint16(0x04b0)
	var transPtr uintptr
	var transLen uint32
	transQuery, _ := syscall.UTF16PtrFromString(`\VarFileInfo\Translation`)
	if r, _, _ := procVerQueryValueW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(transQuery)), uintptr(unsafe.Pointer(&transPtr)), uintptr(unsafe.Pointer(&transLen))); r != 0 && transLen >= 4 && transPtr != 0 {
		words := unsafe.Slice((*uint16)(at(transPtr)), 2)
		lang, codepage = words[0], words[1]
	}
	queryString := func(key string) string {
		sub := fmt.Sprintf(`\StringFileInfo\%04x%04x\%s`, lang, codepage, key)
		q, _ := syscall.UTF16PtrFromString(sub)
		var ptr uintptr
		var n uint32
		r, _, _ := procVerQueryValueW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(q)), uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&n)))
		if r == 0 || ptr == 0 || n == 0 {
			return ""
		}
		return strings.TrimSpace(syscall.UTF16ToString(unsafe.Slice((*uint16)(at(ptr)), n)))
	}
	return &peVersionInfo{
		ProductName:     queryString("ProductName"),
		FileDescription: queryString("FileDescription"),
		FileVersion:     queryString("FileVersion"),
	}, nil
}

// validateReplacementProgram 确认选中的 exe 是幕光匣主程序，避免把安装包或
// 其它程序误复制成 幕光匣.exe。返回可展示给用户的版本号。
func validateReplacementProgram(path string) (string, error) {
	info, err := readPEVersionInfo(path)
	if err != nil {
		return "", fmt.Errorf("所选文件不是有效的幕光匣主程序（没有可识别的版本信息）。请选择下载好的 幕光匣.exe，不是安装包")
	}
	name := strings.TrimSpace(info.ProductName + " " + info.FileDescription)
	lower := strings.ToLower(name)
	if !strings.Contains(name, "幕光匣") && !strings.Contains(lower, "muguangxia") {
		label := strings.TrimSpace(name)
		if label == "" {
			label = "未知程序"
		}
		return "", fmt.Errorf("所选文件不是幕光匣主程序（识别为「%s」）", label)
	}
	if strings.TrimSpace(info.FileVersion) == "" {
		return "未知版本", nil
	}
	return strings.TrimSpace(info.FileVersion), nil
}
