import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { expect, test, type Page } from '@playwright/test'
import { app } from './app'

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
    await expect(page.getByText('All required checks passed')).toBeVisible()
    await expect(page.getByRole('list', { name: 'Verification checks' })).toContainText('Manifest is signed by a trusted publisher')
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

  const gateway = process.env.GATEWAY_URL ?? 'http://localhost:8080'
  const headers = { Origin: process.env.SHELL_URL ?? 'http://localhost:5173' }
  const install = await page.request.post(`${gateway}/api/admin/modules/install`, {
    headers,
    data: { candidateId: 'anything', approvedPermissions: [] },
  })
  expect(install.status()).toBe(403)

  const preview = await page.request.post(`${gateway}/api/admin/modules/preview`, { headers, data: { source: 'reference' } })
  expect(preview.status()).toBe(403)
})

test('admin actions and denied attempts appear in the audit log, readers cannot read it', async ({ browser }) => {
  const gateway = process.env.GATEWAY_URL ?? 'http://localhost:8080'

  const readerPage = await (await browser.newContext()).newPage()
  await signIn(readerPage, 'reader')
  expect((await readerPage.request.get(`${gateway}/api/admin/audit`)).status()).toBe(403)
  const denied = await readerPage.request.post(`${gateway}/api/admin/modules/install`, {
    headers: { Origin: process.env.SHELL_URL ?? 'http://localhost:5173' },
    data: { approvedPermissions: ['reference.read'] },
  })
  expect(denied.status()).toBe(403)

  const adminPage = await (await browser.newContext()).newPage()
  await signIn(adminPage, 'admin')
  const response = await adminPage.request.get(`${gateway}/api/admin/audit?limit=200`)
  expect(response.status()).toBe(200)
  const { events } = (await response.json()) as {
    events: { actor: string; action: string; outcome: string; details: Record<string, unknown> }[]
  }

  expect(events.some((e) => e.action === 'auth.login' && e.outcome === 'success')).toBe(true)
  expect(events.some((e) => e.action === 'module.install' && e.outcome === 'denied')).toBe(true)
  const deniedEntry = events.find((e) => e.action === 'module.install' && e.outcome === 'denied')
  const adminEntry = events.find((e) => e.action === 'module.install' && e.outcome === 'success')
  expect(adminEntry?.details.module).toBe('reference')
  expect(deniedEntry?.actor).not.toBe(adminEntry?.actor)
  expect(JSON.stringify(events)).not.toMatch(/moduverdan_session|Bearer|client-secret/i)
})

test('the configured application name shapes branding, realm and cookies', async ({ page, context }) => {
  await page.goto('/')
  await expect(page.getByRole('heading', { level: 1, name: app.displayName })).toBeVisible()
  await expect(page).toHaveTitle(app.displayName)

  await page.getByRole('link', { name: 'Sign in with OIDC' }).click()
  expect(page.url()).toContain(`/realms/${app.name}/`)
  await page.locator('#username').fill('admin')
  await page.locator('#password').fill(password)
  await page.locator('#kc-login').click()
  await expect(page.getByRole('button', { name: 'Administration' })).toBeVisible()

  const names = (await context.cookies()).map((cookie) => cookie.name)
  expect(names).toContain(`${app.ident}_session`)
  // The scaffold's own name must not leak into a renamed application.
  if (app.name !== 'moduverdan') expect(names.filter((name) => name.includes('moduverdan'))).toEqual([])
  expect(names.filter((name) => name.endsWith('_session') && name !== `${app.ident}_session`)).toEqual([])
})

test('uploaded bundles are verified: a signed one passes, a tampered or unsigned one is rejected', async ({ browser }) => {
  const gateway = process.env.GATEWAY_URL ?? 'http://localhost:8080'
  const origin = process.env.SHELL_URL ?? 'http://localhost:5173'
  const bundlePath = resolve(import.meta.dirname, '../../.installation/reference-bundle.tar.gz')

  const page = await (await browser.newContext()).newPage()
  await signIn(page, 'admin')
  const upload = async (content: Buffer, name: string) => {
    const response = await page.request.post(`${gateway}/api/admin/modules/preview`, {
      headers: { Origin: origin },
      multipart: { bundle: { name, mimeType: 'application/gzip', buffer: content } },
    })
    return { status: response.status(), body: response.status() === 200 ? await response.json() : await response.text() }
  }

  const signed = await upload(readFileSync(bundlePath), 'reference-bundle.tar.gz')
  expect(signed.status).toBe(200)
  expect(signed.body.report.ok).toBe(true)
  expect(signed.body.report.checks.map((c: { id: string }) => c.id)).toEqual(
    expect.arrayContaining(['schema', 'signature', 'migrations', 'images', 'image-signatures', 'compatibility', 'namespaces', 'events', 'resources']),
  )

  // Flipping a byte in the compressed data must never produce an approvable bundle. The byte comes from
  // the middle of the stream: near the end it can fall into unused padding bits, which would leave the
  // archive intact and make the test depend on the random signing key of each run.
  const damaged = Buffer.from(readFileSync(bundlePath))
  damaged[Math.floor(damaged.length / 2)] ^= 0xff
  const rejected = await upload(damaged, 'damaged.tar.gz')
  expect(rejected.status === 422 || (rejected.status === 200 && rejected.body.report.ok === false)).toBe(true)

  const notABundle = await upload(Buffer.from('not a bundle'), 'x.tar.gz')
  expect(notABundle.status).toBe(422)
})
