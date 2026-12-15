import { useCallback, useEffect, useState, type FormEvent, type ReactNode } from 'react'
import NodeMonitoring from './NodeMonitoring'

type Node = {
  id: string
  name: string
  internalAddress: string
  externalAddress?: string
  sshPort: number
  role: 'agent' | 'server'
  zone: string
  state: string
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
  startedAt: string
  updatedAt: string
}

const finalEnrollmentStates = ['ready', 'failed']

function Modal({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  useEffect(() => {
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', closeOnEscape)
    return () => window.removeEventListener('keydown', closeOnEscape)
  }, [onClose])

  return (
    <div className="modal-backdrop">
      <section className="modal" role="dialog" aria-modal="true" aria-labelledby="modal-title">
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
  const [nodes, setNodes] = useState<Node[]>([])
  const [cursor, setCursor] = useState('')
  const [name, setName] = useState('')
  const [address, setAddress] = useState('')
  const [externalAddress, setExternalAddress] = useState('')
  const [port, setPort] = useState('22')
  const [zone, setZone] = useState('')
  const [role, setRole] = useState<'agent' | 'server'>('agent')
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [fingerprint, setFingerprint] = useState<{ node: string; address: string; value: string } | null>(null)
  const [confirmTarget, setConfirmTarget] = useState<{ node: Node; address: 'internal' | 'external' } | null>(null)
  const [confirmedFingerprint, setConfirmedFingerprint] = useState('')
  const [independentlyVerified, setIndependentlyVerified] = useState(false)
  const [preflightTarget, setPreflightTarget] = useState<{ node: Node; address: 'internal' | 'external' } | null>(null)
  const [sshUser, setSshUser] = useState('')
  const [authType, setAuthType] = useState<'password' | 'privateKey'>('password')
  const [credential, setCredential] = useState('')
  const [preflight, setPreflight] = useState<Preflight | null>(null)
  const [busy, setBusy] = useState(false)
  const [enrollTarget, setEnrollTarget] = useState<Node | null>(null)
  const [enrollUser, setEnrollUser] = useState('root')
  const [enrollAuthType, setEnrollAuthType] = useState<'password' | 'privateKey'>('password')
  const [enrollCredential, setEnrollCredential] = useState('')
  const [enrollment, setEnrollment] = useState<Enrollment | null>(null)
  const [joinOpen, setJoinOpen] = useState(false)

  const enrollmentId = enrollment?.id
  const enrollmentNodeId = enrollment?.nodeId
  const enrollmentActive = enrollment !== null && !finalEnrollmentStates.includes(enrollment.state)
  const load = useCallback(async (after = '', signal?: AbortSignal) => {
    const query = after ? `?after=${encodeURIComponent(after)}` : ''
    const response = await fetch(`/api/admin/nodes${query}`, { credentials: 'same-origin', signal })
    if (!response.ok) throw new Error((await response.text()).trim() || `Node inventory unavailable (${response.status})`)
    const data = (await response.json()) as { nodes: Node[]; nextCursor: string }
    if (signal?.aborted) return
    setNodes((previous) => after ? [...previous, ...data.nodes] : data.nodes)
    setCursor(data.nextCursor)
  }, [])

  useEffect(() => {
    if (!canRead) return
    const controller = new AbortController()
    load('', controller.signal).catch((reason: unknown) => {
      if (!controller.signal.aborted) setError(reason instanceof Error ? reason.message : 'Node inventory unavailable')
    })
    return () => { controller.abort() }
  }, [canRead, load])

  useEffect(() => {
    if (!enrollmentActive || !enrollmentId || !enrollmentNodeId) return
    const controller = new AbortController()
    const timer = window.setInterval(() => {
      fetch(`/api/admin/nodes/${enrollmentNodeId}/enrollment`, { credentials: 'same-origin', signal: controller.signal })
        .then(async (response) => {
          if (!response.ok) throw new Error((await response.text()).trim() || `Enrollment status unavailable (${response.status})`)
          const next = (await response.json()) as Enrollment
          setEnrollment(next)
          if (finalEnrollmentStates.includes(next.state)) await load()
        })
        .catch((reason: unknown) => {
          if (!controller.signal.aborted) setError(reason instanceof Error ? reason.message : 'Enrollment status unavailable')
        })
    }, 3000)
    return () => {
      controller.abort()
      window.clearInterval(timer)
    }
  }, [enrollmentActive, enrollmentId, enrollmentNodeId, load])

  async function register(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    setBusy(true)
    setError('')
    setNotice('')
    try {
      const response = await fetch('/api/admin/nodes', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: name.trim(), internalAddress: address.trim(), externalAddress: externalAddress.trim(),
          sshPort: Number(port), zone: zone.trim(), role, labels: {},
        }),
      })
      if (!response.ok) throw new Error((await response.text()).trim() || `Registration failed (${response.status})`)
      setName('')
      setAddress('')
      setExternalAddress('')
      setZone('')
      setJoinOpen(false)
      if (canRead) await load()
      setNotice('Node metadata registered. The host has not been joined.')
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'Registration failed')
    } finally {
      setBusy(false)
    }
  }

  async function startEnrollment(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!enrollTarget) return
    setBusy(true)
    setError('')
    setNotice('')
    const secret = enrollCredential
    setEnrollCredential('')
    try {
      const response = await fetch(`/api/admin/nodes/${enrollTarget.id}/enroll`, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ address: 'internal', user: enrollUser.trim(), authType: enrollAuthType, credential: secret }),
      })
      if (!response.ok) throw new Error((await response.text()).trim() || `Enrollment failed to start (${response.status})`)
      setEnrollment((await response.json()) as Enrollment)
      setEnrollTarget(null)
      setNotice(`Enrollment started for ${enrollTarget.name}.`)
      await load()
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'Enrollment failed to start')
    } finally {
      setBusy(false)
    }
  }

  function chooseEnrollment(node: Node) {
    setEnrollTarget(node)
    setEnrollCredential('')
    setPreflightTarget(null)
    setConfirmTarget(null)
    setError('')
    setNotice('')
  }

  async function more() {
    setBusy(true)
    setError('')
    try {
      await load(cursor)
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'Node inventory unavailable')
    } finally {
      setBusy(false)
    }
  }

  async function observe(node: Node, address: 'internal' | 'external') {
    setBusy(true)
    setError('')
    setFingerprint(null)
    try {
      const response = await fetch(`/api/admin/nodes/${node.id}/observe-host-key`, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ address }),
      })
      if (!response.ok) throw new Error((await response.text()).trim() || `Host-key observation failed (${response.status})`)
      const result = (await response.json()) as { fingerprint: string }
      setFingerprint({ node: node.name, address, value: result.fingerprint })
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'Host-key observation failed')
    } finally {
      setBusy(false)
    }
  }

  async function confirmHostKey(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!confirmTarget || !independentlyVerified) return
    setBusy(true)
    setError('')
    setNotice('')
    try {
      const response = await fetch(`/api/admin/nodes/${confirmTarget.node.id}/confirm-host-key`, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ address: confirmTarget.address, fingerprint: confirmedFingerprint.trim() }),
      })
      if (!response.ok) throw new Error((await response.text()).trim() || `Host-key confirmation failed (${response.status})`)
      setNotice(`Host key confirmed for ${confirmTarget.node.name}. The host has not been joined.`)
      setConfirmTarget(null)
      setConfirmedFingerprint('')
      setIndependentlyVerified(false)
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'Host-key confirmation failed')
    } finally {
      setBusy(false)
    }
  }

  function chooseConfirmation(node: Node, address: 'internal' | 'external') {
    setConfirmTarget({ node, address })
    setPreflightTarget(null)
    setCredential('')
    setConfirmedFingerprint('')
    setIndependentlyVerified(false)
    setError('')
    setNotice('')
  }

  async function runPreflight(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!preflightTarget) return
    setBusy(true)
    setError('')
    setNotice('')
    setPreflight(null)
    const secret = credential
    setCredential('')
    try {
      const response = await fetch(`/api/admin/nodes/${preflightTarget.node.id}/preflight`, {
        method: 'POST',
        credentials: 'same-origin',
        signal: AbortSignal.timeout(70_000),
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ address: preflightTarget.address, user: sshUser.trim(), authType, credential: secret }),
      })
      if (!response.ok) throw new Error((await response.text()).trim() || `Preflight failed (${response.status})`)
      setPreflight((await response.json()) as Preflight)
      setPreflightTarget(null)
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'Preflight failed')
    } finally {
      setBusy(false)
    }
  }

  function choosePreflight(node: Node, address: 'internal' | 'external') {
    setPreflightTarget({ node, address })
    setConfirmTarget(null)
    setCredential('')
    setPreflight(null)
    setError('')
    setNotice('')
  }

  function closeEnroll() {
    setEnrollCredential('')
    setEnrollTarget(null)
  }

  function closeConfirm() {
    setConfirmTarget(null)
    setConfirmedFingerprint('')
    setIndependentlyVerified(false)
  }

  function closePreflight() {
    setCredential('')
    setPreflightTarget(null)
  }

  function closeJoin() {
    setJoinOpen(false)
  }

  const dialogOpen = joinOpen || enrollTarget !== null || confirmTarget !== null || preflightTarget !== null
  const alerts = (
    <>
      {error ? <p className="alert error" role="alert">{error}</p> : null}
      {notice ? <p className="alert success" role="status">{notice}</p> : null}
    </>
  )

  return (
    <section className="panel" aria-labelledby="nodes-title">
      <div className="panel-heading">
        <div>
          <p className="eyebrow">ADMINISTRATION</p>
          <h2 id="nodes-title">Node inventory</h2>
        </div>
        {canManage ? (
          <button type="button" className="primary-button" disabled={busy} onClick={() => { setError(''); setNotice(''); setJoinOpen(true) }}>
            Join node
          </button>
        ) : null}
      </div>
      <div className="panel-body">
        <p className="muted">Registration stores metadata only. Hosts are not checked, installed, or joined yet.</p>
        {dialogOpen ? null : alerts}
        {!canRead ? <p className="muted">Node inventory requires read permission.</p> : nodes.length ? (
          <div className="table-wrap">
            <table className="data-table" aria-label="Registered nodes">
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col">Internal address</th>
                  <th scope="col">External address</th>
                  <th scope="col">Role</th>
                  <th scope="col">Zone</th>
                  <th scope="col">State</th>
                  {canManage ? <th scope="col">Actions</th> : null}
                </tr>
              </thead>
              <tbody>
                {nodes.map((node) => (
                  <tr key={node.id}>
                    <td><strong>{node.name}</strong></td>
                    <td><code>{node.internalAddress}:{node.sshPort}</code></td>
                    <td>{node.externalAddress || '—'}</td>
                    <td>{node.role}</td>
                    <td>{node.zone}</td>
                    <td><span className={`state-badge ${node.state}`}>{node.state}</span></td>
                    {canManage ? (
                      <td>
                        <div className="row-actions">
                          <button type="button" disabled={busy} aria-label={`Observe ${node.name} internal host key`} onClick={() => void observe(node, 'internal')}>Observe</button>
                          <button type="button" disabled={busy} aria-label={`Confirm ${node.name} internal host key`} onClick={() => chooseConfirmation(node, 'internal')}>Confirm</button>
                          <button type="button" disabled={busy} aria-label={`Preflight ${node.name} internal address`} onClick={() => choosePreflight(node, 'internal')}>Preflight</button>
                          {node.externalAddress ? <button type="button" disabled={busy} aria-label={`Observe ${node.name} external host key`} onClick={() => void observe(node, 'external')}>Observe ext.</button> : null}
                          {node.externalAddress ? <button type="button" disabled={busy} aria-label={`Confirm ${node.name} external host key`} onClick={() => chooseConfirmation(node, 'external')}>Confirm ext.</button> : null}
                          {node.externalAddress ? <button type="button" disabled={busy} aria-label={`Preflight ${node.name} external address`} onClick={() => choosePreflight(node, 'external')}>Preflight ext.</button> : null}
                          {node.state === 'approved' || node.state === 'failed' ? <button type="button" className="primary-button" disabled={busy} aria-label={`Enroll ${node.name}`} onClick={() => chooseEnrollment(node)}>Enroll</button> : null}
                        </div>
                      </td>
                    ) : null}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : <p className="muted">No registered nodes.</p>}
        {enrollment ? (
          <p role="status">
            Enrollment of {nodes.find((node) => node.id === enrollment.nodeId)?.name ?? enrollment.nodeId}: <strong>{enrollment.state}</strong>
            {enrollment.step ? ` (${enrollment.step})` : ''}
            {enrollment.reason ? ` — ${enrollment.reason}` : ''}
          </p>
        ) : null}
      {enrollTarget ? (
        <Modal title={`Enroll ${enrollTarget.name} into the cluster`} onClose={closeEnroll}>
          <form className="dialog-form" onSubmit={(event) => void startEnrollment(event)}>
            <p className="muted">The node is checked, joined as an agent, and then cordoned until its canary checks pass. Credentials are used once and not stored.</p>
            <label htmlFor="enroll-user">SSH user</label>
            <input id="enroll-user" required autoComplete="off" value={enrollUser} onChange={(event) => setEnrollUser(event.target.value)} />
            <label htmlFor="enroll-auth">Authentication</label>
            <select id="enroll-auth" value={enrollAuthType} onChange={(event) => setEnrollAuthType(event.target.value === 'privateKey' ? 'privateKey' : 'password')}>
              <option value="password">Password</option>
              <option value="privateKey">Unencrypted private key</option>
            </select>
            <label htmlFor="enroll-credential">One-time SSH credential</label>
            {enrollAuthType === 'privateKey'
              ? <textarea id="enroll-credential" required autoComplete="off" value={enrollCredential} onChange={(event) => setEnrollCredential(event.target.value)} />
              : <input id="enroll-credential" required type="password" autoComplete="new-password" value={enrollCredential} onChange={(event) => setEnrollCredential(event.target.value)} />}
            <div className="dialog-actions">
              <button type="button" disabled={busy} onClick={closeEnroll}>Cancel</button>
              <button type="submit" className="primary-button" disabled={busy}>{busy ? 'Starting…' : 'Start enrollment'}</button>
            </div>
          </form>
          {alerts}
        </Modal>
      ) : null}
      {fingerprint ? (
        <p role="status">
          Observed {fingerprint.address} host key for {fingerprint.node}: <code>{fingerprint.value}</code>.
          Verify it independently on the host; observation alone does not establish trust.
        </p>
      ) : null}
      {confirmTarget ? (
        <Modal title={`Confirm ${confirmTarget.node.name} ${confirmTarget.address} host key`} onClose={closeConfirm}>
          <form className="dialog-form" onSubmit={(event) => void confirmHostKey(event)}>
            <p className="muted">Enter the fingerprint obtained independently from the host or a trusted channel.</p>
            <label htmlFor="confirmed-fingerprint">Independently verified SHA256 fingerprint</label>
            <input id="confirmed-fingerprint" required value={confirmedFingerprint} onChange={(event) => setConfirmedFingerprint(event.target.value)} />
            <label className="checkbox-label">
              <input type="checkbox" checked={independentlyVerified} onChange={(event) => setIndependentlyVerified(event.target.checked)} />
              I verified this fingerprint independently.
            </label>
            <div className="dialog-actions">
              <button type="button" onClick={closeConfirm} disabled={busy}>Cancel</button>
              <button type="submit" className="primary-button" disabled={busy || !independentlyVerified}>Confirm host key</button>
            </div>
          </form>
          {alerts}
        </Modal>
      ) : null}
      {preflightTarget ? (
        <Modal title={`Preflight ${preflightTarget.node.name} ${preflightTarget.address} address`} onClose={closePreflight}>
          <form className="dialog-form" onSubmit={(event) => void runPreflight(event)}>
            <p className="muted">Confirm the host key independently first. Credentials are used only for this check.</p>
            <label htmlFor="ssh-user">SSH user</label>
            <input id="ssh-user" required autoComplete="off" value={sshUser} onChange={(event) => setSshUser(event.target.value)} />
            <label htmlFor="ssh-auth">Authentication</label>
            <select id="ssh-auth" value={authType} onChange={(event) => setAuthType(event.target.value === 'privateKey' ? 'privateKey' : 'password')}>
              <option value="password">Password</option>
              <option value="privateKey">Unencrypted private key</option>
            </select>
            <label htmlFor="ssh-credential">One-time SSH credential</label>
            {authType === 'privateKey'
              ? <textarea id="ssh-credential" required autoComplete="off" value={credential} onChange={(event) => setCredential(event.target.value)} />
              : <input id="ssh-credential" required type="password" autoComplete="new-password" value={credential} onChange={(event) => setCredential(event.target.value)} />}
            <div className="dialog-actions">
              <button type="button" disabled={busy} onClick={closePreflight}>Cancel</button>
              <button type="submit" className="primary-button" disabled={busy}>{busy ? 'Checking…' : 'Run read-only preflight'}</button>
            </div>
          </form>
          {alerts}
        </Modal>
      ) : null}
      {preflight ? (
        <section aria-label="Preflight report">
          <h3>Preflight report</h3>
          <p>{preflight.approvalReady ? 'Required checks passed.' : `Approval blocked: ${preflight.blockedReason}`}</p>
          <ul className="check-list">
            {preflight.report.checks.map((check) => (
              <li className={`check ${check.status}`} key={check.id}>
                <strong>{check.id}: {check.status}</strong> {check.detail}
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      {cursor ? <button type="button" disabled={busy} onClick={() => void more()}>Load more</button> : null}
      </div>
      {canManage && joinOpen ? (
        <Modal title="Join node" onClose={closeJoin}>
          <form className="dialog-form" onSubmit={(event) => void register(event)}>
            <p className="muted">Registers the node's metadata only. Run enrollment afterwards to join the host.</p>
            <label htmlFor="node-name">Name</label>
            <input id="node-name" required value={name} onChange={(event) => setName(event.target.value)} />
            <label htmlFor="node-address">Internal address</label>
            <input id="node-address" required value={address} onChange={(event) => setAddress(event.target.value)} />
            <label htmlFor="node-external">External address (optional)</label>
            <input id="node-external" value={externalAddress} onChange={(event) => setExternalAddress(event.target.value)} />
            <label htmlFor="node-port">SSH port</label>
            <input id="node-port" type="number" min="1" max="65535" required value={port} onChange={(event) => setPort(event.target.value)} />
            <label htmlFor="node-zone">Zone</label>
            <input id="node-zone" required value={zone} onChange={(event) => setZone(event.target.value)} />
            <label htmlFor="node-role">Role</label>
            <select id="node-role" value={role} onChange={(event) => setRole(event.target.value === 'server' ? 'server' : 'agent')}>
              <option value="agent">Agent</option>
              <option value="server">Server (not available for joining)</option>
            </select>
            <div className="dialog-actions">
              <button type="button" disabled={busy} onClick={closeJoin}>Cancel</button>
              <button className="primary-button" disabled={busy} type="submit">{busy ? 'Registering…' : 'Register metadata'}</button>
            </div>
          </form>
          {alerts}
        </Modal>
      ) : null}
      <NodeMonitoring canRead={canRead} canManage={canManage} />
    </section>
  )
}
