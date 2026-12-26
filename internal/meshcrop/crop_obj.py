#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
AeroMesh 倾斜摄影源网格多线框精确裁剪与 Obj2Tiles 重切脚本。

核心特性：
1. 严格只读原任务目录（odm_texturing/odm_textured_model_geo.obj），输出与临时文件仅写入指定临时目录；
2. 复用 ODX ogctiles.py 完全相同的 UTM -> ENU 变换公式（coords.txt + proj.txt）保证与原 3d_tiles 毫米级对齐；
3. 使用 Shapely 2.x 精确二维多边形布尔运算 + Constrained Delaunay 三角剖分支持：
   - 任意数量的保留框（keep_inside）与挖洞框（cut_inside）组合；
   - 凹多边形、多洞、越界挖洞；
   - 交点重心坐标插值，保留原有 UV 纹理坐标与法线；
   - 垂直退化三角面（2D 面积接近 0）按质心归属保留/丢弃，避免除零 NaN；
4. 调用引擎内置 Obj2Tiles.exe 重新生成 KTX2 压缩的 OGC 3D Tiles 1.1，并保底根节点的 geometricError。
"""

import argparse
import array
import json
import math
import os
import shutil
import subprocess
import sys
import time

import numpy as np
import shapely
from pyproj import CRS, Transformer
from shapely.geometry import GeometryCollection, MultiPolygon, Point, Polygon, box
from shapely.ops import unary_union


def log(msg: str) -> None:
    print(msg, flush=True)


def parse_args():
    p = argparse.ArgumentParser(description="Crop ODM textured OBJ by clip.json and retile with Obj2Tiles.")
    p.add_argument("--task-dir", required=True, help="Original task directory (read-only)")
    p.add_argument("--clip-json", required=True, help="Path to clip.json")
    p.add_argument("--out-dir", required=True, help="Output 3d_tiles/model directory")
    p.add_argument("--work-dir", required=True, help="Temporary working directory (will be removed on exit unless --keep-work)")
    p.add_argument("--obj2tiles", required=True, help="Path to Obj2Tiles executable")
    p.add_argument("--ktx2-threads", type=int, default=8, help="Threads for KTX2 texture encoding")
    p.add_argument("--max-texture-size", type=int, default=None, help="Max texture dimension (default: read from options.json)")
    p.add_argument("--lod-texture-scale", type=float, default=0.5, help="LOD texture downscale factor")
    p.add_argument("--leaf", type=float, default=None, help="Adaptive octree leaf size floor in meters (default: read from options.json)")
    p.add_argument("--max-finest", type=int, default=None, help="Adaptive octree max finest level (default: read from options.json)")
    p.add_argument("--keep-work", action="store_true", help="Keep intermediate OBJ work directory for inspection")
    return p.parse_args()


def resolve_tiling_params(task_dir: str, args):
    """优先透传任务原 options.json 中的 3D Tiles 切片参数，避免精细档/极速档被写死为标准档。"""
    opts_path = os.path.join(task_dir, "options.json")
    raw_opts = {}
    source = "默认兜底"
    if os.path.isfile(opts_path):
        try:
            with open(opts_path, "r", encoding="utf-8") as f:
                loaded = json.load(f)
            if isinstance(loaded, dict):
                raw_opts = loaded
                source = "options.json"
        except Exception as e:
            log(f"读取 options.json 失败，使用默认切片参数: {e}")

    def pick_float(cli_val, key, default, lo, hi):
        val = cli_val if cli_val is not None else raw_opts.get(key)
        try:
            num = float(val) if val is not None else float(default)
            if not math.isfinite(num):
                num = float(default)
        except (TypeError, ValueError):
            num = float(default)
        return max(lo, min(hi, num))

    def pick_int(cli_val, key, default, lo, hi):
        val = cli_val if cli_val is not None else raw_opts.get(key)
        try:
            num = int(round(float(val))) if val is not None else int(default)
        except (TypeError, ValueError):
            num = int(default)
        return max(lo, min(hi, num))

    leaf = pick_float(args.leaf, "3d_tiles_leaf", 32.0, 4.0, 512.0)
    max_finest = pick_int(args.max_finest, "3d_tiles_max_finest", 8, 1, 10)
    max_texture_size = pick_int(args.max_texture_size, "3d_tiles_max_texture_size", 2048, 256, 8192)
    log(f"切片参数（来源 {source}）: leaf={leaf:g}m, max_finest={max_finest}, max_texture_size={max_texture_size}")
    return leaf, max_finest, max_texture_size


def find_source_obj(task_dir: str) -> str:
    candidates = [
        os.path.join(task_dir, "odm_texturing", "odm_textured_model_geo.obj"),
        os.path.join(task_dir, "odm_25dtexturing", "odm_textured_model_geo.obj"),
    ]
    for c in candidates:
        if os.path.isfile(c):
            return c
    raise FileNotFoundError("未找到源网格 odm_textured_model_geo.obj")


def ecef_enu_frame(lat0: float, lon0: float, alt0: float):
    t_lla_ecef = Transformer.from_crs(CRS.from_epsg(4326), CRS.from_epsg(4978), always_xy=True)
    ox, oy, oz = t_lla_ecef.transform(lon0, lat0, alt0)
    origin_ecef = np.array([ox, oy, oz], dtype=np.float64)

    lat_r = math.radians(lat0)
    lon_r = math.radians(lon0)
    R = np.array([
        [-math.sin(lon_r), math.cos(lon_r), 0.0],
        [-math.sin(lat_r) * math.cos(lon_r), -math.sin(lat_r) * math.sin(lon_r), math.cos(lat_r)],
        [math.cos(lat_r) * math.cos(lon_r), math.cos(lat_r) * math.sin(lon_r), math.sin(lat_r)],
    ], dtype=np.float64)
    return origin_ecef, R


class UtmToEnuTransformer:
    def __init__(self, east_off: float, north_off: float, proj4_str: str, lat0: float, lon0: float, alt0: float):
        self.east_off = float(east_off)
        self.north_off = float(north_off)
        self.t_utm_ecef = Transformer.from_crs(CRS.from_proj4(proj4_str), CRS.from_epsg(4978), always_xy=True)
        self.origin_ecef, self.R = ecef_enu_frame(lat0, lon0, alt0)

    def transform_points(self, pts: np.ndarray) -> np.ndarray:
        if len(pts) == 0:
            return pts
        utm_x = pts[:, 0] + self.east_off
        utm_y = pts[:, 1] + self.north_off
        utm_z = pts[:, 2]
        ex, ey, ez = self.t_utm_ecef.transform(utm_x, utm_y, utm_z)
        ecef = np.column_stack((ex, ey, ez))
        return (ecef - self.origin_ecef) @ self.R.T

    def local_normal_rotation(self, center_pt: np.ndarray) -> np.ndarray:
        step = 10.0
        probe = np.array([
            center_pt,
            center_pt + np.array([step, 0.0, 0.0]),
            center_pt + np.array([0.0, step, 0.0]),
            center_pt + np.array([0.0, 0.0, step]),
        ], dtype=np.float64)
        out = self.transform_points(probe)
        J = np.column_stack([
            (out[1] - out[0]) / step,
            (out[2] - out[0]) / step,
            (out[3] - out[0]) / step,
        ])
        U, _, Vt = np.linalg.svd(J)
        R_loc = U @ Vt
        if np.linalg.det(R_loc) < 0:
            U[:, -1] *= -1
            R_loc = U @ Vt
        return R_loc


def load_georef(task_dir: str):
    """对齐 ODX ogctiles.py 的 _per_model_reference_lla + _create_utm_to_enu_transformer。"""
    coords_file = os.path.join(task_dir, "odm_georeferencing", "coords.txt")
    proj_file = os.path.join(task_dir, "odm_georeferencing", "proj.txt")
    ref_file = os.path.join(task_dir, "opensfm", "reference_lla.json")

    if os.path.isfile(coords_file) and os.path.isfile(proj_file):
        with open(coords_file, "r", encoding="utf-8") as f:
            lines = [ln.strip() for ln in f.read().splitlines() if ln.strip()]
        with open(proj_file, "r", encoding="utf-8") as f:
            proj4_str = f.read().strip()
        if len(lines) >= 2 and proj4_str:
            east_off, north_off = [float(v) for v in lines[1].split()[:2]]
            t_utm_wgs = Transformer.from_crs(CRS.from_proj4(proj4_str), CRS.from_epsg(4326), always_xy=True)
            lon0, lat0 = t_utm_wgs.transform(east_off, north_off)
            alt0 = 0.0
            utm_to_enu = UtmToEnuTransformer(east_off, north_off, proj4_str, lat0, lon0, alt0)
            return lat0, lon0, alt0, utm_to_enu

    if os.path.isfile(ref_file):
        with open(ref_file, "r", encoding="utf-8") as f:
            data = json.load(f)
        lat0 = float(data["latitude"])
        lon0 = float(data["longitude"])
        alt0 = float(data.get("altitude", 0.0) or 0.0)
        return lat0, lon0, alt0, None

    raise FileNotFoundError("缺少地理配准文件（odm_georeferencing/coords.txt + proj.txt 或 opensfm/reference_lla.json）")


def load_clip_geoms(clip_json_path: str, lat0: float, lon0: float, alt0: float):
    with open(clip_json_path, "r", encoding="utf-8") as f:
        cf = json.load(f)

    t_lla_ecef = Transformer.from_crs(CRS.from_epsg(4326), CRS.from_epsg(4978), always_xy=True)
    origin_ecef, R = ecef_enu_frame(lat0, lon0, alt0)

    def to_enu_xy(wgs_ring):
        lons = np.array([float(p[0]) for p in wgs_ring if len(p) >= 2], dtype=np.float64)
        lats = np.array([float(p[1]) for p in wgs_ring if len(p) >= 2], dtype=np.float64)
        alts = np.full_like(lons, alt0)
        ex, ey, ez = t_lla_ecef.transform(lons, lats, alts)
        ecef = np.column_stack((ex, ey, ez))
        enu = (ecef - origin_ecef) @ R.T
        return [(float(p[0]), float(p[1])) for p in enu]

    keeps = []
    cuts = []
    for sh in cf.get("shapes", []):
        if sh.get("visible") is False:
            continue
        ring = sh.get("wgs84Polygon") or []
        if len(ring) < 3:
            continue
        pts = to_enu_xy(ring)
        if len(pts) < 3:
            continue
        poly = Polygon(pts)
        if not poly.is_valid:
            poly = poly.buffer(0)
        if poly.is_empty:
            continue
        mode = sh.get("mode", "")
        if mode == "keep_inside":
            keeps.append(poly)
        elif mode == "cut_inside":
            cuts.append(poly)

    if not keeps and not cuts:
        raise ValueError("clip.json 中没有有效可见的裁剪多边形")

    keep_geom = unary_union(keeps) if keeps else None
    cut_geom = unary_union(cuts) if cuts else None
    return keep_geom, cut_geom


def load_obj_arrays(input_obj: str):
    v_buf = array.array("d")
    vt_buf = array.array("d")
    vn_buf = array.array("d")
    with open(input_obj, "r", encoding="utf-8", errors="replace") as fin:
        for line in fin:
            if line.startswith("v "):
                parts = line.split()
                if len(parts) >= 4:
                    v_buf.append(float(parts[1]))
                    v_buf.append(float(parts[2]))
                    v_buf.append(float(parts[3]))
            elif line.startswith("vt "):
                parts = line.split()
                if len(parts) >= 3:
                    vt_buf.append(float(parts[1]))
                    vt_buf.append(float(parts[2]))
            elif line.startswith("vn "):
                parts = line.split()
                if len(parts) >= 4:
                    vn_buf.append(float(parts[1]))
                    vn_buf.append(float(parts[2]))
                    vn_buf.append(float(parts[3]))
    v_arr = np.frombuffer(v_buf, dtype=np.float64).reshape(-1, 3).copy() if v_buf else np.empty((0, 3), dtype=np.float64)
    vt_arr = np.frombuffer(vt_buf, dtype=np.float64).reshape(-1, 2).copy() if vt_buf else np.empty((0, 2), dtype=np.float64)
    vn_arr = np.frombuffer(vn_buf, dtype=np.float64).reshape(-1, 3).copy() if vn_buf else np.empty((0, 3), dtype=np.float64)
    return v_arr, vt_arr, vn_arr


def parse_corner(tok: str, n_v: int, n_vt: int, n_vn: int):
    parts = tok.split("/")
    vi = int(parts[0])
    vi = vi - 1 if vi > 0 else n_v + vi
    vti = -1
    if len(parts) >= 2 and parts[1]:
        raw = int(parts[1])
        vti = raw - 1 if raw > 0 else n_vt + raw
    vni = -1
    if len(parts) >= 3 and parts[2]:
        raw = int(parts[2])
        vni = raw - 1 if raw > 0 else n_vn + raw
    return vi, vti, vni


def format_corner(vi_1: int, vti_1: int, vni_1: int) -> str:
    if vti_1 > 0 and vni_1 > 0:
        return f"{vi_1}/{vti_1}/{vni_1}"
    if vti_1 > 0:
        return f"{vi_1}/{vti_1}"
    if vni_1 > 0:
        return f"{vi_1}//{vni_1}"
    return f"{vi_1}"


def iter_polygons(geom):
    if geom is None or geom.is_empty:
        return
    if isinstance(geom, Polygon):
        if geom.area > 1e-10:
            yield geom
    elif isinstance(geom, (MultiPolygon, GeometryCollection)):
        for g in geom.geoms:
            yield from iter_polygons(g)


def triangulate_polygon(poly: Polygon):
    """使用 Shapely CDT 对裁剪后的任意多边形（含凹角与洞）做精确三角剖分。"""
    ext_coords = list(poly.exterior.coords)
    if len(ext_coords) == 4 and len(poly.interiors) == 0:
        # 已经是三角形，直接返回
        yield ext_coords[0], ext_coords[1], ext_coords[2]
        return
    try:
        cdt = shapely.constrained_delaunay_triangles(poly)
        for tri in iter_polygons(cdt):
            coords = list(tri.exterior.coords)
            if len(coords) >= 4:
                yield coords[0], coords[1], coords[2]
    except Exception:
        # 极罕见退化自交多边形兜底
        cleaned = poly.buffer(0)
        for sub in iter_polygons(cleaned):
            cdt = shapely.constrained_delaunay_triangles(sub)
            for tri in iter_polygons(cdt):
                coords = list(tri.exterior.coords)
                if len(coords) >= 4:
                    yield coords[0], coords[1], coords[2]


def barycentric_weights(px: float, py: float, ax: float, ay: float, bx: float, by: float, cx: float, cy: float):
    v0x, v0y = bx - ax, by - ay
    v1x, v1y = cx - ax, cy - ay
    v2x, v2y = px - ax, py - ay
    denom = v0x * v1y - v1x * v0y
    if abs(denom) < 1e-14:
        return None
    inv = 1.0 / denom
    v = (v2x * v1y - v1x * v2y) * inv
    w = (v0x * v2y - v2x * v0y) * inv
    u = 1.0 - v - w
    return u, v, w


def stage_material_files(src_obj: str, dst_dir: str) -> None:
    """将源 OBJ 同目录的 .mtl 和贴图文件硬链接（跨盘回退拷贝）到临时工作目录，保持源目录严格只读。"""
    src_dir = os.path.dirname(src_obj)
    mtl_names = []
    with open(src_obj, "r", encoding="utf-8", errors="replace") as fin:
        for line in fin:
            if line.startswith("mtllib "):
                mtl_names.append(line[7:].strip())
            elif line.startswith("f "):
                break

    def link_or_copy(src_p: str, dst_p: str):
        if not os.path.isfile(src_p) or os.path.exists(dst_p):
            return
        try:
            os.link(src_p, dst_p)
        except OSError:
            shutil.copy2(src_p, dst_p)

    for mtl_name in mtl_names:
        src_mtl = os.path.join(src_dir, mtl_name)
        if not os.path.isfile(src_mtl):
            continue
        dst_mtl = os.path.join(dst_dir, os.path.basename(mtl_name))
        link_or_copy(src_mtl, dst_mtl)
        with open(src_mtl, "r", encoding="utf-8", errors="replace") as mf:
            for mline in mf:
                s = mline.strip()
                if s.startswith(("map_Kd ", "map_Ka ", "map_Ks ", "map_Bump ", "bump ", "norm ")):
                    tex_rel = s.split(None, 1)[1].strip()
                    src_tex = os.path.join(src_dir, tex_rel)
                    dst_tex = os.path.join(dst_dir, tex_rel)
                    os.makedirs(os.path.dirname(dst_tex), exist_ok=True)
                    link_or_copy(src_tex, dst_tex)


def crop_obj(
    src_obj: str,
    dst_obj: str,
    utm_to_enu,
    keep_geom,
    cut_geom,
):
    t0 = time.time()
    log("正在读取源网格顶点与贴图坐标...")
    v_raw, vt_arr, vn_raw = load_obj_arrays(src_obj)
    n_orig_v = len(v_raw)
    n_orig_vt = len(vt_arr)
    n_orig_vn = len(vn_raw)
    if n_orig_v == 0:
        raise ValueError("源 OBJ 没有任何顶点")

    if utm_to_enu is not None:
        v_enu = utm_to_enu.transform_points(v_raw)
        if n_orig_vn > 0:
            R_loc = utm_to_enu.local_normal_rotation(np.mean(v_raw, axis=0))
            vn_enu = vn_raw @ R_loc.T
            norms = np.linalg.norm(vn_enu, axis=1, keepdims=True)
            vn_enu = np.divide(vn_enu, np.where(norms > 1e-12, norms, 1.0))
        else:
            vn_enu = vn_raw
    else:
        v_enu = v_raw
        vn_enu = vn_raw
    del v_raw, vn_raw

    minx, miny = float(np.min(v_enu[:, 0])), float(np.min(v_enu[:, 1]))
    maxx, maxy = float(np.max(v_enu[:, 0])), float(np.max(v_enu[:, 1]))
    mesh_box = box(minx - 1.0, miny - 1.0, maxx + 1.0, maxy + 1.0)

    if keep_geom is not None and cut_geom is not None:
        target_geom = keep_geom.difference(cut_geom)
    elif keep_geom is not None:
        target_geom = keep_geom
    else:
        target_geom = mesh_box.difference(cut_geom)

    if target_geom.is_empty:
        raise ValueError("裁剪后有效区域为空，请检查线框范围")

    shapely.prepare(target_geom)
    target_boundary = target_geom.boundary
    shapely.prepare(target_boundary)

    # 预解析全部原始三角面并保留材质/分组标记
    used_v = np.zeros(n_orig_v, dtype=bool)
    used_vt = np.zeros(n_orig_vt, dtype=bool)
    used_vn = np.zeros(n_orig_vn, dtype=bool)

    new_v_buf = array.array("d")
    new_vt_buf = array.array("d")
    new_vn_buf = array.array("d")
    interp_cache = {}

    kept_orig = 0
    clipped_emitted = 0
    dropped = 0

    def mark_orig(c):
        used_v[c[0]] = True
        if c[1] >= 0:
            used_vt[c[1]] = True
        if c[2] >= 0:
            used_vn[c[2]] = True

    def add_interp_vertex(px, py, c0, c1, c2):
        # 吸附到已有原始顶点以减少重复插值顶点
        a = v_enu[c0[0]]
        b = v_enu[c1[0]]
        c = v_enu[c2[0]]
        for orig_p, orig_c in ((a, c0), (b, c1), (c, c2)):
            if abs(px - orig_p[0]) < 1e-6 and abs(py - orig_p[1]) < 1e-6:
                mark_orig(orig_c)
                return orig_c

        key = (round(px, 5), round(py, 5), c0[1] >= 0, c0[2] >= 0)
        cached = interp_cache.get(key)
        if cached is not None:
            return cached

        bw = barycentric_weights(px, py, a[0], a[1], b[0], b[1], c[0], c[1])
        if bw is None:
            mark_orig(c0)
            return c0
        u, v, w = bw
        u = max(0.0, min(1.0, u))
        v = max(0.0, min(1.0, v))
        w = max(0.0, min(1.0, w))
        s = u + v + w
        if s > 0:
            u /= s
            v /= s
            w /= s

        pz = u * a[2] + v * b[2] + w * c[2]
        new_vi = n_orig_v + (len(new_v_buf) // 3)
        new_v_buf.append(px)
        new_v_buf.append(py)
        new_v_buf.append(pz)

        new_vti = -1
        if c0[1] >= 0 and c1[1] >= 0 and c2[1] >= 0:
            ta, tb, tc = vt_arr[c0[1]], vt_arr[c1[1]], vt_arr[c2[1]]
            new_vti = n_orig_vt + (len(new_vt_buf) // 2)
            new_vt_buf.append(u * ta[0] + v * tb[0] + w * tc[0])
            new_vt_buf.append(u * ta[1] + v * tb[1] + w * tc[1])

        new_vni = -1
        if c0[2] >= 0 and c1[2] >= 0 and c2[2] >= 0:
            na, nb, nc = vn_enu[c0[2]], vn_enu[c1[2]], vn_enu[c2[2]]
            nx = u * na[0] + v * nb[0] + w * nc[0]
            ny = u * na[1] + v * nb[1] + w * nc[1]
            nz = u * na[2] + v * nb[2] + w * nc[2]
            nl = math.sqrt(nx * nx + ny * ny + nz * nz)
            if nl > 1e-12:
                nx /= nl
                ny /= nl
                nz /= nl
            new_vni = n_orig_vn + (len(new_vn_buf) // 3)
            new_vn_buf.append(nx)
            new_vn_buf.append(ny)
            new_vn_buf.append(nz)

        res = (new_vi, new_vti, new_vni)
        interp_cache[key] = res
        return res

    log(f"源网格共 {n_orig_v} 顶点，开始按多边形裁剪三角面...")
    tmp_faces_path = dst_obj + ".faces.tmp"
    header_lines = []
    # 分块收集三角形做向量化 C 级相交预判，兼顾速度与内存
    CHUNK_SIZE = 40000
    chunk_tris = []  # [(c0, c1, c2), ...]
    chunk_meta = []  # [(idx_in_chunk, meta_line), ...]

    def flush_chunk(fout_faces):
        nonlocal kept_orig, clipped_emitted, dropped
        if not chunk_tris and not chunk_meta:
            return
        meta_by_idx = {}
        for idx, ml in chunk_meta:
            meta_by_idx.setdefault(idx, []).append(ml)

        n_c = len(chunk_tris)
        if n_c > 0:
            vi0 = np.fromiter((t[0][0] for t in chunk_tris), dtype=np.int64, count=n_c)
            vi1 = np.fromiter((t[1][0] for t in chunk_tris), dtype=np.int64, count=n_c)
            vi2 = np.fromiter((t[2][0] for t in chunk_tris), dtype=np.int64, count=n_c)

            p0 = v_enu[vi0, :2]
            p1 = v_enu[vi1, :2]
            p2 = v_enu[vi2, :2]

            # 预判：顶点是否在 target_geom 内 + 2D 面积
            in0 = shapely.contains_xy(target_geom, p0[:, 0], p0[:, 1])
            in1 = shapely.contains_xy(target_geom, p1[:, 0], p1[:, 1])
            in2 = shapely.contains_xy(target_geom, p2[:, 0], p2[:, 1])

            area2 = np.abs((p1[:, 0] - p0[:, 0]) * (p2[:, 1] - p0[:, 1]) - (p2[:, 0] - p0[:, 0]) * (p1[:, 1] - p0[:, 1]))

            # 对候选跨界三角形仅在 bbox 与目标边界相交时构建 Polygon
            tminx = np.minimum(np.minimum(p0[:, 0], p1[:, 0]), p2[:, 0])
            tmaxx = np.maximum(np.maximum(p0[:, 0], p1[:, 0]), p2[:, 0])
            tminy = np.minimum(np.minimum(p0[:, 1], p1[:, 1]), p2[:, 1])
            tmaxy = np.maximum(np.maximum(p0[:, 1], p1[:, 1]), p2[:, 1])

            bminx, bminy, bmaxx, bmaxy = target_boundary.bounds
            maybe_cross_bnd = (tmaxx >= bminx) & (tminx <= bmaxx) & (tmaxy >= bminy) & (tminy <= bmaxy)

            cross_indices = np.nonzero(maybe_cross_bnd)[0]
            cross_hits = np.zeros(n_c, dtype=bool)
            if len(cross_indices) > 0:
                boxes = shapely.box(tminx[cross_indices], tminy[cross_indices], tmaxx[cross_indices], tmaxy[cross_indices])
                cross_hits[cross_indices] = shapely.intersects(target_boundary, boxes)

            for i in range(n_c):
                if i in meta_by_idx:
                    for ml in meta_by_idx[i]:
                        fout_faces.write(ml)
                c0, c1, c2 = chunk_tris[i]
                # 1. bbox 完全不碰目标边界：直接由顶点归属判定（极快路径）
                if not cross_hits[i]:
                    if in0[i] and in1[i] and in2[i]:
                        mark_orig(c0)
                        mark_orig(c1)
                        mark_orig(c2)
                        fout_faces.write(f"F {c0[0]} {c0[1]} {c0[2]} {c1[0]} {c1[1]} {c1[2]} {c2[0]} {c2[1]} {c2[2]}\n")
                        kept_orig += 1
                    else:
                        dropped += 1
                    continue

                # 2. 垂直退化三角面（2D 面积接近 0）：按质心归属保留/丢弃
                if area2[i] < 1e-10:
                    cx = (p0[i, 0] + p1[i, 0] + p2[i, 0]) / 3.0
                    cy = (p0[i, 1] + p1[i, 1] + p2[i, 1]) / 3.0
                    if shapely.contains_xy(target_geom, cx, cy):
                        mark_orig(c0)
                        mark_orig(c1)
                        mark_orig(c2)
                        fout_faces.write(f"F {c0[0]} {c0[1]} {c0[2]} {c1[0]} {c1[1]} {c1[2]} {c2[0]} {c2[1]} {c2[2]}\n")
                        kept_orig += 1
                    else:
                        dropped += 1
                    continue

                # 3. 精确二维裁剪 + CDT 三角剖分
                tri_poly = Polygon([(p0[i, 0], p0[i, 1]), (p1[i, 0], p1[i, 1]), (p2[i, 0], p2[i, 1])])
                clipped = tri_poly.intersection(target_geom)
                if clipped.is_empty:
                    dropped += 1
                    continue
                if isinstance(clipped, Polygon) and len(clipped.interiors) == 0 and abs(clipped.area - tri_poly.area) <= tri_poly.area * 1e-6:
                    mark_orig(c0)
                    mark_orig(c1)
                    mark_orig(c2)
                    fout_faces.write(f"F {c0[0]} {c0[1]} {c0[2]} {c1[0]} {c1[1]} {c1[2]} {c2[0]} {c2[1]} {c2[2]}\n")
                    kept_orig += 1
                    continue

                emitted_any = False
                for part in iter_polygons(clipped):
                    for ta, tb, tc in triangulate_polygon(part):
                        oc0 = add_interp_vertex(ta[0], ta[1], c0, c1, c2)
                        oc1 = add_interp_vertex(tb[0], tb[1], c0, c1, c2)
                        oc2 = add_interp_vertex(tc[0], tc[1], c0, c1, c2)
                        if oc0[0] == oc1[0] or oc1[0] == oc2[0] or oc0[0] == oc2[0]:
                            continue
                        fout_faces.write(f"F {oc0[0]} {oc0[1]} {oc0[2]} {oc1[0]} {oc1[1]} {oc1[2]} {oc2[0]} {oc2[1]} {oc2[2]}\n")
                        clipped_emitted += 1
                        emitted_any = True
                if not emitted_any:
                    dropped += 1

        if n_c in meta_by_idx:
            for ml in meta_by_idx[n_c]:
                fout_faces.write(ml)

        chunk_tris.clear()
        chunk_meta.clear()

    total_orig_tris = 0
    with open(src_obj, "r", encoding="utf-8", errors="replace") as fin, \
            open(tmp_faces_path, "w", encoding="utf-8") as fout_faces:
        for line in fin:
            if line.startswith(("v ", "vt ", "vn ")):
                continue
            if line.startswith("mtllib "):
                # 统一保留文件名，搭配 stage_material_files 放置同目录
                mtl_base = os.path.basename(line[7:].strip())
                header_lines.append(f"mtllib {mtl_base}\n")
                continue
            if line.startswith(("usemtl ", "o ", "g ", "s ")):
                chunk_meta.append((len(chunk_tris), "M " + line))
                continue
            if line.startswith("f "):
                toks = line.split()[1:]
                if len(toks) < 3:
                    continue
                corners = [parse_corner(tok, n_orig_v, n_orig_vt, n_orig_vn) for tok in toks]
                for m in range(1, len(corners) - 1):
                    chunk_tris.append((corners[0], corners[m], corners[m + 1]))
                    total_orig_tris += 1
                if len(chunk_tris) >= CHUNK_SIZE:
                    flush_chunk(fout_faces)
                    if total_orig_tris % 200000 < CHUNK_SIZE:
                        log(f"裁剪进度：已处理 {total_orig_tris} 面（保留 {kept_orig}，重切新增 {clipped_emitted}，剔除 {dropped}）")
        flush_chunk(fout_faces)

    out_tris = kept_orig + clipped_emitted
    log(f"裁剪完成：原始 {total_orig_tris} 面 → 输出 {out_tris} 面（保留原面 {kept_orig}，沿线重切 {clipped_emitted}，剔除 {dropped}），耗时 {time.time()-t0:.1f}s")
    if out_tris == 0:
        try:
            os.remove(tmp_faces_path)
        except OSError:
            pass
        raise ValueError("裁剪后剩余 0 个三角面，请检查裁剪框位置")

    # 紧凑重映射索引并写出最终 ENU OBJ
    new_v_arr = np.frombuffer(new_v_buf, dtype=np.float64).reshape(-1, 3) if new_v_buf else np.empty((0, 3), dtype=np.float64)
    new_vt_arr = np.frombuffer(new_vt_buf, dtype=np.float64).reshape(-1, 2) if new_vt_buf else np.empty((0, 2), dtype=np.float64)
    new_vn_arr = np.frombuffer(new_vn_buf, dtype=np.float64).reshape(-1, 3) if new_vn_buf else np.empty((0, 3), dtype=np.float64)

    n_new_v = len(new_v_arr)
    n_new_vt = len(new_vt_arr)
    n_new_vn = len(new_vn_arr)

    v_map = np.zeros(n_orig_v + n_new_v, dtype=np.int64)
    orig_v_idx = np.nonzero(used_v)[0]
    v_map[orig_v_idx] = np.arange(1, len(orig_v_idx) + 1, dtype=np.int64)
    if n_new_v > 0:
        v_map[n_orig_v:] = np.arange(len(orig_v_idx) + 1, len(orig_v_idx) + n_new_v + 1, dtype=np.int64)

    vt_map = np.zeros(n_orig_vt + n_new_vt, dtype=np.int64)
    orig_vt_idx = np.nonzero(used_vt)[0]
    vt_map[orig_vt_idx] = np.arange(1, len(orig_vt_idx) + 1, dtype=np.int64)
    if n_new_vt > 0:
        vt_map[n_orig_vt:] = np.arange(len(orig_vt_idx) + 1, len(orig_vt_idx) + n_new_vt + 1, dtype=np.int64)

    vn_map = np.zeros(n_orig_vn + n_new_vn, dtype=np.int64)
    orig_vn_idx = np.nonzero(used_vn)[0]
    vn_map[orig_vn_idx] = np.arange(1, len(orig_vn_idx) + 1, dtype=np.int64)
    if n_new_vn > 0:
        vn_map[n_orig_vn:] = np.arange(len(orig_vn_idx) + 1, len(orig_vn_idx) + n_new_vn + 1, dtype=np.int64)

    out_v_min = np.array([math.inf, math.inf], dtype=np.float64)
    out_v_max = np.array([-math.inf, -math.inf], dtype=np.float64)
    if len(orig_v_idx) > 0:
        pts_o = v_enu[orig_v_idx, :2]
        out_v_min = np.minimum(out_v_min, np.min(pts_o, axis=0))
        out_v_max = np.maximum(out_v_max, np.max(pts_o, axis=0))
    if n_new_v > 0:
        pts_n = new_v_arr[:, :2]
        out_v_min = np.minimum(out_v_min, np.min(pts_n, axis=0))
        out_v_max = np.maximum(out_v_max, np.max(pts_n, axis=0))
    max_dim = float(max(out_v_max[0] - out_v_min[0], out_v_max[1] - out_v_min[1]))

    log(f"正在写出裁剪后 ENU OBJ（顶点 {len(orig_v_idx)+n_new_v}，范围 {max_dim:.1f}m）...")
    with open(dst_obj, "w", encoding="utf-8") as fout:
        for hl in header_lines:
            fout.write(hl)
        for idx in orig_v_idx:
            p = v_enu[idx]
            fout.write(f"v {p[0]:.6f} {p[1]:.6f} {p[2]:.6f}\n")
        for p in new_v_arr:
            fout.write(f"v {p[0]:.6f} {p[1]:.6f} {p[2]:.6f}\n")
        for idx in orig_vt_idx:
            t = vt_arr[idx]
            fout.write(f"vt {t[0]:.6f} {t[1]:.6f}\n")
        for t in new_vt_arr:
            fout.write(f"vt {t[0]:.6f} {t[1]:.6f}\n")
        for idx in orig_vn_idx:
            n = vn_enu[idx]
            fout.write(f"vn {n[0]:.6f} {n[1]:.6f} {n[2]:.6f}\n")
        for n in new_vn_arr:
            fout.write(f"vn {n[0]:.6f} {n[1]:.6f} {n[2]:.6f}\n")

        with open(tmp_faces_path, "r", encoding="utf-8") as ff:
            for fline in ff:
                if fline.startswith("M "):
                    fout.write(fline[2:])
                elif fline.startswith("F "):
                    ps = fline.split()
                    a0 = int(v_map[int(ps[1])])
                    a1 = int(vt_map[int(ps[2])]) if int(ps[2]) >= 0 else 0
                    a2 = int(vn_map[int(ps[3])]) if int(ps[3]) >= 0 else 0
                    b0 = int(v_map[int(ps[4])])
                    b1 = int(vt_map[int(ps[5])]) if int(ps[5]) >= 0 else 0
                    b2 = int(vn_map[int(ps[6])]) if int(ps[6]) >= 0 else 0
                    c0 = int(v_map[int(ps[7])])
                    c1 = int(vt_map[int(ps[8])]) if int(ps[8]) >= 0 else 0
                    c2 = int(vn_map[int(ps[9])]) if int(ps[9]) >= 0 else 0
                    fout.write(f"f {format_corner(a0, a1, a2)} {format_corner(b0, b1, b2)} {format_corner(c0, c1, c2)}\n")

    try:
        os.remove(tmp_faces_path)
    except OSError:
        pass
    return max_dim


def tiling_from_max_dim(max_dim: float, leaf_floor: float, max_finest: int):
    leaf_floor = max(4.0, float(leaf_floor))
    max_finest = max(1, min(10, int(max_finest)))
    if not math.isfinite(max_dim) or max_dim <= 0:
        return 0, 3
    max_grid = float(1 << max_finest)
    leaf = max(leaf_floor, max_dim / max_grid)
    finest_raw = 0 if max_dim <= leaf else math.ceil(math.log2(max_dim / leaf) - 1e-9)
    finest = min(max(0, finest_raw), max_finest)
    lods = max(1, min(6, finest))
    divisions = max(0, finest - (lods - 1))
    return divisions, lods


def ensure_root_geometric_error(tileset_path: str, max_dim: float):
    floor_err = max(100.0, max_dim * 0.5) if max_dim and max_dim > 0 else 100.0
    with open(tileset_path, "r", encoding="utf-8") as f:
        ts = json.load(f)
    if not isinstance(ts, dict) or not isinstance(ts.get("root"), dict):
        return
    top_num = float(ts["geometricError"]) if isinstance(ts.get("geometricError"), (int, float)) else 0.0
    root_num = float(ts["root"]["geometricError"]) if isinstance(ts["root"].get("geometricError"), (int, float)) else 0.0
    new_top = max(top_num, floor_err)
    new_root = max(root_num, floor_err)
    if new_top != top_num or new_root != root_num:
        ts["geometricError"] = new_top
        ts["root"]["geometricError"] = new_root
        with open(tileset_path, "w", encoding="utf-8") as f:
            json.dump(ts, f, indent=2)


def run_obj2tiles(args, obj_path: str, lat0: float, lon0: float, alt0: float, max_dim: float, leaf: float, max_finest: int, max_texture_size: int):
    divisions, lods = tiling_from_max_dim(max_dim, leaf, max_finest)
    os.makedirs(args.out_dir, exist_ok=True)
    cmd = [
        args.obj2tiles,
        obj_path,
        args.out_dir,
        "--octree",
        "--glb",
        "--texture-format", "Ktx2",
        "--max-texture-size", str(max_texture_size),
        "--single-material-per-part",
        "--lod-texture-scale", str(args.lod_texture_scale),
        "--ktx2-threads", str(max(1, min(32, args.ktx2_threads))),
        "--divisions", str(divisions),
        "--lods", str(lods),
        "--progress",
        "-t",
        "--lat", f"{lat0:.10f}",
        "--lon", f"{lon0:.10f}",
        "--alt", f"{alt0:.4f}",
    ]
    log(f"开始 Obj2Tiles 重切（divisions={divisions}, lods={lods}, max_dim={max_dim:.1f}m, ktx2_threads={args.ktx2_threads}）...")
    proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    assert proc.stdout is not None
    last_stage_bucket = {}
    tail_lines = []
    for line in proc.stdout:
        s = line.strip()
        if not s:
            continue
        if len(tail_lines) >= 20:
            tail_lines.pop(0)
        tail_lines.append(s)
        # 过滤海量逐瓦片输出，避免刷爆任务日志与持久化文件
        if s.startswith(("-> Converting to glb", "-> Copied ")):
            continue
        if s.startswith("{") and '"stage"' in s:
            try:
                obj = json.loads(s)
                stage = obj.get("stage", "")
                pct = float(obj.get("percent", 0))
                if stage == "done":
                    log(f"Obj2Tiles 完成（耗时 {obj.get('elapsed', 0):.1f}s）")
                else:
                    bucket = int(pct // 10)
                    if stage not in last_stage_bucket or bucket > last_stage_bucket[stage] or pct >= 100:
                        last_stage_bucket[stage] = bucket
                        done = obj.get("done", "")
                        total = obj.get("total", "")
                        log(f"Obj2Tiles 阶段 {stage}: {pct:.1f}% ({done}/{total})")
                continue
            except Exception:
                pass
        if s.startswith(("***", "=>", "?>", "-> Generating", "-> Decimating", "ERROR", "Error", "WARN")):
            log(s)
    rc = proc.wait()
    if rc != 0:
        err_tail = " | ".join(tail_lines[-8:])
        raise RuntimeError(f"Obj2Tiles 执行失败（exit={rc}）: {err_tail}")

    tileset_path = os.path.join(args.out_dir, "tileset.json")
    if not os.path.isfile(tileset_path):
        raise RuntimeError("Obj2Tiles 未生成 tileset.json")
    ensure_root_geometric_error(tileset_path, max_dim)
    log("Obj2Tiles 重切完成！")


def main():
    args = parse_args()
    src_obj = find_source_obj(args.task_dir)
    leaf, max_finest, max_texture_size = resolve_tiling_params(args.task_dir, args)
    lat0, lon0, alt0, utm_to_enu = load_georef(args.task_dir)
    keep_geom, cut_geom = load_clip_geoms(args.clip_json, lat0, lon0, alt0)

    os.makedirs(args.work_dir, exist_ok=True)
    cropped_obj = os.path.join(args.work_dir, "cropped_enu.obj")
    try:
        stage_material_files(src_obj, args.work_dir)
        max_dim = crop_obj(src_obj, cropped_obj, utm_to_enu, keep_geom, cut_geom)
        run_obj2tiles(args, cropped_obj, lat0, lon0, alt0, max_dim, leaf, max_finest, max_texture_size)
    finally:
        if not args.keep_work:
            shutil.rmtree(args.work_dir, ignore_errors=True)


if __name__ == "__main__":
    main()
