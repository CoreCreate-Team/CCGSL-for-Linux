import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// base 用相对路径:构建产物会被嵌入 Go 后端任意路径下。
export default defineConfig({
  plugins: [vue()],
  base: './',
  build: {
    outDir: 'dist',
    assetsDir: 'assets',
  },
  server: {
    proxy: {
      '/api': 'http://127.0.0.1:8720',
      '/mcp': 'http://127.0.0.1:8720',
    },
  },
})
