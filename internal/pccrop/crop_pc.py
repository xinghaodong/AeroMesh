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


def load_clip_wkts(clip_json: str, target_crs: CRS):
    with open(clip_json, "r", encoding="utf-8") as f:
        cf = json.load(f)

    tf = Transformer.from_crs(CRS.from_epsg(4326), target_crs, always_xy=True)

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
    for sh in cf.get("shapes", []):
        if sh.get("visible") is False:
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

    if not keeps and not cuts:
        raise ValueError("clip.json 中没有有效可见的裁剪多边形")

    keep_geom = unary_union(keeps) if keeps else None
    cut_geom = unary_union(cuts) if cuts else None
    # PDAL filters.crop 对带孔或 MultiPolygon 使用 WKT 表达最稳定
    keep_wkt = keep_geom.wkt if keep_geom is not None else ""
    cut_wkt = cut_geom.wkt if cut_geom is not None else ""
    return keep_wkt, cut_wkt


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
    keep_wkt, cut_wkt = load_clip_wkts(args.clip_json, target_crs)

    os.makedirs(args.work_dir, exist_ok=True)
    out_geo_dir = os.path.join(args.stage_dir, "odm_georeferencing")
    os.makedirs(out_geo_dir, exist_ok=True)
    dst_laz = os.path.join(out_geo_dir, "odm_georeferenced_model.laz")

    stages = [{"type": "readers.las", "filename": src_laz}]
    if keep_wkt:
        stages.append({"type": "filters.crop", "polygon": keep_wkt, "outside": False})
    if cut_wkt:
        stages.append({"type": "filters.crop", "polygon": cut_wkt, "outside": True})
    stages.append({"type": "writers.las", "filename": dst_laz, "compression": "laszip"})

    pipeline_path = os.path.join(args.work_dir, "crop_pipeline.json")
    with open(pipeline_path, "w", encoding="utf-8") as f:
        json.dump({"pipeline": stages}, f)

    log("正在使用 PDAL 按多边形精确裁剪点云 LAZ...")
    run_stream([args.pdal, "pipeline", pipeline_path], "PDAL")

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
