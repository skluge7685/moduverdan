import { useCallback, useEffect, useState, type FormEvent } from 'react'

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

type PreflightResult = {
  node: string
  report: { checks: { id: string; status: 'pass' | 'warn' | 'fail'; detail: string }[] }
  approvalReady: boolean
  blockedReason: string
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
  const [preflightTarget, setPreflightTarget] = useState<MonitoredNode | null>(null)
  const [sshUser, setSshUser] = useState('')
  const [authType, setAuthType] = useState<'password' | 'privateKey'>('password')
  const [credential, setCredential] = useState('')
  const [preflight, setPreflight] = useState<PreflightResult | null>(null)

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

  const choosePreflight = (node: MonitoredNode) => {
    setPreflightTarget(node)
    setCredential('')
    setPreflight(null)
    setError('')
    setNotice('')
  }

  // The credential is sent once and never stored. The server seals it for this run only.
  const runPreflight = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const node = preflightTarget
    if (!node?.id) return
    const secret = credential
    setCredential('')
    setPending(node.id)
    setError('')
    setNotice('')
    setPreflight(null)
    try {
      const response = await fetch(`/api/admin/nodes/${node.id}/preflight`, {
        method: 'POST',
        credentials: 'same-origin',
        signal: AbortSignal.timeout(70_000),
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ address: 'internal', user: sshUser.trim(), authType, credential: secret }),
      })
      if (!response.ok) throw new Error((await response.text()).trim() || `Preflight failed (${response.status})`)
      setPreflight({ node: node.name, ...(await response.json()) as Omit<PreflightResult, 'node'> })
      setPreflightTarget(null)
      await load()
    } catch (reason: unknown) {
      setError(reason instanceof Error ? reason.message : 'Preflight failed')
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
                    {node.id ? (
                      <>
                        <button type="button" onClick={() => choosePreflight(node)} disabled={pending !== ''}>
                          Preflight
                        </button>
                        {node.enrollmentState === 'ready' && (
                          <>
                            {' '}<button type="button" onClick={() => void scheduling(node)} disabled={pending !== ''}>
                              {node.cordoned ? 'Uncordon' : 'Cordon'}
                            </button>
                            {node.cordoned && (
                              <>
                                {' '}<button type="button" onClick={() => void drain(node)} disabled={pending !== ''}>
                                  Drain
                                </button>
                              </>
                            )}
                          </>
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
      {preflightTarget && (
        <form className="source-form" onSubmit={(event) => void runPreflight(event)}>
          <h3>Preflight {preflightTarget.name} (internal address)</h3>
          <p className="muted">
            Runs a read-only check. The SSH credential is used once and not stored. The host key must already be confirmed; use Administration &gt; Nodes if the check reports it is missing.
          </p>
          <label htmlFor="monitor-ssh-user">SSH user</label>
          <input id="monitor-ssh-user" required autoComplete="off" value={sshUser} onChange={(event) => setSshUser(event.target.value)} />
          <label htmlFor="monitor-ssh-auth">Authentication</label>
          <select id="monitor-ssh-auth" value={authType} onChange={(event) => setAuthType(event.target.value === 'privateKey' ? 'privateKey' : 'password')}>
            <option value="password">Password</option>
            <option value="privateKey">Unencrypted private key</option>
          </select>
          <label htmlFor="monitor-ssh-credential">One-time SSH credential</label>
          {authType === 'privateKey'
            ? <textarea id="monitor-ssh-credential" required autoComplete="off" value={credential} onChange={(event) => setCredential(event.target.value)} />
            : <input id="monitor-ssh-credential" required type="password" autoComplete="new-password" value={credential} onChange={(event) => setCredential(event.target.value)} />}
          <button type="submit" disabled={pending !== ''}>{pending !== '' ? 'Checking…' : 'Run read-only preflight'}</button>
          {' '}<button type="button" disabled={pending !== ''} onClick={() => { setCredential(''); setPreflightTarget(null) }}>Cancel</button>
        </form>
      )}
      {preflight && (
        <section aria-label="Preflight report">
          <h3>Preflight report for {preflight.node}</h3>
          <p>{preflight.approvalReady ? 'Required checks passed.' : `Approval blocked: ${preflight.blockedReason}`}</p>
          <ul>
            {preflight.report.checks.map((check) => (
              <li key={check.id} data-status={check.status}>
                <strong>{check.id}: {check.status}</strong> {check.detail}
              </li>
            ))}
          </ul>
        </section>
      )}
    </section>
  )
}
