# ==============================================================================
# 脚本说明：AeroMesh 引擎发行版打包工具（Windows PowerShell 脚本，开发者发版使用）
# 核心职责：
#   1. 从本机验证通过的引擎目录（$SourceRoot）中剔除测试样本与缓存废料：
#      - nodeodx/data、nodeodx/tmp、nodeodx/tests、__pycache__、engine.json
#   2. 调用 7z.exe 压缩生成干净的精简版离线安装包（.zip）；
#   3. 自动计算压缩包真实字节数、解压后净体积与 SHA-256 指纹，
#      并同步写出供客户端在线下载/核验使用的 engine-manifest.json 清单文件。
# ==============================================================================

param(
    [string]$SourceRoot = 'D:\xuexi\go\stage05-verify\engine-portable',
    [string]$OutDir = 'D:\xuexi\go\aeromesh\dist-engine',
    [string]$Version = '3.8.7-aeromesh.1',
    [string]$BaseUrl = 'https://github.com/xinghaodong/AeroMesh/releases/download/engine-3.8.7'
)

$ErrorActionPreference = 'Stop'

$sourceClean = [System.IO.Path]::GetFullPath($SourceRoot)
if (-not (Test-Path (Join-Path $sourceClean 'odx\run.py'))) {
    throw "SourceRoot missing odx\run.py: $sourceClean"
}
if (-not (Test-Path (Join-Path $sourceClean 'nodeodx\nodeodx.exe'))) {
    throw "SourceRoot missing nodeodx\nodeodx.exe: $sourceClean"
}

$sevenZ = Join-Path $sourceClean 'nodeodx\apps\7z\7z.exe'
if (-not (Test-Path $sevenZ)) {
    throw "7z.exe not found at $sevenZ"
}

New-Item -ItemType Directory -Path $OutDir -Force | Out-Null
$zipName = "aeromesh-engine-windows-amd64-$Version.zip"
$zipPath = Join-Path $OutDir $zipName
$manifestPath = Join-Path $OutDir 'engine-manifest.json'

if (Test-Path $zipPath) { Remove-Item $zipPath -Force }

Write-Output "Calculating trimmed unpacked size..."
$unpackedBytes = (
    Get-ChildItem $sourceClean -Recurse -File |
    Where-Object {
        $_.FullName -notmatch '\\nodeodx\\(data|tmp|tests)(\\|$)' -and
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
    '-xr!__pycache__' `
    '-xr!engine.json' `
    $zipPath odx nodeodx redist | Select-Object -Last 6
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
    notes         = 'ODX v3.8.7 + NodeODX v2.4.1 + Obj2Tiles v1.12.0 + ODM PoissonRecon + KTX2/Split patches'
}

$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
[System.IO.File]::WriteAllText($manifestPath, ($manifest | ConvertTo-Json -Depth 4), $utf8NoBom)

Write-Output "=== Engine Package Ready ==="
Write-Output ("  Archive  : $zipPath (" + [math]::Round($zipInfo.Length / 1MB, 2) + " MB)")
Write-Output ("  Unpacked : " + [math]::Round($unpackedBytes / 1MB, 2) + " MB")
Write-Output ("  SHA-256  : $hash")
Write-Output ("  Manifest : $manifestPath")
