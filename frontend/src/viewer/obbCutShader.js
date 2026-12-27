// 文件说明：基于 Cesium 1.148.1 WebGL2 (#version 300 es) CustomShader + Float RGBA TextureUniform 的
// 多 OBB 立体盒体积裁剪引擎（倾斜模型 3D Tiles 专用）与高斯泼溅混合裁剪着色器辅助模块。
//
// 关键工程约束：
// 1. Cesium 1.148.1 CustomShader 编译为 GLSL ES 3.00 (#version 300 es)，纹理采样必须用 texture()（禁用 texture2D）。
// 2. 倾斜模型 3D Tiles 为不透明材质，material.alpha = 0.0 会被忽略；必须显式 discard; 配合
//    CustomShaderTranslucencyMode.OPAQUE 才能真正切空体积并看到内部结构。
// 3. 局部 ENU 参考系基准（originWC、eastWC、northWC、upWC）在 CPU 端双精度计算，
//    每帧 preRender 通过 camera.viewMatrix 转换到眼坐标 uniform，避免大坐标浮抖。
// 4. 64×2 RGBA FLOAT 纹理（NEAREST、repeat: false）存储最多 64 个旋转 OBB：
//    - Row 0 (v = 0.25): (centerE, centerN, centerU, yawRad)
//    - Row 1 (v = 0.75): (halfE,   halfN,   halfU,   activeFlag)
//    拖拽/旋转/增删/缩放盒子时仅更新纹理与标量 uniform，零 shader 重编译。

export const MAX_OBB_BOXES = 64
export const MAX_PRISMS = 32
export const MAX_PRISM_VERTS = 32

const BOX_TEX_WIDTH = MAX_OBB_BOXES
const BOX_TEX_HEIGHT = 2
// 32 个立体棱柱 × (1 行元信息 + 32 行顶点 = 33 行)，取 2 的幂 64 行兼容所有驱动
const PRISM_TEX_WIDTH = MAX_PRISMS
const PRISM_TEX_HEIGHT = 64

const GLSL_OBB_HELPER = `
  bool amInsideAnyObb(vec3 enuPos) {
    int count = clamp(u_boxCount, 0, ${MAX_OBB_BOXES});
    for (int i = 0; i < ${MAX_OBB_BOXES}; i++) {
      if (i >= count) break;
      float u = (float(i) + 0.5) / ${MAX_OBB_BOXES}.0;
      vec4 row0 = texture(u_boxes, vec2(u, 0.25));
      vec4 row1 = texture(u_boxes, vec2(u, 0.75));
      if (row1.w < 0.5) continue;
      vec3 d = enuPos - row0.xyz;
      float c = cos(row0.w);
      float s = sin(row0.w);
      // 约定：yawRad 为 ENU 平面内从东向北（逆时针）旋转角，将偏移量旋至盒子局部坐标系
      float lx =  c * d.x + s * d.y;
      float ly = -s * d.x + c * d.y;
      float lz = d.z;
      if (abs(lx) <= row1.x && abs(ly) <= row1.y && abs(lz) <= row1.z) {
        return true;
      }
    }
    return false;
  }

  bool amInsideAnyPrism(vec3 enuPos) {
    int pCount = clamp(u_prismCount, 0, ${MAX_PRISMS});
    for (int i = 0; i < ${MAX_PRISMS}; i++) {
      if (i >= pCount) break;
      float u = (float(i) + 0.5) / ${MAX_PRISMS}.0;
      vec4 meta = texture(u_prisms, vec2(u, 0.5 / ${PRISM_TEX_HEIGHT}.0));
      if (meta.w < 0.5) continue;
      if (enuPos.z < meta.x || enuPos.z > meta.y) continue;
      int vCount = clamp(int(meta.z + 0.5), 0, ${MAX_PRISM_VERTS});
      if (vCount < 3) continue;
      bool inside = false;
      vec2 pj = texture(u_prisms, vec2(u, (float(vCount) + 0.5) / ${PRISM_TEX_HEIGHT}.0)).xy;
      for (int k = 0; k < ${MAX_PRISM_VERTS}; k++) {
        if (k >= vCount) break;
        vec2 pi = texture(u_prisms, vec2(u, (float(k + 1) + 0.5) / ${PRISM_TEX_HEIGHT}.0)).xy;
        bool cond = ((pi.y > enuPos.y) != (pj.y > enuPos.y)) &&
          (enuPos.x < (pj.x - pi.x) * (enuPos.y - pi.y) / (pj.y - pi.y + 1e-6) + pi.x);
        if (cond) inside = !inside;
        pj = pi;
      }
      if (inside) return true;
    }
    return false;
  }
`

function createBoxTextureUniform(typedArray, Cesium) {
  return new Cesium.TextureUniform({
    typedArray,
    width: BOX_TEX_WIDTH,
    height: BOX_TEX_HEIGHT,
    repeat: false,
    pixelFormat: Cesium.PixelFormat.RGBA,
    pixelDatatype: Cesium.PixelDatatype.FLOAT,
    minificationFilter: Cesium.TextureMinificationFilter.NEAREST,
    magnificationFilter: Cesium.TextureMagnificationFilter.NEAREST
  })
}

function createPrismTextureUniform(typedArray, Cesium) {
  return new Cesium.TextureUniform({
    typedArray,
    width: PRISM_TEX_WIDTH,
    height: PRISM_TEX_HEIGHT,
    repeat: false,
    pixelFormat: Cesium.PixelFormat.RGBA,
    pixelDatatype: Cesium.PixelDatatype.FLOAT,
    minificationFilter: Cesium.TextureMinificationFilter.NEAREST,
    magnificationFilter: Cesium.TextureMagnificationFilter.NEAREST
  })
}

/**
 * 将 N 边形立体棱柱数组打包进 32×64 RGBA Float32Array 纹理。
 * 每个 prism 需包含：positionsWC (Cartesian3[3..32]) 或 enuPoly ([e,n][3..32]) 与 zMin/zMax（绝对高程，配合 frame.originWC 计算相对 U）或 zMinEnu/zMaxEnu。
 */
export function packPrismsIntoBuffer(prisms, targetBuffer, frame, Cesium) {
  targetBuffer.fill(0)
  if (!Array.isArray(prisms) || prisms.length === 0 || !frame || !Cesium) {
    return { count: 0, truncated: false }
  }
  const truncated = prisms.length > MAX_PRISMS
  const limit = Math.min(prisms.length, MAX_PRISMS)
  let count = 0
  const tmpLocal = new Cesium.Cartesian3()

  for (let i = 0; i < limit; i++) {
    const p = prisms[i]
    if (!p) continue
    const ptsWC = Array.isArray(p.positionsWC) ? p.positionsWC : null
    const ptsEnu = Array.isArray(p.enuPoly) ? p.enuPoly : null
    const rawCount = ptsWC ? ptsWC.length : ptsEnu ? ptsEnu.length : 0
    if (rawCount < 3) continue
    const vCount = Math.min(rawCount, MAX_PRISM_VERTS)

    let zMinU = 0
    let zMaxU = 0
    const hasEnuZ =
      p.zMinEnu !== null &&
      p.zMinEnu !== undefined &&
      p.zMaxEnu !== null &&
      p.zMaxEnu !== undefined &&
      Number.isFinite(Number(p.zMinEnu)) &&
      Number.isFinite(Number(p.zMaxEnu))
    if (hasEnuZ) {
      zMinU = Number(p.zMinEnu)
      zMaxU = Number(p.zMaxEnu)
    } else if (Array.isArray(p.zRange) && p.zRange.length >= 2 && p.anchorLonLat) {
      const pBot = Cesium.Cartesian3.fromDegrees(p.anchorLonLat[0], p.anchorLonLat[1], Number(p.zRange[0]))
      const pTop = Cesium.Cartesian3.fromDegrees(p.anchorLonLat[0], p.anchorLonLat[1], Number(p.zRange[1]))
      Cesium.Matrix4.multiplyByPoint(frame.fixedToEnu, pBot, tmpLocal)
      zMinU = tmpLocal.z
      Cesium.Matrix4.multiplyByPoint(frame.fixedToEnu, pTop, tmpLocal)
      zMaxU = tmpLocal.z
    } else {
      continue
    }
    if (zMaxU < zMinU) {
      const t = zMinU
      zMinU = zMaxU
      zMaxU = t
    }

    const metaIdx = count * 4
    targetBuffer[metaIdx + 0] = zMinU
    targetBuffer[metaIdx + 1] = zMaxU
    targetBuffer[metaIdx + 2] = vCount
    targetBuffer[metaIdx + 3] = 1.0

    for (let k = 0; k < vCount; k++) {
      let ex = 0
      let ny = 0
      if (ptsWC) {
        Cesium.Matrix4.multiplyByPoint(frame.fixedToEnu, ptsWC[k], tmpLocal)
        ex = tmpLocal.x
        ny = tmpLocal.y
      } else {
        ex = Number(ptsEnu[k][0]) || 0
        ny = Number(ptsEnu[k][1]) || 0
      }
      const vIdx = ((k + 1) * PRISM_TEX_WIDTH + count) * 4
      targetBuffer[vIdx + 0] = ex
      targetBuffer[vIdx + 1] = ny
      targetBuffer[vIdx + 2] = 0
      targetBuffer[vIdx + 3] = 0
    }
    count++
  }

  return { count, truncated }
}

function createBaseEnuUniforms(Cesium) {
  return {
    u_originEC: { type: Cesium.UniformType.VEC3, value: new Cesium.Cartesian3() },
    u_eastEC: { type: Cesium.UniformType.VEC3, value: new Cesium.Cartesian3(1, 0, 0) },
    u_northEC: { type: Cesium.UniformType.VEC3, value: new Cesium.Cartesian3(0, 1, 0) },
    u_upEC: { type: Cesium.UniformType.VEC3, value: new Cesium.Cartesian3(0, 0, 1) }
  }
}

/**
 * 将局部 ENU 参考系的相机空间基向量同步至 CustomShader。
 */
export function syncEnuUniformsToShader(shader, viewer, frame, Cesium) {
  if (!shader || !viewer || !frame || !Cesium) return
  const vm = viewer.camera.viewMatrix
  const originEC = Cesium.Matrix4.multiplyByPoint(vm, frame.originWC, new Cesium.Cartesian3())
  const eastEC4 = Cesium.Matrix4.multiplyByVector(vm, frame.eastWC, new Cesium.Cartesian4())
  const northEC4 = Cesium.Matrix4.multiplyByVector(vm, frame.northWC, new Cesium.Cartesian4())
  const upEC4 = Cesium.Matrix4.multiplyByVector(vm, frame.upWC, new Cesium.Cartesian4())
  shader.setUniform('u_originEC', originEC)
  shader.setUniform('u_eastEC', new Cesium.Cartesian3(eastEC4.x, eastEC4.y, eastEC4.z))
  shader.setUniform('u_northEC', new Cesium.Cartesian3(northEC4.x, northEC4.y, northEC4.z))
  shader.setUniform('u_upEC', new Cesium.Cartesian3(upEC4.x, upEC4.y, upEC4.z))
}

/**
 * 根据 OBB 列表与共享 ENU 参考系，打包 64×2 RGBA Float32Array 纹理数据。
 * 每个 box 元素需包含：
 * - enuCenter: [e, n, u]（相对 frame.originWC）或 centerWC: Cartesian3
 * - halfExtents: [halfE, halfN, halfU]
 * - yawRad: number（可选，默认 0）
 * 返回实际写入的有效盒子数（<= MAX_OBB_BOXES）及是否发生截断。
 */
export function packObbBoxesIntoBuffer(boxes, targetBuffer, frame, Cesium) {
  targetBuffer.fill(0)
  if (!Array.isArray(boxes) || boxes.length === 0 || !frame || !Cesium) {
    return { count: 0, truncated: false }
  }
  const truncated = boxes.length > MAX_OBB_BOXES
  const limit = Math.min(boxes.length, MAX_OBB_BOXES)
  let count = 0
  const tmpLocal = new Cesium.Cartesian3()

  for (let i = 0; i < limit; i++) {
    const b = boxes[i]
    if (!b || !Array.isArray(b.halfExtents) || b.halfExtents.length !== 3) continue
    const he = Math.max(0.01, Number(b.halfExtents[0]) || 0)
    const hn = Math.max(0.01, Number(b.halfExtents[1]) || 0)
    const hu = Math.max(0.01, Number(b.halfExtents[2]) || 0)
    if (!Number.isFinite(he) || !Number.isFinite(hn) || !Number.isFinite(hu)) continue

    let ce = 0
    let cn = 0
    let cu = 0
    if (b.centerWC) {
      Cesium.Matrix4.multiplyByPoint(frame.fixedToEnu, b.centerWC, tmpLocal)
      ce = tmpLocal.x
      cn = tmpLocal.y
      cu = tmpLocal.z
    } else if (Array.isArray(b.enuCenter) && b.enuCenter.length === 3) {
      ce = Number(b.enuCenter[0]) || 0
      cn = Number(b.enuCenter[1]) || 0
      cu = Number(b.enuCenter[2]) || 0
    } else {
      continue
    }

    const yaw = Number.isFinite(Number(b.yawRad)) ? Number(b.yawRad) : 0
    const row0 = count * 4
    targetBuffer[row0 + 0] = ce
    targetBuffer[row0 + 1] = cn
    targetBuffer[row0 + 2] = cu
    targetBuffer[row0 + 3] = yaw

    const row1 = (BOX_TEX_WIDTH + count) * 4
    targetBuffer[row1 + 0] = he
    targetBuffer[row1 + 1] = hn
    targetBuffer[row1 + 2] = hu
    targetBuffer[row1 + 3] = 1.0
    count++
  }

  return { count, truncated }
}

/**
 * 构建 3D Tiles 倾斜模型专用的多 OBB 体积挖除着色器（一次编译，零重编译热更新）。
 */
export function createMeshObbCutController(getViewer, getCesium) {
  let shader = null
  let currentTileset = null
  let currentFrame = null
  let preRenderRemove = null
  let activeCount = 0
  const texBuffer = new Float32Array(BOX_TEX_WIDTH * BOX_TEX_HEIGHT * 4)
  const prismTexBuffer = new Float32Array(PRISM_TEX_WIDTH * PRISM_TEX_HEIGHT * 4)

  function ensureShader(Cesium) {
    if (shader) return shader
    const frag = `
      ${GLSL_OBB_HELPER}
      void fragmentMain(FragmentInput fsInput, inout czm_modelMaterial material) {
        vec3 d = fsInput.attributes.positionEC - u_originEC;
        vec3 enuPos = vec3(dot(d, u_eastEC), dot(d, u_northEC), dot(d, u_upEC));
        if (amInsideAnyObb(enuPos) || amInsideAnyPrism(enuPos)) {
          discard;
        }
      }
    `
    shader = new Cesium.CustomShader({
      mode: Cesium.CustomShaderMode.MODIFY_MATERIAL,
      translucencyMode: Cesium.CustomShaderTranslucencyMode.OPAQUE,
      fragmentShaderText: frag,
      uniforms: {
        ...createBaseEnuUniforms(Cesium),
        u_boxCount: { type: Cesium.UniformType.INT, value: 0 },
        u_boxes: {
          type: Cesium.UniformType.SAMPLER_2D,
          value: createBoxTextureUniform(new Float32Array(texBuffer), Cesium)
        },
        u_prismCount: { type: Cesium.UniformType.INT, value: 0 },
        u_prisms: {
          type: Cesium.UniformType.SAMPLER_2D,
          value: createPrismTextureUniform(new Float32Array(prismTexBuffer), Cesium)
        }
      }
    })
    return shader
  }

  function ensurePreRender(viewer, Cesium) {
    if (preRenderRemove || !viewer) return
    preRenderRemove = viewer.scene.preRender.addEventListener(() => {
      if (shader && currentFrame && activeCount > 0) {
        syncEnuUniformsToShader(shader, viewer, currentFrame, Cesium)
      }
    })
  }

  function removePreRender() {
    if (preRenderRemove) {
      preRenderRemove()
      preRenderRemove = null
    }
  }

  /**
   * 更新倾斜模型的 OBB + N 边形棱柱挖除列表；无有效立体体时立即卸下 customShader 零开销运行。
   * @returns {{ count: number, prismCount: number, truncated: boolean }}
   */
  function update(tileset, boxes, frame, prisms = []) {
    const viewer = getViewer?.()
    const Cesium = getCesium?.()
    if (currentTileset && currentTileset !== tileset) {
      currentTileset.customShader = undefined
    }
    currentTileset = tileset || null

    const hasAnyInput = (Array.isArray(boxes) && boxes.length > 0) || (Array.isArray(prisms) && prisms.length > 0)
    if (!tileset || !viewer || !Cesium || !frame || !hasAnyInput) {
      activeCount = 0
      currentFrame = null
      if (tileset) tileset.customShader = undefined
      removePreRender()
      return { count: 0, prismCount: 0, truncated: false }
    }

    const s = ensureShader(Cesium)
    const boxRes = packObbBoxesIntoBuffer(boxes, texBuffer, frame, Cesium)
    const prismRes = packPrismsIntoBuffer(prisms, prismTexBuffer, frame, Cesium)
    activeCount = boxRes.count + prismRes.count
    if (activeCount === 0) {
      currentFrame = null
      tileset.customShader = undefined
      removePreRender()
      return { count: 0, prismCount: 0, truncated: boxRes.truncated || prismRes.truncated }
    }

    currentFrame = frame
    s.setUniform('u_boxCount', boxRes.count)
    s.setUniform('u_boxes', createBoxTextureUniform(new Float32Array(texBuffer), Cesium))
    s.setUniform('u_prismCount', prismRes.count)
    s.setUniform('u_prisms', createPrismTextureUniform(new Float32Array(prismTexBuffer), Cesium))
    syncEnuUniformsToShader(s, viewer, frame, Cesium)
    if (tileset.customShader !== s) {
      tileset.customShader = s
    }
    ensurePreRender(viewer, Cesium)
    return { count: boxRes.count, prismCount: prismRes.count, truncated: boxRes.truncated || prismRes.truncated }
  }

  function clear() {
    activeCount = 0
    currentFrame = null
    removePreRender()
    if (currentTileset) {
      currentTileset.customShader = undefined
    }
  }

  function dispose() {
    clear()
    currentTileset = null
    shader = null
  }

  return {
    update,
    clear,
    dispose
  }
}

/**
 * 构建高斯泼溅专用的混合裁剪着色器（平面保留/挖洞多边形 + 全局 Z 高度区间 + 64 路 OBB 纹理挖除）。
 * 平面多边形数量/顶点变更时会重建着色器；仅 OBB 位置/尺寸/旋转变化时通过 updateBoxes 热更新，零重编译。
 */
export function createSplatClipController(getViewer, getCesium) {
  let shader = null
  let currentTileset = null
  let currentFrame = null
  let polySignature = ''
  let preRenderRemove = null
  let hasActiveClip = false
  const texBuffer = new Float32Array(BOX_TEX_WIDTH * BOX_TEX_HEIGHT * 4)
  const prismTexBuffer = new Float32Array(PRISM_TEX_WIDTH * PRISM_TEX_HEIGHT * 4)

  function buildShader(keepPolys, cutPolys, zMin, zMax, boxCount, prismCount, Cesium) {
    const fnBlocks = []
    const keepChecks = []
    const cutChecks = []
    let idx = 0

    const addPolyFn = (enuPts) => {
      const fnName = `amInPoly_${idx++}`
      const n = enuPts.length
      const vecDecls = enuPts.map(([e, no]) => `vec2(${e.toFixed(4)}, ${no.toFixed(4)})`).join(', ')
      fnBlocks.push(`
        bool ${fnName}(vec2 p) {
          vec2 poly[${n}] = vec2[${n}](${vecDecls});
          bool inside = false;
          int j = ${n - 1};
          for (int i = 0; i < ${n}; i++) {
            vec2 pi = poly[i];
            vec2 pj = poly[j];
            bool cond = ((pi.y > p.y) != (pj.y > p.y)) &&
              (p.x < (pj.x - pi.x) * (p.y - pi.y) / (pj.y - pi.y + 1e-6) + pi.x);
            if (cond) inside = !inside;
            j = i;
          }
          return inside;
        }
      `)
      return fnName
    }

    for (const poly of keepPolys) keepChecks.push(`${addPolyFn(poly)}(p)`)
    for (const poly of cutPolys) cutChecks.push(`${addPolyFn(poly)}(p)`)

    const baseKeepExpr = keepChecks.length > 0 ? `(${keepChecks.join(' || ')})` : 'true'
    const cutExpr = cutChecks.length > 0 ? `(${cutChecks.join(' || ')})` : 'false'

    const frag = `
      ${fnBlocks.join('\n')}
      ${GLSL_OBB_HELPER}
      void fragmentMain(FragmentInput fsInput, inout czm_modelMaterial material) {
        vec3 d = fsInput.attributes.positionEC - u_originEC;
        float e = dot(d, u_eastEC);
        float n = dot(d, u_northEC);
        float u = dot(d, u_upEC);
        vec2 p = vec2(e, n);
        bool baseKeep = ${baseKeepExpr};
        bool cutOut = ${cutExpr};
        bool inZ = (u >= u_zMin && u <= u_zMax);
        vec3 enuPos = vec3(e, n, u);
        bool inVol = amInsideAnyObb(enuPos) || amInsideAnyPrism(enuPos);
        if (!(baseKeep && !cutOut && inZ && !inVol)) {
          material.alpha = 0.0;
        }
      }
    `

    return new Cesium.CustomShader({
      mode: Cesium.CustomShaderMode.MODIFY_MATERIAL,
      fragmentShaderText: frag,
      uniforms: {
        ...createBaseEnuUniforms(Cesium),
        u_zMin: { type: Cesium.UniformType.FLOAT, value: Number(zMin) },
        u_zMax: { type: Cesium.UniformType.FLOAT, value: Number(zMax) },
        u_boxCount: { type: Cesium.UniformType.INT, value: boxCount },
        u_boxes: {
          type: Cesium.UniformType.SAMPLER_2D,
          value: createBoxTextureUniform(new Float32Array(texBuffer), Cesium)
        },
        u_prismCount: { type: Cesium.UniformType.INT, value: prismCount },
        u_prisms: {
          type: Cesium.UniformType.SAMPLER_2D,
          value: createPrismTextureUniform(new Float32Array(prismTexBuffer), Cesium)
        }
      }
    })
  }

  function ensurePreRender(viewer, Cesium) {
    if (preRenderRemove || !viewer) return
    preRenderRemove = viewer.scene.preRender.addEventListener(() => {
      if (shader && currentFrame && hasActiveClip) {
        syncEnuUniformsToShader(shader, viewer, currentFrame, Cesium)
      }
    })
  }

  function removePreRender() {
    if (preRenderRemove) {
      preRenderRemove()
      preRenderRemove = null
    }
  }

  function update(tileset, { keepPolys = [], cutPolys = [], boxes = [], prisms = [], frame, zMin = -120, zMax = 120 }) {
    const viewer = getViewer?.()
    const Cesium = getCesium?.()
    if (currentTileset && currentTileset !== tileset) {
      currentTileset.customShader = undefined
    }
    currentTileset = tileset || null

    const hasPolys = keepPolys.length > 0 || cutPolys.length > 0
    const hasBoxes = Array.isArray(boxes) && boxes.length > 0
    const hasPrisms = Array.isArray(prisms) && prisms.length > 0
    if (!tileset || !viewer || !Cesium || !frame || (!hasPolys && !hasBoxes && !hasPrisms)) {
      clear()
      return { count: 0, prismCount: 0, truncated: false }
    }

    const boxRes = packObbBoxesIntoBuffer(boxes, texBuffer, frame, Cesium)
    const prismRes = packPrismsIntoBuffer(prisms, prismTexBuffer, frame, Cesium)
    if (!hasPolys && boxRes.count === 0 && prismRes.count === 0) {
      clear()
      return { count: 0, prismCount: 0, truncated: boxRes.truncated || prismRes.truncated }
    }

    const sig = JSON.stringify({
      o: [frame.originWC.x.toFixed(2), frame.originWC.y.toFixed(2), frame.originWC.z.toFixed(2)],
      k: keepPolys.map((p) => p.map(([x, y]) => [x.toFixed(3), y.toFixed(3)])),
      c: cutPolys.map((p) => p.map(([x, y]) => [x.toFixed(3), y.toFixed(3)]))
    })

    if (sig !== polySignature || !shader) {
      polySignature = sig
      shader = buildShader(keepPolys, cutPolys, zMin, zMax, boxRes.count, prismRes.count, Cesium)
      tileset.customShader = shader
    } else {
      shader.setUniform('u_zMin', Number(zMin))
      shader.setUniform('u_zMax', Number(zMax))
      shader.setUniform('u_boxCount', boxRes.count)
      shader.setUniform('u_boxes', createBoxTextureUniform(new Float32Array(texBuffer), Cesium))
      shader.setUniform('u_prismCount', prismRes.count)
      shader.setUniform('u_prisms', createPrismTextureUniform(new Float32Array(prismTexBuffer), Cesium))
      if (tileset.customShader !== shader) {
        tileset.customShader = shader
      }
    }

    currentFrame = frame
    hasActiveClip = true
    syncEnuUniformsToShader(shader, viewer, frame, Cesium)
    ensurePreRender(viewer, Cesium)
    return { count: boxRes.count, prismCount: prismRes.count, truncated: boxRes.truncated || prismRes.truncated }
  }

  function updateZRange(zMin, zMax) {
    if (!shader) return
    shader.setUniform('u_zMin', Number(zMin))
    shader.setUniform('u_zMax', Number(zMax))
  }

  function clear() {
    hasActiveClip = false
    currentFrame = null
    polySignature = ''
    removePreRender()
    if (currentTileset) {
      currentTileset.customShader = undefined
    }
  }

  function dispose() {
    clear()
    currentTileset = null
    shader = null
  }

  return {
    update,
    updateZRange,
    clear,
    dispose
  }
}
