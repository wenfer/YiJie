import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// yijie Web 管理端打包配置
// 产物由 Go 端 go:embed 嵌入二进制（web/embed.go），构建后由 scripts/gzip.mjs 生成预压缩副本
export default defineConfig({
  plugins: [react()],
  server: {
    proxy: {
      '/api': 'http://127.0.0.1:8096'
    }
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    target: 'es2020',
    sourcemap: false,
    minify: 'oxc',
    cssCodeSplit: true,
    chunkSizeWarningLimit: 300,
    rolldownOptions: {
      output: {
        // 框架代码独立分包：业务页面更新时不影响 vendor 缓存
        codeSplitting: {
          groups: [
            {
              name: 'vendor-react',
              test: /[\\/]node_modules[\\/](react|react-dom|scheduler)[\\/]/
            },
            {
              name: 'vendor-hls',
              test: /[\\/]node_modules[\\/]hls\.js[\\/]/
            }
          ]
        }
      }
    }
  }
})
