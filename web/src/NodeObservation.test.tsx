import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import Nodes from './Nodes'

vi.mock('./NodeMonitoring', () => ({ default: () => null }))

function response(body: unknown, status = 200) {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
    text: async () => typeof body === 'string' ? body : '',
  } as Response
}

beforeEach(() => {
  vi.restoreAllMocks()
  vi.stubGlobal('fetch', vi.fn())
})

it('shows an observed fingerprint but requires independent verification', async () => {
  vi.mocked(fetch)
    .mockResolvedValueOnce(response({
      nodes: [{ id: 'abc', name: 'worker', internalAddress: '192.0.2.1', externalAddress: '192.0.2.2', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }],
      nextCursor: '',
    }))
    .mockResolvedValueOnce(response({ fingerprint: 'SHA256:fingerprint' }))
  render(<Nodes canRead canManage />)
  fireEvent.click(await screen.findByRole('button', { name: 'Observe worker external host key' }))
  expect(await screen.findByRole('status')).toHaveTextContent('SHA256:fingerprint')
  expect(screen.getByRole('status')).toHaveTextContent('Verify it independently')
  expect(fetch).toHaveBeenLastCalledWith('/api/admin/nodes/abc/observe-host-key', expect.objectContaining({
    method: 'POST', body: JSON.stringify({ address: 'external' }),
  }))
})

it('surfaces a failed host-key observation', async () => {
  vi.mocked(fetch)
    .mockResolvedValueOnce(response({
      nodes: [{ id: 'abc', name: 'worker', internalAddress: '192.0.2.1', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }],
      nextCursor: '',
    }))
    .mockResolvedValueOnce(response('host-key observation failed', 502))
  render(<Nodes canRead canManage />)
  fireEvent.click(await screen.findByRole('button', { name: 'Observe worker internal host key' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('host-key observation failed')
  expect(screen.queryByRole('status')).not.toBeInTheDocument()
})
