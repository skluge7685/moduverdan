import { expect, test, type Page } from '@playwright/test'

const password = process.env.E2E_PASSWORD ?? 'local-dev-only'

async function signIn(page: Page, username: string) {
  await page.goto('/')
  await page.getByRole('link', { name: 'Sign in with OIDC' }).click()
  await page.locator('#username').fill(username)
  await page.locator('#password').fill(password)
  await page.locator('#kc-login').click()
  await expect(page.getByText('Modular application platform')).toBeHidden()
}

test('admin installs the signed reference module and persists a note', async ({ page }) => {
  await signIn(page, 'admin')

  await page.getByRole('button', { name: 'Administration' }).click()
  await expect(page.getByRole('heading', { name: 'Administration' })).toBeVisible()

  const install = page.getByRole('button', { name: 'Approve and install' })
  if (await install.isVisible()) {
    await expect(page.getByText('Signature verified')).toBeVisible()
    await page.getByLabel(/I reviewed and approve these permissions/).check()
    await install.click()
  }
  await expect(page.getByRole('heading', { name: 'Reference' })).toBeVisible()

  await page.getByRole('button', { name: 'Reference', exact: true }).click()
  const module = page.frameLocator('iframe[title="Reference module"]')
  // The module consumes the platform's installed event over JetStream and records it once.
  // Delivery is asynchronous and the module loads its notes once, so reload until it shows up.
  await expect(async () => {
    await page.reload()
    await page.getByRole('button', { name: 'Reference', exact: true }).click()
    await expect(
      page.frameLocator('iframe[title="Reference module"]').getByText(/Platform event: module reference .* was installed\./),
    ).toHaveCount(1, { timeout: 2_000 })
  }).toPass({ timeout: 30_000 })
  const note = `e2e note ${Date.now()}`
  await module.getByLabel('Add a note').fill(note)
  await module.getByRole('button', { name: 'Save note' }).click()
  await expect(module.getByText(note)).toBeVisible()

  await page.reload()
  await page.getByRole('button', { name: 'Reference', exact: true }).click()
  await expect(page.frameLocator('iframe[title="Reference module"]').getByText(note)).toBeVisible()
})

test('reader sees module navigation but no administration', async ({ page }) => {
  await signIn(page, 'reader')

  await expect(page.getByRole('button', { name: 'Administration' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Reference', exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Settings' })).toHaveCount(0)
})

test('unauthenticated visitors cannot call protected gateway APIs', async ({ request }) => {
  const response = await request.get(`${process.env.GATEWAY_URL ?? 'http://localhost:8080'}/api/modules`)
  expect(response.status()).toBe(401)
})

test('server rejects admin API calls from a reader even when the UI is bypassed', async ({ page }) => {
  await signIn(page, 'reader')

  const response = await page.request.post(
    `${process.env.GATEWAY_URL ?? 'http://localhost:8080'}/api/admin/modules/reference/install`,
    { headers: { Origin: process.env.SHELL_URL ?? 'http://localhost:5173' }, data: { approvedPermissions: [] } },
  )
  expect(response.status()).toBe(403)

  const preview = await page.request.get(`${process.env.GATEWAY_URL ?? 'http://localhost:8080'}/api/admin/modules/reference/preview`)
  expect(preview.status()).toBe(403)
})
