<p align="center">
  <img src="zhangping-icon/png/zhangping-icon-light-1024.png" width="120" alt="幕光匣图标">
</p>

<h1 align="center">幕光匣</h1>

<p align="center">一个入口，聚合你自己的所有片源。</p>

幕光匣是一款原生桌面播放器（Go + MyGo），当前主要在 Windows 上使用。不导入任何片源也能直接播本地视频，或连自己的 Emby / Jellyfin、SMB、WebDAV、OpenList；导入自备的 TVBox 配置和 IPTV 列表后，可以跨站搜索、选集播放、播放中自动换线。

**幕光匣不内置任何片源、直播源、影视源，也不预置网站网址**：片源和网站全部由使用者自己配置。本项目主要供作者本人和身边朋友自用，按 MIT 许可开源，欢迎参考，但请自备合规的片源。

当前版本：**0.1.10**

## 功能

- **直播**：m3u / TXT 频道表，分组 + 省份归类，节目单（EPG 与央视官方节目单），线路按清晰度与延迟排序，失效自动换线，收藏置顶。
- **影视**：TVBox / CatVod 配置，跨站搜索，选集播放，线路失效自动换线，详情页线路芯片。
- **本地与私有库**：本地视频、SMB、WebDAV、OpenList、Emby / Jellyfin，支持剧集与海报墙。
- **播放**：mpv 硬解，进度记忆、自动下一集、跳过片头片尾、倍速、弹幕、外挂字幕、画中画、系统媒体控制；HLS 默认启用保守的「M3U8 净化」，在本地代理里清理插播广告切片并保留正片，检测不可靠时自动回退原始清单（可在设置 → 播放净化里关闭）。
- **手机遥控**：同网扫码接入，「看直播」与「搜影视」两种模式互斥折叠；手机上可以搜片、选集、换线并直接在电脑上开播。
- **互传**：按 LocalSend 协议与同网设备互传文件；收到文件请求时在任意页面弹窗确认，默认收进软件目录下的「互传文件」。
- **网站**：内置浏览器可以打开自己添加的网站，支持站内搜索、镜像与全网聚合搜索；**不预置任何网址**。
- **网络测速**：设置 → 网络工具 → 网络测速，接入中国信通院「全球网测」官方测速节点；参考华为式选点思路，先 TCP 探测候选节点，再对延迟最低的前 3 个节点并行申请会话并按 TCP 与会话响应综合择优。页面提供表盘、下载/上传/延迟/抖动/丢包评级卡、独立下载与上传渐变走势图、1 GB 下载与 100 MB 上传耗时估算和网络指南；测速记录使用 AES-256-GCM 加密保存在本机，不保存出口 IP，官方节点不可用时回退 Cloudflare 备用节点。
- **界面**：三套主题（影院深色 / 玻璃拟态 / 深空蓝）、四档沉浸光感（强 / 均衡 / 弱 / 关）、无边框窗口、统一动效；设置页限宽居中，窄窗自动收起侧栏。

## 下载与更新

- 安装包与增量更新清单同步发布在 Gitee Releases 与 GitHub Releases：国内优先使用 Gitee 下载安装包；软件内更新包也优先从 Gitee 下载，失败自动切换 GitHub，并在界面显示当前源、进度、下载速度、已用时间与预计剩余时间。
- 程序文件为 `幕光匣.exe`。设置页「检查更新」只下载和本地校验值不一致的文件，替换安装目录下的同名程序文件后自动重启（或退出时静默覆盖，下次启动生效）。安装、升级都是覆盖安装，安装位置和主要文件不变。
- 官网：<https://20200505-1.github.io/muguangxia/>，设置页「关于」提供「打开官网」按钮。
- 设置页「检查更新」带「自动更新」开关（默认开启）：启动时自动检查并后台下载，退出软件时自动覆盖安装；关闭后只能手动检查。新安装包沿用原安装位置与升级标识，可直接覆盖旧版并清理旧程序名。
- 设置页「检查更新 → 手动替换程序」可以选择已下载的新版 `幕光匣.exe`，自动退出、覆盖并重启，避免运行中直接复制同名程序被 Windows 拦截；旧版正在托盘运行时如需手动复制，请先从托盘菜单退出幕光匣。
- 设置页「桌面图标」可以一键创建或修复桌面「幕光匣」快捷方式，按当前程序位置重建图标并刷新系统图标缓存。
- **直播源、影视源、网址、播放历史、互传文件等用户数据不在替换清单里**，更新与卸载都不会删除。

## 运行数据

程序固定读写 `%APPDATA%\幕光匣`（便携版会把它联接/复制到程序目录旁的 `resources`）。从旧版（`Zhangping.exe`、`%APPDATA%\zhangping` / `掌屏` 等）升级时会自动迁移旧程序文件名、旧数据目录和 WebView2 登录数据，原有数据保持不变。主要文件：

| 文件 | 用途 |
| --- | --- |
| `source.json` | 当前启用的影视源 / 直播源地址与备用源列表 |
| `source-config.json` | 影视配置缓存 |
| `source-live.json` | 直播频道缓存（按源表解析生成，可删，会自动重建） |
| `web-sites.json` | 自己添加的网站（初始为空，不预置） |
| `history.json` / `favorites.json` | 播放历史、追剧 |
| `preferences.json` | 音量、主题、光感、遥控、互传等偏好 |

直播源表、影视配置与网站由使用者自己维护，仓库和安装包里都不带。

## 构建

环境：Go 1.27.4+、Git、MyGo 构建工具（随 `go.mod` 的 tool 依赖提供）、`mpv-2.dll` 放在仓库根目录（也可从 Release 附件获取）。

仓库不携带修改过的 mygo / mygo-player 源码，只放了两份补丁（见 [`patches/README.md`](patches/README.md)）。首次构建前先准备本地补丁模块：

```powershell
powershell -ExecutionPolicy Bypass -File scripts\prepare-forks.ps1
```

```powershell
# Windows：产出 build\windows-amd64\幕光匣.exe 与安装包，并把 exe 复制到仓库根目录（缺 .forks 时自动先跑上一步）
powershell -ExecutionPolicy Bypass -File scripts\build-windows.ps1
```

```bash
go tool mygo dev                                                  # 开发运行
go tool mygo build -platform windows/amd64 -skip-installer       # 仅构建
```

## 发布（GitHub Releases）

`scripts\release-github.ps1` 会在本地构建、生成 `update.json`（版本号、更新说明、每个文件的 sha256 与大小），并提示把附件上传到对应 tag 的 Release：

```powershell
powershell -ExecutionPolicy Bypass -File scripts\release-github.ps1 -Version 0.1.4 -NotesFile CHANGELOG.md
```

需要上传的 Release 附件：`update.json`、`muguangxia.exe`（GitHub 附件名不支持中文，客户端的清单里用 `asset` 标明远端下载名，下载后保存为 `幕光匣.exe`）、`mpv-2.dll`（没变可以不带）、`THIRD_PARTY_NOTICES.txt`、`icon.png`，以及安装包 `muguangxia-setup-<版本>-amd64.exe`。从旧版 0.1.3 自动升级的过渡版本发布时，脚本加 `-BridgeExeName Zhangping.exe`，让旧客户端能先下到新版二进制，再由新版自己迁移成 `幕光匣.exe`。客户端的更新地址由 `cmd/muguangxia/about.go` 里的 `githubRepo` 决定。安装包与构建输出不会打包 `resources` 下的任何用户数据、直播源、影视源或网址。

## 引用与许可

- 本项目基于 [arixbit/xiaomu-desktop](https://github.com/arixbit/xiaomu-desktop)（MIT）二次开发：沿用其应用结构与多源播放方案，并做了改名、精简、界面重做和自用功能调整；上游版权声明保留在 [LICENSE](LICENSE)。
- 界面与构建基础：[MyGo](https://github.com/egoist/mygo)（MIT）。
- 播放后端：[mygo-player](https://github.com/arixbit/mygo-player)（MIT），动态链接 libmpv（LGPL-2.1-or-later）。
- 互传按 LocalSend 公开协议自行实现，未复制其代码。
- 其余 Go 依赖及第三方组件授权见 [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt)。

## 致谢与说明

感谢上游作者的开源工作。本项目主要供作者本人和身边朋友自用，软件本体不包含任何直播源、影视源或网址；使用者需自行确保所配置片源的来源合法合规。
