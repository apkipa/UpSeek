import { fileURLToPath, URL } from 'node:url'
import tailwindcss from '@tailwindcss/vite'
import vue from '@vitejs/plugin-vue'
import { defineConfig } from 'vite'

const apiProxy = process.env.UPSEEK_API_PROXY || 'http://127.0.0.1:8090'
const s3Proxy = process.env.UPSEEK_S3_PROXY || 'http://127.0.0.1:8333'
const s3Bucket = (process.env.UPSEEK_S3_BUCKET || 'upseek').replace(/^\/+|\/+$/g, '') || 'upseek'
const s3Path = `/${s3Bucket}/`
const devPort = Number(process.env.UPSEEK_WEB_PORT) || 5173

// The Go API owns /api and S3 owns /<bucket>/; Vite proxies both on the same
// origin during development (changeOrigin aligns Host with Go's offline SigV4
// signature against s3.endpoint).
export default defineConfig({
  plugins: [vue(), tailwindcss()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  server: {
    port: devPort,
    proxy: {
      '/api': apiProxy,
      [s3Path]: {
        target: s3Proxy,
        changeOrigin: true,
      },
    },
  },
  preview: {
    port: 4173,
    proxy: {
      '/api': apiProxy,
      [s3Path]: {
        target: s3Proxy,
        changeOrigin: true,
      },
    },
  },
})
