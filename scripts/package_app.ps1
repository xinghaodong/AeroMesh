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
    [switch]$Offline,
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

if (-not $Offline -and [string]::IsNullOrWhiteSpace($BaseUrl)) {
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
    $modeLabel = if ($Offline) { 'offline-internal' } else { 'standard' }
    Write-Output "Building AeroMesh ($Version, $modeLabel) via wails3 task build ..."
    $infoJsonPath = Join-Path $repoRoot 'build\windows\info.json'
    $manifestXmlPath = Join-Path $repoRoot 'build\windows\wails.exe.manifest'
    $origInfoBytes = $null
    $origManifestBytes = $null
    $prevViteOffline = $env:VITE_OFFLINE_BUILD
    Push-Location $repoRoot
    try {
        $frontendDist = Join-Path $repoRoot 'frontend\dist'
        if (Test-Path $frontendDist) {
            Remove-Item -Path $frontendDist -Recurse -Force
        }
        $buildArgs = @('task', 'build', "APP_VERSION=$Version")
        if ($Offline) {
            $env:VITE_OFFLINE_BUILD = 'true'
            $buildArgs += 'EXTRA_TAGS=offline'
            if (Test-Path $infoJsonPath) {
                $origInfoBytes = [System.IO.File]::ReadAllBytes($infoJsonPath)
                $neutralInfo = [ordered]@{
                    fixed = [ordered]@{
                        file_version    = $Version
                        product_version = $Version
                    }
                    info = [ordered]@{
                        '0409' = [ordered]@{
                            FileVersion     = $Version
                            ProductVersion  = $Version
                            CompanyName     = 'AeroMesh'
                            FileDescription = 'AeroMesh 三维重建工作台'
                            LegalCopyright  = '© 2026 AeroMesh'
                            ProductName     = 'AeroMesh'
                            Comments        = 'AeroMesh'
                        }
                    }
                }
                $utf8NoBomTmp = New-Object System.Text.UTF8Encoding($false)
                [System.IO.File]::WriteAllText($infoJsonPath, ($neutralInfo | ConvertTo-Json -Depth 5), $utf8NoBomTmp)
            }
            if (Test-Path $manifestXmlPath) {
                $origManifestBytes = [System.IO.File]::ReadAllBytes($manifestXmlPath)
                $utf8NoBomTmp = New-Object System.Text.UTF8Encoding($false)
                $manifestText = [System.Text.Encoding]::UTF8.GetString($origManifestBytes)
                $neutralManifest = $manifestText -replace 'name="com\.xinghaodong\.aeromesh"', 'name="com.aeromesh.desktop"'
                [System.IO.File]::WriteAllText($manifestXmlPath, $neutralManifest, $utf8NoBomTmp)
            }
        }
        & wails3 @buildArgs
        if ($LASTEXITCODE -ne 0) {
            throw "wails3 task build failed with exit $LASTEXITCODE"
        }
    } finally {
        if ($null -ne $origInfoBytes) {
            [System.IO.File]::WriteAllBytes($infoJsonPath, $origInfoBytes)
        }
        if ($null -ne $origManifestBytes) {
            [System.IO.File]::WriteAllBytes($manifestXmlPath, $origManifestBytes)
        }
        if ($null -eq $prevViteOffline) {
            Remove-Item Env:VITE_OFFLINE_BUILD -ErrorAction SilentlyContinue
        } else {
            $env:VITE_OFFLINE_BUILD = $prevViteOffline
        }
        Pop-Location
    }
}

$srcExe = Join-Path $repoRoot 'bin\aeromesh.exe'
if (-not (Test-Path $srcExe)) {
    throw "Binary not found: $srcExe (run wails3 build first or remove -SkipBuild)"
}

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null

$exeName = if ($Offline) { "aeromesh-internal-windows-amd64-$Version.exe" } else { "aeromesh-windows-amd64-$Version.exe" }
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

if ($Offline) {
    Write-Output "=== Internal Offline App Ready ==="
    Write-Output ("  Binary   : $dstExe (" + [math]::Round($exeInfo.Length / 1MB, 2) + " MB)")
    Write-Output ("  SHA-256  : $hash")
    Write-Output "  Note     : Offline build does NOT overwrite app-manifest.json and should NOT be uploaded to public GitHub Releases."
    return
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
