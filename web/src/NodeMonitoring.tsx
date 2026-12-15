import { useCallback, useEffect, useState } from 'react'

type MonitoredNode = {
  id?: string
  name: string
  role?: string
  zone?: string
  internalAddress?: string
  externalAddress?: string
  enrollmentState: string
  status: 'ok' | 'degraded' | 'down' | 'unknown'
  reason: string
  lastCheck?: string
  kubernetesVersion?: string
  cpuCapacity?: string
  cpuAllocatable?: string
  memoryCapacity?: string
  memoryAllocatable?: string
  podCount: number
  cordoned: boolean
}

type MonitoringResponse = {
  clusterAvailable: boolean
  clusterError: string
  nodes: MonitoredNode[]
}

const statusLabels: Record<MonitoredNode['status'], string> = {
  ok: 'OK',
  degraded: 'Degraded',
  down: 'Down',
  unknown: 'Unknown',
}

export default function NodeMonitoring({ canRead, canManage }: { canRead: boolean; canManage: boolean }) {
  const [data, setData] = useState<MonitoringResponse | null>(null)
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(false)
  const [pending, setPending] = useState('')
  const [notice, setNotice] = useState('')

  const load = useCallback(async (signal?: AbortSignal) => {
    setLoading(true)
    try {
      const response = await fetch('/api/admin/monitoring/nodes', { credentials: 'same-origin', signal })
      if (!response.ok) throw new Error((await response.text()).trim() || `Node monitoring unavailable (${response.status})`)
      const body = (await response.json()) as MonitoringResponse
      if (signal?.aborted) return
      setData(body)
      setError('')
    } catch (reason: unknown) {
      if (signal?.aborted) return
      setError(reason instanceof Error ? reason.message : 'Node monitoring unavailable')
    } finally {
      if (!signal?.aborted) setLoading(false)
    }
  }, [])

  useEffect(() => {
    if (!canRead) return
    const controller = new AbortController()
    void load(controller.signal)
    return () => { controller.abort() }
  }, [canRead, load])

  const scheduling = async (node: MonitoredNode) => {
    const action = node.cordoned ? 'uncordon' : 'cordon'
    setPending(node.id ?? '')
    setError('')
    setNotice('')
    try {
      const response = await fetch(`/api/admin/nodes/${node.id}/${action}`, { method: 'POST', credentials: 'same-origin' })
      if (!response.ok) throw new Error((await response.text()).trim() || `${action} failed (${response.status})`)
      await load()
    } catch (reason: unknown) {
      setError(reason instanceof Error ? reason.message : `${action} failed`)
    } finally {
      setPending('')
    }
  }

  // Drain returns 202 while evictions continue in the background; the outcome is in the audit log.
  const drain = async (node: MonitoredNode) => {
    setPending(node.id ?? '')
    setError('')
    setNotice('')
    try {
      const response = await fetch(`/api/admin/nodes/${node.id}/drain`, { method: 'POST', credentials: 'same-origin' })
      if (!response.ok) throw new Error((await response.text()).trim() || `drain failed (${response.status})`)
      setNotice(`Drain started for ${node.name}. Evictions continue in the background; refresh to see remaining pods.`)
      await load()
    } catch (reason: unknown) {
      setError(reason instanceof Error ? reason.message : 'drain failed')
    } finally {
      setPending('')
    }
  }

  if (!canRead) return null

  return (
    <section aria-label="Node monitoring">
      <header>
        <h2>Monitoring</h2>
        <button type="button" onClick={() => void load()} disabled={loading}>
          {loading ? 'Refreshing…' : 'Refresh'}
        </button>
      </header>
      {error && <p role="alert">{error}</p>}
      {notice && <p role="status">{notice}</p>}
      {data && !data.clusterAvailable && (
        <p role="status">Cluster state is unavailable: {data.clusterError}. Statuses below are unknown, not healthy.</p>
      )}
      {data && data.nodes.length === 0 && <p>No nodes to monitor.</p>}
      {data && data.nodes.length > 0 && (
        <table>
          <thead>
            <tr>
              <th scope="col">Node</th>
              <th scope="col">Status</th>
              <th scope="col">Reason</th>
              <th scope="col">Role</th>
              <th scope="col">Zone</th>
              <th scope="col">Address</th>
              <th scope="col">Enrollment</th>
              <th scope="col">Kubernetes</th>
              <th scope="col">CPU (allocatable / capacity)</th>
              <th scope="col">Memory (allocatable / capacity)</th>
              <th scope="col">Pods</th>
              <th scope="col">Last check</th>
              {canManage && <th scope="col">Actions</th>}
            </tr>
          </thead>
          <tbody>
            {data.nodes.map((node) => (
              <tr key={`${node.name}-${node.id ?? ''}`}>
                <td>{node.name}</td>
                <td><span data-status={node.status}>{statusLabels[node.status]}</span></td>
                <td>{node.reason}</td>
                <td>{node.role ?? '—'}</td>
                <td>{node.zone || '—'}</td>
                <td>{node.internalAddress || node.externalAddress || '—'}</td>
                <td>{node.enrollmentState}</td>
                <td>{node.kubernetesVersion || '—'}</td>
                <td>{node.cpuAllocatable && node.cpuCapacity ? `${node.cpuAllocatable} / ${node.cpuCapacity}` : '—'}</td>
                <td>{node.memoryAllocatable && node.memoryCapacity ? `${node.memoryAllocatable} / ${node.memoryCapacity}` : '—'}</td>
                <td>{node.podCount}</td>
                <td>{node.lastCheck ? new Date(node.lastCheck).toLocaleString() : '—'}</td>
                {canManage && (
                  <td>
                    {node.id && node.enrollmentState === 'ready' ? (
                      <>
                        <button type="button" onClick={() => void scheduling(node)} disabled={pending !== ''}>
                          {node.cordoned ? 'Uncordon' : 'Cordon'}
                        </button>
                        {node.cordoned && (
                          <button type="button" onClick={() => void drain(node)} disabled={pending !== ''}>
                            Drain
                          </button>
                        )}
                      </>
                    ) : '—'}
                  </td>
                )}
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  )
}
