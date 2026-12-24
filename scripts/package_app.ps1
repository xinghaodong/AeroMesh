# ==============================================================================
# AeroMesh Client App Distribution Packager (Windows PowerShell)
# 1. Optionally runs `wails3 build` (unless -SkipBuild is set).
# 2. Copies bin\aeromesh.exe -> dist-app\aeromesh-windows-amd64-<Version>.exe.
# 3. Computes size + SHA-256 and writes dist-app\app-manifest.json automatically.
# ==============================================================================

param(
    [string]$Version = '',
    [string]$MinEngineVersion = '3.8.7-aeromesh.4',
    [string]$Notes = '',
    [string]$OutDir = '',
    [string]$ReleaseTag = 'engine-3.8.7-aeromesh.5',
    [string]$BaseUrl = '',
    [switch]$SkipBuild
)

$ErrorActionPreference = 'Stop'

$repoRoot = Split-Path -Parent $PSScriptRoot
if ([string]::IsNullOrWhiteSpace($Version)) {
    $taskfilePath = Join-Path $repoRoot 'Taskfile.yml'
    if (Test-Path $taskfilePath) {
        $tfLine = Select-String -Path $taskfilePath -Pattern '^\s*APP_VERSION:\s*"?([^"\s#]+)"?' | Select-Object -First 1
        if ($tfLine) {
            $Version = $tfLine.Matches[0].Groups[1].Value.Trim()
        }
    }
    if ([string]::IsNullOrWhiteSpace($Version)) {
        throw 'Failed to read APP_VERSION from Taskfile.yml; please pass -Version explicitly.'
    }
}
if ([string]::IsNullOrWhiteSpace($Notes)) {
    $Notes = "AeroMesh v$Version"
}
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
        throw 'Failed to read git origin URL; please pass -BaseUrl explicitly.'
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
    throw "Binary not found: $srcExe (run wails3 build first or remove -SkipBuild)"
}

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null

$exeName = "aeromesh-windows-amd64-$Version.exe"
$dstExe = Join-Path $OutDir $exeName
$manifestPath = Join-Path $OutDir 'app-manifest.json'

Copy-Item -Path $srcExe -Destination $dstExe -Force

$exeInfo = Get-Item $dstExe
$sha256 = [System.Security.Cryptography.SHA256]::Create()
$fs = [System.IO.File]::OpenRead($dstExe)
try {
    $hash = ([System.BitConverter]::ToString($sha256.ComputeHash($fs)) -replace '-', '').ToLowerInvariant()
} finally {
    $fs.Dispose()
    $sha256.Dispose()
}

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
