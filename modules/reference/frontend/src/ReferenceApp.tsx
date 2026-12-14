import { type FormEvent, useCallback, useEffect, useState } from 'react'

type Message = {
  id: number
  body: string
  createdBy: string
  createdAt: string
}

declare global {
  interface Window {
    __MODULE_CONFIG__?: { apiUrl?: string; loginUrl?: string }
  }
}

// Container deployments inject /config.js at start; Vite development falls back to the gateway and
// shell on the host the page was opened on (localhost, or the VM's address).
const runtimeConfig = window.__MODULE_CONFIG__ ?? {}
const apiURL = runtimeConfig.apiUrl || (import.meta.env.DEV ? `http://${window.location.hostname}:8080` : '')
const shellLoginURL = runtimeConfig.loginUrl || (
  import.meta.env.DEV ? `http://${window.location.hostname}:5173/auth/login` : ''
)

async function requestError(response: Response) {
  const message = (await response.text()).trim()
  return message || `Request failed (${response.status})`
}

export default function ReferenceApp() {
  const [messages, setMessages] = useState<Message[]>([])
  const [body, setBody] = useState('')
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')

  const loadMessages = useCallback(async () => {
    const response = await fetch(`${apiURL}/api/reference/messages`, { credentials: 'include' })
    if (!response.ok) throw new Error(await requestError(response))
    const result = (await response.json()) as { messages: Message[] }
    setMessages(result.messages)
  }, [])

  useEffect(() => {
    if (!apiURL || !shellLoginURL) return
    let active = true
    loadMessages()
      .catch((loadError: unknown) => {
        if (active) setError(loadError instanceof Error ? loadError.message : 'Unable to load messages')
      })
      .finally(() => {
        if (active) setLoading(false)
      })
    return () => {
      active = false
    }
  }, [loadMessages])

  if (!apiURL || !shellLoginURL) {
    return <main className="module-page" role="alert">Module runtime configuration is missing.</main>
  }

  async function addMessage(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const trimmed = body.trim()
    if (!trimmed || trimmed.length > 500) {
      setError('Enter a message between 1 and 500 characters.')
      return
    }
    setSaving(true)
    setError('')
    try {
      const response = await fetch(`${apiURL}/api/reference/messages`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ body: trimmed }),
      })
      if (!response.ok) throw new Error(await requestError(response))
      const created = (await response.json()) as Message
      setMessages((current) => [created, ...current])
      setBody('')
    } catch (saveError) {
      setError(saveError instanceof Error ? saveError.message : 'Unable to save message')
    } finally {
      setSaving(false)
    }
  }

  return (
    <main className="module-page">
      <header className="module-header">
        <div className="module-mark" aria-hidden="true">R</div>
        <div>
          <p className="overline">REFERENCE MODULE</p>
          <h1>Shared notes</h1>
          <p className="intro">A small persisted module surface, isolated from the platform shell.</p>
        </div>
      </header>

      {error ? (
        <section className="module-alert" role="alert">
          <p>{error}</p>
          {error.includes('authentication') || error.includes('permission') ? (
            <a href={shellLoginURL} target="_top">Return to sign in</a>
          ) : null}
        </section>
      ) : null}

      <section className="note-panel" aria-labelledby="notes-heading">
        <div className="panel-title">
          <div>
            <p className="overline">MODULE DATA</p>
            <h2 id="notes-heading">Notes</h2>
          </div>
          <span className="note-count">{messages.length} saved</span>
        </div>

        <form className="note-form" onSubmit={(event) => void addMessage(event)}>
          <label htmlFor="note-body">Add a note</label>
          <div className="input-row">
            <input
              id="note-body"
              maxLength={500}
              value={body}
              onChange={(event) => setBody(event.target.value)}
              placeholder="Share something with your team…"
            />
            <button type="submit" disabled={saving || !body.trim()}>
              {saving ? 'Saving…' : 'Save note'}
            </button>
          </div>
          <span className="helper-text">Up to 500 characters</span>
        </form>

        <div className="note-list" aria-live="polite">
          {loading ? <p className="empty-copy">Loading notes…</p> : null}
          {!loading && messages.length === 0 ? (
            <p className="empty-copy">No notes yet. Add the first one above.</p>
          ) : null}
          {messages.map((message) => (
            <article className="note-item" key={message.id}>
              <span className="note-avatar">{message.createdBy.slice(0, 1).toUpperCase()}</span>
              <div>
                <p>{message.body}</p>
                <span>{message.createdBy} · {new Date(message.createdAt).toLocaleString()}</span>
              </div>
            </article>
          ))}
        </div>
      </section>
      <footer className="module-footer">Data is stored by the reference module backend.</footer>
    </main>
  )
}
