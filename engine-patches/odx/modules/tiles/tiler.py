import os
import sys
import math
import shutil
import threading
from modules import log
from modules import system
from modules import io
from modules.concurrency import parallel_map
from .static_tiler import StaticTiler

def generate_tiles(geotiff, output_dir, max_concurrency, resolution):
    circumference_earth_cm = 2*math.pi*637_813_700
    px_per_tile = 256
    resolution_equator_cm = circumference_earth_cm/px_per_tile
    zoom = math.ceil(math.log(resolution_equator_cm/resolution, 2))

    z_min = 5  # 4.89 km/px
    z_max = min(zoom, 23)  # No deeper zoom than 23 (1.86 cm/px at equator)

    if os.path.isdir(output_dir):
        shutil.rmtree(output_dir)

    log.INFO("Generating static tiles for %s" % geotiff)
    with StaticTiler(geotiff, output_dir, px_per_tile, tms=True) as tiler:
        all_tiles = []
        for z in range(z_min, z_max + 1):
            all_tiles.extend(tiler.get_tiles_for_zoom(z))

        workers = max(1, int(max_concurrency or 1))
        if workers <= 1 or len(all_tiles) < 16:
            for tx, ty, tz in all_tiles:
                tiler.tile(tz, tx, ty)
            return

    log.INFO("[AeroMesh] Orthophoto tiles 并行切片启动：%d 个瓦片，%d 线程" % (len(all_tiles), workers))
    tls = threading.local()
    opened = []
    opened_lock = threading.Lock()

    def get_tiler():
        inst = getattr(tls, "tiler", None)
        if inst is None:
            inst = StaticTiler(geotiff, output_dir, px_per_tile, tms=True)
            tls.tiler = inst
            with opened_lock:
                opened.append(inst)
        return inst

    def render_tile(item):
        tx, ty, tz = item
        get_tiler().tile(tz, tx, ty)

    try:
        parallel_map(render_tile, all_tiles, max_workers=workers)
    finally:
        for inst in opened:
            try:
                inst.close()
            except Exception:
                pass
    log.INFO("[AeroMesh] Orthophoto tiles 并行切片完成：%d 个瓦片" % len(all_tiles))

def generate_orthophoto_tiles(geotiff, output_dir, max_concurrency, resolution):
    try:
        generate_tiles(geotiff, output_dir, max_concurrency, resolution)
    except Exception as e:
        log.WARNING("Cannot generate orthophoto tiles: %s" % str(e))

def generate_colored_hillshade(geotiff):
    relief_file = os.path.join(os.path.dirname(__file__), "color_relief.txt")
    hsv_merge_script = os.path.join(os.path.dirname(__file__), "hsv_merge.py")
    colored_dem = io.related_file_path(geotiff, postfix="color")
    hillshade_dem = io.related_file_path(geotiff, postfix="hillshade")
    colored_hillshade_dem = io.related_file_path(geotiff, postfix="colored_hillshade")
    try:
        outputs = [colored_dem, hillshade_dem, colored_hillshade_dem]

        # Cleanup previous
        for f in outputs:
            if os.path.isfile(f):
                os.remove(f)

        system.run('gdaldem color-relief "%s" "%s" "%s" -alpha -co ALPHA=YES' % (geotiff, relief_file, colored_dem))
        system.run('gdaldem hillshade "%s" "%s" -z 1.0 -s 1.0 -az 315.0 -alt 45.0' % (geotiff, hillshade_dem))
        system.run('"%s" "%s" "%s" "%s" "%s"' % (sys.executable, hsv_merge_script, colored_dem, hillshade_dem, colored_hillshade_dem))
        
        return outputs
    except Exception as e:
        log.WARNING("Cannot generate colored hillshade: %s" % str(e))
        return (None, None, None)

def generate_dem_tiles(geotiff, output_dir, max_concurrency, resolution):
    # AeroMesh patch: skip single-threaded 2D colored-hillshade DEM tiles (dsm_tiles/dtm_tiles).
    # AeroMesh uses Quantized-Mesh terrain_tiles for 3D terrain and only consumes orthophoto_tiles.
    log.INFO("[AeroMesh] Skipping 2D DEM static tiles for %s (unused; orthophoto tiles still generated)" % geotiff)
    return
