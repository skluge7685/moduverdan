import { useCallback, useEffect, useState } from 'react'
import Nodes from './Nodes'
import './App.css'

type User = {
  email: string
  name: string
  permissions?: string[] | null
  roles?: string[] | null
}

type MenuItem = {
  id: string
  label: string
  path: string
  permission?: string
  children?: MenuItem[]
}

type InstalledModule = {
  id: string
  version: string
  status: string
  frontendUrl: string
  manifest: {
    metadata: { id: string; name: string; version: string }
    menus: MenuItem[]
  }
}

type Check = {
  id: string
  title: string
  status: 'pass' | 'warn' | 'fail'
  detail: string
}

// What the platform found when it verified a module bundle. A candidateId only
// exists if every check passed; it is what gets approved.
type ModulePreview = {
  candidateId?: string
  report: {
    id: string
    name: string
    version: string
    permissions: string[]
    checks: Check[]
    ok: boolean
  }
}

const checkIcon: Record<Check['status'], string> = { pass: '✓', warn: '!', fail: '✕' }

type Session = {
  user: User
  isAdmin: boolean
}

async function responseError(response: Response) {
  const message = (await response.text()).trim()
  return message || `Request failed (${response.status})`
}

function MenuTree({
  items,
  onSelect,
}: {
  items: MenuItem[]
  onSelect: (path: string) => void
}) {
  return (
    <ul className="menu-list">
      {items.map((item) => (
        <li key={item.id}>
          <button className="menu-link" onClick={() => onSelect(item.path)}>
            {item.label}
          </button>
          {item.children?.length ? (
            <MenuTree items={item.children} onSelect={onSelect} />
          ) : null}
        </li>
      ))}
    </ul>
  )
}

function App() {
  const [appName, setAppName] = useState('Application')
  const [session, setSession] = useState<Session | null>(null)
  const [modules, setModules] = useState<InstalledModule[]>([])
  const [preview, setPreview] = useState<ModulePreview | null>(null)
  const [selected, setSelected] = useState<{ module: InstalledModule; path: string } | null>(null)
  const [activePage, setActivePage] = useState<'overview' | 'admin' | 'nodes'>('overview')
  const [confirmed, setConfirmed] = useState(false)
  const [inspecting, setInspecting] = useState(false)
  const [githubRepository, setGithubRepository] = useState('')
  const [githubTag, setGithubTag] = useState('')
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')

  const loadModules = useCallback(async () => {
    const response = await fetch('/api/modules', { credentials: 'same-origin' })
    if (!response.ok) throw new Error(await responseError(response))
    const body = (await response.json()) as { modules: InstalledModule[] }
    setModules(body.modules)
  }, [])

  // The application's name comes from the platform, so one build serves every application.
  useEffect(() => {
    let active = true
    fetch('/api/app')
      .then(async (response) => {
        if (!response.ok) return
        const body = (await response.json()) as { displayName?: unknown }
        if (active && typeof body.displayName === 'string' && body.displayName) setAppName(body.displayName)
      })
      .catch(() => undefined)
    return () => {
      active = false
    }
  }, [])

  useEffect(() => {
    document.title = appName
  }, [appName])

  useEffect(() => {
    let active = true
    async function initialize() {
      try {
        const response = await fetch('/api/me', { credentials: 'same-origin' })
        if (response.status === 401) {
          if (active) setSession(null)
          return
        }
        if (!response.ok) throw new Error(await responseError(response))
        const identity = (await response.json()) as Session
        if (!active) return
        setSession(identity)
        const modulesResponse = await fetch('/api/modules', { credentials: 'same-origin' })
        if (!modulesResponse.ok) throw new Error(await responseError(modulesResponse))
        const body = (await modulesResponse.json()) as { modules: InstalledModule[] }
        if (active) setModules(body.modules)
      } catch (loadError) {
        if (active) setError(loadError instanceof Error ? loadError.message : 'Unable to load platform')
      } finally {
        if (active) setLoading(false)
      }
    }
    void initialize()
    return () => {
      active = false
    }
  }, [])

  useEffect(() => {
    if (loading || !session?.isAdmin || modules.some((module) => module.id === 'reference')) {
      setPreview(null)
      return
    }
    let active = true
    fetch('/api/admin/modules/preview', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ source: 'reference' }),
    })
      .then(async (response) => {
        if (!response.ok) throw new Error(await responseError(response))
        return (await response.json()) as ModulePreview
      })
      .then((result) => {
        if (active) setPreview(result)
      })
      .catch((loadError: unknown) => {
        if (active) setError(loadError instanceof Error ? loadError.message : 'Unable to inspect module')
      })
    return () => {
      active = false
    }
  }, [loading, modules, session])

  async function inspect(init: RequestInit) {
    setInspecting(true)
    setError('')
    setNotice('')
    try {
      const response = await fetch('/api/admin/modules/preview', { method: 'POST', credentials: 'same-origin', ...init })
      if (!response.ok) throw new Error(await responseError(response))
      setPreview((await response.json()) as ModulePreview)
      setConfirmed(false)
    } catch (inspectError) {
      setError(inspectError instanceof Error ? inspectError.message : 'Unable to inspect module')
    } finally {
      setInspecting(false)
    }
  }

  function inspectRelease() {
    void inspect({
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ source: 'github', repository: githubRepository.trim(), tag: githubTag.trim() }),
    })
  }

  function inspectUpload(file: File | undefined) {
    if (!file) return
    const form = new FormData()
    form.append('bundle', file)
    void inspect({ body: form })
  }

  async function installModule() {
    if (!preview?.candidateId || !confirmed) return
    setBusy(true)
    setError('')
    setNotice('')
    try {
      const response = await fetch('/api/admin/modules/install', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ candidateId: preview.candidateId, approvedPermissions: preview.report.permissions }),
      })
      if (!response.ok) throw new Error(await responseError(response))
      await loadModules()
      setConfirmed(false)
      setPreview(null)
      setNotice(`${preview.report.name} approved. Its installation event is queued for JetStream delivery.`)
    } catch (installError) {
      setError(installError instanceof Error ? installError.message : 'Module installation failed')
    } finally {
      setBusy(false)
    }
  }

  async function logout() {
    setBusy(true)
    try {
      const response = await fetch('/auth/logout', {
        method: 'POST',
        credentials: 'same-origin',
      })
      if (!response.ok) throw new Error(await responseError(response))
      setSession(null)
      setModules([])
      setSelected(null)
      setNotice('')
    } catch (logoutError) {
      setError(logoutError instanceof Error ? logoutError.message : 'Logout failed')
    } finally {
      setBusy(false)
    }
  }

  if (loading) return <main className="center-state">Loading {appName}…</main>
  if (!session) {
    return (
      <main className="login-page">
        <section className="login-card">
          <div className="brand-mark" aria-hidden="true">{appName.slice(0, 1).toUpperCase()}</div>
          <p className="eyebrow">Modular application platform</p>
          <h1>{appName}</h1>
          <p className="muted">Sign in with your organization account to continue.</p>
          {error ? <p className="alert error" role="alert">{error}</p> : null}
          <a className="primary-button login-button" href="/auth/login">Sign in with OIDC</a>
        </section>
      </main>
    )
  }

  const canReadNodes = session.isAdmin || session.user.permissions?.includes('platform.nodes.read') || session.user.roles?.includes('platform.nodes.read')
  const canManageNodes = session.isAdmin || session.user.permissions?.includes('platform.nodes.manage') || session.user.roles?.includes('platform.nodes.manage')

  return (
    <div className="app-shell">
      <aside className="sidebar">
        <a
          className="brand"
          href="/"
          onClick={(event) => { event.preventDefault(); setSelected(null); setActivePage('overview') }}
        >
          <span className="brand-mark" aria-hidden="true">{appName.slice(0, 1).toUpperCase()}</span>
          <span>{appName}</span>
        </a>
        <div className="nav-heading">WORKSPACE</div>
        <button
          className={`menu-link ${activePage === 'overview' && !selected ? 'selected' : ''}`}
          onClick={() => { setSelected(null); setActivePage('overview') }}
        >
          Overview
        </button>
        {modules.filter((module) => module.status === 'installed').map((module) => (
          <section className="module-nav" key={module.id}>
            <div className="nav-heading">{module.manifest.metadata.name}</div>
            <MenuTree
              items={module.manifest.menus}
              onSelect={(path) => { setSelected({ module, path }); setActivePage('overview') }}
            />
          </section>
        ))}
        {session.isAdmin ? (
          <button
            className={`menu-link admin-link ${activePage === 'admin' && !selected ? 'selected' : ''}`}
            onClick={() => { setSelected(null); setActivePage('admin') }}
          >
            Administration
          </button>
        ) : null}
        {canReadNodes || canManageNodes ? (
          <button
            className={`menu-link sub-link ${activePage === 'nodes' && !selected ? 'selected' : ''}`}
            onClick={() => { setSelected(null); setActivePage('nodes') }}
          >
            Nodes
          </button>
        ) : null}
        <div className="sidebar-footer">
          <span className="avatar">{(session.user.name || session.user.email || 'U').slice(0, 1).toUpperCase()}</span>
          <span className="account-name">{session.user.name || session.user.email}</span>
          <button className="icon-button" aria-label="Sign out" onClick={() => void logout()} disabled={busy}>↗</button>
        </div>
      </aside>

      <main className="main-content">
        <header className="topbar">
          <span className="breadcrumb">
            {selected ? selected.module.manifest.metadata.name : activePage === 'admin' ? 'Administration' : activePage === 'nodes' ? <>Administration <span>/</span> Nodes</> : 'Overview'}
          </span>
          <span className="environment-badge"><span /> Platform</span>
        </header>
        <div className={activePage === 'nodes' ? 'page-content page-content-wide' : 'page-content'}>
          {error ? <p className="alert error" role="alert">{error}</p> : null}
          {notice ? <p className="alert success" role="status">{notice}</p> : null}
          {selected ? (
            <section className="module-surface" aria-label={`${selected.module.manifest.metadata.name} module`}>
              <iframe
                title={`${selected.module.manifest.metadata.name} module`}
                src={`${selected.module.frontendUrl.replace(/\/?$/, '/')}${selected.path.replace(/^\//, '')}`}
                sandbox="allow-forms allow-scripts allow-same-origin"
                referrerPolicy="strict-origin"
              />
            </section>
          ) : (
            <>
              <div className="page-heading">
                <div>
                  <p className="eyebrow">PLATFORM</p>
                  <h1>{activePage === 'admin' && session.isAdmin ? 'Administration' : activePage === 'nodes' ? 'Nodes' : 'Your workspace'}</h1>
                  <p className="muted">{activePage === 'nodes' ? 'Join, inspect, and maintain the cluster nodes.' : 'Manage installed modules and access your workspace.'}</p>
                </div>
                {activePage === 'admin' && session.isAdmin ? <span className="role-badge">Administrator</span> : null}
              </div>

              {activePage === 'nodes' ? (
                <Nodes canRead={Boolean(canReadNodes)} canManage={Boolean(canManageNodes)} />
              ) : activePage === 'admin' && session.isAdmin ? (
                <section className="panel" aria-labelledby="modules-title">
                  <div className="panel-heading">
                    <div>
                      <p className="eyebrow">PLATFORM CONTROL</p>
                      <h2 id="modules-title">Module management</h2>
                    </div>
                    <span className="count-badge">{modules.length} installed</span>
                  </div>
                  {modules.length ? (
                    <div className="module-grid">
                      {modules.map((module) => (
                        <article className="module-card" key={module.id}>
                          <div className="module-icon">{module.manifest.metadata.name.slice(0, 1)}</div>
                          <div>
                            <h3>{module.manifest.metadata.name}</h3>
                            <p className="muted">Version {module.version} · {module.status}</p>
                          </div>
                          <span className="status-dot" aria-label={module.status === 'installed' ? 'Installed' : 'Approved'} />
                        </article>
                      ))}
                    </div>
                  ) : (
                    <div className="empty-state">
                      <div className="empty-icon">◇</div>
                      <h3>No modules installed</h3>
                      <p className="muted">Review the reference module bundle below, or check another module, to get started.</p>
                    </div>
                  )}
                  {preview ? (
                    <div className="approval-card">
                      <div className="approval-heading">
                        <div>
                          <p className="eyebrow">VERIFIED BUNDLE</p>
                          <h3>{preview.report.name} <span className="version-pill">v{preview.report.version}</span></h3>
                        </div>
                        {preview.report.ok ? (
                          <span className="signature-badge"><span>✓</span> All required checks passed</span>
                        ) : (
                          <span className="signature-badge failed"><span>✕</span> Verification failed</span>
                        )}
                      </div>
                      <ul className="check-list" aria-label="Verification checks">
                        {preview.report.checks.map((check) => (
                          <li key={check.id} className={`check ${check.status}`}>
                            <span aria-hidden="true">{checkIcon[check.status]}</span>
                            <div>
                              <strong>{check.title}</strong>
                              <p className="muted">{check.detail}</p>
                            </div>
                          </li>
                        ))}
                      </ul>
                      <p className="muted">Requested permissions</p>
                      <ul className="permission-list">
                        {preview.report.permissions.map((permission) => <li key={permission}><code>{permission}</code></li>)}
                      </ul>
                      <label className="approval-confirm">
                        <input
                          type="checkbox"
                          checked={confirmed}
                          disabled={!preview.candidateId}
                          onChange={(event) => setConfirmed(event.target.checked)}
                        />
                        I reviewed and approve these permissions for this module.
                      </label>
                      <button
                        className="primary-button"
                        disabled={!preview.candidateId || !confirmed || busy}
                        onClick={() => void installModule()}
                      >
                        {busy ? 'Installing…' : 'Approve and install'}
                      </button>
                    </div>
                  ) : null}
                  <div className="source-forms">
                    <h3>Check another module</h3>
                    <div className="source-form">
                      <label htmlFor="github-repository">GitHub repository (owner/name)</label>
                      <input id="github-repository" value={githubRepository} onChange={(event) => setGithubRepository(event.target.value)} />
                      <label htmlFor="github-tag">Release tag</label>
                      <input id="github-tag" value={githubTag} onChange={(event) => setGithubTag(event.target.value)} />
                      <button
                        className="primary-button"
                        disabled={inspecting || !githubRepository.trim() || !githubTag.trim()}
                        onClick={inspectRelease}
                      >
                        {inspecting ? 'Checking…' : 'Check release'}
                      </button>
                    </div>
                    <div className="source-form">
                      <label htmlFor="bundle-file">Module bundle (.tar.gz)</label>
                      <input
                        id="bundle-file"
                        type="file"
                        accept=".tar.gz,.tgz,application/gzip"
                        disabled={inspecting}
                        onChange={(event) => inspectUpload(event.target.files?.[0])}
                      />
                    </div>
                  </div>
                </section>
              ) : (
                <section className="panel">
                  <div className="empty-state">
                    <h2>Welcome back, {session.user.name || 'there'}.</h2>
                    <p className="muted">Your administrator-managed modules appear in the navigation.</p>
                  </div>
                </section>
              )}
            </>
          )}
        </div>
      </main>
    </div>
  )
}

export default App
