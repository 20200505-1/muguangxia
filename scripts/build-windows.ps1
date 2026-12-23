# Builds the Windows app the way MyGo ships it: GUI subsystem, embedded icon,
# version info and manifest, with the mpv runtime next to the executable.
#
# A plain `go build` links Go's console subsystem instead, so the app opens a
# black console window beside its own window and dies when that window closes.
# Build through this script or MyGo, never with bare `go build`.
[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'

$root = Split-Path -Parent $PSScriptRoot
$out = Join-Path $root 'build\windows-amd64'

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw 'go is not on PATH: add the Go bin directory (for example C:\Program Files\Go\bin) to PATH first.'
}

# The repo ships patches (patches/*.patch) instead of the patched mygo /
# mygo-player sources. On a fresh clone, materialise them under .forks/ first.
$forks = Join-Path $root '.forks'
$mygoDir = & go list -m -f '{{.Dir}}' github.com/egoist/mygo 2>$null
if ($LASTEXITCODE -ne 0 -or -not $mygoDir -or -not (Test-Path -LiteralPath (Join-Path $mygoDir 'ui\uiscale.go'))) {
    & (Join-Path $PSScriptRoot 'prepare-forks.ps1')
    if ($LASTEXITCODE -ne 0) { throw 'prepare-forks.ps1 failed' }
}

Push-Location $root
try {
    # 先清掉旧的构建输出，避免上次构建残留（包括旧版打包器复制进去的资源）
    # 被这一次的安装包一起收进去。用户数据在仓库根目录的 resources，不在这里。
    if (Test-Path -LiteralPath $out) {
        Remove-Item -LiteralPath $out -Recurse -Force
    }
    # 同时产出 Windows 安装包（muguangxia-setup-<版本>-amd64.exe），首次构建
    # 会自动下载 NSIS；没有 NSIS 或离线时可用 mygo build 的 -skip-installer。
    # mygo.json 的 resourcesExclude 排除了 resources 下的全部用户数据，
    # 所以安装包只包含软件本体，不会打包直播源、影视源、网址或互传文件。
    & go tool mygo build -platform windows/amd64
    if ($LASTEXITCODE -ne 0) { throw "mygo build failed with exit code $LASTEXITCODE" }

    $exeName = '幕光匣.exe'
    # Keep mpv-2.dll and icon.png at the repository root in step with the build;
    # the hand-built exe people double-click is 幕光匣.exe now.
    Copy-Item -LiteralPath (Join-Path $out 'mpv-2.dll') -Destination $root -Force
    if (Test-Path -LiteralPath (Join-Path $out 'icon.png')) {
        Copy-Item -LiteralPath (Join-Path $out 'icon.png') -Destination $root -Force
    }
    # The notice at the repo root is the source of truth; the bundler regenerates
    # a stock copy in $out, so overwrite it with ours for packaging/release.
    $notice = Join-Path $root 'THIRD_PARTY_NOTICES.txt'
    if (Test-Path -LiteralPath $notice) {
        Copy-Item -LiteralPath $notice -Destination (Join-Path $out 'THIRD_PARTY_NOTICES.txt') -Force
    }
    Copy-Item -LiteralPath (Join-Path $out $exeName) -Destination (Join-Path $root $exeName) -Force
    # 旧文件名不再留在仓库根目录，避免误点旧入口。
    foreach ($legacy in 'zhangping.exe', 'Zhangping.exe') {
        $p = Join-Path $root $legacy
        if (Test-Path -LiteralPath $p) { Remove-Item -LiteralPath $p -Force -ErrorAction SilentlyContinue }
    }

    Write-Host "Built $out\$exeName (also $root\$exeName)"
    $setup = Get-ChildItem -LiteralPath $out -File -Filter 'muguangxia-setup-*-amd64.exe' -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($setup) { Write-Host "Installer $($setup.FullName)" }
}
finally {
    Pop-Location
}
