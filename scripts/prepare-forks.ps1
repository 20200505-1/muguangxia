# Prepares the two patched Go modules (not shipped in the repo) under .forks/.
# Requires: go on PATH, git on PATH.
[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$forks = Join-Path $root '.forks'
$patches = Join-Path $root 'patches'

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw 'go is not on PATH: add the Go bin directory to PATH first.'
}

function Get-ModuleDir([string]$module, [string]$version, [string]$dest) {
    $json = & go mod download -json "$module@$version" | Out-String
    if ($LASTEXITCODE -ne 0) { throw "go mod download $module@$version failed" }
    $info = $json | ConvertFrom-Json
    if (-not $info.Dir -or -not (Test-Path -LiteralPath $info.Dir)) {
        throw "module source not found for $module@$version"
    }
    if (Test-Path -LiteralPath $dest) {
        Get-ChildItem -LiteralPath $dest -Recurse -File -Force | ForEach-Object { $_.IsReadOnly = $false }
        Remove-Item -LiteralPath $dest -Recurse -Force
    }
    Copy-Item -LiteralPath $info.Dir -Destination $dest -Recurse
    Get-ChildItem -LiteralPath $dest -Recurse -File -Force | ForEach-Object { $_.IsReadOnly = $false }
}

$jobs = @(
    @{ Module = 'github.com/egoist/mygo'; Version = 'v0.11.1'; Dir = 'mygo'; Patch = 'mygo.patch' },
    @{ Module = 'github.com/arixbit/mygo-player'; Version = 'v0.6.2'; Dir = 'mygo-player'; Patch = 'mygo-player.patch' }
)

New-Item -ItemType Directory -Force -Path $forks | Out-Null
foreach ($job in $jobs) {
    $dest = Join-Path $forks $job.Dir
    if (Test-Path -LiteralPath $dest) {
        Get-ChildItem -LiteralPath $dest -Recurse -File -Force | ForEach-Object { $_.IsReadOnly = $false }
        Remove-Item -LiteralPath $dest -Recurse -Force
    }
    Get-ModuleDir $job.Module $job.Version $dest
    $patch = Join-Path $patches $job.Patch
    if (Test-Path -LiteralPath $patch) {
        Push-Location $dest
        try {
            & git apply --whitespace=nowarn $patch
            if ($LASTEXITCODE -ne 0) { throw "git apply failed for $($job.Patch)" }
        }
        finally { Pop-Location }
    }
    & go mod edit "-replace=$($job.Module)=./.forks/$($job.Dir)"
    if ($LASTEXITCODE -ne 0) { throw "go mod edit failed for $($job.Module)" }
}
Write-Host 'forks prepared under .forks/'