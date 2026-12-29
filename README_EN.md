<div align="center">

# AeroMesh

**Desktop workbench for drone photogrammetry & 3D reconstruction built with Go + Wails v3 + Vue 3 + Vite 8 + Naive UI + CesiumJS**

[简体中文](README.md) | [English](README_EN.md)

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Wails](https://img.shields.io/badge/Wails-v3.1-DF0000?logo=wails&logoColor=white)](https://v3.wails.io/)
[![Vue](https://img.shields.io/badge/Vue-3.5-4FC08D?logo=vuedotjs&logoColor=white)](https://vuejs.org/)
[![Vite](https://img.shields.io/badge/Vite-8-646CFF?logo=vite&logoColor=white)](https://vite.dev/)
[![Pinia](https://img.shields.io/badge/Pinia-3.x-FFD859?logo=pinia&logoColor=black)](https://pinia.vuejs.org/)
[![Naive UI](https://img.shields.io/badge/Naive%20UI-2.x-18A058)](https://www.naiveui.com/)
[![CesiumJS](https://img.shields.io/badge/CesiumJS-1.148-6CADDF?logo=cesium&logoColor=white)](https://cesium.com/platform/cesiumjs/)
[![Platform](https://img.shields.io/badge/Platform-Windows%20x64-0078D4)](README_EN.md)
[![License](https://img.shields.io/badge/License-AGPL--3.0-blue)](LICENSE)

</div>

**AeroMesh** targets **air-gapped intranet and local workstation** photogrammetry workflows (**Windows x64 available now; Linux / Docker planned**).

It decouples the desktop shell from the photogrammetry engine runtime (**ODX + Obj2Tiles + PoissonRecon**, running ODX directly without NodeODX), providing hardware-aware queueing, offline terrain tiling, local Cesium 3D preview, true cropped export copies, and background system tray support.

---

## Key Features

- **Drone Photogrammetry**
  - Import aerial photos to start reconstruction, with fast / standard / fine presets, large-scene splitting, optional boundary limits, OpenSfM-only mode, and advanced engine options.
  - Estimates duration, memory, and disk usage automatically; tunes concurrency and thread limits to the local CPU / RAM / GPU and suggests splitting when RAM is tight.
- **Task Management**
  - Queue multiple jobs and keep them running in the system tray after closing the window; receive system notifications on completion or failure; view live logs with keyword filtering.
  - Detects 3D Tiles, orthophoto, DSM / DTM, terrain tiles, point clouds, and Gaussian splats automatically, with one-click preview or folder opening.
- **3D Viewer & Cropping**
  - Built-in offline 3D viewer for meshes, point clouds, Gaussian splats, orthophoto, and terrain.
  - Draw crop areas and export a separate cropped copy without touching the original task folder; supports meshes, point clouds, splats, orthophoto, and elevation data, with history of cropped versions.
- **Gaussian Splatting**
  - Generate splat 3D tiles from OpenSfM results, optionally chained automatically after an OpenSfM-only task; install or update the splat extension pack online or from a local archive.
- **Offline & Intranet Deployment**
  - The engine is decoupled from the desktop app, with online manifest updates or offline archive import and multi-version switching; an air-gapped build is available.
  - Terrain tiling and 3D preview work offline without Docker or internet access.
- **Desktop Experience**
  - System tray, native notifications, and single-instance running; updates and installations verify file integrity, and insecure `http://` manifest addresses require confirmation.

### Roadmap

- [x] **Stage 1**: Portable engine hosting, hardware scheduling, task queue, and offline 3D preview
- [x] **Stage 2**: Online engine download, offline import, version rollback, and trimmed packaging
- [x] **Stage 3**: Offline terrain tiling and orthophoto overlay
- [x] **UX & Platform**: System tray, native notifications, and UI polish
- [x] **Stage 4**: Advanced modeling options, large-scene splitting, resource estimation, and boundary import
- [x] **Extended Capabilities**: 3D clipping, true cropped export copies, Gaussian splatting, and extension-pack management
- [x] **Security Hardening**: Update verification, single-instance running, and task concurrency protection
- [ ] **Stage 5**: Linux / Docker engine support and automated multi-platform release builds

---

## Project Structure

```text
aeromesh/
├── main.go                     # Wails v3 entry point, system tray & //go:embed assets
├── singleinstance_*.go         # Single-instance lock (Windows named mutex / non-Windows flock)
├── app.go                      # Backend bridge controller (engine, queue, preview, terrain)
├── app_ops.go                  # App-wide operation gate & per-task sub-operation registry
├── app_crop_export.go          # True cropped export orchestration (crop_gdal / crop_geometry / crop_history / crop_splat)
├── app_splat.go                # Gaussian splatting pipeline, extension-pack install & status
├── app_updater.go              # Engine manager & update check bindings
├── openfolder_*.go             # Cross-platform file explorer launcher (//go:build)
├── go.mod / go.sum             # Go module manifest
├── Taskfile.yml                # Wails v3 build & task configuration
├── engine-patches/             # Git-tracked ODX Python patches & Obj2Tiles diff patch
├── scripts/
│   ├── package_app.ps1         # Desktop app packager & app-manifest.json generator
│   ├── package_engine.ps1      # Patch sync, self-check, engine archive & manifest generator
│   └── package_splat_pack.ps1  # Splat extension pack (Brush + gotiler) packager & splat-manifest.json
├── docs/                       # Design docs & hardening plan (GCP, splat experiment, security-hardening)
├── internal/                   # Core Go packages
│   ├── config/                 # Directory layout, config.json persistence, hardware planner
│   ├── engine/                 # Engine lifecycle, environment relocation, process supervision
│   ├── estimator/              # Duration, peak RAM (incl. system commit limit) & disk footprint estimator
│   ├── meshcrop/               # Mesh true cropping (source OBJ triangle clipping + Obj2Tiles re-tiling)
│   ├── pccrop/                 # Point-cloud true cropping (LAZ filtering + PDAL/Entwine rebuild)
│   ├── splat/                  # Gaussian splatting pipeline (OpenSfM→COLMAP, Brush, gotiler, outlier filter)
│   ├── nodeodx/                # ODX option schema & legacy client compatibility layer
│   ├── tasks/                  # Task queue persistence, direct ODX runner, log throttling, cleanup & scanner
│   ├── updater/                # Manifest parser, downloader, checksum verification & installer
│   ├── viewer/                 # Offline loopback server for Cesium, 3D Tiles, DOM & terrain
│   └── terrain/                # Offline Quantized-Mesh terrain tiling (embedded Python script)
├── frontend/                   # Vue 3 + Vite 8 + Naive UI (MPA)
│   ├── index.html / viewer.html
│   ├── jsconfig.json           # JS module resolution config
│   ├── vite.config.js          # Vite 8 MPA & Cesium runtime asset copy
│   ├── package.json            # Frontend dependencies
│   ├── bindings/               # Auto-generated Wails v3 bindings (do not edit manually)
│   └── src/
│       ├── components/         # Top bar, task queue, detail panel, drawers & log console
│       ├── stores/appStore.js  # Pinia store & Wails event listeners
│       ├── theme/              # Bundled open-source font configuration
│       ├── viewer/             # Standalone offline Cesium 3D viewer
│       └── types/wails.d.ts    # Type declarations
├── bin/                        # Build output directory
└── build/                      # Wails v3 platform Taskfiles, icons & Windows packaging config
```

---

## Development & Build

### Prerequisites

- **Platform Status**: **Windows x64** is supported today (including portable engine packaging and Python/venv relocation). **Linux / Docker** support is planned and not yet shipped with an engine runtime.
- **Go** `1.26+` (developed on `1.27.5`)
- **Node.js** `20+` & npm
- **Wails CLI** `v3` (`go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`)
- Windows: WebView2 Runtime (pre-installed on Windows 10/11); Linux (planned): `webkit2gtk`

### Common Commands

```bash
# 1. Verify local Wails v3 toolchain & dependencies
wails3 doctor

# 2. Start hot-reload desktop development (Go backend + Vite 8 frontend)
wails3 dev

# 3. Run Go unit tests & static checks
go vet ./...
go test -count=1 ./...

# 4. Regenerate Wails v3 JS bindings after adding/modifying exported Go methods
wails3 generate bindings -clean=true

# 5. Build production binary (output: bin/aeromesh.exe) & Windows installer (requires NSIS)
wails3 build
wails3 package
```

### Packaging a Portable Engine Bundle (Maintainers)

Install `pymartini` and `quantized-mesh-encoder` (pre-built `cp312 win_amd64` wheels) into the engine source `venv` before packaging:

```powershell
& "<engine-src>\odx\venv\Scripts\python.exe" -m pip install --only-binary=:all: pymartini==0.6.0 quantized-mesh-encoder==0.5.0
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\package_engine.ps1
```

This excludes temporary data and cache directories, produces a clean `.zip`, and generates `dist-engine/engine-manifest.json` with SHA-256 checksums.

---

## License

Copyright (C) 2026 xinghaodong

AeroMesh is licensed under the **GNU Affero General Public License v3.0 (AGPL-3.0)** — see [LICENSE](LICENSE) for full terms, aligned with the ODX / ODM photogrammetry engine runtime.
