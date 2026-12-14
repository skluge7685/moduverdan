import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import App from './App'

function response(body: unknown, status = 200) {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
    text: async () => '',
  } as Response
}

const referenceModule = {
  id: 'reference',
  version: '0.1.0',
  status: 'installed',
  frontendUrl: 'http://localhost:5174/',
  manifest: {
    metadata: { id: 'reference', name: 'Reference', version: '0.1.0' },
    menus: [{
      id: 'home',
      label: 'Reference home',
      path: '/reference',
      children: [{ id: 'settings', label: 'Settings', path: '/settings' }],
    }],
  },
}

const otherModule = {
  id: 'other',
  version: '1.2.0',
  status: 'installed',
  frontendUrl: 'http://localhost:5175/',
  manifest: {
    metadata: { id: 'other', name: 'Other', version: '1.2.0' },
    menus: [{ id: 'other-home', label: 'Other Home', path: '/other' }],
  },
}

const appResponse = response({ name: 'acme-shop', displayName: 'Acme Shop' })

function verifiedPreview(permissions: string[], ok = true) {
  return response({
    candidateId: ok ? 'candidate-1' : undefined,
    report: {
      id: 'reference',
      name: 'Reference',
      version: '0.1.0',
      permissions,
      ok,
      checks: [
        { id: 'signature', title: 'Manifest is signed by a trusted publisher', status: ok ? 'pass' : 'fail', detail: ok ? 'valid Ed25519 signature' : 'the bundle is unsigned' },
        { id: 'image-signatures', title: 'Images are signed by a trusted identity', status: 'warn', detail: 'image signatures were NOT verified' },
      ],
    },
  })
}

describe('web shell', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.stubGlobal('fetch', vi.fn())
  })

  it('offers OIDC login when no session exists', async () => {
    vi.mocked(fetch).mockResolvedValue(response({}, 401))
    render(<App />)
    expect(await screen.findByRole('link', { name: 'Sign in with OIDC' })).toHaveAttribute('href', '/auth/login')
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Application')
  })

  it('shows the application name configured on the platform', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(appResponse).mockResolvedValue(response({}, 401))
    render(<App />)
    expect(await screen.findByRole('heading', { level: 1, name: 'Acme Shop' })).toBeInTheDocument()
    expect(document.title).toBe('Acme Shop')
    expect(fetch).toHaveBeenCalledWith('/api/app')
  })

  it('keeps the default name when the platform sends no usable name', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response({ displayName: 42 })).mockResolvedValue(response({}, 401))
    render(<App />)
    expect(await screen.findByRole('heading', { level: 1, name: 'Application' })).toBeInTheDocument()
  })

  it('keeps the default name when the name request fails', async () => {
    vi.mocked(fetch).mockRejectedValueOnce(new Error('offline')).mockResolvedValue(response({}, 401))
    render(<App />)
    expect(await screen.findByRole('heading', { level: 1, name: 'Application' })).toBeInTheDocument()
  })

  it('ignores a late identity response after the shell unmounts', async () => {
    let resolveIdentity!: (value: Response) => void
    const identityResponse = new Promise<Response>((resolve) => {
      resolveIdentity = resolve
    })
    vi.mocked(fetch).mockResolvedValueOnce(appResponse).mockReturnValueOnce(identityResponse)
    const { unmount } = render(<App />)
    unmount()
    await act(async () => {
      resolveIdentity(response({}, 401))
      await identityResponse
      await Promise.resolve()
    })
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('shows installed module navigation and embeds its UI in an isolated frame', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'A User', email: 'user@example.test', permissions: ['reference.read'] },
        isAdmin: false,
      }))
      .mockResolvedValueOnce(response({ modules: [referenceModule] }))
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Reference home' }))
    expect(screen.getByTitle('Reference module')).toHaveAttribute(
      'src',
      'http://localhost:5174/reference',
    )
    expect(screen.getByTitle('Reference module')).toHaveAttribute(
      'sandbox',
      'allow-forms allow-scripts allow-same-origin',
    )
  })

  it('returns to the workspace from a selected module surface', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'A User', email: 'user@example.test', permissions: ['reference.read'] },
        isAdmin: false,
      }))
      .mockResolvedValueOnce(response({ modules: [referenceModule] }))
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Reference home' }))
    expect(screen.getByTitle('Reference module')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('link', { name: 'Acme Shop' }))
    expect(screen.queryByTitle('Reference module')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Overview' }))
    expect(screen.getByRole('heading', { name: 'Your workspace' })).toBeInTheDocument()
  })

  it('clears a selected module surface when the refreshed inventory removes it', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'Admin User', email: 'admin@example.test', permissions: [] },
        isAdmin: true,
      }))
      .mockResolvedValueOnce(response({ modules: [otherModule] }))
      .mockResolvedValueOnce(verifiedPreview(['reference.read']))
      .mockResolvedValueOnce(response({}, 201))
      .mockResolvedValueOnce(response({ modules: [referenceModule] }))

    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Other Home' }))
    expect(screen.getByTitle('Other module')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Administration' }))
    fireEvent.click(await screen.findByRole('checkbox'))
    fireEvent.click(screen.getByRole('button', { name: 'Approve and install' }))
    expect(await screen.findByRole('status')).toHaveTextContent('Reference approved')
    await waitFor(() => expect(screen.queryByTitle('Other module')).not.toBeInTheDocument())
  })

  it('requires an explicit permission approval before installing a signed module', async () => {
    const installedModule = { ...referenceModule }
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'Admin User', email: 'admin@example.test', permissions: [] },
        isAdmin: true,
      }))
      .mockResolvedValueOnce(response({ modules: [] }))
      .mockResolvedValueOnce(verifiedPreview(['reference.read', 'reference.write']))
      .mockResolvedValueOnce(response({}, 201))
      .mockResolvedValueOnce(response({ modules: [installedModule] }))

    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Administration' }))
    expect(await screen.findByText('All required checks passed')).toBeInTheDocument()
    const install = screen.getByRole('button', { name: 'Approve and install' })
    expect(install).toBeDisabled()
    fireEvent.click(screen.getByRole('checkbox', {
      name: 'I reviewed and approve these permissions for this module.',
    }))
    expect(install).toBeEnabled()
    fireEvent.click(install)
    expect(await screen.findByRole('status')).toHaveTextContent('Reference approved')
    expect(fetch).toHaveBeenNthCalledWith(5,
      '/api/admin/modules/install',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ candidateId: 'candidate-1', approvedPermissions: ['reference.read', 'reference.write'] }),
      }),
    )
  })

  it('displays API errors instead of showing an empty success state', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'User', email: 'user@example.test', permissions: [] },
        isAdmin: false,
      }))
      .mockResolvedValueOnce({
        ok: false,
        status: 503,
        text: async () => 'module service unavailable',
      } as Response)
    render(<App />)
    expect(await screen.findByRole('alert')).toHaveTextContent('module service unavailable')
  })

  it('surfaces identity service failures on the login screen', async () => {
    vi.mocked(fetch).mockResolvedValue({
      ok: false,
      status: 503,
      text: async () => '',
    } as Response)
    render(<App />)
    expect(await screen.findByRole('alert')).toHaveTextContent('Request failed (503)')
    expect(screen.getByRole('link', { name: 'Sign in with OIDC' })).toBeInTheDocument()
  })

  it('reports preview verification failures in the admin panel', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'Admin User', email: 'admin@example.test', permissions: [] },
        isAdmin: true,
      }))
      .mockResolvedValueOnce(response({ modules: [] }))
      .mockResolvedValueOnce({
        ok: false,
        status: 422,
        text: async () => 'reference module signature verification failed',
      } as Response)
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Administration' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('signature verification failed')
  })

  function adminWithNoModules() {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'Admin User', email: 'admin@example.test', permissions: [] },
        isAdmin: true,
      }))
      .mockResolvedValueOnce(response({ modules: [] }))
  }

  it('shows every verification check and blocks approval when one failed', async () => {
    adminWithNoModules()
    vi.mocked(fetch).mockResolvedValueOnce(verifiedPreview(['reference.read'], false))
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Administration' }))
    expect(await screen.findByText('Verification failed')).toBeInTheDocument()
    const checks = screen.getByRole('list', { name: 'Verification checks' })
    expect(checks).toHaveTextContent('Manifest is signed by a trusted publisher')
    expect(checks).toHaveTextContent('the bundle is unsigned')
    expect(checks).toHaveTextContent('image signatures were NOT verified')
    expect(screen.getByRole('checkbox')).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Approve and install' })).toBeDisabled()
  })

  it('checks a GitHub release through the platform', async () => {
    adminWithNoModules()
    vi.mocked(fetch)
      .mockResolvedValueOnce(verifiedPreview(['reference.read']))
      .mockResolvedValueOnce(verifiedPreview(['notes.read']))
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Administration' }))
    await screen.findByText('All required checks passed')
    const check = screen.getByRole('button', { name: 'Check release' })
    expect(check).toBeDisabled()
    fireEvent.change(screen.getByLabelText('GitHub repository (owner/name)'), { target: { value: ' acme/modules ' } })
    fireEvent.change(screen.getByLabelText('Release tag'), { target: { value: 'v1.2.0' } })
    fireEvent.click(check)
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(5))
    expect(fetch).toHaveBeenLastCalledWith('/api/admin/modules/preview', expect.objectContaining({
      method: 'POST',
      body: JSON.stringify({ source: 'github', repository: 'acme/modules', tag: 'v1.2.0' }),
    }))
    expect(await screen.findByText('notes.read')).toBeInTheDocument()
  })

  it('uploads a module bundle for verification and reports a rejected upload', async () => {
    adminWithNoModules()
    vi.mocked(fetch)
      .mockResolvedValueOnce(verifiedPreview(['reference.read']))
      .mockResolvedValueOnce({ ok: false, status: 422, text: async () => 'bundle is not a gzip-compressed tar archive' } as Response)
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Administration' }))
    await screen.findByText('All required checks passed')
    fireEvent.change(screen.getByLabelText('Module bundle (.tar.gz)'), { target: { files: [] } })
    expect(fetch).toHaveBeenCalledTimes(4)
    const file = new File(['not a bundle'], 'bundle.tar.gz', { type: 'application/gzip' })
    fireEvent.change(screen.getByLabelText('Module bundle (.tar.gz)'), { target: { files: [file] } })
    expect(await screen.findByRole('alert')).toHaveTextContent('not a gzip-compressed tar archive')
    const [, init] = vi.mocked(fetch).mock.calls[4]
    expect(init?.method).toBe('POST')
    expect(init?.body).toBeInstanceOf(FormData)
    expect((init?.body as FormData).get('bundle')).toBe(file)
    expect(init?.headers).toBeUndefined()
  })

  it('lists approved modules but only puts installed ones into the navigation', async () => {
    const approved = { ...otherModule, id: 'notes', status: 'approved', manifest: { ...otherModule.manifest, metadata: { id: 'notes', name: 'Notes', version: '1.0.0' } } }
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'Admin User', email: 'admin@example.test', permissions: [] },
        isAdmin: true,
      }))
      .mockResolvedValueOnce(response({ modules: [referenceModule, approved] }))
    render(<App />)
    expect(await screen.findByRole('button', { name: 'Reference home' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Other Home' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Administration' }))
    expect(await screen.findByLabelText('Approved')).toBeInTheDocument()
  })

  it('reports install conflicts without claiming success', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'Admin User', email: 'admin@example.test', permissions: [] },
        isAdmin: true,
      }))
      .mockResolvedValueOnce(response({ modules: [] }))
      .mockResolvedValueOnce(verifiedPreview(['reference.read']))
      .mockResolvedValueOnce({
        ok: false,
        status: 409,
        text: async () => 'module version is already installed',
      } as Response)
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Administration' }))
    fireEvent.click(await screen.findByRole('checkbox'))
    fireEvent.click(screen.getByRole('button', { name: 'Approve and install' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('module version is already installed')
  })

  it('reports a module inventory refresh failure after an install', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'Admin User', email: 'admin@example.test', permissions: [] },
        isAdmin: true,
      }))
      .mockResolvedValueOnce(response({ modules: [] }))
      .mockResolvedValueOnce(verifiedPreview(['reference.read']))
      .mockResolvedValueOnce(response({}, 201))
      .mockResolvedValueOnce({
        ok: false,
        status: 503,
        text: async () => 'module inventory unavailable',
      } as Response)
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Administration' }))
    fireEvent.click(await screen.findByRole('checkbox'))
    fireEvent.click(screen.getByRole('button', { name: 'Approve and install' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('module inventory unavailable')
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })

  it('clears the local shell after successful logout', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'Admin User', email: 'admin@example.test', permissions: [] },
        isAdmin: true,
      }))
      .mockResolvedValueOnce(response({ modules: [referenceModule] }))
      .mockResolvedValueOnce(response({}, 204))
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }))
    await waitFor(() => expect(screen.getByRole('link', { name: 'Sign in with OIDC' })).toBeInTheDocument())
    expect(fetch).toHaveBeenLastCalledWith('/auth/logout', expect.objectContaining({ method: 'POST' }))
  })

  it('keeps the session visible when logout fails', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'Admin User', email: 'admin@example.test', permissions: [] },
        isAdmin: true,
      }))
      .mockResolvedValueOnce(response({ modules: [referenceModule] }))
      .mockResolvedValueOnce({
        ok: false,
        status: 500,
        text: async () => '',
      } as Response)
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Request failed (500)')
    expect(screen.queryByRole('link', { name: 'Sign in with OIDC' })).not.toBeInTheDocument()
  })

  it('uses safe display fallbacks when the identity has no name or email', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: '', email: '', permissions: [] },
        isAdmin: false,
      }))
      .mockResolvedValueOnce(response({ modules: [] }))
    render(<App />)
    expect(await screen.findByText('U')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Welcome back, there.' })).toBeInTheDocument()
  })

  it('shows a safe fallback when logout rejects with a non-Error value', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(appResponse)
      .mockResolvedValueOnce(response({
        user: { name: 'Admin User', email: 'admin@example.test', permissions: [] },
        isAdmin: true,
      }))
      .mockResolvedValueOnce(response({ modules: [referenceModule] }))
      .mockRejectedValueOnce('network unavailable')
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Logout failed')
  })
})
