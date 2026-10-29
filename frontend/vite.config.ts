import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// The Go API owns /api; the dev server proxies it so cookies and EventSource
// stay same-origin during development.
export default defineConfig({
  plugins: [vue()],
  server: {
    port: 5173,
    proxy: {
      '/api': 'http://127.0.0.1:8090',
    },
  },
  preview: {
    port: 4173,
    proxy: {
      '/api': 'http://127.0.0.1:8090',
    },
  },
})
