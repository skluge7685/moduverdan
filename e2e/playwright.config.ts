import { defineConfig, devices } from '@playwright/test'

export default defineConfig({
  testDir: './tests',
  fullyParallel: false,
  workers: 1,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [['list'], ['html', { open: 'never' }]] : 'list',
  use: {
    baseURL: process.env.SHELL_URL ?? 'http://localhost:5173',
    // Only for the throw-away test cluster, whose certificates come from its own CA.
    ignoreHTTPSErrors: process.env.PW_IGNORE_HTTPS_ERRORS === '1',
    trace: 'retain-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
})
