import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'

type MonitoredNode = {
  id?: string
  name: string
  role?: string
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
  pods?: MonitoredPod[]
  conditions?: MonitoredCondition[]
  cordoned: boolean
  cpuUsage?: string
  memoryUsage?: string
  events?: MonitoredEvent[]
  dataServices?: MonitoredDataService[]
}

type MonitoredCondition = {
  type: string
  status: string
  reason?: string
  message?: string
  lastTransitionTime?: string
}

type MonitoredEvent = {
  type: string
  reason: string
  message: string
  count: number
  lastSeen: string
}

type MonitoredDataService = {
  name: string
  pod?: string
  role: string
}

type NodeHistory = {
  enrollments: Enrollment[]
  preflight: { checks: { id: string; status: string; detail: string }[] } | null
}

type DrainJob = {
  state: 'running' | 'completed' | 'failed'
  startedAt: string
  finishedAt?: string
}

type MonitoredPod = {
  namespace: string
  name: string
  phase: string
  reason?: string
  ready: string
  restarts: number
  createdAt: string
}

type MonitoringResponse = {
  clusterAvailable: boolean
  clusterError: string
  metricsError?: string
  eventsError?: string
  servers?: number
  nodes: MonitoredNode[]
}

type Preflight = {
  report: { checks: { id: string; status: 'pass' | 'warn' | 'fail'; detail: string }[] }
  approvalReady: boolean
  blockedReason: string
}

type Enrollment = {
  id: string
  nodeId: string
  state: string
  step: string
  reason: string
}

type StepState = 'pending' | 'running' | 'done' | 'skipped' | 'failed'
type StepId = 'register' | 'hostKey' | 'preflight' | 'approve' | 'enroll'
type JoinStep = { id: StepId; label: string; state: StepState; detail: string }

const initialSteps: JoinStep[] = [
  { id: 'register', label: 'Register node', state: 'pending', detail: '' },
  { id: 'hostKey', label: 'Trust host key', state: 'pending', detail: '' },
  { id: 'preflight', label: 'Read-only preflight', state: 'pending', detail: '' },
  { id: 'approve', label: 'Approve', state: 'pending', detail: '' },
  { id: 'enroll', label: 'Join cluster', state: 'pending', detail: '' },
]

const statusLabels: Record<MonitoredNode['status'], string> = {
  ok: 'OK',
  degraded: 'Degraded',
  down: 'Down',
  unknown: 'Unknown',
}

const stepLabels: Record<StepState, string> = {
  pending: 'Waiting',
  running: 'Running',
  done: 'Done',
  skipped: 'Skipped',
  failed: 'Failed',
}

const stepIcons: Record<StepState, string> = {
  pending: '○',
  running: '…',
  done: '✓',
  skipped: '–',
  failed: '✕',
}

const checkIcons: Record<Preflight['report']['checks'][number]['status'], string> = {
  pass: '✓',
  warn: '!',
  fail: '✕',
}

const checkLabels: Record<Preflight['report']['checks'][number]['status'], string> = {
  pass: 'Passed',
  warn: 'Warning',
  fail: 'Failed',
}

const finalEnrollmentStates = ['ready', 'failed']
// States in which a row can be joined: cluster-only (unregistered) or registered, approved or failed.
const joinableStates = ['unregistered', 'registered', 'approved', 'failed']
const enrollmentPollMs = 3000
const enrollmentPollLimit = 200
const preflightTimeoutMs = 70_000

function errorMessage(reason: unknown, fallback: string) {
  return reason instanceof Error ? reason.message : fallback
}

function sleep(ms: number) {
  return new Promise((resolve) => window.setTimeout(resolve, ms))
}

async function send(url: string, options: { method?: string; body?: unknown; timeoutMs?: number } = {}) {
  const response = await fetch(url, {
    method: options.method ?? 'POST',
    credentials: 'same-origin',
    headers: options.body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: options.body === undefined ? undefined : JSON.stringify(options.body),
    signal: options.timeoutMs ? AbortSignal.timeout(options.timeoutMs) : undefined,
  })
  if (!response.ok) throw new Error((await response.text()).trim() || `Request failed (${response.status})`)
  return response
}

function Modal({ title, wide = false, onClose, children }: { title: string; wide?: boolean; onClose: () => void; children: ReactNode }) {
  useEffect(() => {
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', closeOnEscape)
    return () => window.removeEventListener('keydown', closeOnEscape)
  }, [onClose])

  return (
    <div className="modal-backdrop">
      <section className={wide ? 'modal modal-wide' : 'modal'} role="dialog" aria-modal="true" aria-labelledby="modal-title">
        <div className="modal-heading">
          <h3 id="modal-title">{title}</h3>
          <button type="button" className="icon-button" aria-label="Close" onClick={onClose}>×</button>
        </div>
        {children}
      </section>
    </div>
  )
}

export default function Nodes({ canRead, canManage }: { canRead: boolean; canManage: boolean }) {
  const [data, setData] = useState<MonitoringResponse | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [pending, setPending] = useState('')
  const [joinOpen, setJoinOpen] = useState(false)
  const [joinName, setJoinName] = useState('')
  const [joinAddress, setJoinAddress] = useState('')
  const [joinRole, setJoinRole] = useState<'agent' | 'server'>('agent')
  const [joinUser, setJoinUser] = useState('root')
  const [joinAuthType, setJoinAuthType] = useState<'password' | 'privateKey'>('password')
  const [joinCredential, setJoinCredential] = useState('')
  const [joinSteps, setJoinSteps] = useState<JoinStep[]>(initialSteps)
  const [joinRunning, setJoinRunning] = useState(false)
  const [joinError, setJoinError] = useState('')
  const [removeTarget, setRemoveTarget] = useState<MonitoredNode | null>(null)
  const [podsNodeName, setPodsNodeName] = useState<string | null>(null)
  const [detailsNodeName, setDetailsNodeName] = useState<string | null>(null)
  const [drainJobs, setDrainJobs] = useState<Record<string, DrainJob>>({})
  const podsNode = data?.nodes.find((node) => node.name === podsNodeName) ?? null
  const detailsNode = data?.nodes.find((node) => node.name === detailsNodeName) ?? null
  const detailsNodeId = detailsNode?.id
  const [nodeHistory, setNodeHistory] = useState<NodeHistory | null>(null)
  const [historyError, setHistoryError] = useState('')
  const [removeConfirm, setRemoveConfirm] = useState('')
  const [removeUser, setRemoveUser] = useState('root')
  const [removeAuthType, setRemoveAuthType] = useState<'password' | 'privateKey'>('password')
  const [removeCredential, setRemoveCredential] = useState('')
  const [removeRunning, setRemoveRunning] = useState(false)
  const [removeError, setRemoveError] = useState('')
  const [preflightReport, setPreflightReport] = useState<Preflight | null>(null)
  const unmounted = useRef(false)

  useEffect(() => {
    unmounted.current = false
    return () => { unmounted.current = true }
  }, [])

  useEffect(() => {
    setNodeHistory(null)
    setHistoryError('')
    if (!detailsNodeId) return
    const controller = new AbortController()
    fetch(`/api/admin/nodes/${detailsNodeId}/history`, { credentials: 'same-origin', signal: controller.signal })
      .then(async (response) => {
        if (!response.ok) throw new Error(`History request failed (${response.status})`)
        return (await response.json()) as NodeHistory
      })
      .then((history) => setNodeHistory(history))
      .catch((error: unknown) => {
        if (!controller.signal.aborted) setHistoryError(error instanceof Error ? error.message : 'History unavailable')
      })
    return () => controller.abort()
  }, [detailsNodeId])

  const load = useCallback(async (signal?: AbortSignal) => {
    setLoading(true)
    try {
      const response = await fetch('/api/admin/monitoring/nodes', { credentials: 'same-origin', signal })
      if (!response.ok) throw new Error((await response.text()).trim() || `Node status unavailable (${response.status})`)
      const body = (await response.json()) as MonitoringResponse
      if (signal?.aborted) return
      setData(body)
      setError('')
      const cordoned = body.nodes.filter((node): node is MonitoredNode & { id: string } => node.cordoned && Boolean(node.id))
      const jobs = await Promise.all(cordoned.map(async (node) => {
        try {
          const drain = await fetch(`/api/admin/nodes/${node.id}/drain`, { credentials: 'same-origin', signal })
          return drain.ok ? [node.id, (await drain.json()) as DrainJob] as const : null
        } catch {
          return null
        }
      }))
      if (signal?.aborted) return
      setDrainJobs(Object.fromEntries(jobs.filter((entry): entry is readonly [string, DrainJob] => entry !== null)))
    } catch (reason: unknown) {
      if (signal?.aborted) return
      setError(errorMessage(reason, 'Node status unavailable'))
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

  // A removal runs in the background; keep refreshing until no row is decommissioning.
  const removalRunning = data?.nodes.some((node) => node.enrollmentState === 'decommissioning') ?? false
  useEffect(() => {
    if (!canRead || !removalRunning) return
    const timer = window.setInterval(() => { void load() }, 3000)
    return () => window.clearInterval(timer)
  }, [canRead, removalRunning, load])

  const resume = async (node: MonitoredNode) => {
    if (!node.id) return
    setPending(node.id)
    setError('')
    setNotice('')
    try {
      await send(`/api/admin/nodes/${node.id}/uncordon`)
      await load()
    } catch (reason: unknown) {
      setError(errorMessage(reason, 'resume failed'))
    } finally {
      setPending('')
    }
  }

  // Pause cordons the node and then drains it. Drain returns 202 while evictions continue in the background.
  const pause = async (node: MonitoredNode) => {
    if (!node.id) return
    setPending(node.id)
    setError('')
    setNotice('')
    try {
      if (!node.cordoned) await send(`/api/admin/nodes/${node.id}/cordon`)
      await send(`/api/admin/nodes/${node.id}/drain`)
      setNotice(`${node.name} is paused. Evictions continue in the background; refresh to see remaining pods.`)
      await load()
    } catch (reason: unknown) {
      setError(errorMessage(reason, 'pause failed'))
    } finally {
      setPending('')
    }
  }

  // Drain returns 202 while evictions continue in the background; the outcome is in the audit log.
  const drain = async (node: MonitoredNode) => {
    if (!node.id) return
    setPending(node.id)
    setError('')
    setNotice('')
    try {
      await send(`/api/admin/nodes/${node.id}/drain`)
      setNotice(`Drain started for ${node.name}. Evictions continue in the background; refresh to see remaining pods.`)
      await load()
    } catch (reason: unknown) {
      setError(errorMessage(reason, 'drain failed'))
    } finally {
      setPending('')
    }
  }

  const openRemove = (node: MonitoredNode) => {
    setRemoveTarget(node)
    setRemoveConfirm('')
    setRemoveCredential('')
    setRemoveError('')
  }

  const closeRemove = () => {
    if (removeRunning) return
    setRemoveTarget(null)
    setRemoveCredential('')
  }

  // The removal runs in the background. The node is deleted from the cluster and its host is cleaned.
  const runRemove = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!removeTarget?.id) return
    const target = removeTarget
    setRemoveRunning(true)
    setRemoveError('')
    try {
      await send(`/api/admin/nodes/${target.id}/decommission`, {
        body: { user: removeUser, authType: removeAuthType, credential: removeCredential },
      })
      setRemoveTarget(null)
      setNotice(`Removal started for ${target.name}. The node is drained, its K3s files are deleted, and its registration is removed. The row shows progress until it finishes.`)
      await load()
    } catch (reason: unknown) {
      setRemoveError(errorMessage(reason, 'removal failed'))
    } finally {
      setRemoveCredential('')
      setRemoveRunning(false)
    }
  }

  const updateStep = (id: StepId, patch: Partial<Pick<JoinStep, 'state' | 'detail'>>) => {
    setJoinSteps((previous) => previous.map((step) => (step.id === id ? { ...step, ...patch } : step)))
  }

  // Opening from a row prefills the node; an existing registration skips the register step in runJoin.
  function openJoin(node?: MonitoredNode) {
    setError('')
    setNotice('')
    setJoinError('')
    setJoinCredential('')
    setJoinSteps(initialSteps)
    setPreflightReport(null)
    setJoinName(node?.name ?? '')
    setJoinAddress(node?.internalAddress ?? '')
    setJoinRole(node?.role === 'server' ? 'server' : 'agent')
    setJoinOpen(true)
  }

  function closeJoin() {
    if (joinRunning) return
    setJoinCredential('')
    setJoinOpen(false)
  }

  // The SSH credential is held only in this function's scope: it is sent to preflight and enroll, then dropped.
  // The observed host key is trusted automatically and its fingerprint is recorded in the audit trail.
  async function runJoin(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const name = joinName.trim()
    const address = joinAddress.trim()
    const user = joinUser.trim()
    const authType = joinAuthType
    const role = joinRole
    const secret = joinCredential
    setJoinCredential('')
    setJoinRunning(true)
    setJoinError('')
    setJoinSteps(initialSteps)
    setPreflightReport(null)
    setNotice('')
    let stage: StepId = 'register'
    try {
      const existing = data?.nodes.find((node) => node.id !== undefined && node.name === name)
      if (existing?.enrollmentState === 'ready') throw new Error(`${name} is already joined to the cluster.`)
      if (existing?.role && existing.role !== role) {
        throw new Error(`${name} is registered as ${existing.role}. Choose ${existing.role} to join it, or use a different name.`)
      }
      let nodeId = existing?.id ?? ''
      let state = existing?.enrollmentState ?? ''
      if (nodeId) {
        updateStep('register', { state: 'skipped', detail: `Already registered (${state})` })
      } else {
        updateStep('register', { state: 'running' })
        const created = (await (await send('/api/admin/nodes', {
          body: { name, internalAddress: address, sshPort: 22, role, labels: {} },
        })).json()) as { id: string }
        nodeId = created.id
        state = 'registered'
        updateStep('register', { state: 'done', detail: address })
      }

      stage = 'hostKey'
      updateStep('hostKey', { state: 'running' })
      const observed = (await (await send(`/api/admin/nodes/${nodeId}/observe-host-key`, { body: { address: 'internal' } })).json()) as { fingerprint: string }
      await send(`/api/admin/nodes/${nodeId}/confirm-host-key`, { body: { address: 'internal', fingerprint: observed.fingerprint } })
      updateStep('hostKey', { state: 'done', detail: observed.fingerprint })

      stage = 'preflight'
      updateStep('preflight', { state: 'running' })
      const preflight = (await (await send(`/api/admin/nodes/${nodeId}/preflight`, {
        body: { address: 'internal', user, authType, credential: secret },
        timeoutMs: preflightTimeoutMs,
      })).json()) as Preflight
      setPreflightReport(preflight)
      if (!preflight.approvalReady) throw new Error(`Approval blocked: ${preflight.blockedReason}`)
      updateStep('preflight', { state: 'done' })

      stage = 'approve'
      if (state === 'approved' || state === 'failed') {
        updateStep('approve', { state: 'skipped', detail: `Already ${state}` })
      } else {
        updateStep('approve', { state: 'running' })
        await send(`/api/admin/nodes/${nodeId}/approve`, { body: {} })
        state = 'approved'
        updateStep('approve', { state: 'done' })
      }

      stage = 'enroll'
      updateStep('enroll', { state: 'running' })
      let enrollment = (await (await send(`/api/admin/nodes/${nodeId}/enroll`, {
        body: { address: 'internal', user, authType, credential: secret },
      })).json()) as Enrollment
      for (let attempt = 0; !finalEnrollmentStates.includes(enrollment.state) && attempt < enrollmentPollLimit; attempt++) {
        await sleep(enrollmentPollMs)
        if (unmounted.current) return
        enrollment = (await (await send(`/api/admin/nodes/${nodeId}/enrollment`, { method: 'GET' })).json()) as Enrollment
        updateStep('enroll', { detail: enrollment.step })
      }
      if (enrollment.state !== 'ready') throw new Error(enrollment.reason || `Join ended in state ${enrollment.state}`)
      updateStep('enroll', { state: 'done', detail: 'Ready' })
      setNotice(`${name} joined the cluster.`)
    } catch (reason: unknown) {
      const message = errorMessage(reason, 'Join failed')
      updateStep(stage, { state: 'failed', detail: message })
      setJoinError(message)
    } finally {
      setJoinRunning(false)
      if (!unmounted.current) void load()
    }
  }

  const joinStarted = joinSteps.some((step) => step.state !== 'pending')

  return (
    <section className="panel" aria-labelledby="nodes-title">
      <div className="panel-heading">
        <div>
          <p className="eyebrow">ADMINISTRATION</p>
          <h2 id="nodes-title">Nodes</h2>
        </div>
        {canManage ? (
          <button type="button" className="primary-button" disabled={pending !== '' || joinRunning} onClick={() => openJoin()}>
            Join
          </button>
        ) : null}
      </div>
      <div className="panel-body">
        {error ? <p className="alert error" role="alert">{error}</p> : null}
        {notice ? <p className="alert success" role="status">{notice}</p> : null}
        {!canRead ? <p className="muted">Node status requires read permission.</p> : null}
        {canRead && data && !data.clusterAvailable ? (
          <p role="status">Cluster state is unavailable: {data.clusterError}. Statuses below are unknown, not healthy.</p>
        ) : null}
        {canRead && loading && !data ? <p className="muted">Loading nodes…</p> : null}
        {canRead && data && data.nodes.length === 0 ? <p className="muted">No nodes yet. Use Join to add one.</p> : null}
        {canRead && data && data.nodes.length > 0 ? (
          <>
          <p className="muted nodes-version">Moduverdan {import.meta.env.VITE_APP_VERSION || 'dev'}</p>
          <div className="table-wrap">
            <table className="data-table" aria-label="Cluster nodes">
              <thead>
                <tr>
                  <th scope="col">Node</th>
                  <th scope="col">Status</th>
                  <th scope="col">Reason</th>
                  <th scope="col">Role</th>
                  <th scope="col">Address</th>
                  <th scope="col">Enrollment</th>
                  <th scope="col">Kubernetes</th>
                  <th scope="col">CPU (allocatable / capacity)</th>
                  <th scope="col">Memory (allocatable / capacity)</th>
                  <th scope="col">Pods</th>
                  <th scope="col">Last check</th>
                  {canManage ? <th scope="col">Actions</th> : null}
                </tr>
              </thead>
              <tbody>
                {data.nodes.map((node) => (
                  <tr key={`${node.name}-${node.id ?? ''}`}>
                    <td>
                      <strong>{node.name}</strong>{' '}
                      <button type="button" className="link-button" onClick={() => setDetailsNodeName(node.name)}>Details</button>
                      {(pending !== '' && pending === node.id) || node.enrollmentState === 'decommissioning' ? (
                        <span
                          className="row-spinner"
                          role="status"
                          aria-label={node.enrollmentState === 'decommissioning' ? 'Removing node' : 'Working on node'}
                        />
                      ) : null}
                    </td>
                    <td><span data-status={node.status}>{statusLabels[node.status]}</span></td>
                    <td>{node.reason}</td>
                    <td>{node.role ?? '—'}</td>
                    <td>{node.internalAddress || node.externalAddress || '—'}</td>
                    <td><span className={`state-badge ${node.enrollmentState}`}>{node.enrollmentState}</span>{node.id && node.cordoned && drainJobs[node.id] ? <span className={`state-badge ${drainJobs[node.id].state}`}> drain {drainJobs[node.id].state}</span> : null}</td>
                    <td>{node.kubernetesVersion || '—'}</td>
                    <td>{node.cpuAllocatable && node.cpuCapacity ? `${node.cpuAllocatable} / ${node.cpuCapacity}` : '—'}</td>
                    <td>{node.memoryAllocatable && node.memoryCapacity ? `${node.memoryAllocatable} / ${node.memoryCapacity}` : '—'}</td>
                    <td>
                      {node.podCount > 0 ? (
                        <button type="button" onClick={() => setPodsNodeName(node.name)}>
                          {node.podCount}
                        </button>
                      ) : (
                        node.podCount
                      )}
                    </td>
                    <td>{node.lastCheck ? new Date(node.lastCheck).toLocaleString() : '—'}</td>
                    {canManage ? (
                      <td>
                        {node.id && (node.enrollmentState === 'ready' || node.enrollmentState === 'failed' || node.enrollmentState === 'decommissioning') ? (
                          <div className="row-actions">
                            {node.enrollmentState === 'ready' && node.cordoned ? (
                              <>
                                <button type="button" disabled={pending !== '' || joinRunning} onClick={() => void resume(node)}>Resume</button>
                                <button type="button" disabled={pending !== '' || joinRunning} onClick={() => void drain(node)}>Drain</button>
                              </>
                            ) : node.enrollmentState === 'ready' ? (
                              <button type="button" disabled={pending !== '' || joinRunning} onClick={() => void pause(node)}>Pause</button>
                            ) : null}
                            <button type="button" className="danger" disabled={pending !== '' || joinRunning} onClick={() => openRemove(node)}>Remove</button>
                          </div>
                        ) : node.enrollmentState === 'unregistered' && node.role === 'server' ? (
                          <span className="muted" title="Control-plane node bootstrapped outside the node manager">Not managed</span>
                        ) : joinableStates.includes(node.enrollmentState) ? (
                          <button type="button" disabled={pending !== '' || joinRunning} onClick={() => openJoin(node)}>Join</button>
                        ) : '—'}
                      </td>
                    ) : null}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          </>
        ) : null}
      </div>
      {detailsNode ? (
        <Modal title={`Details of ${detailsNode.name}`} wide onClose={() => setDetailsNodeName(null)}>
          <h4>Metrics</h4>
          {data?.metricsError ? <p className="alert error" role="alert">{data.metricsError}</p> : null}
          <div className="table-wrap">
            <table className="data-table" aria-label={`Metrics of ${detailsNode.name}`}>
              <thead>
                <tr>
                  <th scope="col">Resource</th>
                  <th scope="col">Usage</th>
                  <th scope="col">Allocatable</th>
                </tr>
              </thead>
              <tbody>
                <tr>
                  <td>CPU</td>
                  <td>{detailsNode.cpuUsage || '—'}</td>
                  <td>{detailsNode.cpuAllocatable || '—'}</td>
                </tr>
                <tr>
                  <td>Memory</td>
                  <td>{detailsNode.memoryUsage || '—'}</td>
                  <td>{detailsNode.memoryAllocatable || '—'}</td>
                </tr>
              </tbody>
            </table>
          </div>
          <h4>Data services</h4>
          <div className="table-wrap">
            <table className="data-table" aria-label={`Data services on ${detailsNode.name}`}>
              <thead>
                <tr>
                  <th scope="col">Service</th>
                  <th scope="col">Pod</th>
                  <th scope="col">Role</th>
                </tr>
              </thead>
              <tbody>
                {(detailsNode.dataServices ?? []).length === 0 ? (
                  <tr><td colSpan={3}>No data services on this node.</td></tr>
                ) : (detailsNode.dataServices ?? []).map((service) => (
                  <tr key={`${service.name}-${service.pod ?? ''}`}>
                    <td>{service.name}</td>
                    <td>{service.pod || '—'}</td>
                    <td>{service.role}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <h4>Events</h4>
          {data?.eventsError ? <p className="alert error" role="alert">{data.eventsError}</p> : null}
          <div className="table-wrap">
            <table className="data-table" aria-label={`Events of ${detailsNode.name}`}>
              <thead>
                <tr>
                  <th scope="col">Type</th>
                  <th scope="col">Reason</th>
                  <th scope="col">Message</th>
                  <th scope="col">Count</th>
                  <th scope="col">Last seen</th>
                </tr>
              </thead>
              <tbody>
                {(detailsNode.events ?? []).length === 0 ? (
                  <tr><td colSpan={5}>No recent events.</td></tr>
                ) : (detailsNode.events ?? []).map((event) => (
                  <tr key={`${event.reason}-${event.lastSeen}`}>
                    <td>{event.type}</td>
                    <td>{event.reason}</td>
                    <td>{event.message}</td>
                    <td>{event.count}</td>
                    <td>{new Date(event.lastSeen).toLocaleString()}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <h4>Conditions</h4>
          <div className="table-wrap">
            <table className="data-table" aria-label={`Conditions of ${detailsNode.name}`}>
              <thead>
                <tr>
                  <th scope="col">Type</th>
                  <th scope="col">Status</th>
                  <th scope="col">Reason</th>
                  <th scope="col">Message</th>
                  <th scope="col">Last transition</th>
                </tr>
              </thead>
              <tbody>
                {(detailsNode.conditions ?? []).map((condition) => (
                  <tr key={condition.type}>
                    <td>{condition.type}</td>
                    <td>{condition.status}</td>
                    <td>{condition.reason || '—'}</td>
                    <td>{condition.message || '—'}</td>
                    <td>{condition.lastTransitionTime ? new Date(condition.lastTransitionTime).toLocaleString() : '—'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <h4>Enrollments</h4>
          {historyError ? <p className="alert error" role="alert">{historyError}</p> : null}
          {nodeHistory && !historyError ? (
            <div className="table-wrap">
              <table className="data-table" aria-label={`Enrollments of ${detailsNode.name}`}>
                <thead>
                  <tr>
                    <th scope="col">State</th>
                    <th scope="col">Step</th>
                    <th scope="col">Reason</th>
                  </tr>
                </thead>
                <tbody>
                  {nodeHistory.enrollments.length === 0 ? (
                    <tr><td colSpan={3}>No enrollment runs recorded.</td></tr>
                  ) : nodeHistory.enrollments.map((enrollment) => (
                    <tr key={enrollment.id}>
                      <td>{enrollment.state}</td>
                      <td>{enrollment.step || '—'}</td>
                      <td>{enrollment.reason || '—'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
          <h4>Last preflight</h4>
          {nodeHistory && !historyError ? (
            nodeHistory.preflight ? (
              <div className="table-wrap">
                <table className="data-table" aria-label={`Preflight of ${detailsNode.name}`}>
                  <thead>
                    <tr>
                      <th scope="col">Check</th>
                      <th scope="col">Status</th>
                      <th scope="col">Detail</th>
                    </tr>
                  </thead>
                  <tbody>
                    {nodeHistory.preflight.checks.map((check) => (
                      <tr key={check.id}>
                        <td>{check.id}</td>
                        <td>{check.status}</td>
                        <td>{check.detail || '—'}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : <p>No preflight report recorded.</p>
          ) : null}
        </Modal>
      ) : null}
      {podsNode ? (
        <Modal title={`Pods on ${podsNode.name}`} wide onClose={() => setPodsNodeName(null)}>
          <div className="table-wrap">
            <table className="data-table" aria-label={`Pods on ${podsNode.name}`}>
              <thead>
                <tr>
                  <th scope="col">Namespace</th>
                  <th scope="col">Pod</th>
                  <th scope="col">Status</th>
                  <th scope="col">Ready</th>
                  <th scope="col">Restarts</th>
                  <th scope="col">Created</th>
                </tr>
              </thead>
              <tbody>
                {(podsNode.pods ?? []).map((pod) => (
                  <tr key={`${pod.namespace}/${pod.name}`}>
                    <td>{pod.namespace}</td>
                    <td>{pod.name}</td>
                    <td>{pod.reason || pod.phase}</td>
                    <td>{pod.ready}</td>
                    <td>{pod.restarts}</td>
                    <td>{new Date(pod.createdAt).toLocaleString()}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Modal>
      ) : null}
      {canManage && joinOpen ? (
        <Modal title="Join node" wide onClose={closeJoin}>
          <form className="dialog-form" onSubmit={(event) => void runJoin(event)}>
            <p className="dialog-intro">
              Registers the node, trusts its SSH host key, runs a read-only check, and joins it to the cluster.
              The SSH credential is used for this run only and is not stored.
            </p>
            <fieldset disabled={joinRunning} className="dialog-section">
              <legend>Node</legend>
              <div className="form-grid">
                <div className="form-field">
                  <label htmlFor="join-name">Name</label>
                  <input id="join-name" required autoComplete="off" value={joinName} onChange={(event) => setJoinName(event.target.value)} />
                </div>
                <div className="form-field">
                  <label htmlFor="join-address">Address (SSH port 22)</label>
                  <input id="join-address" required autoComplete="off" value={joinAddress} onChange={(event) => setJoinAddress(event.target.value)} />
                </div>
              </div>
              <fieldset className="role-options" aria-label="Role">
                <legend>Role</legend>
                <label className={joinRole === 'agent' ? 'role-option selected' : 'role-option'}>
                  <input type="radio" name="join-role" value="agent" checked={joinRole === 'agent'} onChange={() => setJoinRole('agent')} />
                  <span><strong>Agent</strong><small>Runs workloads only.</small></span>
                </label>
                <label className={joinRole === 'server' ? 'role-option selected' : 'role-option'}>
                  <input type="radio" name="join-role" value="server" checked={joinRole === 'server'} onChange={() => setJoinRole('server')} />
                  <span><strong>Server</strong><small>Control plane. Internal network only.</small></span>
                </label>
              </fieldset>
              {joinRole === 'server' && data?.servers !== undefined && (data.servers + 1) % 2 === 0 ? (
                <p className="alert warning" role="note">
                  This makes {data.servers + 1} servers. An even count adds no fault tolerance; use 3 or 5.
                </p>
              ) : null}
            </fieldset>
            <fieldset disabled={joinRunning} className="dialog-section">
              <legend>SSH access (one-time)</legend>
              <div className="form-grid">
                <div className="form-field">
                  <label htmlFor="join-user">SSH user</label>
                  <input id="join-user" required autoComplete="off" value={joinUser} onChange={(event) => setJoinUser(event.target.value)} />
                </div>
                <div className="form-field">
                  <label htmlFor="join-auth">Authentication</label>
                  <select id="join-auth" value={joinAuthType} onChange={(event) => setJoinAuthType(event.target.value === 'privateKey' ? 'privateKey' : 'password')}>
                    <option value="password">Password</option>
                    <option value="privateKey">Unencrypted private key</option>
                  </select>
                </div>
              </div>
              <div className="form-field">
                <label htmlFor="join-credential">One-time SSH credential</label>
                {joinAuthType === 'privateKey'
                  ? <textarea id="join-credential" required autoComplete="off" value={joinCredential} onChange={(event) => setJoinCredential(event.target.value)} />
                  : <input id="join-credential" required type="password" autoComplete="new-password" value={joinCredential} onChange={(event) => setJoinCredential(event.target.value)} />}
              </div>
            </fieldset>
            {joinStarted ? (
              <ol aria-label="Join progress" className="join-steps">
                {joinSteps.map((step, index) => (
                  <li key={step.id} data-step={step.id} data-state={step.state}>
                    <span className="step-icon" aria-hidden="true">
                      {step.state === 'pending' ? index + 1 : stepIcons[step.state]}
                    </span>
                    <div className="step-text">
                      <strong>{step.label}: {stepLabels[step.state]}</strong>
                      {step.detail ? <p>{step.detail}</p> : null}
                    </div>
                  </li>
                ))}
              </ol>
            ) : null}
            {preflightReport ? (
              <section className="preflight" aria-label="Preflight checks">
                <header className="preflight-heading">
                  <strong>Read-only checks</strong>
                  <span>{preflightReport.report.checks.filter((check) => check.status === 'pass').length} of {preflightReport.report.checks.length} passed</span>
                </header>
                <ul className="preflight-checks">
                  {preflightReport.report.checks.map((check) => (
                    <li key={check.id} className={`check ${check.status}`} data-status={check.status}>
                      <span className="check-icon" aria-hidden="true">{checkIcons[check.status]}</span>
                      <div className="check-text">
                        <strong>{check.id}</strong>
                        <p>{check.detail}</p>
                      </div>
                      <span className={`check-badge ${check.status}`}>{checkLabels[check.status]}</span>
                    </li>
                  ))}
                </ul>
              </section>
            ) : null}
            {joinError ? <p className="alert error" role="alert">{joinError}</p> : null}
            <div className="dialog-actions">
              <button type="button" disabled={joinRunning} onClick={closeJoin}>Close</button>
              <button type="submit" className="primary-button" disabled={joinRunning}>{joinRunning ? 'Joining…' : 'Join node'}</button>
            </div>
          </form>
        </Modal>
      ) : null}
      {removeTarget ? (
        <Modal title="Remove node" onClose={closeRemove}>
          <form className="dialog-form" onSubmit={(event) => void runRemove(event)}>
            <p className="dialog-intro">
              Removes <strong>{removeTarget.name}</strong> from the cluster. The node is drained first, K3s and all
              Moduverdan files are deleted from the host, and the Node object is removed. This cannot be undone.
              The SSH credential is used for this run only and is not stored.
            </p>
            <fieldset disabled={removeRunning} className="dialog-section">
              <legend>Confirm</legend>
              <div className="form-field">
                <label htmlFor="remove-confirm">Type <strong>{removeTarget.name}</strong> to confirm</label>
                <input id="remove-confirm" required autoComplete="off" value={removeConfirm} onChange={(event) => setRemoveConfirm(event.target.value)} />
              </div>
            </fieldset>
            <fieldset disabled={removeRunning} className="dialog-section">
              <legend>SSH access (one-time)</legend>
              <div className="form-grid">
                <div className="form-field">
                  <label htmlFor="remove-user">SSH user</label>
                  <input id="remove-user" required autoComplete="off" value={removeUser} onChange={(event) => setRemoveUser(event.target.value)} />
                </div>
                <div className="form-field">
                  <label htmlFor="remove-auth">Authentication</label>
                  <select id="remove-auth" value={removeAuthType} onChange={(event) => setRemoveAuthType(event.target.value === 'privateKey' ? 'privateKey' : 'password')}>
                    <option value="password">Password</option>
                    <option value="privateKey">Unencrypted private key</option>
                  </select>
                </div>
              </div>
              <div className="form-field">
                <label htmlFor="remove-credential">One-time SSH credential</label>
                {removeAuthType === 'privateKey'
                  ? <textarea id="remove-credential" required autoComplete="off" value={removeCredential} onChange={(event) => setRemoveCredential(event.target.value)} />
                  : <input id="remove-credential" required type="password" autoComplete="new-password" value={removeCredential} onChange={(event) => setRemoveCredential(event.target.value)} />}
              </div>
            </fieldset>
            {removeError ? <p className="alert error" role="alert">{removeError}</p> : null}
            <div className="dialog-actions">
              <button type="button" disabled={removeRunning} onClick={closeRemove}>Cancel</button>
              <button type="submit" className="danger-button" disabled={removeRunning || removeConfirm !== removeTarget.name}>
                {removeRunning ? 'Removing…' : 'Remove node'}
              </button>
            </div>
          </form>
        </Modal>
      ) : null}
    </section>
  )
}
