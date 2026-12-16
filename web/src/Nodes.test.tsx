import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Nodes from './Nodes'

function response(body: unknown, status = 200) {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
    text: async () => typeof body === 'string' ? body : '',
  } as Response
}

const preflightOk = { report: { checks: [{ id: 'ssh', status: 'pass', detail: 'login ok' }] }, approvalReady: true, blockedReason: '' }

function routeFetch(routes: Record<string, (init?: RequestInit) => Response>) {
  vi.mocked(fetch).mockImplementation(async (input, init) => {
    const key = `${init?.method ?? 'GET'} ${String(input)}`
    const handler = routes[key]
    if (!handler) throw new Error(`unexpected request ${key}`)
    return handler(init)
  })
}

function fillJoinForm(name: string) {
  const dialog = screen.getByRole('dialog')
  fireEvent.change(within(dialog).getByLabelText('Name'), { target: { value: name } })
  fireEvent.change(within(dialog).getByLabelText('Address (SSH port 22)'), { target: { value: '192.0.2.5' } })
  fireEvent.change(within(dialog).getByLabelText('SSH user'), { target: { value: 'root' } })
  fireEvent.change(within(dialog).getByLabelText('One-time SSH credential'), { target: { value: 's3cret' } })
  return dialog
}

describe('nodes page', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.stubGlobal('fetch', vi.fn())
  })

  it('joins a new node through register, host key, preflight, approve and enroll', async () => {
    const monitoring = { clusterAvailable: true, clusterError: '', nodes: [] as unknown[] }
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response(monitoring),
      'POST /api/admin/nodes': () => response({ id: 'n1' }, 201),
      'POST /api/admin/nodes/n1/observe-host-key': () => response({ fingerprint: 'SHA256:abc' }),
      'POST /api/admin/nodes/n1/confirm-host-key': () => response({}),
      'POST /api/admin/nodes/n1/preflight': () => response(preflightOk),
      'POST /api/admin/nodes/n1/approve': () => response({}),
      'POST /api/admin/nodes/n1/enroll': () => response({ id: 'e1', nodeId: 'n1', state: 'ready', step: 'done', reason: '' }),
    })
    render(<Nodes canRead canManage />)
    expect(await screen.findByText('No nodes yet. Use Join to add one.')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Join' }))
    const dialog = fillJoinForm('worker')
    expect(within(dialog).queryByLabelText(/zone/i)).not.toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Join node' }))

    expect(await within(dialog).findByText('Join cluster: Done')).toBeInTheDocument()
    const calls = vi.mocked(fetch).mock.calls.map(([url, init]) => `${init?.method ?? 'GET'} ${String(url)}`)
    expect(calls.indexOf('POST /api/admin/nodes/n1/confirm-host-key')).toBeGreaterThan(calls.indexOf('POST /api/admin/nodes/n1/observe-host-key'))
    expect(calls.indexOf('POST /api/admin/nodes/n1/approve')).toBeGreaterThan(calls.indexOf('POST /api/admin/nodes/n1/preflight'))
    expect(calls.indexOf('POST /api/admin/nodes/n1/enroll')).toBeGreaterThan(calls.indexOf('POST /api/admin/nodes/n1/approve'))

    const registerBody = JSON.parse(String(vi.mocked(fetch).mock.calls.find(([url]) => url === '/api/admin/nodes')?.[1]?.body))
    expect(registerBody).toEqual({ name: 'worker', internalAddress: '192.0.2.5', sshPort: 22, role: 'agent', labels: {} })

    const preflightBody = JSON.parse(String(vi.mocked(fetch).mock.calls.find(([url]) => String(url).endsWith('/preflight'))?.[1]?.body))
    const enrollBody = JSON.parse(String(vi.mocked(fetch).mock.calls.find(([url]) => String(url).endsWith('/enroll'))?.[1]?.body))
    expect(preflightBody.credential).toBe('s3cret')
    expect(enrollBody.credential).toBe('s3cret')
    expect(within(dialog).getByLabelText('One-time SSH credential')).toHaveValue('')
  })

  it('stops the join when preflight blocks approval and does not approve', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({ clusterAvailable: true, clusterError: '', nodes: [] }),
      'POST /api/admin/nodes': () => response({ id: 'n1' }, 201),
      'POST /api/admin/nodes/n1/observe-host-key': () => response({ fingerprint: 'SHA256:abc' }),
      'POST /api/admin/nodes/n1/confirm-host-key': () => response({}),
      'POST /api/admin/nodes/n1/preflight': () => response({ ...preflightOk, approvalReady: false, blockedReason: 'ssh login failed' }),
    })
    render(<Nodes canRead canManage />)
    await screen.findByText('No nodes yet. Use Join to add one.')
    fireEvent.click(screen.getByRole('button', { name: 'Join' }))
    const dialog = fillJoinForm('worker')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Join node' }))

    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Approval blocked: ssh login failed')
    expect(within(dialog).getByText('Read-only preflight: Failed', { exact: false })).toBeInTheDocument()
    expect(fetch).not.toHaveBeenCalledWith('/api/admin/nodes/n1/approve', expect.anything())
    expect(fetch).not.toHaveBeenCalledWith('/api/admin/nodes/n1/enroll', expect.anything())
  })

  it('reuses a registered node with the same name instead of registering it again', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [{ id: 'n2', name: 'worker', enrollmentState: 'approved', status: 'unknown', reason: '', podCount: 0, cordoned: false }],
      }),
      'POST /api/admin/nodes/n2/observe-host-key': () => response({ fingerprint: 'SHA256:xyz' }),
      'POST /api/admin/nodes/n2/confirm-host-key': () => response({}),
      'POST /api/admin/nodes/n2/preflight': () => response(preflightOk),
      'POST /api/admin/nodes/n2/enroll': () => response({ id: 'e2', nodeId: 'n2', state: 'ready', step: '', reason: '' }),
    })
    render(<Nodes canRead canManage />)
    expect(await screen.findByText('worker')).toBeInTheDocument()
    const table = screen.getByRole('table', { name: 'Cluster nodes' })
    fireEvent.click(within(table).getByRole('button', { name: 'Join' }))
    const dialog = fillJoinForm('worker')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Join node' }))

    expect(await within(dialog).findByText('Join cluster: Done')).toBeInTheDocument()
    expect(within(dialog).getByText('Approve: Skipped', { exact: false })).toBeInTheDocument()
    expect(fetch).not.toHaveBeenCalledWith('/api/admin/nodes', expect.anything())
    expect(fetch).not.toHaveBeenCalledWith('/api/admin/nodes/n2/approve', expect.anything())
  })

  it('joins as a server, warns when the server count would become even, and sends the role', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({ clusterAvailable: true, clusterError: '', servers: 1, nodes: [] }),
      'POST /api/admin/nodes': () => response({ id: 'n4' }, 201),
      'POST /api/admin/nodes/n4/observe-host-key': () => response({ fingerprint: 'SHA256:srv' }),
      'POST /api/admin/nodes/n4/confirm-host-key': () => response({}),
      'POST /api/admin/nodes/n4/preflight': () => response(preflightOk),
      'POST /api/admin/nodes/n4/approve': () => response({}),
      'POST /api/admin/nodes/n4/enroll': () => response({ id: 'e4', nodeId: 'n4', state: 'ready', step: 'done', reason: '' }),
    })
    render(<Nodes canRead canManage />)
    await screen.findByText('No nodes yet. Use Join to add one.')
    fireEvent.click(screen.getByRole('button', { name: 'Join' }))
    const dialog = fillJoinForm('cp2')
    fireEvent.click(within(dialog).getByRole('radio', { name: /Server/ }))
    expect(within(dialog).getByRole('note')).toHaveTextContent('This makes 2 servers')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Join node' }))

    expect(await within(dialog).findByText('Join cluster: Done')).toBeInTheDocument()
    const registerBody = JSON.parse(String(vi.mocked(fetch).mock.calls.find(([url]) => url === '/api/admin/nodes')?.[1]?.body))
    expect(registerBody.role).toBe('server')
  })

  it('blocks a join whose role differs from the node already registered under that name', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [{ id: 'n5', name: 'worker', role: 'agent', enrollmentState: 'approved', status: 'unknown', reason: '', podCount: 0, cordoned: false }],
      }),
    })
    render(<Nodes canRead canManage />)
    expect(await screen.findByText('worker')).toBeInTheDocument()
    fireEvent.click(within(screen.getByRole('table', { name: 'Cluster nodes' })).getByRole('button', { name: 'Join' }))
    const dialog = fillJoinForm('worker')
    fireEvent.click(within(dialog).getByRole('radio', { name: /Server/ }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Join node' }))

    expect(await within(dialog).findByRole('alert')).toHaveTextContent('worker is registered as agent')
    expect(fetch).not.toHaveBeenCalledWith('/api/admin/nodes/n5/observe-host-key', expect.anything())
  })

  it('lists cluster-only nodes with a row Join that prefills the dialog, and offers cordon for joined nodes', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [
          { name: 'modurivon-1', internalAddress: '192.168.40.217', enrollmentState: 'unregistered', status: 'ok', reason: '', podCount: 3, cordoned: false },
          { id: 'n3', name: 'modurivon-2', enrollmentState: 'ready', status: 'ok', reason: '', podCount: 1, cordoned: false },
        ],
      }),
      'POST /api/admin/nodes/n3/cordon': () => response({}),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    expect(within(table).getByText('modurivon-1')).toBeInTheDocument()
    expect(within(table).queryByText('Zone')).not.toBeInTheDocument()

    fireEvent.click(within(table).getByRole('button', { name: 'Join' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByLabelText('Name')).toHaveValue('modurivon-1')
    expect(within(dialog).getByLabelText('Address (SSH port 22)')).toHaveValue('192.168.40.217')

    fireEvent.click(within(table).getByRole('button', { name: 'Cordon' }))
    await waitFor(() => expect(fetch).toHaveBeenCalledWith('/api/admin/nodes/n3/cordon', expect.objectContaining({ method: 'POST' })))
  })
})
