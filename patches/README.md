# 本地依赖补丁（mygo / mygo-player）

掌屏用到的两个 Go 模块在官方版本之上打了很小的补丁，补丁以 unified diff 形式放在本目录，
不复制第三方源码，只记录我们改动的文件。

| 模块 | 基线版本（go.mod 里 require 的版本） | 上游仓库 | 许可 | 补丁 |
| --- | --- | --- | --- | --- |
| `github.com/egoist/mygo` | v0.11.1 | https://github.com/egoist/mygo | MIT | `mygo.patch` |
| `github.com/arixbit/mygo-player` | v0.6.2 | https://github.com/arixbit/mygo-player | MIT | `mygo-player.patch` |

补丁内容：

- **mygo.patch**：界面整体放大（`ui.SetTextScale` / `ui.SetIconScale`、`ui/uiscale.go`）、
  窗口满幅客户区（`WindowOptions.FullBleed` 及窗口边框处理）、Windows 文字与布局的配套调整。
  共 12 个文件（2 个新增、10 个修改）。
- **mygo-player.patch**：Windows 软件渲染回退与帧诊断、颜色提示、截图与统计的小修正。
  共 15 个文件（3 个新增、10 个修改、2 个删除：internal/mpv/syscall_native.go 与 syscall_other.go，改走通用绑定路径）。

构建前运行 `scripts/prepare-forks.ps1`：它会用 `go mod download` 取回上表两个基线版本的官方源码，
复制到 `.forks/`（已 gitignore），再执行 `git apply` 打上补丁，并把 `go.mod` 的 `replace`
指向本地副本。`scripts/build-windows.ps1` 检测到补丁尚未准备时会自动调用它。

两个模块均沿用 MIT 许可；补丁同样以 MIT 许可发布，版权归 Zhangping contributors 所有，
原版权归各上游作者所有（见仓库根目录 `LICENSE` 与 `THIRD_PARTY_NOTICES.txt`）。