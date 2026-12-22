#!/usr/bin/env python3
"""Generate Cesium Quantized-Mesh 1.0 terrain tiles from a GeoTIFF DEM (DTM/DSM).

Uses the portable engine's bundled rasterio (with PROJ/GDAL data), numpy, pymartini,
and quantized-mesh-encoder. Zero Docker dependency.

Upgraded with:
- Streaming EPSG:4326 reprojection (skips reprojection if input is already EPSG:4326).
- Windowed per-tile reads (no full-raster RAM load, safe for large regional DEMs).
- Multi-process worker pool (ProcessPoolExecutor) with per-worker dataset & Martini reuse.
- Adaptive snapZoom for both small drone sites (Z14-Z18) and large regional DEMs.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import datetime as dt
import gzip
import importlib
import io
import json
import math
import os
import shutil
import sys
import tempfile
import time
from pathlib import Path
from typing import Any, Tuple

import numpy as np
import rasterio
from pymartini import Martini
from rasterio.crs import CRS
from rasterio.transform import from_bounds
from rasterio.warp import Resampling, calculate_default_transform, reproject
from rasterio.windows import Window, from_bounds as window_from_bounds

_qme_encode = importlib.import_module("quantized_mesh_encoder.encode")

# Per-worker cached handles initialized once per subprocess.
_WORKER_STATE: dict[str, Any] = {}


def encode_quantized_mesh_f64(
    buf: io.BytesIO,
    positions: np.ndarray,
    verts: np.ndarray,
    indices: np.ndarray,
    grid_size: int,
) -> None:
    """Encode Quantized-Mesh using float64 header & exact integer u/v quantization.

    Workaround for quantized-mesh-encoder 0.5.0 casting positions to float32 inside
    encode(), which truncates high-zoom lon/lat spans and opens grid seams between tiles.
    """
    pos64 = np.asarray(positions, dtype=np.float64).reshape(-1, 3)
    tris = np.asarray(indices, dtype=np.uint32).reshape(-1, 3)

    header = _qme_encode.compute_header(pos64.astype(np.float32), None)
    min_h = float(pos64[:, 2].min())
    max_h = float(pos64[:, 2].max())
    header["minimumHeight"] = min_h
    header["maximumHeight"] = max_h
    _qme_encode.encode_header(buf, header)

    scale = float(grid_size - 1)
    u = np.rint((verts[:, 0].astype(np.float64) / scale) * 32767.0).astype(np.int16)
    v = np.rint((verts[:, 1].astype(np.float64) / scale) * 32767.0).astype(np.int16)
    if max_h > min_h:
        h = np.rint(((pos64[:, 2] - min_h) / (max_h - min_h)) * 32767.0).astype(np.int16)
    else:
        h = np.zeros(pos64.shape[0], dtype=np.int16)
    quantized = np.vstack([u, v, h]).T

    n_vertices = quantized.shape[0]
    _qme_encode.write_vertices(buf, quantized, n_vertices)
    _qme_encode.write_indices(buf, tris, n_vertices)
    _qme_encode.write_edge_indices(buf, quantized, n_vertices)


def log(msg: str) -> None:
    print(f"[terrain] {msg}", flush=True)


def prepare_epsg4326(src_tif: Path, dst_tif: Path) -> Path:
    """Return src_tif directly if already EPSG:4326; otherwise stream-reproject to a tiled GeoTIFF."""
    target_crs = CRS.from_epsg(4326)
    with rasterio.open(src_tif) as src:
        if src.crs is None:
            raise RuntimeError(f"输入 DEM 缺少坐标系信息: {src_tif}")
        if src.crs == target_crs:
            log("输入 DEM 已是 EPSG:4326，跳过重投影")
            return src_tif

        transform, width, height = calculate_default_transform(
            src.crs, target_crs, src.width, src.height, *src.bounds
        )
        profile = src.profile.copy()
        profile.update(
            driver="GTiff",
            crs=target_crs,
            transform=transform,
            width=width,
            height=height,
            dtype="float32",
            count=1,
            nodata=-9999.0,
            tiled=True,
            blockxsize=512,
            blockysize=512,
            compress="deflate",
            BIGTIFF="IF_SAFER",
        )
        num_threads = max(1, min(os.cpu_count() or 1, 16))
        with rasterio.open(dst_tif, "w", **profile) as dst:
            reproject(
                source=rasterio.band(src, 1),
                destination=rasterio.band(dst, 1),
                src_transform=src.transform,
                src_crs=src.crs,
                src_nodata=src.nodata,
                dst_transform=transform,
                dst_crs=target_crs,
                dst_nodata=-9999.0,
                resampling=Resampling.bilinear,
                num_threads=num_threads,
            )
    return dst_tif


def is_valid_mask(arr: np.ndarray, nodata: float | None) -> np.ndarray:
    valid = np.isfinite(arr) & (arr > -500.0) & (arr < 9000.0)
    if nodata is not None and math.isfinite(nodata):
        valid &= np.abs(arr - nodata) > 1e-3
    return valid


def compute_snapped_geo_bounds(
    raw_bounds: Tuple[float, float, float, float],
    max_zoom_override: int | None,
) -> Tuple[int, int, int, Tuple[float, float, float, float]]:
    xmin, ymin, xmax, ymax = raw_bounds
    span_deg = max(xmax - xmin, ymax - ymin, 1e-5)
    ideal_snap = int(math.floor(math.log2(180.0 / span_deg))) + 1
    # Preserve original drone-site snapping (14..18) for small areas,
    # while allowing regional/provincial DEMs to snap naturally to lower zooms.
    if span_deg < 0.5:
        snap_zoom = max(14, min(18, ideal_snap))
    else:
        snap_zoom = max(2, min(14, ideal_snap))
    tile_deg = 180.0 / (2 ** snap_zoom)

    x0 = math.floor((xmin + 180.0) / tile_deg)
    x1 = math.ceil((xmax + 180.0) / tile_deg)
    y0 = math.floor((ymin + 90.0) / tile_deg)
    y1 = math.ceil((ymax + 90.0) / tile_deg)

    sw = -180.0 + x0 * tile_deg
    se = -180.0 + x1 * tile_deg
    ss = -90.0 + y0 * tile_deg
    sn = -90.0 + y1 * tile_deg

    target_max = max_zoom_override if max_zoom_override is not None else 21
    max_zoom = max(snap_zoom, min(23, int(target_max)))
    return snap_zoom, snap_zoom, max_zoom, (sw, ss, se, sn)


def build_filled_background(
    tif_4326: Path,
) -> Tuple[np.ndarray, Tuple[float, float, float, float], dict]:
    """Build a compact 4-directionally gap-filled elevation grid to prevent 0m edge cliffs."""
    with rasterio.open(tif_4326) as ds:
        nodata = ds.nodata
        sample_w = min(ds.width, 256)
        sample_h = min(ds.height, 256)
        data = ds.read(
            1,
            out_shape=(sample_h, sample_w),
            resampling=Resampling.bilinear,
        ).astype(np.float32)
        b = ds.bounds
        raw_bounds = (float(b.left), float(b.bottom), float(b.right), float(b.top))

    valid = is_valid_mask(data, nodata)
    if np.any(valid):
        vals = data[valid]
        mean_h = float(np.mean(vals))
        min_h = float(np.min(vals))
        max_h = float(np.max(vals))
    else:
        mean_h = 0.0
        min_h = 0.0
        max_h = 0.0

    filled = data.copy()
    valid_filled = valid.copy()

    # 4-pass directional propagation (left->right, right->left, top->bottom, bottom->top)
    for y in range(sample_h):
        last = np.nan
        for x in range(sample_w):
            if valid_filled[y, x]:
                last = filled[y, x]
            elif not math.isnan(last):
                filled[y, x] = last
                valid_filled[y, x] = True
        last = np.nan
        for x in range(sample_w - 1, -1, -1):
            if valid_filled[y, x]:
                last = filled[y, x]
            elif not math.isnan(last):
                filled[y, x] = last
                valid_filled[y, x] = True

    for x in range(sample_w):
        last = np.nan
        for y in range(sample_h):
            if valid_filled[y, x]:
                last = filled[y, x]
            elif not math.isnan(last):
                filled[y, x] = last
                valid_filled[y, x] = True
        last = np.nan
        for y in range(sample_h - 1, -1, -1):
            if valid_filled[y, x]:
                last = filled[y, x]
            elif not math.isnan(last):
                filled[y, x] = last
                valid_filled[y, x] = True

    filled[~valid_filled] = mean_h
    stats = {
        "meanHeight": round(mean_h, 2),
        "minHeight": round(min_h, 2),
        "maxHeight": round(max_h, 2),
    }
    return filled, raw_bounds, stats


def sample_background(
    bg: np.ndarray,
    raw_bounds: Tuple[float, float, float, float],
    dst_bounds: Tuple[float, float, float, float],
    grid_size: int,
) -> np.ndarray:
    """Bilinearly sample the filled background grid onto a tile's (grid_size, grid_size) north-up grid."""
    bg_h, bg_w = bg.shape
    rminx, rminy, rmaxx, rmaxy = raw_bounds
    w, s, e, n = dst_bounds

    lons = np.linspace(w, e, grid_size, dtype=np.float64)
    lats = np.linspace(n, s, grid_size, dtype=np.float64)  # north-up

    fx = np.clip((lons - rminx) / max(rmaxx - rminx, 1e-12) * (bg_w - 1), 0.0, bg_w - 1)
    fy = np.clip((rmaxy - lats) / max(rmaxy - rminy, 1e-12) * (bg_h - 1), 0.0, bg_h - 1)

    x0 = np.floor(fx).astype(np.int32)
    x1 = np.minimum(x0 + 1, bg_w - 1)
    tx = (fx - x0).astype(np.float32)

    y0 = np.floor(fy).astype(np.int32)
    y1 = np.minimum(y0 + 1, bg_h - 1)
    ty = (fy - y0).astype(np.float32)

    top = bg[y0[:, None], x0[None, :]] * (1.0 - tx[None, :]) + bg[y0[:, None], x1[None, :]] * tx[None, :]
    bot = bg[y1[:, None], x0[None, :]] * (1.0 - tx[None, :]) + bg[y1[:, None], x1[None, :]] * tx[None, :]
    return (top * (1.0 - ty[:, None]) + bot * ty[:, None]).astype(np.float32)


def ensure_ccw(positions: np.ndarray, triangles: np.ndarray) -> np.ndarray:
    """Ensure triangles are counter-clockwise in (lon, lat) space so Cesium faces them outward."""
    if len(triangles) == 0:
        return triangles
    tris = triangles.reshape(-1, 3)
    v0 = positions[tris[:, 0], :2]
    v1 = positions[tris[:, 1], :2]
    v2 = positions[tris[:, 2], :2]
    cross = (v1[:, 0] - v0[:, 0]) * (v2[:, 1] - v0[:, 1]) - (v1[:, 1] - v0[:, 1]) * (v2[:, 0] - v0[:, 0])
    if float(np.sum(cross)) < 0.0:
        return tris[:, [0, 2, 1]].copy()
    return tris


def tile_bounds_tms(z: int, x: int, y: int) -> Tuple[float, float, float, float]:
    tile_deg = 180.0 / (2 ** z)
    west = -180.0 + x * tile_deg
    south = -90.0 + y * tile_deg
    return (west, south, west + tile_deg, south + tile_deg)


def tile_range_for_bounds(z: int, bounds: Tuple[float, float, float, float]) -> Tuple[int, int, int, int]:
    sw, ss, se, sn = bounds
    tile_deg = 180.0 / (2 ** z)
    eps = 1e-12
    x_max_idx = (2 ** (z + 1)) - 1
    y_max_idx = (2 ** z) - 1
    x0 = max(0, min(x_max_idx, int(math.floor((sw + 180.0 + eps) / tile_deg))))
    x1 = max(x0, min(x_max_idx, int(math.ceil((se + 180.0 - eps) / tile_deg)) - 1))
    y0 = max(0, min(y_max_idx, int(math.floor((ss + 90.0 + eps) / tile_deg))))
    y1 = max(y0, min(y_max_idx, int(math.ceil((sn + 90.0 - eps) / tile_deg)) - 1))
    return x0, y0, x1, y1


def _init_worker(
    tif_path: str,
    out_dir: str,
    bg_grid: np.ndarray,
    raw_bounds: Tuple[float, float, float, float],
    grid_size: int,
) -> None:
    ds = rasterio.open(tif_path)
    _WORKER_STATE.clear()
    _WORKER_STATE.update(
        {
            "ds": ds,
            "nodata": ds.nodata,
            "transform": ds.transform,
            "crs": ds.crs,
            "width": ds.width,
            "height": ds.height,
            "out_dir": Path(out_dir),
            "bg_grid": bg_grid,
            "raw_bounds": raw_bounds,
            "grid_size": grid_size,
            "martini": Martini(grid_size),
        }
    )


def _read_window_for_tile(
    ds: rasterio.DatasetReader,
    w: float,
    s: float,
    e: float,
    n: float,
    nodata: float | None,
) -> Tuple[np.ndarray | None, Any]:
    """Read only the minimal padded raster window overlapping tile bounds."""
    win = window_from_bounds(w, s, e, n, transform=ds.transform)
    col_off = max(0, int(math.floor(win.col_off)) - 2)
    row_off = max(0, int(math.floor(win.row_off)) - 2)
    col_end = min(ds.width, int(math.ceil(win.col_off + win.width)) + 2)
    row_end = min(ds.height, int(math.ceil(win.row_off + win.height)) + 2)

    win_w = col_end - col_off
    win_h = row_end - row_off
    if win_w <= 0 or win_h <= 0:
        return None, None

    clipped = Window(col_off, row_off, win_w, win_h)
    sub_arr = ds.read(1, window=clipped).astype(np.float32)
    sub_transform = ds.window_transform(clipped)

    # Fast check: skip reproject call if entire window is nodata/invalid
    if not np.any(is_valid_mask(sub_arr, nodata)):
        return None, None
    return sub_arr, sub_transform


def _render_tile_batch(batch: list[Tuple[int, int, int, float]]) -> int:
    """Render a batch of (z, x, y, err_tol) tiles inside a worker process."""
    st = _WORKER_STATE
    ds = st["ds"]
    nodata = st["nodata"]
    src_crs = st["crs"]
    out_dir: Path = st["out_dir"]
    bg_grid: np.ndarray = st["bg_grid"]
    raw_bounds: Tuple[float, float, float, float] = st["raw_bounds"]
    grid_size: int = st["grid_size"]
    martini: Martini = st["martini"]
    scale = float(grid_size - 1)
    dst_crs = CRS.from_epsg(4326)

    done = 0
    for z, x, y, err_tol in batch:
        col_dir = out_dir / str(z) / str(x)
        col_dir.mkdir(parents=True, exist_ok=True)

        w, s, e, n = tile_bounds_tms(z, x, y)
        bg_tile = sample_background(bg_grid, raw_bounds, (w, s, e, n), grid_size)

        sub_arr, sub_transform = _read_window_for_tile(ds, w, s, e, n, nodata)
        if sub_arr is not None:
            dst_dem = np.full((grid_size, grid_size), np.nan, dtype=np.float32)
            dst_transform = from_bounds(w, s, e, n, grid_size, grid_size)
            reproject(
                source=sub_arr,
                destination=dst_dem,
                src_transform=sub_transform,
                src_crs=src_crs,
                src_nodata=nodata,
                dst_transform=dst_transform,
                dst_crs=dst_crs,
                dst_nodata=np.nan,
                resampling=Resampling.bilinear,
            )
            valid_dst = is_valid_mask(dst_dem, None)
            north_up = np.where(valid_dst, dst_dem, bg_tile).astype(np.float32)
        else:
            north_up = bg_tile.astype(np.float32)

        # Flip vertically so row=0 is south (y increases northward) -> standard CCW lon/lat frame.
        south_up = np.ascontiguousarray(np.flipud(north_up), dtype=np.float32)

        tile = martini.create_tile(south_up)
        vertices, triangles = tile.get_mesh(err_tol)
        verts = vertices.reshape(-1, 2)
        tris = triangles.reshape(-1, 3)

        # Use float64 lon/lat to preserve sub-millimeter precision at high zoom levels.
        positions = np.empty((verts.shape[0], 3), dtype=np.float64)
        positions[:, 0] = w + (verts[:, 0].astype(np.float64) / scale) * (e - w)
        positions[:, 1] = s + (verts[:, 1].astype(np.float64) / scale) * (n - s)
        positions[:, 2] = south_up[verts[:, 1], verts[:, 0]].astype(np.float64)

        tris = ensure_ccw(positions, tris)

        buf = io.BytesIO()
        encode_quantized_mesh_f64(buf, positions, verts, tris, grid_size)
        compressed = gzip.compress(buf.getvalue(), compresslevel=6)
        (col_dir / f"{y}.terrain").write_bytes(compressed)
        done += 1

    return done


def _chunk_tasks(tasks: list[Tuple[int, int, int, float]], workers: int) -> list[list[Tuple[int, int, int, float]]]:
    chunk_size = max(1, min(64, math.ceil(len(tasks) / max(1, workers * 4))))
    return [tasks[i : i + chunk_size] for i in range(0, len(tasks), chunk_size)]


def main() -> int:
    parser = argparse.ArgumentParser(description="Build Cesium Quantized-Mesh tiles from a GeoTIFF DEM.")
    parser.add_argument("--input", required=True, help="Source DEM GeoTIFF path")
    parser.add_argument("--output", required=True, help="Output directory for .terrain tiles & layer.json")
    parser.add_argument("--kind", choices=["dtm", "dsm"], required=True)
    parser.add_argument("--max-zoom", type=int, default=21)
    parser.add_argument("--max-error", type=float, default=0.2, help="MARTINI simplification tolerance in meters")
    parser.add_argument("--grid-size", type=int, default=257, help="Tile grid size (2^k + 1)")
    parser.add_argument("--workers", type=int, default=0, help="Parallel worker processes (0 = auto)")
    args = parser.parse_args()

    src_tif = Path(args.input).resolve()
    target_dir = Path(args.output).resolve()
    if not src_tif.is_file():
        raise FileNotFoundError(f"输入 DEM 不存在: {src_tif}")

    grid_size = args.grid_size
    if grid_size < 17 or ((grid_size - 1) & (grid_size - 2)) != 0:
        raise ValueError(f"grid-size 必须是 2^k + 1，收到 {grid_size}")

    cpu_count = os.cpu_count() or 1
    workers = args.workers if args.workers > 0 else max(1, min(cpu_count, 16))

    target_dir.parent.mkdir(parents=True, exist_ok=True)
    tmp_root = Path(tempfile.mkdtemp(prefix=f".tmp-qm-{args.kind}-", dir=str(target_dir.parent)))
    t0 = time.time()
    try:
        reprojected_tif = tmp_root / f"{args.kind}_4326.tif"
        out_dir = tmp_root / "out"
        out_dir.mkdir(parents=True, exist_ok=True)

        log(f"[{args.kind.upper()}] 校验/流式重投影至 EPSG:4326 ...")
        tif_4326 = prepare_epsg4326(src_tif, reprojected_tif)

        bg_grid, raw_bounds, stats = build_filled_background(tif_4326)
        snap_zoom, min_zoom, max_zoom, snapped = compute_snapped_geo_bounds(raw_bounds, args.max_zoom)

        available = []
        all_tasks: list[Tuple[int, int, int, float]] = []
        for z in range(0, max_zoom + 1):
            x0, y0, x1, y1 = tile_range_for_bounds(z, snapped)
            available.append([{"startX": x0, "startY": y0, "endX": x1, "endY": y1}])
            err_tol = float(args.max_error) if z >= min_zoom else max(float(args.max_error), 2.0)
            for x in range(x0, x1 + 1):
                for y in range(y0, y1 + 1):
                    all_tasks.append((z, x, y, err_tol))

        total_planned = len(all_tasks)
        effective_workers = 1 if (total_planned < 24 or workers <= 1) else min(workers, total_planned)
        log(
            f"[{args.kind.upper()}] 范围对齐 snapZoom={snap_zoom}, 级别 0~{max_zoom}, "
            f"共 {total_planned} 块瓦片, 并发进程={effective_workers}, "
            f"平均高程 {stats['meanHeight']}m ({stats['minHeight']}m ~ {stats['maxHeight']}m)"
        )

        total_tiles = 0
        if effective_workers == 1:
            _init_worker(str(tif_4326), str(out_dir), bg_grid, raw_bounds, grid_size)
            try:
                for batch in _chunk_tasks(all_tasks, 1):
                    total_tiles += _render_tile_batch(batch)
                    if total_tiles == total_planned or total_tiles % max(1, total_planned // 10) == 0:
                        pct = total_tiles * 100.0 / max(1, total_planned)
                        log(f"[{args.kind.upper()}] 进度 {total_tiles}/{total_planned} ({pct:.1f}%)")
            finally:
                ds = _WORKER_STATE.pop("ds", None)
                if ds is not None:
                    ds.close()
        else:
            batches = _chunk_tasks(all_tasks, effective_workers)
            last_report_t = time.time()
            with concurrent.futures.ProcessPoolExecutor(
                max_workers=effective_workers,
                initializer=_init_worker,
                initargs=(str(tif_4326), str(out_dir), bg_grid, raw_bounds, grid_size),
            ) as pool:
                futs = [pool.submit(_render_tile_batch, batch) for batch in batches]
                for fut in concurrent.futures.as_completed(futs):
                    total_tiles += fut.result()
                    now = time.time()
                    if total_tiles == total_planned or now - last_report_t >= 2.0:
                        pct = total_tiles * 100.0 / max(1, total_planned)
                        elapsed = max(0.1, now - t0)
                        rate = total_tiles / elapsed
                        log(f"[{args.kind.upper()}] 进度 {total_tiles}/{total_planned} ({pct:.1f}%, {rate:.1f} 块/秒)")
                        last_report_t = now

        layer_json = {
            "tilejson": "2.1.0",
            "format": "quantized-mesh-1.0",
            "version": "1.1.0",
            "scheme": "tms",
            "tiles": ["{z}/{x}/{y}.terrain?v={version}"],
            "projection": "EPSG:4326",
            "bounds": list(snapped),
            "minzoom": 0,
            "maxzoom": max_zoom,
            "available": available,
        }
        (out_dir / "layer.json").write_text(json.dumps(layer_json, indent=2), encoding="utf-8")

        meta = {
            "kind": args.kind,
            "bounds": list(snapped),
            "rawBounds": list(raw_bounds),
            "minZoom": min_zoom,
            "maxZoom": max_zoom,
            "snapZoom": snap_zoom,
            "tileCount": total_tiles,
            **stats,
            "generatedAt": dt.datetime.now(dt.timezone.utc).isoformat(),
        }
        (out_dir / "extent.json").write_text(json.dumps(meta, indent=2), encoding="utf-8")

        # Atomic swap into final directory
        if target_dir.exists():
            shutil.rmtree(target_dir)
        os.replace(str(out_dir), str(target_dir))
        elapsed = time.time() - t0
        log(f"[{args.kind.upper()}] 完成 -> {target_dir} ({total_tiles} 块瓦片, zoom 0~{max_zoom}, 耗时 {elapsed:.1f}s)")
        return 0
    finally:
        if tmp_root.exists():
            shutil.rmtree(tmp_root, ignore_errors=True)


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception as exc:
        print(f"[terrain][ERROR] {exc}", file=sys.stderr, flush=True)
        raise SystemExit(1)
