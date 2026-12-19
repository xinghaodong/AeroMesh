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
[![CesiumJS](https://img.shields.io/badge/CesiumJS-1.127-6CADDF?logo=cesium&logoColor=white)](https://cesium.com/platform/cesiumjs/)
[![Platform](https://img.shields.io/badge/Platform-Windows%20x64-0078D4)](README_EN.md)
[![License](https://img.shields.io/badge/License-AGPL--3.0-blue)](LICENSE)

</div>

**AeroMesh** targets **air-gapped intranet and local workstation** photogrammetry workflows (**Windows x64 available now; Linux / Docker planned**).

It decouples the lightweight desktop shell (~tens of MB) from the heavy photogrammetry engine runtime (**ODX / NodeODX + Obj2Tiles + PoissonRecon**), features automatic CPU/RAM concurrency scheduling, persistent multi-task queueing, offline 3D Tiles (KTX2) Cesium inspection, HTTP `Range` resumable engine downloads, and air-gapped intranet `.zip` engine import.

---

## Key Features

- **Decoupled Engine Governance & Air-Gapped Intranet Support**
  - Strict directory separation: `AppDir` (app binary), `ConfigDir` (`config.json`), `EnginesDir` (portable runtimes), and `WorkDir` (`data` & `tmp` linked via NTFS Junctions on Windows).
  - Online HTTP `Range` resumable engine download (with `302` redirect expiry recovery) + SHA-256 verification + ZipSlip-safe extraction + `nodeodx --powercycle` startup probe.
  - Multi-version switching (`active.json` `Current` / `Previous`) with automatic startup rollback on failure, plus local `.zip` offline import for air-gapped environments.
- **Hardware-Aware Task Queue & Process Supervision**
  - Automatic CPU logical core & physical RAM detection (`internal/config/planner.go`) to balance parallel queue slots (`-q`), per-task thread caps (capped at 24), and KTX2 transcoding threads.
  - Persistent `tasks.json` queue with a serialized photo-upload worker, real-time console logs, automatic deliverable discovery (`3D Tiles (KTX2)`, `DSM`, `DTM`, `Orthophoto DOM`), and Windows sleep prevention during overnight jobs.
  - Win32 Job Objects (`supervisor_windows.go`) / Unix process groups (`supervisor_unix.go`) prevent orphaned reconstruction processes when stopping or exiting.
- **Offline Local Cesium 3D Viewer**
  - Loopback-only (`127.0.0.1`) HTTP server protected by a random per-session token and path-traversal guards (`internal/viewer`), serving embedded offline CesiumJS assets + KTX2 `basis_transcoder.wasm` and local `tileset.json`.

### Roadmap

- [x] **Stage 1**: Decoupled portable engine supervisor, hardware scheduler, multi-task queue, and offline Cesium 3D Tiles preview
- [x] **Stage 2**: Engine manifest (`engine-manifest.json`), `Range` resumable downloader, SHA-256 verification, version rollback, intranet offline import, and trimmed packaging script
- [ ] **Stage 3**: Native `ctb-tile` (`Quantized-Mesh`) terrain tiling pipeline (`internal/terrain`)
- [ ] **Stage 4**: Advanced ODX reconstruction parameter drawer
- [ ] **Stage 5**: Linux / Docker engine packaging & CI/CD automated multi-platform release builds

---

## Project Structure

```text
aeromesh/
├── main.go                     # Wails entry point & //go:embed frontend/dist
├── app.go                      # Wails-bound backend controller (engine, queue, preview)
├── app_updater.go              # Wails-bound engine manager & app update check APIs
├── openfolder_*.go             # Cross-platform OS file explorer launcher (//go:build)
├── go.mod / go.sum             # Go module manifest & cryptographic dependency checksums
├── Taskfile.yml                # Wails v3 build & task configuration
├── scripts/
│   └── package_engine.ps1      # Trimmed engine archive & engine-manifest.json generator
├── internal/                   # Private Go business packages
│   ├── config/                 # Directory layout, config.json persistence, hardware planner
│   ├── engine/                 # Portable ODX/NodeODX lifecycle, venv relocation, Job Object
│   ├── nodeodx/                # HTTP client for NodeODX's 8 task lifecycle endpoints
│   ├── tasks/                  # Persistent tasks.json queue, serial uploader, output scanner
│   ├── updater/                # Manifest parser, Range downloader, ZipSlip-safe installer
│   ├── viewer/                 # Token-gated 127.0.0.1 offline Cesium & 3D Tiles HTTP server
│   └── terrain/                # Reserved for Stage 3 DEM / ctb-tile terrain pipeline
├── frontend/                   # Pure JS + Vue 3 + Vite 8 + Naive UI (MPA)
│   ├── index.html / viewer.html
│   ├── jsconfig.json           # JS module & Wails typing check configuration
│   ├── vite.config.js          # Vite 8 MPA + NaiveUI auto-import + Cesium runtime copy
│   ├── package.json            # vue 3, vite 8, naive-ui, pinia, cesium
│   ├── bindings/               # Auto-generated Go <-> JS bindings (do not edit manually)
│   └── src/
│       ├── components/         # TopBar, TaskQueueSidebar, TaskDetailPanel, Drawers, Terminal
│       ├── stores/appStore.js  # Pinia store & Wails runtime event listeners
│       ├── viewer/             # Standalone offline CesiumJS 3D Tiles viewer app
│       └── types/wails.d.ts    # Type declarations for window.go / window.runtime
├── bin/                        # Compiled production binaries & installers
└── build/                      # Wails v3 Taskfiles, app icons, Windows manifest & NSIS scripts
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
go vet ./internal/...
go test -v -count=1 ./internal/...

# 4. Regenerate Wails v3 JS bindings after adding/modifying exported Go methods
wails3 generate bindings -clean=true

# 5. Build production binary (output: bin/aeromesh.exe) & Windows installer
wails3 build
wails3 package
```

### Packaging a Portable Engine Bundle (Maintainers)

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\package_engine.ps1
```

This excludes `nodeodx/data`, `nodeodx/tmp`, `nodeodx/tests`, and `__pycache__`, packs a clean `.zip` via `7z.exe`, and generates `dist-engine/engine-manifest.json` with SHA-256 checksums.

---

## License

Copyright (C) 2026 xinghaodong

AeroMesh is licensed under the **GNU Affero General Public License v3.0 (AGPL-3.0)** — see [LICENSE](LICENSE) for full terms, aligned with the ODX / ODM photogrammetry engine runtime.
