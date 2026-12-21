# Third-Party Notices

AeroMesh 桌面客户端及其便携建模引擎包（`aeromesh-engine-windows-amd64`）集成或调用了以下第三方开源软件与运行库。各组件均受其自身许可证条款约束。

---

## 1. AGPL-3.0 对应源码公开说明（Corresponding Source）

AeroMesh 主程序及便携引擎包中的 **ODX / ODM**、**NodeODX** 与 **Obj2Tiles** 均采用 **GNU Affero General Public License v3.0（AGPL-3.0）**。

根据 AGPL-3.0 第 5、6、13 条要求，凡 AeroMesh 便携引擎包中涉及的修改与自编译构建，其对应源码均随发版公开：

- **ODX / ODM 自定义补丁**（`odx/modules/ogctiles.py`、`odx/modules/mesh.py`、`odx/stages/splitmerge.py`）：随对应 GitHub Release 附带源码补丁包或在公开仓库中同步公开，并标明基于上游版本的修改日期与变更内容。
- **Obj2Tiles v1.12.0（Win64 CET 兼容修复版）**：基于上游 `OpenDroneMap/Obj2Tiles` 标签 `v1.12.0`（commit `27aa57021942d0175937711ceb05d85611204daa`），在 `Obj2Tiles/Obj2Tiles.csproj` 中增加 `<CETCompat>false</CETCompat>` 后按官方 `win-x64.pubxml` 重新编译发布；修改补丁与对应源码包随引擎 Release 一同提供下载。

---

## 2. 核心引擎与二进制组件

### ODX / OpenDroneMap (ODM) v3.8.7
- **用途**：摄影测量三维重建核心管线（特征提取、空三、稠密点云、DSM/DTM、正射 DOM、纹理网格与 3D Tiles 流程）
- **上游地址**：https://github.com/OpenDroneMap/ODM
- **许可证**：GNU Affero General Public License v3.0 (AGPL-3.0)
- **说明**：引擎包内包含针对 KTX2 纹理切瓦片与大任务分块合并的自定义补丁（`ogctiles.py`、`mesh.py`、`splitmerge.py`）。

### NodeODX / NodeODM v2.4.1
- **用途**：本地轻量 HTTP 建模任务服务接口（任务创建、上传、状态轮询与成果下载）
- **上游地址**：https://github.com/OpenDroneMap/NodeODM
- **许可证**：GNU Affero General Public License v3.0 (AGPL-3.0)

### Obj2Tiles v1.12.0（含 libktx）
- **用途**：将纹理 OBJ 网格转换为 OGC 3D Tiles（含 LOD 减面、空间切分与 KTX2/Basis Universal 纹理编码）
- **上游地址**：https://github.com/OpenDroneMap/Obj2Tiles（基于 tag `v1.12.0`，commit `27aa57021942d0175937711ceb05d85611204daa`）
- **许可证**：GNU Affero General Public License v3.0 (AGPL-3.0)
- **本发行版修改**：在 `Obj2Tiles/Obj2Tiles.csproj` 中设置 `<CETCompat>false</CETCompat>` 以兼容缺失 CET 补丁的旧版 Windows 10 环境。
- **内置第三方原生库与依赖**：
  - **KTX-Software (`ktx.dll` / libktx v5.0.0-rc2)**：Apache License 2.0（https://github.com/KhronosGroup/KTX-Software），其中包含：
    - `dfdutils`（Apache License 2.0，The Khronos Group Inc.）
    - `astc-encoder`（Apache License 2.0，Arm Limited）
    - `Basis Universal`（Apache License 2.0，Binomial LLC；含 `Zstandard` BSD、`TinyEXR` BSD-3-Clause、`QOI` MIT、`tiny_dds` MIT、`jpgd`/`pvpngreader` Public Domain）
    - `Ericsson Texture Compression Codec (etcdec)`（Ericsson AB 2013 Software License Agreement，仅用于 Khronos OpenGL/WebGL 规范编解码）
  - **LibTiff.Net 2.4.660**：BSD 3-Clause（https://github.com/BitMiracle/libtiff.net）
  - 完整上游第三方声明见 `OpenDroneMap/Obj2Tiles` 仓库中的 `THIRD_PARTY_NOTICES.md`。

### PoissonRecon（提取自 ODM 3.6.2）
- **用途**：泊松表面重建
- **上游地址**：https://github.com/mkazhdan/PoissonRecon
- **许可证**：MIT License

### Microsoft Visual C++ Redistributable (`vc_redist.x64.exe`)
- **用途**：Windows x64 平台 C/C++ 原生扩展与引擎二进制组件运行库
- **提供方**：Microsoft Corporation
- **许可证**：Microsoft Software License Terms（随官方可再分发运行库条款分发，不改变其专有许可属性）

---

## 3. 引擎内置 Python 地形切片依赖

### pymartini 0.6.0
- **用途**：基于 RTIN（Right-Triangulated Irregular Networks）算法将栅格高程（DTM/DSM）快速网格化
- **上游地址**：https://github.com/kylebarron/pymartini
- **许可证**：ISC License + MIT License
  - `pymartini` Python/Cython 封装采用 **MIT License**（Copyright (c) 2020 Kyle Barron）
  - 底层核心算法移植自 Mapbox **MARTINI**（https://github.com/mapbox/martini），采用 **ISC License**（Copyright (c) 2019 Mapbox）

```text
MIT License (pymartini)
Copyright (c) 2020 Kyle Barron

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

ISC License (Mapbox MARTINI)
Copyright (c) 2019, Mapbox

Permission to use, copy, modify, and/or distribute this software for any purpose
with or without fee is hereby granted, provided that the above copyright notice
and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES WITH
REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF MERCHANTABILITY AND
FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR ANY SPECIAL, DIRECT,
INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES WHATSOEVER RESULTING FROM
LOSS OF USE, DATA OR PROFITS, WHETHER IN AN ACTION OF CONTRACT, NEGLIGENCE OR
OTHER TORTIOUS ACTION, ARISING OUT OF OR IN CONNECTION WITH THE USE OR
PERFORMANCE OF THIS SOFTWARE.
```

### quantized-mesh-encoder 0.5.0
- **用途**：将三角网编码为 Cesium Quantized-Mesh 1.0 `.terrain` 瓦片格式
- **上游地址**：https://github.com/kylebarron/quantized-mesh-encoder
- **许可证**：MIT License

```text
MIT License
Copyright (c) 2020 Kyle Barron

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

---

## 4. 桌面客户端前端与框架主要依赖

### CesiumJS (`cesium` ^1.127.0)
- **用途**：本地离线三维场景、3D Tiles 倾斜模型、正射 DOM 与 Quantized-Mesh 地形渲染引擎
- **上游地址**：https://github.com/CesiumGS/cesium
- **许可证**：Apache License 2.0（Copyright CesiumGS, Inc.）

### 其他核心框架与 UI 组件
- **Wails v3**（MIT License，https://github.com/wailsapp/wails）
- **Vue 3 / Pinia / Vue Router**（MIT License）
- **Naive UI**（MIT License，https://github.com/tusen-ai/naive-ui）
- **@vicons/ionicons5**（MIT License）
- **@fontsource-variable/inter & @fontsource-variable/noto-sans-sc**（SIL Open Font License 1.1）
