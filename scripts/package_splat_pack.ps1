# =====================================================================
# AeroMesh Gaussian Splatting Extension Pack Builder (Brush + gotiler)
# Usage:
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\package_splat_pack.ps1
# =====================================================================
param(
  [string]$Version = "1.0.0-brush.f0c682c-gotiler.3.2.0",
  [string]$BrushDir = "D:\AeroMesh\tools\brush-main",
  [string]$GotilerDir = "D:\AeroMesh\tools\gotiler-v3.2.0",
  [string]$OutDir = "dist-splat",
  [string]$ReleaseTag = "engine-3.8.7-aeromesh.5",
  [string]$BaseUrl = "",
  [string]$Notes = "AeroMesh Gaussian Splatting extension pack (Brush 1.0 + gotiler v3.2.0)"
)

$ErrorActionPreference = 'Stop'

if (-not $BaseUrl) {
  $BaseUrl = "https://github.com/xinghaodong/AeroMesh/releases/download/$ReleaseTag"
}

$brushExe = Join-Path $BrushDir "brush.exe"
if (-not (Test-Path $brushExe)) {
  $brushExe = Join-Path $BrushDir "brush_app.exe"
}
if (-not (Test-Path $brushExe)) {
  throw "brush executable not found under $BrushDir"
}

$gotilerExe = Join-Path $GotilerDir "gotiler.exe"
if (-not (Test-Path $gotilerExe)) {
  throw "gotiler.exe not found under $GotilerDir"
}

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$stageDir = Join-Path $OutDir "_stage"
if (Test-Path $stageDir) { Remove-Item $stageDir -Recurse -Force }
New-Item -ItemType Directory -Force -Path $stageDir | Out-Null

# Copy Brush binary and license/metadata
Copy-Item $brushExe (Join-Path $stageDir "brush.exe") -Force
foreach ($name in @("LICENSE", "README.md", "CHANGELOG.md", "BUILD_INFO.txt")) {
  $p = Join-Path $BrushDir $name
  if (Test-Path $p) {
    Copy-Item $p (Join-Path $stageDir "brush-$name") -Force
  }
}

# Copy gotiler binary, PROJ share data, and license/third-party notices
Copy-Item $gotilerExe (Join-Path $stageDir "gotiler.exe") -Force
$shareSrc = Join-Path $GotilerDir "share"
if (Test-Path $shareSrc) {
  Copy-Item $shareSrc (Join-Path $stageDir "share") -Recurse -Force
}
foreach ($name in @("LICENSE.md", "THIRD-PARTY-LICENSES.md", "README.md")) {
  $p = Join-Path $GotilerDir $name
  if (Test-Path $p) {
    Copy-Item $p (Join-Path $stageDir "gotiler-$name") -Force
  }
}

$unpackedSize = [int64]((Get-ChildItem $stageDir -Recurse -File | Measure-Object Length -Sum).Sum)
$zipName = "aeromesh-splat-windows-amd64-$Version.zip"
$zipPath = Join-Path $OutDir $zipName
if (Test-Path $zipPath) { Remove-Item $zipPath -Force }

Write-Host "Compressing $zipName ..."
Add-Type -AssemblyName System.IO.Compression.FileSystem
[System.IO.Compression.ZipFile]::CreateFromDirectory($stageDir, (Resolve-Path $OutDir).Path + "\" + $zipName, [System.IO.Compression.CompressionLevel]::Optimal, $false)

# Compute SHA-256 without relying on Get-FileHash module path
$sha = [System.Security.Cryptography.SHA256]::Create()
$fs = [System.IO.File]::OpenRead($zipPath)
try {
  $hash = ([System.BitConverter]::ToString($sha.ComputeHash($fs)) -replace '-', '').ToLowerInvariant()
} finally {
  $fs.Close()
  $sha.Dispose()
}

$zipSize = [int64](Get-Item $zipPath).Length
$manifest = [ordered]@{
  schemaVersion = 1
  version       = $Version
  platform      = "windows"
  arch          = "amd64"
  size          = $zipSize
  unpackedSize  = $unpackedSize
  sha256        = $hash
  urls          = @(
    "$($BaseUrl.TrimEnd('/'))/$zipName"
  )
  notes         = $Notes
}

$manifestPath = Join-Path $OutDir "splat-manifest.json"
$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
[System.IO.File]::WriteAllText($manifestPath, ($manifest | ConvertTo-Json -Depth 4), $utf8NoBom)
Remove-Item $stageDir -Recurse -Force

Write-Host ("Done! Zip: {0} ({1:F2} MB), Unpacked: {2:F2} MB" -f $zipPath, ($zipSize / 1MB), ($unpackedSize / 1MB))
Write-Host ("SHA256: {0}" -f $hash)
Write-Host ("Manifest: {0}" -f $manifestPath)
