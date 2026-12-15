import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import NodeMonitoring from './NodeMonitoring'

function response(body: unknown, status = 200) {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
    text: async () => typeof body === 'string' ? body : JSON.stringify(body),
  } as Response
}

describe('node monitoring', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.stubGlobal('fetch', vi.fn())
  })

  it('shows status, reason, and capacity for each node', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response({
      clusterAvailable: true,
      clusterError: '',
      nodes: [{
        name: 'worker-1',
        role: 'agent',
        zone: 'zone-a',
        internalAddress: '192.0.2.5',
        enrollmentState: 'ready',
        status: 'degraded',
        reason: 'MemoryPressure is True',
        kubernetesVersion: 'v1.31.2+k3s1',
        cpuAllocatable: '3900m',
        cpuCapacity: '4',
        memoryAllocatable: '7Gi',
        memoryCapacity: '8Gi',
        podCount: 12,
        lastCheck: '2025-01-02T03:04:05Z',
      }],
    }))
    render(<NodeMonitoring canRead canManage={false} />)
    expect(await screen.findByText('worker-1')).toBeInTheDocument()
    expect(screen.getByText('Degraded')).toBeInTheDocument()
    expect(screen.getByText('MemoryPressure is True')).toBeInTheDocument()
    expect(screen.getByText('3900m / 4')).toBeInTheDocument()
    expect(screen.getByText('7Gi / 8Gi')).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledWith('/api/admin/monitoring/nodes', expect.objectContaining({ credentials: 'same-origin' }))
  })

  it('marks every node unknown when the cluster state is unavailable', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response({
      clusterAvailable: false,
      clusterError: 'cluster API unavailable',
      nodes: [{ name: 'worker-1', enrollmentState: 'ready', status: 'unknown', reason: 'cluster API unavailable', podCount: 0 }],
    }))
    render(<NodeMonitoring canRead canManage={false} />)
    expect(await screen.findByText(/Cluster state is unavailable: cluster API unavailable/)).toBeInTheDocument()
    expect(screen.getByText('Unknown')).toBeInTheDocument()
  })

  it('does not request monitoring without read permission', () => {
    render(<NodeMonitoring canRead={false} canManage={false} />)
    expect(fetch).not.toHaveBeenCalled()
  })

  it('reports a denied monitoring request instead of showing stale data', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response('permission denied', 403))
    render(<NodeMonitoring canRead canManage={false} />)
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('permission denied'))
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })

  it('cordons a ready node and reloads, offering uncordon once cordoned', async () => {
    const node = { id: 'node-1', name: 'worker-1', enrollmentState: 'ready', status: 'ok', reason: 'Ready', podCount: 3, cordoned: false }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response({ ...node, cordoned: true }))
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [{ ...node, cordoned: true }] }))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Cordon' }))
    expect(fetch).toHaveBeenCalledWith('/api/admin/nodes/node-1/cordon', expect.objectContaining({ method: 'POST', credentials: 'same-origin' }))
    expect(await screen.findByRole('button', { name: 'Uncordon' })).toBeInTheDocument()
  })

  it('shows the server reason when a cordon is rejected', async () => {
    const node = { id: 'node-1', name: 'worker-1', enrollmentState: 'ready', status: 'ok', reason: 'Ready', podCount: 3, cordoned: false }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response('cluster API unavailable', 502))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Cordon' }))
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('cluster API unavailable'))
  })

  it('hides scheduling actions without manage permission or for nodes that are not ready', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response({
      clusterAvailable: true,
      clusterError: '',
      nodes: [{ id: 'node-1', name: 'worker-1', enrollmentState: 'registered', status: 'unknown', reason: 'pending', podCount: 0, cordoned: false }],
    }))
    render(<NodeMonitoring canRead canManage />)
    await screen.findByText('worker-1')
    expect(screen.queryByRole('button', { name: 'Cordon' })).not.toBeInTheDocument()
  })

  it('offers drain only on cordoned ready nodes and reports that eviction runs in the background', async () => {
    const node = { id: 'node-1', name: 'worker-1', enrollmentState: 'ready', status: 'ok', reason: 'Ready', podCount: 3, cordoned: true }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response({ ...node, id: 'node-1' }, 202))
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [{ ...node, podCount: 1 }] }))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Drain' }))
    expect(fetch).toHaveBeenCalledWith('/api/admin/nodes/node-1/drain', expect.objectContaining({ method: 'POST', credentials: 'same-origin' }))
    expect(await screen.findByRole('status')).toHaveTextContent('Drain started for worker-1')
  })

  it('does not offer drain for a ready node that is not cordoned', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response({
      clusterAvailable: true,
      clusterError: '',
      nodes: [{ id: 'node-1', name: 'worker-1', enrollmentState: 'ready', status: 'ok', reason: 'Ready', podCount: 3, cordoned: false }],
    }))
    render(<NodeMonitoring canRead canManage />)
    await screen.findByRole('button', { name: 'Cordon' })
    expect(screen.queryByRole('button', { name: 'Drain' })).not.toBeInTheDocument()
  })

  it('runs a read-only preflight with a one-time credential and shows the report', async () => {
    const node = { id: 'node-1', name: 'worker-1', enrollmentState: 'registered', status: 'unknown', reason: 'pending', podCount: 0, cordoned: false }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response({
        report: { checks: [{ id: 'sshReachable', status: 'pass', detail: 'ok' }] },
        approvalReady: false,
        blockedReason: 'kernel check failed',
      }))
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Preflight' }))
    fireEvent.change(screen.getByLabelText('SSH user'), { target: { value: 'ops' } })
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'hunter2' } })
    fireEvent.click(screen.getByRole('button', { name: 'Run read-only preflight' }))

    const call = vi.mocked(fetch).mock.calls[1]
    expect(call[0]).toBe('/api/admin/nodes/node-1/preflight')
    expect(JSON.parse(String((call[1] as RequestInit).body))).toEqual({ address: 'internal', user: 'ops', authType: 'password', credential: 'hunter2' })
    const report = await screen.findByRole('region', { name: 'Preflight report' })
    expect(report).toHaveTextContent('Approval blocked: kernel check failed')
    expect(report).toHaveTextContent('sshReachable: pass')
    expect(screen.queryByLabelText('One-time SSH credential')).not.toBeInTheDocument()
  })

  it('hides preflight without manage permission', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response({
      clusterAvailable: true,
      clusterError: '',
      nodes: [{ id: 'node-1', name: 'worker-1', enrollmentState: 'registered', status: 'unknown', reason: 'pending', podCount: 0, cordoned: false }],
    }))
    render(<NodeMonitoring canRead canManage={false} />)
    await screen.findByText('worker-1')
    expect(screen.queryByRole('button', { name: 'Preflight' })).not.toBeInTheDocument()
  })

  it('sends a private key credential and clears the form when cancelled', async () => {
    const node = { id: 'node-1', name: 'worker-1', enrollmentState: 'registered', status: 'unknown', reason: 'pending', podCount: 0, cordoned: false }
    vi.mocked(fetch).mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Preflight' }))
    fireEvent.change(screen.getByLabelText('Authentication'), { target: { value: 'privateKey' } })
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'KEY' } })
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByLabelText('One-time SSH credential')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Preflight' }))
    expect(screen.getByLabelText('One-time SSH credential')).toHaveValue('')
  })

  it('keeps the preflight form open and shows the server reason when the check is rejected', async () => {
    const node = { id: 'node-1', name: 'worker-1', enrollmentState: 'registered', status: 'unknown', reason: 'pending', podCount: 0, cordoned: false }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response('host key not confirmed', 409))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Preflight' }))
    fireEvent.change(screen.getByLabelText('SSH user'), { target: { value: 'ops' } })
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Run read-only preflight' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('host key not confirmed')
    expect(screen.queryByRole('region', { name: 'Preflight report' })).not.toBeInTheDocument()
    expect(screen.getByLabelText('SSH user')).toBeInTheDocument()
  })

  it('reports an approved preflight without a blocked reason', async () => {
    const node = { id: 'node-1', name: 'worker-1', enrollmentState: 'registered', status: 'unknown', reason: 'pending', podCount: 0, cordoned: false }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response({ report: { checks: [] }, approvalReady: true, blockedReason: '' }))
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Preflight' }))
    fireEvent.change(screen.getByLabelText('SSH user'), { target: { value: 'ops' } })
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Run read-only preflight' }))
    const report = await screen.findByRole('region', { name: 'Preflight report' })
    expect(report).not.toHaveTextContent('Approval blocked')
  })

  it('shows a fallback message when a cordon fails without a server body', async () => {
    const node = { id: 'node-1', name: 'worker-1', enrollmentState: 'ready', status: 'ok', reason: 'Ready', podCount: 3, cordoned: false }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response('', 409))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Cordon' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('cordon failed (409)')
  })

  it('shows dashes for missing addresses, capacity, and check time', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response({
      clusterAvailable: true,
      clusterError: '',
      nodes: [{ name: 'worker-2', enrollmentState: 'registered', status: 'unknown', reason: 'pending', podCount: 0 }],
    }))
    render(<NodeMonitoring canRead canManage={false} />)
    const row = (await screen.findByText('worker-2')).closest('tr') as HTMLElement
    expect(row).toHaveTextContent('—')
    expect(row.querySelectorAll('td')[7]).toHaveTextContent('—')
  })

  it('shows a fallback message when monitoring fails without a body', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response('', 500))
    render(<NodeMonitoring canRead canManage={false} />)
    expect(await screen.findByRole('alert')).toHaveTextContent('Node monitoring unavailable (500)')
  })

  it('shows a fallback message when a drain fails without a body', async () => {
    const node = { id: 'n1', name: 'worker-1', enrollmentState: 'ready', cordoned: true, status: 'ready', podCount: 0 }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response('', 500))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Drain' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('drain failed (500)')
  })

  it('shows a fallback message when a preflight is rejected without a body', async () => {
    const node = { id: 'n1', name: 'worker-1', enrollmentState: 'approved', cordoned: false, status: 'unknown', podCount: 0 }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response('', 502))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Preflight' }))
    fireEvent.change(screen.getByLabelText('SSH user'), { target: { value: 'ops' } })
    fireEvent.change(screen.getByLabelText('One-time SSH credential'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Run read-only preflight' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Preflight failed (502)')
  })

  it('reloads the inventory when Refresh is clicked', async () => {
    const node = { id: 'node-1', name: 'worker-1', enrollmentState: 'ready', status: 'ok', reason: 'Ready', podCount: 3, cordoned: false }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [{ ...node, podCount: 5 }] }))
    render(<NodeMonitoring canRead canManage={false} />)
    await screen.findByText('worker-1')
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    expect(await screen.findByText('5')).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('shows the server reason when a drain is rejected', async () => {
    const node = { id: 'node-1', name: 'worker-1', enrollmentState: 'ready', status: 'ok', reason: 'Ready', podCount: 3, cordoned: true }
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ clusterAvailable: true, clusterError: '', nodes: [node] }))
      .mockResolvedValueOnce(response('node is not cordoned', 409))
    render(<NodeMonitoring canRead canManage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Drain' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('node is not cordoned')
  })
})
