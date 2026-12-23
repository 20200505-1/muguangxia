# 生成 GitHub Release 附件：update.json + 程序文件。
#
# 用法：
#   powershell -ExecutionPolicy Bypass -File scripts\release-github.ps1 -Version 0.1.1 -NotesFile CHANGELOG.md
#   powershell -ExecutionPolicy Bypass -File scripts\release-github.ps1 -Version 0.1.1 -Notes "更新说明" -Publish
#
# 只打包软件本体（可执行文件、mpv 运行时、许可说明、图标、更新清单），
# 不包含 resources 下的任何用户数据、直播源、影视源或网址。
# 生成的附件在 dist\release\v<version>\，用 -Publish 时会调用 gh 创建 Release。
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$Version,
    [string]$NotesFile = '',
    [string]$Notes = '',
    [string]$Repo = '',
    [switch]$SkipBuild,
    [switch]$Publish
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$buildOut = Join-Path $root 'build\windows-amd64'
$tag = "v$($Version.TrimStart('v'))"

if (-not $Repo) {
    $about = Get-Content -LiteralPath (Join-Path $root 'cmd\zhangping\about.go') -Raw
    if ($about -match 'const githubRepo = "([^"]+)"') { $Repo = $Matches[1] }
    else { throw '找不到 githubRepo，请用 -Repo owner/name 指定仓库。' }
}

if (-not $SkipBuild) {
    & (Join-Path $PSScriptRoot 'build-windows.ps1')
    if ($LASTEXITCODE -ne 0) { throw "build-windows.ps1 failed with exit code $LASTEXITCODE" }
}
if (-not (Test-Path -LiteralPath (Join-Path $buildOut 'Zhangping.exe'))) {
    throw "找不到 $buildOut\Zhangping.exe，先构建一次。"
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
    if (-not $Notes) { $Notes = "掌屏 $Version" }
}
if ($Notes.Length -gt 4000) { $Notes = $Notes.Substring(0, 4000) + '…' }

$outDir = Join-Path $root "dist\release\$tag"
if (Test-Path -LiteralPath $outDir) { Remove-Item -LiteralPath $outDir -Recurse -Force }
New-Item -ItemType Directory -Path $outDir -Force | Out-Null

# 放进 Release 的程序文件。mpv-2.dll 没升级时允许不传，update.json 会按 sha256
# 判断本地是否一致：一致就跳过不下载；新版 mpv 记得一起上传。
$names = @('Zhangping.exe', 'mpv-2.dll', 'THIRD_PARTY_NOTICES.txt', 'icon.png')
$files = @()
foreach ($name in $names) {
    $src = Join-Path $buildOut $name
    if (-not (Test-Path -LiteralPath $src)) {
        $src = Join-Path $root $name
    }
    if (-not (Test-Path -LiteralPath $src)) {
        if ($name -eq 'mpv-2.dll') { continue }
        throw "缺少 $name，无法生成更新清单。"
    }
    Copy-Item -LiteralPath $src -Destination (Join-Path $outDir $name) -Force
    $hash = (Get-FileHash -LiteralPath $src -Algorithm SHA256).Hash.ToLowerInvariant()
    $size = (Get-Item -LiteralPath $src).Length
    $files += [ordered]@{ name = $name; sha256 = $hash; size = $size }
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
    & gh release create $tag $outDir\update.json $outDir\Zhangping.exe $outDir\mpv-2.dll $outDir\THIRD_PARTY_NOTICES.txt $outDir\icon.png `
        --repo $Repo --title "掌屏 $Version" --notes-file $notePath
    if ($LASTEXITCODE -ne 0) { throw "gh release create 失败：$LASTEXITCODE" }
    Remove-Item -LiteralPath $notePath -Force
} else {
    Write-Host ''
    Write-Host "下一步（在 $Repo 创建 $tag Release 并上传这些附件；也可加 -Publish 自动执行）："
    Write-Host "  gh release create $tag --repo $Repo --title `"掌屏 $Version`" --notes-file CHANGELOG.md $upload"
}