import { render, screen, waitFor } from '@testing-library/react'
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
    render(<NodeMonitoring canRead />)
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
    render(<NodeMonitoring canRead />)
    expect(await screen.findByText(/Cluster state is unavailable: cluster API unavailable/)).toBeInTheDocument()
    expect(screen.getByText('Unknown')).toBeInTheDocument()
  })

  it('does not request monitoring without read permission', () => {
    render(<NodeMonitoring canRead={false} />)
    expect(fetch).not.toHaveBeenCalled()
  })

  it('reports a denied monitoring request instead of showing stale data', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(response('permission denied', 403))
    render(<NodeMonitoring canRead />)
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('permission denied'))
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })
})
