import { useCallback, useEffect, useState, type FormEvent } from 'react'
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

  return (
    <section className="panel" aria-labelledby="nodes-title">
      <div className="panel-heading">
        <div>
          <p className="eyebrow">PLATFORM CONTROL</p>
          <h2 id="nodes-title">Nodes</h2>
        </div>
      </div>
      <p className="muted">Registration stores metadata only. Hosts are not checked, installed, or joined yet.</p>
      {error ? <p className="alert error" role="alert">{error}</p> : null}
      {notice ? <p className="alert success" role="status">{notice}</p> : null}
      {!canRead ? <p className="muted">Node inventory requires read permission.</p> : nodes.length ? (
        <ul aria-label="Registered nodes">
          {nodes.map((node) => (
            <li key={node.id}>
              <strong>{node.name}</strong> — {node.internalAddress}:{node.sshPort} · {node.role} · {node.zone} · {node.state}
              {node.externalAddress ? ` · ${node.externalAddress}` : ''}
              {canManage ? (
                <>
                  {' '}<button type="button" disabled={busy} onClick={() => void observe(node, 'internal')}>Observe {node.name} internal host key</button>
                  {' '}<button type="button" disabled={busy} onClick={() => chooseConfirmation(node, 'internal')}>Confirm {node.name} internal host key</button>
                  {' '}<button type="button" disabled={busy} onClick={() => choosePreflight(node, 'internal')}>Preflight {node.name} internal address</button>
                  {node.externalAddress ? <button type="button" disabled={busy} onClick={() => void observe(node, 'external')}>Observe {node.name} external host key</button> : null}
                  {node.externalAddress ? <button type="button" disabled={busy} onClick={() => chooseConfirmation(node, 'external')}>Confirm {node.name} external host key</button> : null}
                  {node.externalAddress ? <button type="button" disabled={busy} onClick={() => choosePreflight(node, 'external')}>Preflight {node.name} external address</button> : null}
                  {node.state === 'approved' || node.state === 'failed' ? <button type="button" disabled={busy} onClick={() => chooseEnrollment(node)}>Enroll {node.name}</button> : null}
                </>
              ) : null}
            </li>
          ))}
        </ul>
      ) : <p className="muted">No registered nodes.</p>}
      {enrollment ? (
        <p role="status">
          Enrollment of {nodes.find((node) => node.id === enrollment.nodeId)?.name ?? enrollment.nodeId}: <strong>{enrollment.state}</strong>
          {enrollment.step ? ` (${enrollment.step})` : ''}
          {enrollment.reason ? ` — ${enrollment.reason}` : ''}
        </p>
      ) : null}
      {enrollTarget ? (
        <form className="source-form" onSubmit={(event) => void startEnrollment(event)}>
          <h3>Enroll {enrollTarget.name} into the cluster</h3>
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
          <button type="submit" className="primary-button" disabled={busy}>{busy ? 'Starting…' : 'Start enrollment'}</button>
          <button type="button" disabled={busy} onClick={() => { setEnrollCredential(''); setEnrollTarget(null) }}>Cancel</button>
        </form>
      ) : null}
      {fingerprint ? (
        <p role="status">
          Observed {fingerprint.address} host key for {fingerprint.node}: <code>{fingerprint.value}</code>.
          Verify it independently on the host; observation alone does not establish trust.
        </p>
      ) : null}
      {confirmTarget ? (
        <form className="source-form" onSubmit={(event) => void confirmHostKey(event)}>
          <h3>Confirm {confirmTarget.node.name} {confirmTarget.address} host key</h3>
          <p className="muted">Enter the fingerprint obtained independently from the host or a trusted channel.</p>
          <label htmlFor="confirmed-fingerprint">Independently verified SHA256 fingerprint</label>
          <input id="confirmed-fingerprint" required value={confirmedFingerprint} onChange={(event) => setConfirmedFingerprint(event.target.value)} />
          <label>
            <input type="checkbox" checked={independentlyVerified} onChange={(event) => setIndependentlyVerified(event.target.checked)} />
            I verified this fingerprint independently.
          </label>
          <button type="submit" className="primary-button" disabled={busy || !independentlyVerified}>Confirm host key</button>
          <button type="button" onClick={() => setConfirmTarget(null)} disabled={busy}>Cancel</button>
        </form>
      ) : null}
      {preflightTarget ? (
        <form className="source-form" onSubmit={(event) => void runPreflight(event)}>
          <h3>Preflight {preflightTarget.node.name} {preflightTarget.address} address</h3>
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
          <button type="submit" className="primary-button" disabled={busy}>{busy ? 'Checking…' : 'Run read-only preflight'}</button>
          <button type="button" disabled={busy} onClick={() => { setCredential(''); setPreflightTarget(null) }}>Cancel</button>
        </form>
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
      {canManage ? (
        <form className="source-form" onSubmit={(event) => void register(event)}>
          <h3>Register node metadata</h3>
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
          <button className="primary-button" disabled={busy} type="submit">{busy ? 'Registering…' : 'Register metadata'}</button>
        </form>
      ) : null}
      <NodeMonitoring canRead={canRead} canManage={canManage} />
    </section>
  )
}
