#!/usr/bin/env python3
"""Generate Cesium Quantized-Mesh 1.0 terrain tiles from a GeoTIFF DEM (DTM/DSM).

Uses the portable engine's bundled rasterio (with PROJ/GDAL data), numpy, pymartini,
and quantized-mesh-encoder. Zero Docker dependency.

Phase-2 features:
- Streaming uncompressed tiled EPSG:4326 reprojection with strip progress logs.
- Adaptive maxZoom derived from DEM ground resolution (cap 21; overrideable via --max-zoom).
- Skips all-nodata empty tiles above snapZoom and writes compact layer.json availability rects.
- Interleaved dynamic batching (smaller tail chunks) with bounded in-flight backpressure.
- 5-second heartbeat logs when tail batches take longer to finish.
- Honors scheduler-supplied --workers for both reprojection and tile worker pool.
"""

from __future__ import annotations

import argparse
import atexit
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
from collections import defaultdict
from pathlib import Path
from typing import Any, Tuple

import numpy as np
import rasterio
from pymartini import Martini
from rasterio.crs import CRS
from rasterio.transform import from_bounds
from rasterio.vrt import WarpedVRT
from rasterio.warp import Resampling, calculate_default_transform, reproject
from rasterio.windows import Window, from_bounds as window_from_bounds

_qme_encode = importlib.import_module("quantized_mesh_encoder.encode")

# Per-worker cached handles initialized once per subprocess.
_WORKER_STATE: dict[str, Any] = {}


def _close_worker_state() -> None:
    ds = _WORKER_STATE.pop("ds", None)
    if ds is not None:
        try:
            ds.close()
        except Exception:
            pass
    _WORKER_STATE.clear()


atexit.register(_close_worker_state)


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


def prepare_epsg4326(src_tif: Path, dst_tif: Path, kind_tag: str, workers: int) -> Path:
    """Return src_tif directly if already EPSG:4326; otherwise stream-reproject to an uncompressed tiled GeoTIFF."""
    target_crs = CRS.from_epsg(4326)
    with rasterio.open(src_tif) as src:
        if src.crs is None:
            raise RuntimeError(f"输入 DEM 缺少坐标系信息: {src_tif}")
        if src.crs == target_crs:
            log(f"[{kind_tag}] [1/3] 输入 DEM 已是 EPSG:4326，跳过重投影")
            return src_tif

        transform, width, height = calculate_default_transform(
            src.crs, target_crs, src.width, src.height, *src.bounds
        )
        profile = src.profile.copy()
        profile.pop("compress", None)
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
            BIGTIFF="IF_SAFER",
        )
        num_threads = max(1, workers)
        log(f"[{kind_tag}] [1/3] 流式重投影至 EPSG:4326 ({width}x{height}, 无压缩临时图, 线程={num_threads}) ...")

        t0 = time.monotonic()
        last_log_t = t0
        next_pct = 10.0
        strip_h = 1024  # multiple of 512 blockysize

        vrt_kwargs: dict[str, Any] = {
            "crs": target_crs,
            "transform": transform,
            "width": width,
            "height": height,
            "resampling": Resampling.bilinear,
            "nodata": -9999.0,
            "warp_extras": {"NUM_THREADS": str(num_threads)},
        }
        if src.nodata is not None:
            vrt_kwargs["src_nodata"] = src.nodata

        with WarpedVRT(src, **vrt_kwargs) as vrt, rasterio.open(dst_tif, "w", **profile) as dst:
            for row_off in range(0, height, strip_h):
                h = min(strip_h, height - row_off)
                win = Window(0, row_off, width, h)
                arr = vrt.read(1, window=win).astype(np.float32, copy=False)
                dst.write(arr, 1, window=win)

                done_rows = row_off + h
                pct = done_rows * 100.0 / max(1, height)
                now = time.monotonic()
                if done_rows >= height or pct >= next_pct or (now - last_log_t) >= 2.0:
                    log(f"[{kind_tag}] [1/3] 重投影进度 {pct:.1f}% ({done_rows}/{height} 行, {now - t0:.1f}s)")
                    last_log_t = now
                    while next_pct <= pct:
                        next_pct += 10.0
    return dst_tif


def is_valid_mask(arr: np.ndarray, nodata: float | None) -> np.ndarray:
    valid = np.isfinite(arr) & (arr > -500.0) & (arr < 9000.0)
    if nodata is not None and math.isfinite(nodata):
        valid &= np.abs(arr - nodata) > 1e-3
    return valid


def estimate_dem_resolution_m(tif_4326: Path) -> float:
    """Estimate ground resolution in meters from an EPSG:4326 raster."""
    with rasterio.open(tif_4326) as ds:
        res_x_deg = abs(float(ds.transform.a))
        res_y_deg = abs(float(ds.transform.e))
        b = ds.bounds
        mid_lat = max(-85.0, min(85.0, 0.5 * (float(b.bottom) + float(b.top))))
    cos_lat = max(0.1, math.cos(math.radians(mid_lat)))
    res_x_m = res_x_deg * 111320.0 * cos_lat
    res_y_m = res_y_deg * 111320.0
    return max(1e-4, min(res_x_m, res_y_m))


def compute_snapped_geo_bounds(
    raw_bounds: Tuple[float, float, float, float],
    dem_res_m: float,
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

    if max_zoom_override is not None and max_zoom_override > 0:
        max_zoom = max(snap_zoom, min(23, int(max_zoom_override)))
    else:
        mid_lat = max(-85.0, min(85.0, 0.5 * (ymin + ymax)))
        cos_lat = max(0.1, math.cos(math.radians(mid_lat)))
        # Cell spacing at zoom z is (180 / 2^z) * 111320 * cos(lat) / 256 <= dem_res_m
        z0_cell_m = (180.0 * 111320.0 * cos_lat) / 256.0
        auto_z = int(math.ceil(math.log2(max(1.0, z0_cell_m / max(dem_res_m, 1e-4)))))
        max_zoom = max(snap_zoom, min(21, auto_z))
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


def build_available_rects(coords_by_z: dict[int, list[Tuple[int, int]]], max_zoom: int) -> list[list[dict[str, int]]]:
    """Compress written (x, y) coordinates per zoom level into compact Cesium layer.json rectangles."""
    available: list[list[dict[str, int]]] = []
    for z in range(0, max_zoom + 1):
        pts = coords_by_z.get(z)
        if not pts:
            available.append([])
            continue

        rows: dict[int, list[int]] = defaultdict(list)
        for x, y in pts:
            rows[y].append(x)

        active: dict[Tuple[int, int], dict[str, int]] = {}
        finished: list[dict[str, int]] = []
        for y in sorted(rows.keys()):
            xs = sorted(set(rows[y]))
            runs: list[Tuple[int, int]] = []
            start_x = prev_x = xs[0]
            for x in xs[1:]:
                if x == prev_x + 1:
                    prev_x = x
                else:
                    runs.append((start_x, prev_x))
                    start_x = prev_x = x
            runs.append((start_x, prev_x))

            next_active: dict[Tuple[int, int], dict[str, int]] = {}
            for run in runs:
                if run in active and active[run]["endY"] == y - 1:
                    rect = active.pop(run)
                    rect["endY"] = y
                    next_active[run] = rect
                else:
                    next_active[run] = {
                        "startX": run[0],
                        "startY": y,
                        "endX": run[1],
                        "endY": y,
                    }
            finished.extend(active.values())
            active = next_active

        finished.extend(active.values())
        finished.sort(key=lambda r: (r["startY"], r["startX"]))
        available.append(finished)
    return available


def _init_worker(
    tif_path: str,
    out_dir: str,
    bg_grid: np.ndarray,
    raw_bounds: Tuple[float, float, float, float],
    grid_size: int,
) -> None:
    _close_worker_state()
    ds = rasterio.open(tif_path)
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


def _render_tile_batch(
    batch: list[Tuple[int, int, int, float, bool]],
) -> Tuple[list[Tuple[int, int, int]], int]:
    """Render a batch of (z, x, y, err_tol, skip_empty) tiles inside a worker process."""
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

    written: list[Tuple[int, int, int]] = []
    skipped = 0

    for z, x, y, err_tol, skip_empty in batch:
        w, s, e, n = tile_bounds_tms(z, x, y)
        sub_arr, sub_transform = _read_window_for_tile(ds, w, s, e, n, nodata)
        if sub_arr is None:
            if skip_empty:
                skipped += 1
                continue
            north_up = sample_background(bg_grid, raw_bounds, (w, s, e, n), grid_size).astype(np.float32)
        else:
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
            if skip_empty and not np.any(valid_dst):
                skipped += 1
                continue
            if np.all(valid_dst):
                north_up = dst_dem
            else:
                bg_tile = sample_background(bg_grid, raw_bounds, (w, s, e, n), grid_size)
                north_up = np.where(valid_dst, dst_dem, bg_tile).astype(np.float32)

        col_dir = out_dir / str(z) / str(x)
        col_dir.mkdir(parents=True, exist_ok=True)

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
        written.append((z, x, y))

    return written, skipped


def _build_dynamic_batches(
    tasks: list[Tuple[int, int, int, float, bool]],
    workers: int,
) -> list[list[Tuple[int, int, int, float, bool]]]:
    """Interleave tasks to balance spatial density and shrink tail batches to flatten stragglers."""
    n = len(tasks)
    if n == 0:
        return []
    if workers <= 1:
        step = max(1, min(48, n))
        return [tasks[i : i + step] for i in range(0, n, step)]

    # Stride interleave spreads dense valid areas and empty nodata areas across all workers
    stride = max(2, workers * 2)
    interleaved = [tasks[i] for offset in range(stride) for i in range(offset, n, stride)]

    main_chunk = max(16, min(48, (n // max(1, workers * 8)) or 16))
    tail_chunk = max(4, min(16, (main_chunk // 3) or 4))
    tail_start = int(n * 0.85)

    batches: list[list[Tuple[int, int, int, float, bool]]] = []
    idx = 0
    while idx < tail_start:
        end = min(tail_start, idx + main_chunk)
        batches.append(interleaved[idx:end])
        idx = end
    while idx < n:
        end = min(n, idx + tail_chunk)
        batches.append(interleaved[idx:end])
        idx = end
    return batches


def main() -> int:
    parser = argparse.ArgumentParser(description="Build Cesium Quantized-Mesh tiles from a GeoTIFF DEM.")
    parser.add_argument("--input", required=True, help="Source DEM GeoTIFF path")
    parser.add_argument("--output", required=True, help="Output directory for .terrain tiles & layer.json")
    parser.add_argument("--kind", choices=["dtm", "dsm"], required=True)
    parser.add_argument("--max-zoom", type=int, default=0, help="Max zoom override (0 = auto from DEM resolution, cap 21)")
    parser.add_argument("--max-error", type=float, default=0.2, help="MARTINI simplification tolerance in meters")
    parser.add_argument("--grid-size", type=int, default=257, help="Tile grid size (2^k + 1)")
    parser.add_argument("--workers", type=int, default=0, help="Parallel worker processes (0 = conservative auto)")
    args = parser.parse_args()

    src_tif = Path(args.input).resolve()
    target_dir = Path(args.output).resolve()
    if not src_tif.is_file():
        raise FileNotFoundError(f"输入 DEM 不存在: {src_tif}")

    grid_size = args.grid_size
    if grid_size < 17 or ((grid_size - 1) & (grid_size - 2)) != 0:
        raise ValueError(f"grid-size 必须是 2^k + 1，收到 {grid_size}")

    cpu_count = os.cpu_count() or 1
    if args.workers > 0:
        workers = max(1, min(args.workers, 16))
    else:
        # Conservative fallback when not specified by scheduler (avoid pegging RAM at 99%)
        workers = max(1, min(max(1, cpu_count // 2), 8))

    kind_tag = args.kind.upper()
    target_dir.parent.mkdir(parents=True, exist_ok=True)
    tmp_root = Path(tempfile.mkdtemp(prefix=f".tmp-qm-{args.kind}-", dir=str(target_dir.parent)))
    t0 = time.time()
    try:
        reprojected_tif = tmp_root / f"{args.kind}_4326.tif"
        out_dir = tmp_root / "out"
        out_dir.mkdir(parents=True, exist_ok=True)

        tif_4326 = prepare_epsg4326(src_tif, reprojected_tif, kind_tag, workers)

        log(f"[{kind_tag}] [2/3] 构建防悬崖背景网格与自适应缩放范围 ...")
        bg_grid, raw_bounds, stats = build_filled_background(tif_4326)
        dem_res_m = estimate_dem_resolution_m(tif_4326)
        max_zoom_override = args.max_zoom if args.max_zoom > 0 else None
        snap_zoom, min_zoom, max_zoom, snapped = compute_snapped_geo_bounds(
            raw_bounds, dem_res_m, max_zoom_override
        )

        all_tasks: list[Tuple[int, int, int, float, bool]] = []
        for z in range(0, max_zoom + 1):
            x0, y0, x1, y1 = tile_range_for_bounds(z, snapped)
            err_tol = float(args.max_error) if z >= min_zoom else max(float(args.max_error), 2.0)
            skip_empty = z > snap_zoom
            for x in range(x0, x1 + 1):
                for y in range(y0, y1 + 1):
                    all_tasks.append((z, x, y, err_tol, skip_empty))

        total_planned = len(all_tasks)
        effective_workers = 1 if (total_planned < 24 or workers <= 1) else min(workers, total_planned)
        mode_label = f"指定 {max_zoom}" if max_zoom_override else f"自适应 {max_zoom} (DEM≈{dem_res_m:.3f}m)"
        log(
            f"[{kind_tag}] [3/3] 开始切片: snapZoom={snap_zoom}, 级别 0~{max_zoom} ({mode_label}), "
            f"计划 {total_planned} 块瓦片, 并发进程={effective_workers}, "
            f"平均高程 {stats['meanHeight']}m ({stats['minHeight']}m ~ {stats['maxHeight']}m)"
        )

        coords_by_z: dict[int, list[Tuple[int, int]]] = defaultdict(list)
        total_written = 0
        total_skipped = 0
        processed_tasks = 0
        t_tile_start = time.time()

        if effective_workers == 1:
            _init_worker(str(tif_4326), str(out_dir), bg_grid, raw_bounds, grid_size)
            try:
                batches = _build_dynamic_batches(all_tasks, 1)
                last_report_t = t_tile_start
                for batch in batches:
                    written_coords, skipped = _render_tile_batch(batch)
                    for z, x, y in written_coords:
                        coords_by_z[z].append((x, y))
                    total_written += len(written_coords)
                    total_skipped += skipped
                    processed_tasks += len(written_coords) + skipped
                    now = time.time()
                    if processed_tasks >= total_planned or (now - last_report_t) >= 2.0:
                        pct = processed_tasks * 100.0 / max(1, total_planned)
                        rate = processed_tasks / max(0.1, now - t_tile_start)
                        log(
                            f"[{kind_tag}] [3/3] 进度 {processed_tasks}/{total_planned} ({pct:.1f}%, {rate:.1f} 块/秒, "
                            f"写出 {total_written}, 跳过空块 {total_skipped})"
                        )
                        last_report_t = now
            finally:
                _close_worker_state()
        else:
            batches = _build_dynamic_batches(all_tasks, effective_workers)
            max_in_flight = effective_workers * 2
            batch_idx = 0
            last_report_t = t_tile_start

            with concurrent.futures.ProcessPoolExecutor(
                max_workers=effective_workers,
                initializer=_init_worker,
                initargs=(str(tif_4326), str(out_dir), bg_grid, raw_bounds, grid_size),
            ) as pool:
                pending: set[concurrent.futures.Future] = set()
                try:
                    while batch_idx < len(batches) and len(pending) < max_in_flight:
                        pending.add(pool.submit(_render_tile_batch, batches[batch_idx]))
                        batch_idx += 1

                    while pending:
                        done, pending = concurrent.futures.wait(
                            pending,
                            timeout=5.0,
                            return_when=concurrent.futures.FIRST_COMPLETED,
                        )
                        now = time.time()
                        if not done:
                            pct = processed_tasks * 100.0 / max(1, total_planned)
                            elapsed = max(0.1, now - t_tile_start)
                            log(
                                f"[{kind_tag}] [3/3] 尾块心跳: 已处理 {processed_tasks}/{total_planned} ({pct:.1f}%), "
                                f"写出 {total_written}, 跳过空块 {total_skipped}, "
                                f"在途批次 {len(pending)}, 已耗时 {elapsed:.1f}s"
                            )
                            last_report_t = now
                            continue

                        for fut in done:
                            written_coords, skipped = fut.result()
                            for z, x, y in written_coords:
                                coords_by_z[z].append((x, y))
                            total_written += len(written_coords)
                            total_skipped += skipped
                            processed_tasks += len(written_coords) + skipped

                            if batch_idx < len(batches):
                                pending.add(pool.submit(_render_tile_batch, batches[batch_idx]))
                                batch_idx += 1

                        if processed_tasks >= total_planned or (now - last_report_t) >= 2.0:
                            pct = processed_tasks * 100.0 / max(1, total_planned)
                            rate = processed_tasks / max(0.1, now - t_tile_start)
                            log(
                                f"[{kind_tag}] [3/3] 进度 {processed_tasks}/{total_planned} ({pct:.1f}%, {rate:.1f} 块/秒, "
                                f"写出 {total_written}, 跳过空块 {total_skipped})"
                            )
                            last_report_t = now
                except Exception:
                    for fut in pending:
                        fut.cancel()
                    raise

        available = build_available_rects(coords_by_z, max_zoom)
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
            "tileCount": total_written,
            "skippedEmptyTiles": total_skipped,
            "demResolutionM": round(dem_res_m, 4),
            **stats,
            "generatedAt": dt.datetime.now(dt.timezone.utc).isoformat(),
        }
        (out_dir / "extent.json").write_text(json.dumps(meta, indent=2), encoding="utf-8")

        # Atomic swap into final directory
        if target_dir.exists():
            shutil.rmtree(target_dir)
        os.replace(str(out_dir), str(target_dir))
        elapsed = time.time() - t0
        log(
            f"[{kind_tag}] 完成 -> {target_dir} (写出 {total_written} 块, 跳过空块 {total_skipped} 块, "
            f"zoom 0~{max_zoom}, 总耗时 {elapsed:.1f}s)"
        )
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
