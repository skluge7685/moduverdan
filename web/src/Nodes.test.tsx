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
    fireEvent.click(screen.getByRole('button', { name: 'Join node' }))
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

  it('opens the join dialog from a button and closes it with Escape', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response({ nodes: [], nextCursor: '' }))
    render(<Nodes canRead canManage />)
    expect(await screen.findByText('No registered nodes.')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Join node' }))
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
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
    fireEvent.click(screen.getByRole('button', { name: 'Join node' }))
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
    fireEvent.click(screen.getByRole('button', { name: 'Join node' }))
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'worker' } })
    fireEvent.change(screen.getByLabelText('Internal address'), { target: { value: '127.0.0.1' } })
    fireEvent.change(screen.getByLabelText('Zone'), { target: { value: 'zone-a' } })
    fireEvent.click(screen.getByRole('button', { name: 'Register metadata' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('address is not allowed')
    expect(screen.getByLabelText('Name')).toHaveValue('worker')
  })

  it('starts enrollment with a one-time credential and shows the enrollment state', async () => {
    const node = { id: 'n1', name: 'worker', internalAddress: '192.0.2.5', externalAddress: '', sshPort: 22, zone: 'a', role: 'agent', state: 'approved' }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ nodes: [node], nextCursor: '' }))
      .mockResolvedValueOnce(response({ id: 'e1', nodeId: 'n1', state: 'preflight', step: 'ssh', reason: 'checking host' }, 202))
      .mockResolvedValueOnce(response({ nodes: [node], nextCursor: '' }))
    render(<Nodes canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enroll worker' }))
    fireEvent.change(screen.getByLabelText('Authentication'), { target: { value: 'privateKey' } })
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'KEY' } })
    fireEvent.change(screen.getByLabelText('SSH user'), { target: { value: 'ops' } })
    fireEvent.click(screen.getByRole('button', { name: 'Start enrollment' }))

    const status = await screen.findByText(/Enrollment of worker/)
    expect(status).toHaveTextContent('preflight (ssh) — checking host')
    expect(JSON.parse(String((vi.mocked(fetch).mock.calls[1][1] as RequestInit).body))).toEqual({ address: 'internal', user: 'ops', authType: 'privateKey', credential: 'KEY' })
    expect(screen.queryByLabelText('One-time SSH credential')).not.toBeInTheDocument()
  })

  it('keeps the enrollment form open and shows the reason when starting is rejected', async () => {
    const node = { id: 'n1', name: 'worker', internalAddress: '192.0.2.5', externalAddress: '', sshPort: 22, zone: 'a', role: 'agent', state: 'failed' }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ nodes: [node], nextCursor: '' }))
      .mockResolvedValueOnce(response('node is decommissioning', 409))
    render(<Nodes canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enroll worker' }))
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Start enrollment' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('node is decommissioning')
    expect(screen.getByLabelText('SSH user')).toBeInTheDocument()
  })

  it('cancels an enrollment and clears the credential', async () => {
    const node = { id: 'n1', name: 'worker', internalAddress: '192.0.2.5', externalAddress: '', sshPort: 22, zone: 'a', role: 'agent', state: 'approved' }
    vi.mocked(fetch).mockResolvedValueOnce(response({ nodes: [node], nextCursor: '' }))
    render(<Nodes canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enroll worker' }))
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('heading', { name: 'Enroll worker into the cluster' })).not.toBeInTheDocument()
  })

  it('observes the external host key and shows the fingerprint for independent verification', async () => {
    const node = { id: 'n1', name: 'worker', internalAddress: '192.0.2.5', externalAddress: '203.0.113.9', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ nodes: [node], nextCursor: '' }))
      .mockResolvedValueOnce(response({ fingerprint: 'SHA256:abc' }))
    render(<Nodes canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Observe worker external host key' }))
    expect(await screen.findByText('SHA256:abc')).toBeInTheDocument()
    expect(JSON.parse(String((vi.mocked(fetch).mock.calls[1][1] as RequestInit).body))).toEqual({ address: 'external' })
  })

  it('reports a failed host-key observation', async () => {
    const node = { id: 'n1', name: 'worker', internalAddress: '192.0.2.5', externalAddress: '', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ nodes: [node], nextCursor: '' }))
      .mockResolvedValueOnce(response('', 502))
    render(<Nodes canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Observe worker internal host key' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Host-key observation failed (502)')
  })

  it('reports a failed next-page request and keeps the loaded nodes', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({
        nodes: [{ id: '1', name: 'first', internalAddress: '192.0.2.1', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }],
        nextCursor: 'abc',
      }))
      .mockResolvedValueOnce(response('inventory busy', 503))
    render(<Nodes canRead canManage={false} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Load more' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('inventory busy')
    expect(screen.getByText('first')).toBeInTheDocument()
  })

  it('shows a fallback message when the inventory fails without a body', async () => {
    vi.mocked(fetch).mockResolvedValue(response('', 500))
    render(<Nodes canRead canManage={false} />)
    expect(await screen.findByRole('alert')).toHaveTextContent('Node inventory unavailable (500)')
  })

  it('opens a preflight for the external address and cancels it without keeping the credential', async () => {
    const node = { id: 'n1', name: 'worker', internalAddress: '192.0.2.5', externalAddress: '203.0.113.9', sshPort: 22, zone: 'a', role: 'agent', state: 'registered' }
    vi.mocked(fetch).mockResolvedValueOnce(response({ nodes: [node], nextCursor: '' }))
    render(<Nodes canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Preflight worker external address' }))
    expect(screen.getByRole('heading', { name: 'Preflight worker external address' })).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByLabelText('One-time SSH credential')).not.toBeInTheDocument()
  })

  it('shows an enrollment without step or reason as just its state', async () => {
    const node = { id: 'n1', name: 'worker', internalAddress: '192.0.2.5', externalAddress: '', sshPort: 22, zone: 'a', role: 'agent', state: 'approved' }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ nodes: [node], nextCursor: '' }))
      .mockResolvedValueOnce(response({ id: 'e2', nodeId: 'n1', state: 'ready', step: '', reason: '' }, 202))
      .mockResolvedValueOnce(response({ nodes: [{ ...node, state: 'ready' }], nextCursor: '' }))
    render(<Nodes canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enroll worker' }))
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Start enrollment' }))
    expect(await screen.findByText(/Enrollment of worker/)).toHaveTextContent(/^Enrollment of worker: ready$/)
  })

  it('polls the enrollment until it reaches a final state and then reloads the inventory', async () => {
    const node = { id: 'n1', name: 'worker', internalAddress: '192.0.2.5', externalAddress: '', sshPort: 22, zone: 'a', role: 'agent', state: 'approved' }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ nodes: [node], nextCursor: '' }))
      .mockResolvedValueOnce(response({ id: 'e3', nodeId: 'n1', state: 'enrolling', step: 'join', reason: '' }, 202))
      .mockResolvedValueOnce(response({ nodes: [node], nextCursor: '' }))
      .mockResolvedValueOnce(response({ id: 'e3', nodeId: 'n1', state: 'ready', step: 'canary', reason: '' }))
      .mockResolvedValueOnce(response({ nodes: [{ ...node, state: 'ready' }], nextCursor: '' }))
    render(<Nodes canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enroll worker' }))
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Start enrollment' }))
    await waitFor(() => expect(screen.getByText(/Enrollment of worker/)).toHaveTextContent('enrolling (join)'))
    await waitFor(() => expect(screen.getByText(/Enrollment of worker/)).toHaveTextContent('ready (canary)'), { timeout: 5000 })
    expect(fetch).toHaveBeenLastCalledWith('/api/admin/nodes', expect.anything())
  })

  it('reports a failed enrollment status poll and keeps the last known state', async () => {
    const node = { id: 'n1', name: 'worker', internalAddress: '192.0.2.5', externalAddress: '', sshPort: 22, zone: 'a', role: 'agent', state: 'approved' }
    vi.mocked(fetch).mockImplementation(async (_input, init) => {
      if (init?.method === 'POST') return response({ id: 'e5', nodeId: 'n1', state: 'enrolling', step: 'join', reason: '' }, 202)
      if (String(_input).endsWith('/enrollment')) return response('', 500)
      return response({ nodes: [node], nextCursor: '' })
    })
    render(<Nodes canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enroll worker' }))
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Start enrollment' }))
    expect(await screen.findByRole('alert', {}, { timeout: 5000 })).toHaveTextContent('Enrollment status unavailable (500)')
  })

  it('falls back to a generic message when registration fails without a body', async () => {
    vi.mocked(fetch).mockResolvedValue(response('', 500))
    render(<Nodes canRead={false} canManage />)
    fireEvent.click(screen.getByRole('button', { name: 'Join node' }))
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'worker' } })
    fireEvent.change(screen.getByLabelText('Internal address'), { target: { value: '192.0.2.5' } })
    fireEvent.change(screen.getByLabelText('External address (optional)'), { target: { value: '203.0.113.9' } })
    fireEvent.change(screen.getByLabelText('Zone'), { target: { value: 'zone-a' } })
    fireEvent.click(screen.getByRole('button', { name: 'Register metadata' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Registration failed (500)')
    expect(JSON.parse(String((vi.mocked(fetch).mock.calls[0][1] as RequestInit).body))).toMatchObject({ externalAddress: '203.0.113.9' })
  })
})
