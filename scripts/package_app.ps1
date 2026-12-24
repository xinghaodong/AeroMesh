# ==============================================================================
# AeroMesh Client App Distribution Packager (Windows PowerShell)
# 1. Optionally runs `wails3 build` (unless -SkipBuild is set).
# 2. Copies bin\aeromesh.exe -> dist-app\aeromesh-windows-amd64-<Version>.exe.
# 3. Computes size + SHA-256 and writes dist-app\app-manifest.json automatically.
# ==============================================================================

param(
    [string]$Version = '0.1.0',
    [string]$MinEngineVersion = '3.8.7-aeromesh.4',
    [string]$Notes = 'AeroMesh Windows x64 桌面客户端',
    [string]$OutDir = '',
    [string]$ReleaseTag = '',
    [string]$BaseUrl = '',
    [switch]$SkipBuild
)

$ErrorActionPreference = 'Stop'

$repoRoot = Split-Path -Parent $PSScriptRoot
if ([string]::IsNullOrWhiteSpace($OutDir)) {
    $OutDir = Join-Path $repoRoot 'dist-app'
}
if ([string]::IsNullOrWhiteSpace($ReleaseTag)) {
    $ReleaseTag = "v$Version"
}

if ([string]::IsNullOrWhiteSpace($BaseUrl)) {
    $origin = (git -C $repoRoot remote get-url origin 2>$null)
    if ($origin) {
        $origin = $origin.Trim() -replace '\.git$', ''
        if ($origin -match '^git@github\.com:(.+)$') {
            $origin = 'https://' + 'github.com/' + $Matches[1]
        }
        $BaseUrl = "$origin/releases/download/$ReleaseTag"
    } else {
        throw '无法自动读取 git origin，请显式传入 -BaseUrl'
    }
}

if (-not $SkipBuild) {
    Write-Output "Building AeroMesh ($Version) via wails3 task build APP_VERSION=$Version ..."
    Push-Location $repoRoot
    try {
        & wails3 task build "APP_VERSION=$Version"
        if ($LASTEXITCODE -ne 0) {
            throw "wails3 task build failed with exit $LASTEXITCODE"
        }
    } finally {
        Pop-Location
    }
}

$srcExe = Join-Path $repoRoot 'bin\aeromesh.exe'
if (-not (Test-Path $srcExe)) {
    throw "未找到编译产物: $srcExe（请先执行 wails3 build 或去掉 -SkipBuild）"
}

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null

$exeName = "aeromesh-windows-amd64-$Version.exe"
$dstExe = Join-Path $OutDir $exeName
$manifestPath = Join-Path $OutDir 'app-manifest.json'

Copy-Item -Path $srcExe -Destination $dstExe -Force

$exeInfo = Get-Item $dstExe
$hash = (Get-FileHash -Path $dstExe -Algorithm SHA256).Hash.ToLowerInvariant()

$manifest = [ordered]@{
    version          = $Version
    minEngineVersion = $MinEngineVersion
    platform         = 'windows'
    arch             = 'amd64'
    size             = [int64]$exeInfo.Length
    sha256           = $hash
    urls             = @(
        "$($BaseUrl.TrimEnd('/'))/$exeName"
    )
    notes            = $Notes
}

$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
[System.IO.File]::WriteAllText($manifestPath, ($manifest | ConvertTo-Json -Depth 4), $utf8NoBom)

Write-Output "=== App Package Ready ==="
Write-Output ("  Binary   : $dstExe (" + [math]::Round($exeInfo.Length / 1MB, 2) + " MB)")
Write-Output ("  SHA-256  : $hash")
Write-Output ("  Manifest : $manifestPath")
Write-Output ("  Upload both files to GitHub Release tag: $ReleaseTag")
