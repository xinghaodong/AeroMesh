# ==============================================================================
# AeroMesh Engine Distribution Packager (Windows PowerShell)
# 1. Pre-package self-checks (patches, libktx, Obj2Tiles --help, terrain venv).
#    Fails immediately if any check fails.
# 2. Packs clean archive via 7z.exe, excluding nodeodx/data, tmp, tests,
#    __pycache__, and engine.json.
# 3. Computes archive size, trimmed unpacked size, SHA-256, and writes
#    engine-manifest.json.
# ==============================================================================

param(
    [string]$SourceRoot = 'D:\xuexi\go\stage05-verify\engine-portable',
    [string]$OutDir = 'D:\xuexi\go\aeromesh\dist-engine',
    [string]$Version = '3.8.7-aeromesh.5',
    [string]$ReleaseTag = '',
    [string]$BaseUrl = '',
    [switch]$IncludeNodeODX
)

$ErrorActionPreference = 'Stop'

if ([string]::IsNullOrWhiteSpace($ReleaseTag)) {
    $ReleaseTag = "engine-$Version"
}
if ([string]::IsNullOrWhiteSpace($BaseUrl)) {
    $BaseUrl = "https://github.com/xinghaodong/AeroMesh/releases/download/$ReleaseTag"
}

$sourceClean = [System.IO.Path]::GetFullPath($SourceRoot)

# ==============================================================================
# 1. Pre-package Self-Check
# ==============================================================================
Write-Output "=== Pre-package Self-Check ($sourceClean) ==="

$requiredFiles = @(
    @{ Label = 'ODX entry (run.py)';       RelPath = 'odx\run.py' },
    @{ Label = 'Patch: ogctiles.py';       RelPath = 'odx\modules\ogctiles.py' },
    @{ Label = 'Patch: config.py';         RelPath = 'odx\modules\config.py' },
    @{ Label = 'Patch: mesh.py';           RelPath = 'odx\modules\mesh.py' },
    @{ Label = 'Patch: splitmerge.py';     RelPath = 'odx\stages\splitmerge.py' },
    @{ Label = 'Patch: tiler.py';          RelPath = 'odx\modules\tiles\tiler.py' },
    @{ Label = 'Patch: dem/merge.py';      RelPath = 'odx\modules\dem\merge.py' },
    @{ Label = 'Binary: Obj2Tiles.exe';    RelPath = 'odx\SuperBuild\install\bin\Obj2Tiles.exe' },
    @{ Label = 'Binary: PoissonRecon.exe'; RelPath = 'odx\SuperBuild\install\bin\PoissonRecon.exe' },
    @{ Label = 'Native libktx (ktx.dll)';  RelPath = 'odx\SuperBuild\install\bin\ktx.dll' },
    @{ Label = 'Engine venv Python';       RelPath = 'odx\venv\Scripts\python.exe' }
)
if ($IncludeNodeODX) {
    $requiredFiles += @{ Label = 'NodeODX executable'; RelPath = 'nodeodx\nodeodx.exe' }
}

foreach ($item in $requiredFiles) {
    $fullPath = Join-Path $sourceClean $item.RelPath
    if (-not (Test-Path -LiteralPath $fullPath -PathType Leaf)) {
        throw "Self-check FAILED: missing $($item.Label) at $fullPath"
    }
    $len = (Get-Item -LiteralPath $fullPath).Length
    Write-Output ("  [OK] {0,-28} ({1} bytes)" -f $item.Label, $len)
}

# Check Obj2Tiles.exe --help exit code is 0 (CommandLineParser writes help text to stderr)
$obj2tilesExe = Join-Path $sourceClean 'odx\SuperBuild\install\bin\Obj2Tiles.exe'
$prevEAP = $ErrorActionPreference
$ErrorActionPreference = 'Continue'
$helpOut = & $obj2tilesExe --help 2>&1 | ForEach-Object { $_.ToString() }
$objExit = $LASTEXITCODE
$ErrorActionPreference = $prevEAP
if ($objExit -ne 0) {
    throw "Self-check FAILED: Obj2Tiles.exe --help exited with code $objExit"
}
$objVerLine = ($helpOut | Where-Object { $_.Trim() -ne '' } | Select-Object -First 1)
Write-Output ("  [OK] Obj2Tiles.exe --help         (exit=0, {0})" -f $objVerLine)

# Check pymartini and quantized_mesh_encoder import in engine venv
$venvPy = Join-Path $sourceClean 'odx\venv\Scripts\python.exe'
$prevEAP = $ErrorActionPreference
$ErrorActionPreference = 'Continue'
$importOut = & $venvPy -c "import pymartini, quantized_mesh_encoder; print('ok')" 2>&1 | ForEach-Object { $_.ToString() }
$pyExit = $LASTEXITCODE
$ErrorActionPreference = $prevEAP
if ($pyExit -ne 0 -or ($importOut -join "`n").Trim() -ne 'ok') {
    throw "Self-check FAILED: venv terrain package import failed (exit=$pyExit): $($importOut -join ' ')"
}
Write-Output "  [OK] venv terrain imports         (pymartini + quantized_mesh_encoder: ok)"

# Verify tiler.py patches (skip 2D DEM static tiles + parallel orthophoto tiles)
$tilerPy = Join-Path $sourceClean 'odx\modules\tiles\tiler.py'
$tilerText = Get-Content -LiteralPath $tilerPy -Raw -Encoding UTF8
if ($tilerText -notmatch '\[AeroMesh\] Skipping 2D DEM static tiles') {
    throw "Self-check FAILED: tiler.py is missing the AeroMesh skip-DEM-tiles patch ($tilerPy)"
}
if ($tilerText -notmatch '\[AeroMesh\] Orthophoto tiles 并行切片启动') {
    throw "Self-check FAILED: tiler.py is missing the AeroMesh parallel orthophoto tiles patch ($tilerPy)"
}
Write-Output "  [OK] Patch: tiler.py              (skip DEM 2D tiles + parallel orthophoto tiles)"

# Verify dem/merge.py and splitmerge.py parallel DEM merge patches
$mergePy = Join-Path $sourceClean 'odx\modules\dem\merge.py'
$mergeText = Get-Content -LiteralPath $mergePy -Raw -Encoding UTF8
if ($mergeText -notmatch '\[AeroMesh\] DEM 合并并行启动') {
    throw "Self-check FAILED: dem/merge.py is missing the AeroMesh parallel DEM merge patch ($mergePy)"
}
$splitMergePy = Join-Path $sourceClean 'odx\stages\splitmerge.py'
$splitMergeText = Get-Content -LiteralPath $splitMergePy -Raw -Encoding UTF8
if ($splitMergeText -notmatch 'euclidean_merge_dems\([^)]*max_workers=args\.max_concurrency') {
    throw "Self-check FAILED: splitmerge.py does not pass max_workers=args.max_concurrency to euclidean_merge_dems ($splitMergePy)"
}
Write-Output "  [OK] Patch: dem/merge.py          (parallel DEM merge + splitmerge max_workers)"

Write-Output "=== All Self-Checks Passed ==="

# ==============================================================================
# 2. Pack Archive and Generate Manifest
# ==============================================================================
$sevenZCandidates = @(
    (Get-Command 7z.exe -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source),
    'C:\Program Files\7-Zip\7z.exe',
    (Join-Path $sourceClean 'nodeodx\apps\7z\7z.exe')
) | Where-Object { $_ -and (Test-Path -LiteralPath $_ -PathType Leaf) }
$sevenZ = $sevenZCandidates | Select-Object -First 1
if (-not $sevenZ) { throw "7z.exe not found (install 7-Zip or keep nodeodx/apps/7z/7z.exe)" }
New-Item -ItemType Directory -Path $OutDir -Force | Out-Null
$zipName = "aeromesh-engine-windows-amd64-$Version.zip"
$zipPath = Join-Path $OutDir $zipName
$manifestPath = Join-Path $OutDir 'engine-manifest.json'

if (Test-Path $zipPath) { Remove-Item $zipPath -Force }

$packTargets = @('odx', 'redist')
if ($IncludeNodeODX) {
    $packTargets += 'nodeodx'
}
if (Test-Path (Join-Path $sourceClean 'THIRD_PARTY_NOTICES.md')) {
    $packTargets += 'THIRD_PARTY_NOTICES.md'
}

Write-Output "Calculating trimmed unpacked size..."
$unpackedBytes = (
    Get-ChildItem $sourceClean -Recurse -File |
    Where-Object {
        ($IncludeNodeODX -or $_.FullName -notmatch '\\nodeodx(\\|$)') -and
        $_.FullName -notmatch '\\nodeodx\\(data|tmp|tests)(\\|$)' -and
        $_.FullName -notmatch '\\nodeodx\\NodeODX\.log$' -and
        $_.FullName -notmatch '\\__pycache__(\\|$)' -and
        $_.Name -ne 'engine.json'
    } |
    Measure-Object -Property Length -Sum
).Sum

Write-Output "Packing $zipPath (excluding nodeodx/data, nodeodx/tmp, nodeodx/tests, __pycache__)..."
Push-Location $sourceClean
& $sevenZ a -tzip -mx=5 `
    '-xr!nodeodx\data' `
    '-xr!nodeodx\tmp' `
    '-xr!nodeodx\tests' `
    '-xr!nodeodx\NodeODX.log' `
    '-xr!__pycache__' `
    '-xr!engine.json' `
    $zipPath @packTargets | Select-Object -Last 6
$zExit = $LASTEXITCODE
Pop-Location
if ($zExit -ne 0) { throw "7z failed with exit $zExit" }

$zipInfo = Get-Item $zipPath
$hash = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()

$manifest = [ordered]@{
    schemaVersion = 1
    version       = $Version
    engineType    = 'odx'
    platform      = 'windows'
    arch          = 'amd64'
    minAppVersion = '0.1.0'
    size          = [int64]$zipInfo.Length
    unpackedSize  = [int64]$unpackedBytes
    sha256        = $hash
    urls          = @(
        "$($BaseUrl.TrimEnd('/'))/$zipName"
    )
    notes         = 'Direct ODX v3.8.7 (no NodeODX) + Obj2Tiles v1.12.0 (CETCompat=false, libktx, 8-layer octree) + ODM PoissonRecon + KTX2/Split/Skip-DEM-2D-Tiles/Parallel-Ortho-Tiles/Parallel-DEM-Merge patches + pymartini/quantized-mesh-encoder'
}

$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
[System.IO.File]::WriteAllText($manifestPath, ($manifest | ConvertTo-Json -Depth 4), $utf8NoBom)

Write-Output "=== Engine Package Ready ==="
Write-Output ("  Archive  : $zipPath (" + [math]::Round($zipInfo.Length / 1MB, 2) + " MB)")
Write-Output ("  Unpacked : " + [math]::Round($unpackedBytes / 1MB, 2) + " MB")
Write-Output ("  SHA-256  : $hash")
Write-Output ("  Manifest : $manifestPath")
