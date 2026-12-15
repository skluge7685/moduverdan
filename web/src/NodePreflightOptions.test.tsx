import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import Nodes from './Nodes'

vi.mock('./NodeMonitoring', () => ({ default: () => null }))

beforeEach(() => {
  vi.restoreAllMocks()
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue({
    ok: true,
    json: async () => ({
      nodes: [{ id: 'abc', name: 'worker', internalAddress: '192.0.2.1', externalAddress: '192.0.2.2', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }],
      nextCursor: '',
    }),
  }))
})

it('clears a private key when a preflight is cancelled', async () => {
  render(<Nodes canRead canManage />)
  fireEvent.click(await screen.findByRole('button', { name: 'Preflight worker external address' }))
  fireEvent.change(screen.getByLabelText('Authentication'), { target: { value: 'privateKey' } })
  fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'temporary-key' } })
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
  expect(screen.queryByLabelText('One-time SSH credential')).not.toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Preflight worker internal address' }))
  expect(screen.getByLabelText('One-time SSH credential')).toHaveValue('')
})
