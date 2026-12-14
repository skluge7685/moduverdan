import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ReferenceApp from './ReferenceApp'

function jsonResponse(body: unknown, status = 200) {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
    text: async () => '',
  }
}

describe('reference module', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllEnvs()
    vi.stubGlobal('fetch', vi.fn())
  })

  it('requires explicit runtime URLs outside development builds', async () => {
    vi.resetModules()
    vi.stubEnv('DEV', false)
    const { default: ConfiguredReferenceApp } = await import('./ReferenceApp')
    render(<ConfiguredReferenceApp />)
    expect(screen.getByRole('alert')).toHaveTextContent('Module runtime configuration is missing.')
    expect(fetch).not.toHaveBeenCalled()
  })

  it('uses the runtime configuration injected by the container', async () => {
    vi.resetModules()
    vi.stubEnv('DEV', false)
    window.__MODULE_CONFIG__ = { apiUrl: 'https://gateway.example', loginUrl: 'https://shell.example/auth/login' }
    vi.mocked(fetch).mockResolvedValue(jsonResponse({ messages: [] }) as Response)
    try {
      const { default: ConfiguredReferenceApp } = await import('./ReferenceApp')
      render(<ConfiguredReferenceApp />)
      expect(await screen.findByText('No notes yet. Add the first one above.')).toBeInTheDocument()
      expect(fetch).toHaveBeenCalledWith('https://gateway.example/api/reference/messages', { credentials: 'include' })
    } finally {
      delete window.__MODULE_CONFIG__
    }
  })

  it('loads persisted notes', async () => {
    vi.mocked(fetch).mockResolvedValue(jsonResponse({
      messages: [{ id: 5, body: 'Persisted note', createdBy: 'alice', createdAt: '2025-01-01T10:00:00Z' }],
    }) as Response)
    render(<ReferenceApp />)
    expect(await screen.findByText('Persisted note')).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledWith(
      'http://localhost:8080/api/reference/messages',
      { credentials: 'include' },
    )
  })

  it('shows an empty state when no notes exist', async () => {
    vi.mocked(fetch).mockResolvedValue(jsonResponse({ messages: [] }) as Response)
    render(<ReferenceApp />)
    expect(await screen.findByText('No notes yet. Add the first one above.')).toBeInTheDocument()
  })

  it('saves a note and updates the list', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(jsonResponse({ messages: [] }) as Response)
      .mockResolvedValueOnce(jsonResponse({
        id: 6,
        body: 'New note',
        createdBy: 'alice',
        createdAt: '2025-01-01T10:01:00Z',
      }, 201) as Response)
    render(<ReferenceApp />)
    const input = await screen.findByLabelText('Add a note')
    fireEvent.change(input, { target: { value: '  New note  ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save note' }))
    expect(await screen.findByText('New note')).toBeInTheDocument()
    expect(fetch).toHaveBeenLastCalledWith(
      'http://localhost:8080/api/reference/messages',
      expect.objectContaining({
        method: 'POST',
        credentials: 'include',
        body: JSON.stringify({ body: 'New note' }),
      }),
    )
    expect(input).toHaveValue('')
  })

  it('shows authorization errors with a link back to login', async () => {
    vi.mocked(fetch).mockResolvedValue({
      ok: false,
      status: 401,
      text: async () => 'authentication required',
    } as Response)
    render(<ReferenceApp />)
    expect(await screen.findByRole('alert')).toHaveTextContent('authentication required')
    expect(screen.getByRole('link', { name: 'Return to sign in' })).toHaveAttribute(
      'href',
      'http://localhost:5173/auth/login',
    )
  })

  it('reports server errors when saving', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(jsonResponse({ messages: [] }) as Response)
      .mockResolvedValueOnce({
        ok: false,
        status: 403,
        text: async () => 'permission denied',
      } as Response)
    render(<ReferenceApp />)
    fireEvent.change(await screen.findByLabelText('Add a note'), { target: { value: 'Denied note' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save note' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('permission denied')
    expect(screen.getByRole('link', { name: 'Return to sign in' })).toBeInTheDocument()
  })

  it('rejects whitespace-only messages without calling the API', async () => {
    vi.mocked(fetch).mockResolvedValue(jsonResponse({ messages: [] }) as Response)
    render(<ReferenceApp />)
    const form = (await screen.findByLabelText('Add a note')).closest('form')
    fireEvent.submit(form!)
    expect(await screen.findByRole('alert')).toHaveTextContent('Enter a message between 1 and 500 characters.')
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('rejects messages longer than the module limit', async () => {
    vi.mocked(fetch).mockResolvedValue(jsonResponse({ messages: [] }) as Response)
    render(<ReferenceApp />)
    const input = await screen.findByLabelText('Add a note')
    fireEvent.change(input, { target: { value: 'x'.repeat(501) } })
    fireEvent.submit(input.closest('form')!)
    expect(await screen.findByRole('alert')).toHaveTextContent('Enter a message between 1 and 500 characters.')
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('shows a safe fallback for non-Error request failures', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(jsonResponse({ messages: [] }) as Response)
      .mockRejectedValueOnce('network unavailable')
    render(<ReferenceApp />)
    fireEvent.change(await screen.findByLabelText('Add a note'), { target: { value: 'Note' } })
    fireEvent.click(await screen.findByRole('button', { name: 'Save note' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Unable to save message')
  })
})
