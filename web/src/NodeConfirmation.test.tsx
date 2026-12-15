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

it('requires an independently entered fingerprint and explicit confirmation', async () => {
  vi.mocked(fetch)
    .mockResolvedValueOnce(response({
      nodes: [{ id: 'abc', name: 'worker', internalAddress: '192.0.2.1', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }],
      nextCursor: '',
    }))
    .mockResolvedValueOnce(response({}, 200))
  render(<Nodes canRead canManage />)
  fireEvent.click(await screen.findByRole('button', { name: 'Confirm worker internal host key' }))
  const fingerprint = screen.getByLabelText('Independently verified SHA256 fingerprint')
  expect(fingerprint).toHaveValue('')
  expect(screen.getByRole('button', { name: 'Confirm host key' })).toBeDisabled()
  fireEvent.change(fingerprint, { target: { value: 'SHA256:verified' } })
  fireEvent.click(screen.getByRole('checkbox', { name: 'I verified this fingerprint independently.' }))
  fireEvent.click(screen.getByRole('button', { name: 'Confirm host key' }))
  expect(await screen.findByRole('status')).toHaveTextContent('host has not been joined')
  expect(fetch).toHaveBeenLastCalledWith('/api/admin/nodes/abc/confirm-host-key', expect.objectContaining({
    method: 'POST', body: JSON.stringify({ address: 'internal', fingerprint: 'SHA256:verified' }),
  }))
})

it('surfaces rejected confirmation', async () => {
  vi.mocked(fetch)
    .mockResolvedValueOnce(response({
      nodes: [{ id: 'abc', name: 'worker', internalAddress: '192.0.2.1', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }],
      nextCursor: '',
    }))
    .mockResolvedValueOnce(response('invalid host-key confirmation', 400))
  render(<Nodes canRead canManage />)
  fireEvent.click(await screen.findByRole('button', { name: 'Confirm worker internal host key' }))
  fireEvent.change(screen.getByLabelText('Independently verified SHA256 fingerprint'), { target: { value: 'bad' } })
  fireEvent.click(screen.getByRole('checkbox', { name: 'I verified this fingerprint independently.' }))
  fireEvent.click(screen.getByRole('button', { name: 'Confirm host key' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('invalid host-key confirmation')
})
