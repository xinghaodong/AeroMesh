import math
import threading
import numpy as np
from scipy import ndimage
import rasterio
from rasterio.transform import Affine, rowcol
from modules import system
from modules.concurrency import parallel_map
from modules.dem.commands import compute_euclidean_map
from modules import log
from modules import io
import os

def euclidean_merge_dems(input_dems, output_dem, creation_options={}, euclidean_map_source=None, max_workers=1):
    """
    Based on https://github.com/mapbox/rio-merge-rgba
    and ideas from Anna Petrasova
    implementation by Piero Toffanin

    Computes a merged DEM by computing/using a euclidean 
    distance to NODATA cells map for all DEMs and then blending all overlapping DEM cells 
    by a weighted average based on such euclidean distance.
    """
    inputs = []
    bounds=None
    precision=7

    existing_dems = []
    for dem in input_dems:
        if not io.file_exists(dem):
            log.WARNING("%s does not exist. Will skip from merged DEM." % dem)
            continue
        existing_dems.append(dem)

    if len(existing_dems) == 0:
        log.WARNING("No input DEMs, skipping euclidean merge.")
        return

    with rasterio.open(existing_dems[0]) as first:
        src_nodata = first.nodatavals[0]
        res = first.res
        dtype = first.dtypes[0]
        profile = first.profile

    for dem in existing_dems:
        eumap = compute_euclidean_map(dem, io.related_file_path(dem, postfix=".euclideand", replace_base=euclidean_map_source), overwrite=False)
        if eumap and io.file_exists(eumap):
            inputs.append((dem, eumap))

    log.INFO("%s valid DEM rasters to merge" % len(inputs))

    sources = [(rasterio.open(d), rasterio.open(e)) for d,e in inputs]

    # Extent from option or extent of all inputs.
    if bounds:
        dst_w, dst_s, dst_e, dst_n = bounds
    else:
        # scan input files.
        # while we're at it, validate assumptions about inputs
        xs = []
        ys = []
        for src_d, src_e in sources:
            left, bottom, right, top = src_d.bounds
            xs.extend([left, right])
            ys.extend([bottom, top])
            if src_d.profile["count"] != 1 or src_e.profile["count"] != 1:
                raise ValueError("Inputs must be 1-band rasters")
        dst_w, dst_s, dst_e, dst_n = min(xs), min(ys), max(xs), max(ys)
    log.INFO("Output bounds: %r %r %r %r" % (dst_w, dst_s, dst_e, dst_n))

    output_transform = Affine.translation(dst_w, dst_n)
    output_transform *= Affine.scale(res[0], -res[1])

    # Compute output array shape. We guarantee it will cover the output
    # bounds completely.
    output_width = int(math.ceil((dst_e - dst_w) / res[0]))
    output_height = int(math.ceil((dst_n - dst_s) / res[1]))

    # Adjust bounds to fit.
    dst_e, dst_s = output_transform * (output_width, output_height)
    log.INFO("Output width: %d, height: %d" % (output_width, output_height))
    log.INFO("Adjusted bounds: %r %r %r %r" % (dst_w, dst_s, dst_e, dst_n))

    profile["transform"] = output_transform
    profile["height"] = output_height
    profile["width"] = output_width
    profile["tiled"] = creation_options.get('TILED', 'YES') == 'YES'
    profile["blockxsize"] = creation_options.get('BLOCKXSIZE', 512)
    profile["blockysize"] = creation_options.get('BLOCKYSIZE', 512)
    profile["compress"] = creation_options.get('COMPRESS', 'LZW')
    profile["nodata"] = src_nodata

    # Creation opts
    profile.update(creation_options)

    # create destination file
    with rasterio.open(output_dem, "w", **profile) as dstrast:
        dst_count = first.count
        small_distance = 0.001953125
        windows = [dst_window for _, dst_window in dstrast.block_windows()]
        workers = max(1, int(max_workers or 1))

        def compute_block(dst_window, block_sources):
            left, bottom, right, top = dstrast.window_bounds(dst_window)
            dst_rows, dst_cols = (dst_window.height, dst_window.width)
            dst_shape = (dst_count, dst_rows, dst_cols)

            dstarr = np.zeros(dst_shape, dtype=dtype)
            distsum = np.zeros(dst_shape, dtype=dtype)

            for src_d, src_e in block_sources:
                nodata = src_d.nodatavals[0]

                src_window_d = tuple(zip(rowcol(
                        src_d.transform, left, top, op=round, precision=precision
                    ), rowcol(
                        src_d.transform, right, bottom, op=round, precision=precision
                    )))

                src_window_e = tuple(zip(rowcol(
                        src_e.transform, left, top, op=round, precision=precision
                    ), rowcol(
                        src_e.transform, right, bottom, op=round, precision=precision
                    )))

                temp_d = np.zeros(dst_shape, dtype=dtype)
                temp_d = src_d.read(
                    out=temp_d, window=src_window_d, boundless=True, masked=False
                )

                temp_e = np.zeros(dst_shape, dtype=dtype)
                temp_e = src_e.read(
                    out=temp_e, window=src_window_e, boundless=True, masked=False
                )

                temp_e[temp_e==0] = small_distance
                temp_e[temp_d==nodata] = 0

                np.multiply(temp_d, temp_e, out=temp_d)
                np.add(dstarr, temp_d, out=dstarr)
                np.add(distsum, temp_e, out=distsum)

            np.divide(dstarr, distsum, out=dstarr, where=distsum[0] != 0.0)

            indices = ndimage.distance_transform_edt(np.logical_and(distsum < 1, distsum > small_distance),
                                                return_distances=False,
                                                return_indices=True)
            dstarr = dstarr[tuple(indices)]
            dstarr[dstarr == 0.0] = src_nodata
            return dstarr

        if workers <= 1 or len(windows) <= 1:
            for dst_window in windows:
                dstrast.write(compute_block(dst_window, sources), window=dst_window)
        else:
            log.INFO("[AeroMesh] DEM 合并并行启动：%d 个块，%d 线程" % (len(windows), workers))
            tls = threading.local()
            write_lock = threading.Lock()
            opened = []
            opened_lock = threading.Lock()

            def get_thread_sources():
                s = getattr(tls, "sources", None)
                if s is None:
                    s = [(rasterio.open(d), rasterio.open(e)) for d, e in inputs]
                    tls.sources = s
                    with opened_lock:
                        opened.extend(s)
                return s

            def process_window(dst_window):
                arr = compute_block(dst_window, get_thread_sources())
                with write_lock:
                    dstrast.write(arr, window=dst_window)

            try:
                parallel_map(process_window, windows, max_workers=workers)
            finally:
                for src_d, src_e in opened:
                    try:
                        src_d.close()
                    except Exception:
                        pass
                    try:
                        src_e.close()
                    except Exception:
                        pass
            log.INFO("[AeroMesh] DEM 合并并行完成：%d 个块" % len(windows))

    for src_d, src_e in sources:
        try:
            src_d.close()
        except Exception:
            pass
        try:
            src_e.close()
        except Exception:
            pass

    return output_dem
