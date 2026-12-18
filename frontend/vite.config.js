import fs from 'node:fs'
import path from 'node:path'
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import AutoImport from 'unplugin-auto-import/vite'
import Components from 'unplugin-vue-components/vite'
import { NaiveUiResolver } from 'unplugin-vue-components/resolvers'
import wails from '@wailsio/runtime/plugins/vite'

function copyCesiumRuntimePlugin() {
  return {
    name: 'copy-cesium-runtime',
    closeBundle() {
      const srcBase = path.resolve(import.meta.dirname, 'node_modules/cesium/Build/Cesium')
      const destBase = path.resolve(import.meta.dirname, 'dist/cesium')
      if (!fs.existsSync(srcBase)) return

      fs.rmSync(destBase, { recursive: true, force: true })
      fs.mkdirSync(destBase, { recursive: true })

      for (const entry of ['Cesium.js', 'Assets', 'ThirdParty', 'Workers', 'Widgets']) {
        const src = path.join(srcBase, entry)
        const dest = path.join(destBase, entry)
        if (fs.existsSync(src)) {
          fs.cpSync(src, dest, { recursive: true })
        }
      }
    }
  }
}

export default defineConfig({
  base: './',
  server: {
    host: '127.0.0.1',
    port: Number(process.env.WAILS_VITE_PORT) || 9245,
    strictPort: true
  },
  plugins: [
    vue(),
    wails('./bindings'),
    AutoImport({
      imports: [
        'vue',
        {
          'naive-ui': ['useDialog', 'useMessage', 'useNotification', 'useLoadingBar']
        }
      ]
    }),
    Components({
      resolvers: [NaiveUiResolver()]
    }),
    copyCesiumRuntimePlugin()
  ],
  build: {
    rollupOptions: {
      input: {
        main: path.resolve(import.meta.dirname, 'index.html'),
        viewer: path.resolve(import.meta.dirname, 'viewer.html')
      }
    }
  }
})
