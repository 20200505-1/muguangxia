package main

// appIdentifier 是 mygo.json 里的应用标识，也是 Windows 里开机启动项
// （HKCU\...\Run）、卸载项和文件关联 ProgID 的前缀。必须与 mygo.json 的
// identifier 保持一致（identity_test.go 会校验）。
const appIdentifier = "com.muguangxia.desktop"

// legacyAppIdentifier 是改名前的旧标识。旧版本写入的开机启动项、文件关联
// 和卸载项还带着这个名字，启动时由 migrateLegacyIdentity 与安装包一起迁走。
const legacyAppIdentifier = "com.zhangping.desktop"

// associatedExtensions 与 mygo.json 里的 fileAssociations 对应，顺序不限；
// 迁移旧 ProgID 和安装包清理旧关联时都按这份列表走。
var associatedExtensions = []string{
	"mp4", "m4v", "mov", "m3u8", "mkv", "webm", "flv", "ts", "m2ts",
	"avi", "wmv", "mpg", "mpeg", "rmvb", "3gp", "ogv",
}
