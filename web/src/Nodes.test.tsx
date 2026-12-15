import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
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

describe('node registry', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.stubGlobal('fetch', vi.fn())
  })

  it('registers metadata and reloads the inventory without claiming the host joined', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ nodes: [], nextCursor: '' }))
      .mockResolvedValueOnce(response({}, 201))
      .mockResolvedValueOnce(response({
        nodes: [{ id: '1', name: 'worker', internalAddress: '192.0.2.5', sshPort: 22, zone: 'zone-a', role: 'agent', state: 'registered' }],
        nextCursor: '',
      }))
    render(<Nodes canRead canManage />)
    expect(await screen.findByText('No registered nodes.')).toBeInTheDocument()
    expect(screen.getByText(/Hosts are not checked, installed, or joined yet/)).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'worker' } })
    fireEvent.change(screen.getByLabelText('Internal address'), { target: { value: '192.0.2.5' } })
    fireEvent.change(screen.getByLabelText('Zone'), { target: { value: 'zone-a' } })
    fireEvent.click(screen.getByRole('button', { name: 'Register metadata' }))
    expect(await screen.findByText('worker')).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledWith('/api/admin/nodes', expect.objectContaining({
      method: 'POST',
      body: JSON.stringify({ name: 'worker', internalAddress: '192.0.2.5', externalAddress: '', sshPort: 22, zone: 'zone-a', role: 'agent', labels: {} }),
    }))
  })

  it('does not offer registration without manage permission and reports inventory errors', async () => {
    vi.mocked(fetch).mockResolvedValue(response('permission denied', 403))
    render(<Nodes canRead canManage={false} />)
    expect(await screen.findByRole('alert')).toHaveTextContent('permission denied')
    expect(screen.queryByRole('button', { name: 'Register metadata' })).not.toBeInTheDocument()
  })

  it('loads the next page without dropping prior nodes', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({
        nodes: [{ id: '1', name: 'first', internalAddress: '192.0.2.1', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }],
        nextCursor: 'abc',
      }))
      .mockResolvedValueOnce(response({
        nodes: [{ id: '2', name: 'second', internalAddress: '192.0.2.2', sshPort: 22, zone: 'b', role: 'agent', state: 'registered' }],
        nextCursor: '',
      }))
    render(<Nodes canRead canManage={false} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Load more' }))
    await waitFor(() => expect(screen.getByText('second')).toBeInTheDocument())
    expect(screen.getByText('first')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument()
  })

  it('allows manage-only users to register without reading inventory', async () => {
    vi.mocked(fetch).mockResolvedValue(response({}, 201))
    render(<Nodes canRead={false} canManage />)
    expect(screen.getByText('Node inventory requires read permission.')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'server' } })
    fireEvent.change(screen.getByLabelText('Internal address'), { target: { value: 'node.example' } })
    fireEvent.change(screen.getByLabelText('Zone'), { target: { value: 'zone-a' } })
    fireEvent.change(screen.getByLabelText('Role'), { target: { value: 'server' } })
    fireEvent.click(screen.getByRole('button', { name: 'Register metadata' }))
    expect(await screen.findByRole('status')).toHaveTextContent('host has not been joined')
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('reports a rejected registration without clearing the form', async () => {
    vi.mocked(fetch).mockResolvedValue(response('address is not allowed', 422))
    render(<Nodes canRead={false} canManage />)
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'worker' } })
    fireEvent.change(screen.getByLabelText('Internal address'), { target: { value: '127.0.0.1' } })
    fireEvent.change(screen.getByLabelText('Zone'), { target: { value: 'zone-a' } })
    fireEvent.click(screen.getByRole('button', { name: 'Register metadata' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('address is not allowed')
    expect(screen.getByLabelText('Name')).toHaveValue('worker')
  })
})
