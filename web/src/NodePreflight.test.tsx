import { fireEvent, render, screen, waitFor } from '@testing-library/react'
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

it('clears the one-time credential and shows why incomplete checks block approval', async () => {
  vi.mocked(fetch)
    .mockResolvedValueOnce(response({
      nodes: [{ id: 'abc', name: 'worker', internalAddress: '192.0.2.1', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }],
      nextCursor: '',
    }))
    .mockResolvedValueOnce(response({
      report: { checks: [{ id: 'ssh-host-key', status: 'pass', detail: 'confirmed host key matched' }] },
      approvalReady: false,
      blockedReason: 'preflight check clock-skew is missing',
    }))
  render(<Nodes canRead canManage />)
  fireEvent.click(await screen.findByRole('button', { name: 'Preflight worker internal address' }))
  fireEvent.change(screen.getByLabelText('SSH user'), { target: { value: 'root' } })
  fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'example-password' } })
  fireEvent.click(screen.getByRole('button', { name: 'Run read-only preflight' }))
  expect(await screen.findByLabelText('Preflight report')).toHaveTextContent('clock-skew is missing')
  expect(screen.getByLabelText('Preflight report')).toHaveTextContent('ssh-host-key: pass')
  expect(screen.queryByLabelText('One-time SSH credential')).not.toBeInTheDocument()
  expect(fetch).toHaveBeenLastCalledWith('/api/admin/nodes/abc/preflight', expect.objectContaining({
    method: 'POST',
    body: JSON.stringify({ address: 'internal', user: 'root', authType: 'password', credential: 'example-password' }),
  }))
})

it('clears a credential even when the preflight fails', async () => {
  vi.mocked(fetch)
    .mockResolvedValueOnce(response({
      nodes: [{ id: 'abc', name: 'worker', internalAddress: '192.0.2.1', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }],
      nextCursor: '',
    }))
    .mockResolvedValueOnce(response('preflight failed', 502))
  render(<Nodes canRead canManage />)
  fireEvent.click(await screen.findByRole('button', { name: 'Preflight worker internal address' }))
  fireEvent.change(screen.getByLabelText('SSH user'), { target: { value: 'root' } })
  fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'example-password' } })
  fireEvent.click(screen.getByRole('button', { name: 'Run read-only preflight' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('preflight failed')
  await waitFor(() => expect(screen.getByLabelText('One-time SSH credential')).toHaveValue(''))
})
