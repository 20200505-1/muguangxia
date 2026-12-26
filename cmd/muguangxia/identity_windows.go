//go:build windows

package main

import (
	"errors"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	advapi32DLL        = windows.NewLazySystemDLL("advapi32.dll")
	procRegSetValueExW = advapi32DLL.NewProc("RegSetValueExW")
)

// setRegValue 写一个任意类型的注册表值。x/sys/windows/registry 只暴露了
// SZ/BINARY/DWORD 等具名 setter，没法原样写 REG_NONE，所以直接调
// RegSetValueExW。
func setRegValue(k registry.Key, name string, typ uint32, data []byte) error {
	pname, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	var pdata *byte
	if len(data) > 0 {
		pdata = &data[0]
	}
	r1, _, e1 := procRegSetValueExW.Call(uintptr(k), uintptr(unsafe.Pointer(pname)), 0, uintptr(typ), uintptr(unsafe.Pointer(pdata)), uintptr(len(data)))
	if r1 != 0 {
		return e1
	}
	return nil
}

// migrateLegacyIdentity 把旧应用标识 com.zhangping.desktop 留在当前用户
// 注册表里的东西搬到 com.muguangxia.desktop：开机启动项、任务管理器的
// 「启动」页开关、文件关联 ProgID 和「打开方式」列表。卸载项由新安装包
// 迁移（连同换掉 Uninstall.exe），运行时不碰它，免得旧卸载器删不到新键。
// 全部是尽力而为：任何一步失败都不该拦住软件启动。
func migrateLegacyIdentity() {
	migrateLegacyIdentityAt(registry.CURRENT_USER, "")
}

func migrateLegacyIdentityAt(root registry.Key, prefix string) {
	p := func(rel string) string {
		if prefix == "" {
			return rel
		}
		return prefix + `\` + rel
	}
	migrateLegacyValue(root, p(`Software\Microsoft\Windows\CurrentVersion\Run`))
	migrateLegacyValue(root, p(`Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`))
	migrateLegacyProgIDs(root, p)
}

// migrateLegacyValue 把 keyPath 下旧标识的值原样搬到新标识（新值已经存在就
// 不覆盖），再删掉旧值。Run 是 REG_SZ，StartupApproved 是二进制，所以按
// 读到的原始类型和字节搬运。
func migrateLegacyValue(root registry.Key, keyPath string) {
	k, err := registry.OpenKey(root, keyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	data, typ, err := readRegValue(k, legacyAppIdentifier)
	if err != nil {
		return
	}
	if !regHasValue(k, appIdentifier) {
		_ = setRegValue(k, appIdentifier, typ, data)
	}
	_ = k.DeleteValue(legacyAppIdentifier)
}

func migrateLegacyProgIDs(root registry.Key, p func(string) string) {
	for _, ext := range associatedExtensions {
		oldProg := legacyAppIdentifier + "." + ext
		newProg := appIdentifier + "." + ext
		// 用户把旧 ProgID 设成了默认打开方式（UserChoice 带哈希，改不了），
		// 留着旧键才能继续用幕光匣打开这种文件。
		if strings.EqualFold(userChoiceProgID(root, p, ext), oldProg) {
			continue
		}
		oldPath := p(`Software\Classes\` + oldProg)
		newPath := p(`Software\Classes\` + newProg)
		oldExists := regKeyExists(root, oldPath)
		if oldExists && !regKeyExists(root, newPath) {
			copyRegTree(root, oldPath, newPath)
		}
		migrateOpenWithProgid(root, p(`Software\Classes\.`+ext+`\OpenWithProgids`), oldProg, newProg)
		if oldExists {
			deleteRegTree(root, oldPath)
		}
	}
}

func migrateOpenWithProgid(root registry.Key, keyPath, oldProg, newProg string) {
	k, err := registry.OpenKey(root, keyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	data, typ, err := readRegValue(k, oldProg)
	if err != nil {
		return
	}
	if !regHasValue(k, newProg) {
		_ = setRegValue(k, newProg, typ, data)
	}
	_ = k.DeleteValue(oldProg)
}

func userChoiceProgID(root registry.Key, p func(string) string, ext string) string {
	path := p(`Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\.` + ext + `\UserChoice`)
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, err := k.GetStringValue("ProgId")
	if err != nil {
		return ""
	}
	return v
}

func regKeyExists(root registry.Key, path string) bool {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	_ = k.Close()
	return true
}

func regHasValue(k registry.Key, name string) bool {
	_, _, err := k.GetValue(name, nil)
	return err == nil || errors.Is(err, windows.ERROR_MORE_DATA)
}

func readRegValue(k registry.Key, name string) ([]byte, uint32, error) {
	n, typ, err := k.GetValue(name, nil)
	if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
		return nil, 0, err
	}
	if n == 0 {
		return []byte{}, typ, nil
	}
	buf := make([]byte, n)
	n, typ, err = k.GetValue(name, buf)
	if err != nil {
		return nil, 0, err
	}
	return buf[:n], typ, nil
}

func copyRegTree(root registry.Key, src, dst string) {
	sk, err := registry.OpenKey(root, src, registry.QUERY_VALUE|registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return
	}
	defer sk.Close()
	dk, _, err := registry.CreateKey(root, dst, registry.SET_VALUE|registry.CREATE_SUB_KEY)
	if err != nil {
		return
	}
	defer dk.Close()
	if names, err := sk.ReadValueNames(-1); err == nil {
		for _, name := range names {
			data, typ, err := readRegValue(sk, name)
			if err == nil {
				_ = setRegValue(dk, name, typ, data)
			}
		}
	}
	if subs, err := sk.ReadSubKeyNames(-1); err == nil {
		for _, sub := range subs {
			copyRegTree(root, src+`\`+sub, dst+`\`+sub)
		}
	}
}

// deleteRegTree 自己从叶子往上删：registry.DeleteKey 只删空键，不会递归。
func deleteRegTree(root registry.Key, path string) {
	k, err := registry.OpenKey(root, path, registry.ENUMERATE_SUB_KEYS|registry.SET_VALUE)
	if err != nil {
		return
	}
	subs, _ := k.ReadSubKeyNames(-1)
	_ = k.Close()
	for _, sub := range subs {
		deleteRegTree(root, path+`\`+sub)
	}
	_ = registry.DeleteKey(root, path)
}
