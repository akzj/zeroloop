/// <reference types="vitest/config" />
import { readFileSync } from 'node:fs'
import react from '@vitejs/plugin-react'
import { defineConfig, type ProxyOptions } from 'vite'

export default defineConfig(({ command }) => {
  const center = process.env.ZEROLOOP_DEV_CENTER
  const origin = process.env.ZEROLOOP_DEV_ORIGIN
  const cert = process.env.ZEROLOOP_DEV_CERT
  const key = process.env.ZEROLOOP_DEV_KEY
  const serving = command === 'serve'
  if (serving && (!!cert !== !!key || (origin && (!cert || !center)))) {
    throw new Error('HTTPS development requires a certificate, key and Center URL')
  }
  const proxy: ProxyOptions = {
    target: center ?? 'https://127.0.0.1:8443',
    changeOrigin: true,
    secure: center !== undefined,
  }

  return {
    plugins: [react()],
    server: {
      https: serving && cert && key ? { cert: readFileSync(cert), key: readFileSync(key) } : undefined,
      proxy: {
        '/auth': {
          ...proxy,
          configure(server) {
            if (!origin || !center) return
            server.on('proxyReq', (out, request) => {
              // Only the configured Vite origin may use Center's logout origin.
              if (request.headers.origin === origin) out.setHeader('Origin', new URL(center).origin)
            })
          },
        },
        '/v1': {
          ...proxy,
          configure(server) {
            if (!origin || !center) return
            server.on('proxyReq', (out, request) => {
              if (request.headers.origin === origin &&
                  (request.method === 'PATCH' && request.url?.endsWith('/executor-access') ||
                   request.method === 'POST' && ['/v1/admin/policy/grant', '/v1/admin/policy/delegation'].includes(request.url ?? ''))) {
                out.setHeader('Origin', new URL(center).origin)
              }
            })
          },
        },
      },
    },
    build: {
      outDir: 'dist',
      emptyOutDir: true,
      assetsDir: 'assets',
    },
    test: {
      environment: 'node',
    },
  }
})
