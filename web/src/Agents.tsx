import { useCallback, useEffect, useRef, useState } from 'react'
import {
  createAgentToken,
  deleteAgent,
  deleteAgentToken,
  fetchAgents,
  fetchAgentTokens,
  updateAgent,
  type AgentInfo,
  type AgentToken,
  type NewAgentToken,
} from './api'
import { ConfirmButton, StatusDot, useAction, useFormError, useCopy, useParkedFocus, ErrorText } from './shared'
import { agentCannotMeasureNote, agentQuietNote, relativeTime } from './util'

const TTL_OPTIONS: { seconds: number; label: string }[] = [
  { seconds: 900, label: '15 minutes' },
  { seconds: 3600, label: '1 hour' },
  { seconds: 14400, label: '4 hours' },
  { seconds: 86400, label: '24 hours' },
]

export default function Agents({
  readOnly = false,
  externalURL,
}: {
  readOnly?: boolean
  /** Where agents should be told to connect, when that is not where this page
   *  was loaded from — a reverse proxy in front, most often. */
  externalURL?: string
}) {
  const [agents, setAgents] = useState<AgentInfo[]>([])
  const [tokens, setTokens] = useState<AgentToken[]>([])
  const [adding, setAdding] = useState(false)
  // The form replaces the button that opened it; give focus back when it closes.
  const addButton = useRef<HTMLButtonElement>(null)
  const wasAdding = useRef(false)
  useEffect(() => {
    if (wasAdding.current && !adding) addButton.current?.focus()
    wasAdding.current = adding
  }, [adding])
  // Holds the plaintext token right after minting. Nothing else — not even a
  // reload — can bring it back once it is dismissed.
  const [minted, setMinted] = useState<NewAgentToken | null>(null)

  const load = useCallback(async () => {
    const [a, t] = await Promise.all([fetchAgents(), fetchAgentTokens()])
    setAgents(a)
    setTokens(t)
  }, [])
  const { error, busy, run, attempt } = useAction(load)

  const agentName = (id: number | undefined) => {
    if (id === undefined) return undefined
    return agents.find((a) => a.id === id)?.name
  }

  return (
    <>
      <h1 className="visually-hidden">Agents</h1>
      {error && <ErrorText>{error}</ErrorText>}

      <section className="card section-card">
        <div className="section-card-head">
          <h2 className="section-card-title">Agents</h2>
        </div>
        <p className="hint">
          Each agent measures from its own vantage point: the place in the network where it
          runs. The measurements of each agent are a series of their own. When two vantage
          points disagree, that difference is the finding, so they are never averaged. The local
          prober is this master itself; it cannot be renamed, disabled or removed.
        </p>
        {agents.length === 0 ? (
          <p className="hint">No agents.</p>
        ) : (
          <table className="alerts">
            <caption className="visually-hidden">Agents</caption>
            <thead className="visually-hidden">
              <tr>
                <th scope="col">Agent</th>
                <th scope="col">Last seen</th>
                <th scope="col">Version</th>
                <th scope="col">Status</th>
                <th scope="col">Actions</th>
              </tr>
            </thead>
            <tbody>
              {agents.map((a) => (
                <AgentRow
                  key={a.id}
                  agent={a}
                  readOnly={readOnly}
                  busy={busy}
                  onRename={(name) => run(() => updateAgent(a.id, { name }), `Agent renamed to ${name}`)}
                  onToggle={() => run(() => updateAgent(a.id, { enabled: !a.enabled }), `Agent ${a.name} ${a.enabled ? 'disabled' : 'enabled'}`)}
                  onRemove={() => run(() => deleteAgent(a.id), `Agent ${a.name} deleted`)}
                />
              ))}
            </tbody>
          </table>
        )}

        {!readOnly &&
          (adding ? (
            <AddAgentForm
              busy={busy}
              onCancel={() => setAdding(false)}
              onSubmit={async (name, ttlS) => {
                const err = await attempt(async () => setMinted(await createAgentToken(name, ttlS)), `Token ${name} created`)
                if (!err) setAdding(false)
                return err
              }}
            />
          ) : (
            <div className="pill-row">
              <button ref={addButton} className="pill accent" disabled={busy} onClick={() => setAdding(true)}>
                Add an agent…
              </button>
            </div>
          ))}

        {minted && (
        <TokenReveal
          token={minted}
          externalURL={externalURL}
          onDismiss={() => {
            // The panel goes, and its button with it. When "Add an agent…" is
            // not there to take the focus (its form is open), TokenReveal
            // parks it.
            setMinted(null)
            addButton.current?.focus()
          }}
        />
      )}
      </section>

      <section className="card section-card">
        <div className="section-card-head">
          <h2 className="section-card-title">Enrolment tokens</h2>
        </div>
        <p className="hint">
          A token is single-use: an agent spends it on its first connection. Unspent tokens expire
          on their own; spent and expired ones are kept here as a record.
        </p>
        {tokens.length === 0 ? (
          <p className="hint">No tokens.</p>
        ) : (
          <table className="alerts">
            <caption className="visually-hidden">Enrolment tokens</caption>
            <thead className="visually-hidden">
              <tr>
                <th scope="col">Token</th>
                <th scope="col">Details</th>
                <th scope="col">Status</th>
                <th scope="col">Actions</th>
              </tr>
            </thead>
            <tbody>
              {tokens.map((t) => (
                <TokenRow
                  key={t.id}
                  token={t}
                  agentName={agentName(t.agent_id)}
                  readOnly={readOnly}
                  busy={busy}
                  onRevoke={() => run(() => deleteAgentToken(t.id), `Token ${t.name} revoked`)}
                />
              ))}
            </tbody>
          </table>
        )}
      </section>
    </>
  )
}

function AgentRow({
  agent,
  readOnly,
  busy,
  onRename,
  onToggle,
  onRemove,
}: {
  agent: AgentInfo
  readOnly: boolean
  busy: boolean
  onRename: (name: string) => Promise<boolean>
  onToggle: () => Promise<boolean>
  onRemove: () => Promise<boolean>
}) {
  const [draft, setDraft] = useState(agent.name)
  useEffect(() => setDraft(agent.name), [agent.name])

  return (
    <tr className={agent.enabled ? '' : 'disabled-row'}>
      <td>
        <span className="dot-label">
          <StatusDot background={agent.enabled ? 'var(--good)' : 'var(--warn)'} label={agent.enabled ? 'enabled' : 'disabled'} />
          {agent.is_local ? (
            <strong>{agent.name}</strong>
          ) : readOnly ? (
            agent.name
          ) : (
            <input
              aria-label={`Rename ${agent.name}`}
              value={draft}
              disabled={busy}
              onChange={(e) => setDraft(e.target.value)}
              onBlur={() => draft.trim() && draft !== agent.name && void onRename(draft.trim())}
              onKeyDown={(e) => e.key === 'Enter' && e.currentTarget.blur()}
            />
          )}
        </span>
        {agent.is_local && <span className="badge">local prober</span>}
      </td>
      {/* The local prober does not report to anything — it is the master. A
          last-seen of "never" there reads as a fault rather than as a
          category that does not apply. */}
      <td className="dim">{agent.is_local ? '—' : relativeTime(agent.last_seen)}</td>
      {/* A fleet upgrades one host at a time, so which version each agent is
          running is the difference between "measured" and "measured by a
          version that predates the timestamp fix". */}
      <td className="mono dim">{agent.version ?? 'unknown'}</td>
      <td>
        {!agent.enabled ? (
          <span className="badge">disabled</span>
        ) : agent.state && agent.state !== 'reporting' ? (
          // In words, with what it is measured against: a colour or a badge
          // alone would not say how late is late.
          <span className="agent-quiet">{agentQuietNote(agent)}</span>
        ) : agent.state === 'reporting' ? (
          <span className="dim">reporting</span>
        ) : null}
        {/* One sentence per probe type, in words: the master does not send
            these targets to an agent that predates the type. */}
        {agent.cannot_measure?.map((t) => (
          <div key={t} className="agent-quiet">
            {agentCannotMeasureNote(agent, t)}
          </div>
        ))}
      </td>
      <td>
        {!agent.is_local && !readOnly && (
          <>
            <button
              className={agent.enabled ? 'pill active' : 'pill'}
              aria-label={`${agent.enabled ? 'Disable' : 'Enable'} ${agent.name}`}
              disabled={busy}
              onClick={() => void onToggle()}
            >
              {agent.enabled ? 'Disable' : 'Enable'}
            </button>
            <ConfirmButton busy={busy} subject={agent.name} onConfirm={onRemove} />
          </>
        )}
      </td>
    </tr>
  )
}

function TokenRow({
  token,
  agentName,
  readOnly,
  busy,
  onRevoke,
}: {
  token: AgentToken
  agentName: string | undefined
  readOnly: boolean
  busy: boolean
  onRevoke: () => Promise<boolean>
}) {
  const state = token.used ? 'spent' : token.expired ? 'expired' : 'unspent'
  const dotColour = state === 'unspent' ? 'var(--good)' : state === 'spent' ? 'var(--warn)' : 'var(--bad)'
  return (
    <tr className={state === 'unspent' ? '' : 'disabled-row'}>
      <td>
        <span className="dot-label">
          <span className="dot" style={{ background: dotColour }} aria-hidden="true" />
          {token.name}
        </span>
      </td>
      <td className="dim">
        {state === 'unspent' && (
          <>
            expires <span className="mono">{new Date(token.expires_at * 1000).toLocaleString()}</span>
          </>
        )}
        {state === 'spent' && (
          <>
            used by {agentName ?? (token.agent_id !== undefined ? `agent ${token.agent_id}` : 'an agent')}
            {token.used_at && (
              <>
                {' · '}
                <span className="mono">{new Date(token.used_at * 1000).toLocaleString()}</span>
              </>
            )}
          </>
        )}
        {state === 'expired' && (
          <>
            expired <span className="mono">{new Date(token.expires_at * 1000).toLocaleString()}</span>
          </>
        )}
      </td>
      <td>{state !== 'unspent' && <span className="badge">{state}</span>}</td>
      <td>
        {state === 'unspent' && !readOnly && (
          <ConfirmButton busy={busy} label="Revoke" subject={token.name} onConfirm={onRevoke} />
        )}
      </td>
    </tr>
  )
}

function AddAgentForm({
  busy,
  onSubmit,
  onCancel,
}: {
  busy: boolean
  onSubmit: (name: string, ttlS: number) => Promise<string | null>
  onCancel: () => void
}) {
  const [name, setName] = useState('')
  const [ttlS, setTtlS] = useState(3600)
  const { error, setError, errorProps, describedBy, onChange, field } = useFormError('agent')
  return (
    <form
      className="card rule-form"
      onChange={onChange}
      onSubmit={async (e) => {
        e.preventDefault()
        setError(null)
        setError(await onSubmit(name.trim(), ttlS))
      }}
    >
      <label className="field">
        <span>Name <span className="note">(required)</span></span>
        <input value={name} autoFocus onChange={(e) => setName(e.target.value)} required {...field('name')} />
      </label>
      <label className="field">
        <span>Token expires in</span>
        <select value={ttlS} onChange={(e) => setTtlS(Number(e.target.value))}>
          {TTL_OPTIONS.map((o) => (
            <option key={o.seconds} value={o.seconds}>
              {o.label}
            </option>
          ))}
        </select>
      </label>
      {error && <ErrorText {...errorProps}>{error}</ErrorText>}
      <div className="pill-row">
        <button className="pill accent" type="submit" aria-describedby={describedBy} disabled={busy}>
          Create token
        </button>
        <button className="pill" type="button" disabled={busy} onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  )
}

function TokenReveal({
  token,
  externalURL,
  onDismiss,
}: {
  token: NewAgentToken
  externalURL?: string
  onDismiss: () => void
}) {
  const dismissed = useParkedFocus()
  // The agent refuses a plain-HTTP master unless told otherwise, because this
  // request is the one carrying a usable credential. Show the command that
  // actually works here, and say why it needs the flag, rather than handing
  // over one that will be rejected.
  // Where the agent must connect, which is not necessarily where this page
  // was loaded from: an admin reaching the master directly, past the proxy
  // everyone else uses, would otherwise be handed a command naming an address
  // no agent can resolve.
  const origin = externalURL || window.location.origin
  const viaProxy = Boolean(externalURL) && externalURL !== window.location.origin
  const overTLS = origin.startsWith('https://')
  const command =
    `smokeng agent run --master ${origin} --token ${token.token}` +
    (overTLS ? '' : ' --insecure-allow-http')
  const [copied, copy] = useCopy(command)

  return (
    <div className="token-reveal">
      <h3>Token for “{token.name}”</h3>
      <p className="hint">
        This token is shown once, here. It cannot be retrieved again: if it is lost, revoke it
        and issue a new one. Run this command on the agent host to enrol it with this master:
      </p>
      <div className="command">
        <code>{command}</code>
      </div>
      {viaProxy && (
        <p className="hint small">
          Addressed to <code>{origin}</code>, this instance's configured external address —
          not <code>{window.location.origin}</code>, which is how you reached this page.
        </p>
      )}
      {!overTLS && (
        <p className="hint">
          This master is not served over TLS, so the command carries{' '}
          <code>--insecure-allow-http</code>. The token is a credential, and this sends it
          unencrypted. Put a proxy that terminates TLS in front of the master before you do
          this over a network you do not trust.
        </p>
      )}
      <div className="pill-row">
        <button className="pill accent" onClick={() => void copy()}>
          {copied ? 'Copied' : 'Copy command'}
        </button>
        <button
          className="pill"
          onClick={() => {
            dismissed.current = true
            onDismiss()
          }}
        >
          I have saved it — dismiss
        </button>
      </div>
    </div>
  )
}

