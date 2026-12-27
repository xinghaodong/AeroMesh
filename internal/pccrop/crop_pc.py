#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
AeroMesh 点云（LAZ / EPT / 3D Tiles PointCloud）多线框精确裁剪与重切脚本。

核心特性：
1. 严格只读原任务目录（odm_georeferencing/odm_georeferenced_model.laz）；
2. 将 clip.json 中的 WGS84 保留框/挖洞框通过 pyproj 精确转换到点云原投影 CRS；
3. 调用引擎自带 pdal.exe filters.crop 做逐点精确二维多边形保留与挖洞（支持凹多边形、多框、多洞）；
4. 调用引擎自带 entwine.exe 重建 3d_tiles/pointcloud 与（若源目录存在时）entwine_pointcloud。
"""

import argparse
import json
import math
import os
import shutil
import subprocess
import time

from pyproj import CRS, Transformer
from shapely.geometry import Polygon
from shapely.ops import unary_union


def log(msg: str) -> None:
    print(msg, flush=True)


def parse_args():
    p = argparse.ArgumentParser(description="Crop ODM LAZ point cloud by clip.json and rebuild EPT / 3D Tiles.")
    p.add_argument("--task-dir", required=True)
    p.add_argument("--clip-json", required=True)
    p.add_argument("--stage-dir", required=True)
    p.add_argument("--work-dir", required=True)
    p.add_argument("--pdal", required=True)
    p.add_argument("--entwine", required=True)
    p.add_argument("--threads", type=int, default=8)
    p.add_argument("--build-ept", action="store_true")
    p.add_argument("--build-tiles", action="store_true")
    return p.parse_args()


def detect_laz_crs(task_dir: str, pdal_exe: str, src_laz: str) -> CRS:
    proj_file = os.path.join(task_dir, "odm_georeferencing", "proj.txt")
    if os.path.isfile(proj_file):
        with open(proj_file, "r", encoding="utf-8") as f:
            proj4 = f.read().strip()
        if proj4:
            return CRS.from_proj4(proj4)

    out = subprocess.check_output([pdal_exe, "info", "--metadata", src_laz], text=True, errors="replace")
    meta = json.loads(out).get("metadata", {})
    srs = meta.get("srs", {}) if isinstance(meta, dict) else {}
    for key in ("compoundwkt", "horizontal", "proj4"):
        val = srs.get(key)
        if val:
            return CRS.from_user_input(val)
    raise RuntimeError("无法识别点云 LAZ 坐标系")


def _enu_axes_ecef(lat0: float, lon0: float):
    lat_r = math.radians(lat0)
    lon_r = math.radians(lon0)
    e = (-math.sin(lon_r), math.cos(lon_r), 0.0)
    n = (-math.sin(lat_r) * math.cos(lon_r), -math.sin(lat_r) * math.sin(lon_r), math.cos(lat_r))
    u = (math.cos(lat_r) * math.cos(lon_r), math.cos(lat_r) * math.sin(lon_r), math.sin(lat_r))
    return e, n, u


def _normalize3(vec):
    ln = math.sqrt(vec[0] * vec[0] + vec[1] * vec[1] + vec[2] * vec[2])
    if ln <= 1e-12:
        return (0.0, 0.0, 0.0)
    return (vec[0] / ln, vec[1] / ln, vec[2] / ln)


def _parse_spatial_obb(sh, t_lla_ecef, t_ecef_crs):
    box_cfg = sh.get("box")
    if not isinstance(box_cfg, dict):
        return None
    center_lla = box_cfg.get("centerLonLatHeight") or []
    half = box_cfg.get("halfExtents") or []
    yaw = float(box_cfg.get("yawRad", 0.0))
    if len(center_lla) != 3 or len(half) != 3:
        return None
    lon, lat, h = float(center_lla[0]), float(center_lla[1]), float(center_lla[2])
    he, hn, hu = float(half[0]), float(half[1]), float(half[2])
    if not all(math.isfinite(v) for v in (lon, lat, h, he, hn, hu, yaw)) or he <= 0 or hn <= 0 or hu <= 0:
        return None

    ox, oy, oz = t_lla_ecef.transform(lon, lat, h)
    c0 = t_ecef_crs.transform(ox, oy, oz)
    e_ecef, n_ecef, u_ecef = _enu_axes_ecef(lat, lon)
    step = 10.0

    def proj_axis(ax_ecef):
        p = t_ecef_crs.transform(ox + ax_ecef[0] * step, oy + ax_ecef[1] * step, oz + ax_ecef[2] * step)
        return _normalize3((p[0] - c0[0], p[1] - c0[1], p[2] - c0[2]))

    ux = proj_axis(e_ecef)
    uy = proj_axis(n_ecef)
    uz = proj_axis(u_ecef)
    c_y, s_y = math.cos(yaw), math.sin(yaw)
    bx = _normalize3(tuple(c_y * ux[i] + s_y * uy[i] for i in range(3)))
    by = _normalize3(tuple(-s_y * ux[i] + c_y * uy[i] for i in range(3)))
    bz = uz
    return {
        "center": (float(c0[0]), float(c0[1]), float(c0[2])),
        "half": (he, hn, hu),
        "axes": (bx, by, bz),
    }


def obb_pdal_stages(obb: dict):
    """使用 PDAL 原生 filters.transformation + filters.crop(3D bounds, outside=True) + 逆变换
    精确剔除任意旋转 3D OBB 内的点，避免 filters.expression 不支持线性算术表达式的限制。
    """
    cx, cy, cz = obb["center"]
    he, hn, hu = obb["half"]
    bx, by, bz = obb["axes"]

    # 正变换: p_loc = B * (p - c)  (B 的行向量为 bx, by, bz)
    tx = -(bx[0] * cx + bx[1] * cy + bx[2] * cz)
    ty = -(by[0] * cx + by[1] * cy + by[2] * cz)
    tz = -(bz[0] * cx + bz[1] * cy + bz[2] * cz)
    fwd = [
        bx[0], bx[1], bx[2], tx,
        by[0], by[1], by[2], ty,
        bz[0], bz[1], bz[2], tz,
        0.0, 0.0, 0.0, 1.0,
    ]
    # 逆变换: p = B^T * p_loc + c  (正交基逆即为转置)
    inv = [
        bx[0], by[0], bz[0], cx,
        bx[1], by[1], bz[1], cy,
        bx[2], by[2], bz[2], cz,
        0.0, 0.0, 0.0, 1.0,
    ]
    fmt = lambda vals: " ".join(f"{v:.15f}" for v in vals)
    bounds = f"([{-he:.10f},{he:.10f}],[{-hn:.10f},{hn:.10f}],[{-hu:.10f},{hu:.10f}])"
    return [
        {"type": "filters.transformation", "matrix": fmt(fwd)},
        {"type": "filters.crop", "bounds": bounds, "outside": True},
        {"type": "filters.transformation", "matrix": fmt(inv)},
    ]


def _parse_spatial_prism(sh, tf, t_lla_ecef, t_ecef_crs):
    if sh.get("kind") != "prism":
        return None
    ring = sh.get("wgs84Polygon") or []
    zr = sh.get("zRange") or []
    if len(ring) < 3 or len(zr) < 2:
        return None
    z0, z1 = float(zr[0]), float(zr[1])
    if not (math.isfinite(z0) and math.isfinite(z1) and z1 > z0):
        return None
    pts = [tf.transform(float(p[0]), float(p[1])) for p in ring if len(p) >= 2]
    if len(pts) < 3:
        return None
    poly = Polygon(pts)
    if not poly.is_valid:
        poly = poly.buffer(0)
    if poly.is_empty:
        return None
    lons = [float(p[0]) for p in ring if len(p) >= 2]
    lats = [float(p[1]) for p in ring if len(p) >= 2]
    clon, clat = sum(lons) / len(lons), sum(lats) / len(lats)
    e0 = t_ecef_crs.transform(*t_lla_ecef.transform(clon, clat, z0))
    e1 = t_ecef_crs.transform(*t_lla_ecef.transform(clon, clat, z1))
    z_min, z_max = (float(e0[2]), float(e1[2])) if e1[2] >= e0[2] else (float(e1[2]), float(e0[2]))
    return {"wkt": poly.wkt, "z_min": z_min, "z_max": z_max}


def load_clip_data(clip_json: str, target_crs: CRS):
    with open(clip_json, "r", encoding="utf-8") as f:
        cf = json.load(f)

    tf = Transformer.from_crs(CRS.from_epsg(4326), target_crs, always_xy=True)
    t_lla_ecef = Transformer.from_crs(CRS.from_epsg(4326), CRS.from_epsg(4978), always_xy=True)
    t_ecef_crs = Transformer.from_crs(CRS.from_epsg(4978), target_crs, always_xy=True)

    def to_poly(ring):
        pts = [tf.transform(float(p[0]), float(p[1])) for p in ring if len(p) >= 2]
        if len(pts) < 3:
            return None
        poly = Polygon(pts)
        if not poly.is_valid:
            poly = poly.buffer(0)
        return None if poly.is_empty else poly

    keeps = []
    cuts = []
    spatial_boxes = []
    spatial_prisms = []
    for sh in cf.get("shapes", []):
        if sh.get("visible") is False:
            continue
        if sh.get("spatial") is True:
            if sh.get("kind") == "prism":
                pr = _parse_spatial_prism(sh, tf, t_lla_ecef, t_ecef_crs)
                if pr is not None:
                    spatial_prisms.append(pr)
            else:
                obb = _parse_spatial_obb(sh, t_lla_ecef, t_ecef_crs)
                if obb is not None:
                    spatial_boxes.append(obb)
            continue
        ring = sh.get("wgs84Polygon") or []
        poly = to_poly(ring)
        if poly is None:
            continue
        mode = sh.get("mode", "")
        if mode == "keep_inside":
            keeps.append(poly)
        elif mode == "cut_inside":
            cuts.append(poly)

    if not keeps and not cuts and not spatial_boxes and not spatial_prisms:
        raise ValueError("clip.json 中没有有效可见的裁剪多边形或空间立体几何")

    keep_geom = unary_union(keeps) if keeps else None
    cut_geom = unary_union(cuts) if cuts else None
    # PDAL filters.crop 对带孔或 MultiPolygon 使用 WKT 表达最稳定
    keep_wkt = keep_geom.wkt if keep_geom is not None else ""
    cut_wkt = cut_geom.wkt if cut_geom is not None else ""
    return keep_wkt, cut_wkt, spatial_boxes, spatial_prisms


def run_stream(cmd, label: str):
    proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    assert proc.stdout is not None
    tail = []
    for line in proc.stdout:
        s = line.strip()
        if not s:
            continue
        if len(tail) >= 16:
            tail.pop(0)
        tail.append(s)
        if s.startswith(("0", "1", "Points:", "Wrote ", "Done", "Adding ", "Joining", "Saving", "Converting:", "Running", "ERROR", "PDAL:", "Error")):
            log(f"[{label}] {s}")
    rc = proc.wait()
    if rc != 0:
        raise RuntimeError(f"{label} 执行失败 (exit={rc}): " + " | ".join(tail[-8:]))


def read_laz_count(pdal_exe: str, laz_path: str) -> int:
    out = subprocess.check_output([pdal_exe, "info", "--summary", laz_path], text=True, errors="replace")
    data = json.loads(out)
    return int(data.get("summary", {}).get("num_points", 0))


def main():
    args = parse_args()
    t0 = time.time()
    src_laz = os.path.join(args.task_dir, "odm_georeferencing", "odm_georeferenced_model.laz")
    if not os.path.isfile(src_laz):
        raise FileNotFoundError("未找到源点云 odm_georeferencing/odm_georeferenced_model.laz")

    target_crs = detect_laz_crs(args.task_dir, args.pdal, src_laz)
    keep_wkt, cut_wkt, spatial_boxes, spatial_prisms = load_clip_data(args.clip_json, target_crs)

    os.makedirs(args.work_dir, exist_ok=True)
    out_geo_dir = os.path.join(args.stage_dir, "odm_georeferencing")
    os.makedirs(out_geo_dir, exist_ok=True)
    dst_laz = os.path.join(out_geo_dir, "odm_georeferenced_model.laz")

    first_out = os.path.join(args.work_dir, "prism_step_0.laz") if spatial_prisms else dst_laz
    stages = [{"type": "readers.las", "filename": src_laz}]
    if keep_wkt:
        stages.append({"type": "filters.crop", "polygon": keep_wkt, "outside": False})
    if cut_wkt:
        stages.append({"type": "filters.crop", "polygon": cut_wkt, "outside": True})
    for obb in spatial_boxes:
        stages.extend(obb_pdal_stages(obb))
    stages.append({"type": "writers.las", "filename": first_out, "compression": "laszip"})

    pipeline_path = os.path.join(args.work_dir, "crop_pipeline.json")
    with open(pipeline_path, "w", encoding="utf-8") as f:
        json.dump({"pipeline": stages}, f)

    log("正在使用 PDAL 按多边形与立体几何精确裁剪点云 LAZ...")
    run_stream([args.pdal, "pipeline", pipeline_path], "PDAL")

    # 每个 N 边形立体棱柱独立双 reader 分支（防止 PDAL filters.range 共享 view 串扰）
    cur_laz = first_out
    for idx, pr in enumerate(spatial_prisms):
        next_laz = dst_laz if idx == len(spatial_prisms) - 1 else os.path.join(args.work_dir, f"prism_step_{idx + 1}.laz")
        z_min = pr["z_min"]
        z_max = pr["z_max"]
        pr_pipe = {
            "pipeline": [
                {"type": "readers.las", "filename": cur_laz, "tag": "s1"},
                {"type": "filters.range", "limits": f"Z[:{z_min:.6f}),Z({z_max:.6f}:]", "inputs": ["s1"], "tag": "out_z"},
                {"type": "readers.las", "filename": cur_laz, "tag": "s2"},
                {"type": "filters.range", "limits": f"Z[{z_min:.6f}:{z_max:.6f}]", "inputs": ["s2"], "tag": "mid"},
                {"type": "filters.crop", "polygon": pr["wkt"], "outside": True, "inputs": ["mid"], "tag": "mid_out"},
                {"type": "filters.merge", "inputs": ["out_z", "mid_out"], "tag": "merged"},
                {"type": "writers.las", "filename": next_laz, "inputs": ["merged"], "compression": "laszip"},
            ]
        }
        pr_path = os.path.join(args.work_dir, f"prism_pipeline_{idx}.json")
        with open(pr_path, "w", encoding="utf-8") as f:
            json.dump(pr_pipe, f)
        run_stream([args.pdal, "pipeline", pr_path], f"PDAL-PRISM-{idx + 1}")
        if cur_laz != src_laz and cur_laz != dst_laz:
            try:
                os.remove(cur_laz)
            except OSError:
                pass
        cur_laz = next_laz

    if not os.path.isfile(dst_laz):
        raise RuntimeError("PDAL 未生成裁剪后的 LAZ 文件")
    kept_pts = read_laz_count(args.pdal, dst_laz)
    log(f"LAZ 裁剪完成：剩余 {kept_pts:,} 个点")
    if kept_pts == 0:
        raise ValueError("裁剪后剩余 0 个点，请检查裁剪框位置")

    # 拷贝轻量配准元数据，便于外部软件识别坐标
    for meta_name in ("proj.txt", "coords.txt"):
        sp = os.path.join(args.task_dir, "odm_georeferencing", meta_name)
        if os.path.isfile(sp):
            shutil.copy2(sp, os.path.join(out_geo_dir, meta_name))

    threads = max(1, min(16, args.threads))

    if args.build_tiles:
        tmp_build = os.path.join(args.work_dir, "entwine_4978_tmp")
        entwine_4978 = os.path.join(args.work_dir, "entwine_4978")
        out_pc_tiles = os.path.join(args.stage_dir, "3d_tiles", "pointcloud")
        os.makedirs(tmp_build, exist_ok=True)
        os.makedirs(out_pc_tiles, exist_ok=True)
        log(f"正在构建 3D Tiles 点云（entwine build, threads={threads}）...")
        run_stream([
            args.entwine, "build",
            "--threads", str(threads),
            "--tmp", tmp_build,
            "-i", dst_laz,
            "-o", entwine_4978,
            "-r", "EPSG:4978",
        ], "EntwineBuild")
        log("正在转换为 Cesium 3D Tiles 点云（entwine convert）...")
        run_stream([
            args.entwine, "convert",
            "-i", entwine_4978,
            "-o", out_pc_tiles,
        ], "EntwineConvert")

    if args.build_ept:
        tmp_ept = os.path.join(args.work_dir, "entwine_ept_tmp")
        out_ept = os.path.join(args.stage_dir, "entwine_pointcloud")
        os.makedirs(tmp_ept, exist_ok=True)
        os.makedirs(out_ept, exist_ok=True)
        log(f"正在构建 EPT 点云索引（threads={threads}）...")
        run_stream([
            args.entwine, "build",
            "--threads", str(threads),
            "--tmp", tmp_ept,
            "-i", dst_laz,
            "-o", out_ept,
        ], "EntwineEPT")

    log(f"点云真裁剪全部完成，剩余 {kept_pts:,} 点，总耗时 {time.time() - t0:.1f}s")


if __name__ == "__main__":
    main()
