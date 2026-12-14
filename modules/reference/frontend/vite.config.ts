import { loadEnv } from 'vite'
import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'

// scripts/dev.sh exports DEV_HOST from .env; Vite refuses host names it does not know (IPs are always allowed).
const devHost = loadEnv('development', '.', 'DEV_HOST').DEV_HOST

export default defineConfig({
  plugins: [react()],
  server: { host: '0.0.0.0', port: 5174, allowedHosts: devHost ? [devHost] : [] },
  test: {
    environment: 'jsdom',
    setupFiles: './src/test-setup.ts',
    coverage: {
      provider: 'v8',
      reporter: ['text', 'lcov'],
      include: ['src/**/*.{ts,tsx}'],
      exclude: ['src/main.tsx', 'src/test-setup.ts', 'src/**/*.test.{ts,tsx}'],
      thresholds: {
        lines: 85,
        functions: 85,
        branches: 85,
        statements: 85
      }
    }
  }
})
