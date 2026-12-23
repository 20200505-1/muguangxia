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
    & go tool mygo build -platform windows/amd64 -skip-installer
    if ($LASTEXITCODE -ne 0) { throw "mygo build failed with exit code $LASTEXITCODE" }

    # The hand-built zhangping.exe at the repository root is what people double-click;
    # keep it in step with the build instead of leaving a console-subsystem binary there.
    foreach ($name in 'mpv-2.dll', 'icon.png') {
        Copy-Item -LiteralPath (Join-Path $out $name) -Destination $root -Force
    }
    # The notice at the repo root is the source of truth; the bundler regenerates
    # a stock copy in $out, so overwrite it with ours for packaging/release.
    $notice = Join-Path $root 'THIRD_PARTY_NOTICES.txt'
    if (Test-Path -LiteralPath $notice) {
        Copy-Item -LiteralPath $notice -Destination (Join-Path $out 'THIRD_PARTY_NOTICES.txt') -Force
    }
    Copy-Item -LiteralPath (Join-Path $out 'Zhangping.exe') -Destination (Join-Path $root 'zhangping.exe') -Force

    Write-Host "Built $out\Zhangping.exe (also $root\zhangping.exe)"
}
finally {
    Pop-Location
}
