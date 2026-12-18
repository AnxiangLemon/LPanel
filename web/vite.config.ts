import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// npm run dev serves the interface on 5173 and forwards calls to a panel on 17880.
export default defineConfig({
  plugins: [vue()],
  build: { outDir: 'dist', emptyOutDir: true, assetsInlineLimit: 0, chunkSizeWarningLimit: 400 },
  server: { proxy: { '/api': { target: 'http://127.0.0.1:17880', changeOrigin: false } } },
})
