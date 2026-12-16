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

  it('lists cluster-only nodes with a row Join that prefills the dialog, and pauses joined nodes by cordoning and draining them', async () => {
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
      'POST /api/admin/nodes/n3/drain': () => response({}, 202),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    expect(within(table).getByText('modurivon-1')).toBeInTheDocument()
    expect(within(table).queryByText('Zone')).not.toBeInTheDocument()

    fireEvent.click(within(table).getByRole('button', { name: 'Join' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByLabelText('Name')).toHaveValue('modurivon-1')
    expect(within(dialog).getByLabelText('Address (SSH port 22)')).toHaveValue('192.168.40.217')

    fireEvent.click(within(table).getByRole('button', { name: 'Pause' }))
    await waitFor(() => expect(fetch).toHaveBeenCalledWith('/api/admin/nodes/n3/drain', expect.objectContaining({ method: 'POST' })))
    expect(fetch).toHaveBeenCalledWith('/api/admin/nodes/n3/cordon', expect.objectContaining({ method: 'POST' }))
  })

  it('resumes a paused node, drains it on demand, and shows a failed removal without closing the dialog', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [{ id: 'n3', name: 'modurivon-2', enrollmentState: 'ready', status: 'ok', reason: '', podCount: 1, cordoned: true }],
      }),
      'POST /api/admin/nodes/n3/uncordon': () => response({}),
      'POST /api/admin/nodes/n3/drain': () => response({}, 202),
      'POST /api/admin/nodes/n3/decommission': () => response('guard blocked', 409),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })

    fireEvent.click(within(table).getByRole('button', { name: 'Drain' }))
    await waitFor(() => expect(fetch).toHaveBeenCalledWith('/api/admin/nodes/n3/drain', expect.objectContaining({ method: 'POST' })))

    fireEvent.click(within(table).getByRole('button', { name: 'Resume' }))
    await waitFor(() => expect(fetch).toHaveBeenCalledWith('/api/admin/nodes/n3/uncordon', expect.objectContaining({ method: 'POST' })))

    fireEvent.click(within(table).getByRole('button', { name: 'Remove' }))
    const dialog = screen.getByRole('dialog', { name: 'Remove node' })
    fireEvent.change(within(dialog).getByLabelText('Type modurivon-2 to confirm'), { target: { value: 'modurivon-2' } })
    fireEvent.change(within(dialog).getByLabelText('One-time SSH credential'), { target: { value: 's3cret' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Remove node' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('guard blocked')
    expect(screen.getByRole('dialog', { name: 'Remove node' })).toBeInTheDocument()
  })

  it('switches the removal to a private key credential and closes the dialog on cancel', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [{ id: 'n3', name: 'modurivon-2', enrollmentState: 'ready', status: 'ok', reason: '', podCount: 1, cordoned: false }],
      }),
      'POST /api/admin/nodes/n3/decommission': () => response({}, 202),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    fireEvent.click(within(table).getByRole('button', { name: 'Remove' }))
    const dialog = screen.getByRole('dialog', { name: 'Remove node' })
    fireEvent.change(within(dialog).getByLabelText('SSH user'), { target: { value: 'admin' } })
    fireEvent.change(within(dialog).getByLabelText('Authentication'), { target: { value: 'privateKey' } })
    expect(within(dialog).getByLabelText('One-time SSH credential').tagName).toBe('TEXTAREA')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('dialog', { name: 'Remove node' })).not.toBeInTheDocument()

    fireEvent.click(within(table).getByRole('button', { name: 'Remove' }))
    const reopened = screen.getByRole('dialog', { name: 'Remove node' })
    fireEvent.change(within(reopened).getByLabelText('Type modurivon-2 to confirm'), { target: { value: 'modurivon-2' } })
    fireEvent.change(within(reopened).getByLabelText('SSH user'), { target: { value: 'admin' } })
    fireEvent.change(within(reopened).getByLabelText('Authentication'), { target: { value: 'privateKey' } })
    fireEvent.change(within(reopened).getByLabelText('One-time SSH credential'), { target: { value: 'KEY' } })
    fireEvent.click(within(reopened).getByRole('button', { name: 'Remove node' }))
    await waitFor(() => expect(fetch).toHaveBeenCalledWith('/api/admin/nodes/n3/decommission', expect.objectContaining({
      body: JSON.stringify({ user: 'admin', authType: 'privateKey', credential: 'KEY' }),
    })))
  })

  it('removes a node only after its name is typed and sends the one-time SSH credential', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [{ id: 'n3', name: 'modurivon-2', enrollmentState: 'ready', status: 'ok', reason: '', podCount: 1, cordoned: true }],
      }),
      'POST /api/admin/nodes/n3/decommission': () => response({}, 202),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    expect(within(table).getByRole('button', { name: 'Resume' })).toBeInTheDocument()

    fireEvent.click(within(table).getByRole('button', { name: 'Remove' }))
    const dialog = screen.getByRole('dialog', { name: 'Remove node' })
    const submit = within(dialog).getByRole('button', { name: 'Remove node' })
    expect(submit).toBeDisabled()
    fireEvent.change(within(dialog).getByLabelText('Type modurivon-2 to confirm'), { target: { value: 'modurivon-2' } })
    fireEvent.change(within(dialog).getByLabelText('One-time SSH credential'), { target: { value: 's3cret' } })
    expect(submit).toBeEnabled()
    fireEvent.click(submit)

    await waitFor(() => expect(fetch).toHaveBeenCalledWith('/api/admin/nodes/n3/decommission', expect.objectContaining({
      method: 'POST',
      body: JSON.stringify({ user: 'root', authType: 'password', credential: 's3cret' }),
    })))
  })

  it('lists the pods of a node in a popup with their status', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [
          {
            name: 'worker', internalAddress: '192.168.40.50', enrollmentState: 'unregistered', status: 'ok', reason: '', podCount: 2, cordoned: false,
            pods: [
              { namespace: 'apps', name: 'web-7d9', phase: 'Running', reason: 'CrashLoopBackOff', ready: '1/2', restarts: 4, createdAt: '2026-01-01T00:00:00Z' },
              { namespace: 'kube-system', name: 'coredns', phase: 'Running', ready: '1/1', restarts: 0, createdAt: '2026-01-01T00:00:00Z' },
            ],
          },
        ],
      }),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    fireEvent.click(within(table).getByRole('button', { name: '2' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('heading', { name: 'Pods on worker' })).toBeInTheDocument()
    const podRow = within(dialog).getByText('web-7d9').closest('tr') as HTMLElement
    expect(within(podRow).getByText('CrashLoopBackOff')).toBeInTheDocument()
    expect(within(podRow).getByText('1/2')).toBeInTheDocument()
    expect(within(podRow).getByText('4')).toBeInTheDocument()
    expect(within(dialog).getByText('coredns')).toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('shows the drain state of a cordoned node', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [
          { id: 'n3', name: 'worker', internalAddress: '192.168.40.50', enrollmentState: 'ready', status: 'ok', reason: '', podCount: 1, cordoned: true },
        ],
      }),
      'GET /api/admin/nodes/n3/drain': () => response({ state: 'running', startedAt: '2026-01-01T00:00:00Z' }),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    expect(await within(table).findByText('drain running')).toBeInTheDocument()
  })

  it('shows the conditions of a node with reason and message in a popup', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [
          {
            name: 'worker', internalAddress: '192.168.40.50', enrollmentState: 'unregistered', status: 'ok', reason: '', podCount: 0, cordoned: false,
            conditions: [
              { type: 'Ready', status: 'True', reason: 'KubeletReady', message: 'kubelet is posting ready status', lastTransitionTime: '2026-01-01T00:00:00Z' },
              { type: 'DiskPressure', status: 'False', reason: 'KubeletHasNoDiskPressure', message: 'kubelet has no disk pressure' },
            ],
          },
        ],
      }),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    fireEvent.click(within(table).getByRole('button', { name: 'Details' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('heading', { name: 'Details of worker' })).toBeInTheDocument()
    const readyRow = within(dialog).getByText('Ready').closest('tr') as HTMLElement
    expect(within(readyRow).getByText('KubeletReady')).toBeInTheDocument()
    expect(within(readyRow).getByText('kubelet is posting ready status')).toBeInTheDocument()
    const diskRow = within(dialog).getByText('DiskPressure').closest('tr') as HTMLElement
    expect(within(diskRow).getByText('KubeletHasNoDiskPressure')).toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('shows metrics, data services, events, and enrollment and preflight history in the details popup', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [
          {
            id: 'n3', name: 'worker', internalAddress: '192.168.40.50', enrollmentState: 'ready', status: 'ok', reason: '', podCount: 3, cordoned: false,
            cpuUsage: '250m', cpuAllocatable: '2', memoryUsage: '1523Mi', memoryAllocatable: '4Gi',
            dataServices: [
              { name: 'PostgreSQL', pod: 'postgres-0', role: 'primary' },
              { name: 'etcd', role: 'member' },
            ],
            events: [{ type: 'Warning', reason: 'NodeNotReady', message: 'Node worker status is now: NodeNotReady', count: 2, lastSeen: '2026-01-01T00:00:00Z' }],
          },
        ],
      }),
      'GET /api/admin/nodes/n3/history': () => response({
        enrollments: [{ id: 'job-1', nodeId: 'n3', state: 'ready', step: 'done', reason: '' }],
        preflight: { checks: [{ id: 'ssh', status: 'pass', detail: 'login ok' }] },
      }),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    fireEvent.click(within(table).getByRole('button', { name: 'Details' }))
    const dialog = await screen.findByRole('dialog')
    const metrics = within(dialog).getByRole('table', { name: 'Metrics of worker' })
    expect(within(metrics).getByText('250m')).toBeInTheDocument()
    expect(within(metrics).getByText('4Gi')).toBeInTheDocument()
    const services = within(dialog).getByRole('table', { name: 'Data services on worker' })
    expect(within(services).getByText('primary')).toBeInTheDocument()
    expect(within(services).getByText('postgres-0')).toBeInTheDocument()
    const events = within(dialog).getByRole('table', { name: 'Events of worker' })
    expect(within(events).getByText('NodeNotReady')).toBeInTheDocument()
    expect(await within(dialog).findByRole('table', { name: 'Enrollments of worker' })).toBeInTheDocument()
    expect(within(dialog).getByRole('table', { name: 'Preflight of worker' })).toBeInTheDocument()
  })

  it('shows the history error inside the details popup without hiding the other sections', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        metricsError: 'metrics API unavailable',
        nodes: [
          { id: 'n3', name: 'worker', enrollmentState: 'ready', status: 'ok', reason: '', podCount: 0, cordoned: false },
        ],
      }),
      'GET /api/admin/nodes/n3/history': () => response({}, 503),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    fireEvent.click(within(table).getByRole('button', { name: 'Details' }))
    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText('History request failed (503)')).toBeInTheDocument()
    expect(within(dialog).getByText('metrics API unavailable')).toBeInTheDocument()
    expect(within(dialog).getByRole('table', { name: 'Events of worker' })).toBeInTheDocument()
  })

  it('does not offer Join for an unregistered control-plane node but keeps it for an agent', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [
          { name: 'modurivon-1', role: 'server', internalAddress: '192.168.40.217', enrollmentState: 'unregistered', status: 'ok', reason: '', podCount: 3, cordoned: false },
          { name: 'worker', internalAddress: '192.168.40.50', enrollmentState: 'unregistered', status: 'ok', reason: '', podCount: 1, cordoned: false },
        ],
      }),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    const serverRow = within(table).getByText('modurivon-1').closest('tr') as HTMLElement
    const agentRow = within(table).getByText('worker').closest('tr') as HTMLElement
    expect(within(serverRow).getByText('Not managed')).toBeInTheDocument()
    expect(within(serverRow).queryByRole('button', { name: 'Join' })).not.toBeInTheDocument()
    expect(within(agentRow).getByRole('button', { name: 'Join' })).toBeInTheDocument()
  })

  it('shows a load failure and an unavailable cluster state', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response('upstream down', 502),
    })
    const { unmount } = render(<Nodes canRead canManage />)
    expect(await screen.findByRole('alert')).toHaveTextContent('upstream down')
    unmount()

    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: false,
        clusterError: 'api timeout',
        nodes: [{ name: 'modurivon-1', role: 'server', internalAddress: '192.168.40.217', enrollmentState: 'unregistered', status: 'unknown', reason: 'no lease', podCount: 0, cordoned: false, cpuAllocatable: '2', cpuCapacity: '4', memoryAllocatable: '3Gi', memoryCapacity: '4Gi', lastCheck: '2026-01-01T00:00:00Z' }],
      }),
    })
    render(<Nodes canRead canManage />)
    expect(await screen.findByText(/Cluster state is unavailable: api timeout/)).toBeInTheDocument()
    const table = screen.getByRole('table', { name: 'Cluster nodes' })
    expect(within(table).getByText('2 / 4')).toBeInTheDocument()
    expect(within(table).getByText('3Gi / 4Gi')).toBeInTheDocument()
  })

  it('reports a failed pause and keeps the node in place', async () => {
    routeFetch({
      'GET /api/admin/monitoring/nodes': () => response({
        clusterAvailable: true,
        clusterError: '',
        nodes: [{ id: 'n3', name: 'modurivon-2', enrollmentState: 'ready', status: 'ok', reason: '', podCount: 1, cordoned: false }],
      }),
      'POST /api/admin/nodes/n3/cordon': () => response('forbidden', 403),
    })
    render(<Nodes canRead canManage />)
    const table = await screen.findByRole('table', { name: 'Cluster nodes' })
    fireEvent.click(within(table).getByRole('button', { name: 'Pause' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('forbidden')
    expect(within(table).getByRole('button', { name: 'Pause' })).toBeEnabled()
  })

  it('shows a spinner while a node is being removed and refreshes until the removal finishes', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      let state = 'decommissioning'
      routeFetch({
        'GET /api/admin/monitoring/nodes': () => response({
          clusterAvailable: true,
          clusterError: '',
          nodes: [{ id: 'n3', name: 'modurivon-2', enrollmentState: state, status: 'degraded', reason: '', podCount: 0, cordoned: true }],
        }),
      })
      render(<Nodes canRead canManage />)
      const table = await screen.findByRole('table', { name: 'Cluster nodes' })
      expect(within(table).getByRole('status', { name: 'Removing node' })).toBeInTheDocument()
      expect(within(table).getByRole('button', { name: 'Remove' })).toBeEnabled()

      state = 'failed'
      await vi.advanceTimersByTimeAsync(3000)
      await waitFor(() => expect(within(table).queryByRole('status', { name: 'Removing node' })).not.toBeInTheDocument())
    } finally {
      vi.useRealTimers()
    }
  })
})
