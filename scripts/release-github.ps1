# 生成 GitHub Release 附件：update.json + 程序文件。
#
# 用法：
#   powershell -ExecutionPolicy Bypass -File scripts\release-github.ps1 -Version 0.1.1 -NotesFile CHANGELOG.md
#   powershell -ExecutionPolicy Bypass -File scripts\release-github.ps1 -Version 0.1.1 -Notes "更新说明" -Publish
#
# 只打包软件本体（可执行文件、mpv 运行时、许可说明、图标、更新清单），
# 不包含 resources 下的任何用户数据、直播源、影视源或网址。
# GitHub Release 附件名会丢掉中文字符，所以程序附件用 muguangxia.exe，
# update.json 里的 name 仍是本地文件名 幕光匣.exe，asset 指向远端附件名。
# 生成的附件在 dist\release\v<version>\，用 -Publish 时会调用 gh 创建 Release。
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$Version,
    [string]$NotesFile = '',
    [string]$Notes = '',
    [string]$Repo = '',
    # 过渡版本用：把新版 exe 同时作为旧文件名放进清单，旧版 0.1.3 的更新白名单
    # 只认 Zhangping.exe；0.1.3.1 启动后会自己迁移成 幕光匣.exe。
    [string]$BridgeExeName = '',
    [switch]$SkipBuild,
    [switch]$Publish
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$buildOut = Join-Path $root 'build\windows-amd64'
$tag = "v$($Version.TrimStart('v'))"

if (-not $Repo) {
    $about = Get-Content -LiteralPath (Join-Path $root 'cmd\muguangxia\about.go') -Raw
    if ($about -match 'const githubRepo = "([^"]+)"') { $Repo = $Matches[1] }
    else { throw '找不到 githubRepo，请用 -Repo owner/name 指定仓库。' }
}

if (-not $SkipBuild) {
    & (Join-Path $PSScriptRoot 'build-windows.ps1')
    if ($LASTEXITCODE -ne 0) { throw "build-windows.ps1 failed with exit code $LASTEXITCODE" }
}
$exeName = '幕光匣.exe'
if (-not (Test-Path -LiteralPath (Join-Path $buildOut $exeName))) {
    throw "找不到 $buildOut\$exeName，先构建一次。"
}

if (-not $Notes) {
    if ($NotesFile -and (Test-Path -LiteralPath (Join-Path $root $NotesFile))) {
        $text = [System.IO.File]::ReadAllText((Join-Path $root $NotesFile), [System.Text.Encoding]::UTF8)
        if ($text -match "(?s)##\s*$([regex]::Escape($Version.TrimStart('v')))\s*\r?\n(.*?)(\r?\n##\s|\z)") {
            $Notes = $Matches[1].Trim()
        } else {
            $Notes = $text.Trim()
        }
    }
    if (-not $Notes) { $Notes = "幕光匣 $Version" }
}
if ($Notes.Length -gt 4000) { $Notes = $Notes.Substring(0, 4000) + '…' }

$outDir = Join-Path $root "dist\release\$tag"
if (Test-Path -LiteralPath $outDir) { Remove-Item -LiteralPath $outDir -Recurse -Force }
New-Item -ItemType Directory -Path $outDir -Force | Out-Null

# 放进 Release 的程序文件。mpv-2.dll 没升级时允许不传，update.json 会按 sha256
# 判断本地是否一致：一致就跳过不下载；新版 mpv 记得一起上传。
$manifestNames = @($exeName, 'mpv-2.dll', 'THIRD_PARTY_NOTICES.txt', 'icon.png')
$files = @()
foreach ($manifestName in $manifestNames) {
    $src = Join-Path $buildOut $manifestName
    if (-not (Test-Path -LiteralPath $src)) {
        $src = Join-Path $root $manifestName
    }
    if (-not (Test-Path -LiteralPath $src)) {
        if ($manifestName -eq 'mpv-2.dll') { continue }
        throw "缺少 $manifestName，无法生成更新清单。"
    }
    $entryName = $manifestName
    $remoteName = $manifestName
    $assetName = ''
    if ($manifestName -eq $exeName) {
        if ($BridgeExeName) {
            # 旧版 0.1.3 只认 Zhangping.exe；清单和附件都用这个旧名字做过渡。
            $entryName = $BridgeExeName
            $remoteName = $BridgeExeName
        } else {
            # GitHub Release 附件名会丢掉中文：远端叫 muguangxia.exe，清单里
            # 写明本地文件名是 幕光匣.exe，客户端下载后按本地名字覆盖。
            $remoteName = 'muguangxia.exe'
            $assetName = $remoteName
        }
    }
    Copy-Item -LiteralPath $src -Destination (Join-Path $outDir $remoteName) -Force
    $hash = (Get-FileHash -LiteralPath $src -Algorithm SHA256).Hash.ToLowerInvariant()
    $size = (Get-Item -LiteralPath $src).Length
    $entry = [ordered]@{ name = $entryName; sha256 = $hash; size = $size }
    if ($assetName) { $entry.asset = $assetName }
    $files += $entry
}
if ($BridgeExeName) {
    # 同时把新名字的程序放进附件（GitHub 附件名用 ASCII），供新用户直接下载；
    # 它不写进这次的 update.json，免得旧版 0.1.3 因为不认识新文件名而拒收。
    Copy-Item -LiteralPath (Join-Path $buildOut $exeName) -Destination (Join-Path $outDir 'muguangxia.exe') -Force
}

$manifest = [ordered]@{
    version = $Version.TrimStart('v')
    notes   = $Notes
    files   = $files
}
$utf8 = [System.Text.UTF8Encoding]::new($false)
[System.IO.File]::WriteAllText((Join-Path $outDir 'update.json'), ($manifest | ConvertTo-Json -Depth 5), $utf8)

Write-Host "Release 附件已生成：$outDir"
Get-ChildItem -LiteralPath $outDir | Select-Object Name, Length | Format-Table -AutoSize | Out-String | Write-Host

$upload = ((Get-ChildItem -LiteralPath $outDir -File | ForEach-Object { '"' + $_.FullName + '"' }) -join ' ')
if ($Publish) {
    if (-not (Get-Command gh -ErrorAction SilentlyContinue)) {
        throw '没有找到 gh CLI。请安装 GitHub CLI（https://cli.github.com/）并 gh auth login，或手动上传上面的附件。'
    }
    $notePath = Join-Path $outDir 'notes.md'
    [System.IO.File]::WriteAllText($notePath, $Notes, $utf8)
    $outNames = @(Get-ChildItem -LiteralPath $outDir -File | Where-Object { $_.Name -ne 'notes.md' } | ForEach-Object { $_.Name })
    $uploadNames = @('update.json') + $outNames | Select-Object -Unique
    $uploadArgs = @()
    foreach ($n in $uploadNames) {
        $p = Join-Path $outDir $n
        if (Test-Path -LiteralPath $p) { $uploadArgs += $p }
    }
    & gh release create $tag @uploadArgs `
        --repo $Repo --title "幕光匣 $Version" --notes-file $notePath
    if ($LASTEXITCODE -ne 0) { throw "gh release create 失败：$LASTEXITCODE" }
    Remove-Item -LiteralPath $notePath -Force
} else {
    Write-Host ''
    Write-Host "下一步（在 $Repo 创建 $tag Release 并上传这些附件；也可加 -Publish 自动执行）："
    Write-Host "  gh release create $tag --repo $Repo --title `"幕光匣 $Version`" --notes-file CHANGELOG.md $upload"
}