import { useCallback, useEffect, useId, useRef, useState } from 'react'
import {
  createApiToken,
  deleteApiToken,
  fetchApiTokens,
  type ApiToken,
  type NewApiToken,
  type Target,
} from './api'
import { ConfirmButton, useAction, useFormError, useCopy, useParkedFocus, ErrorText } from './shared'
import { fmtDate } from './format'
import { expiryFromDate, orderedTargets, relativeTime } from './util'

/** What a token may be allowed to do. A later capability is one more entry. */
const CAPABILITIES: { value: string; label: string }[] = [
  { value: 'status', label: 'status — read the status endpoint' },
  { value: 'ack', label: 'ack — acknowledge firing alerts in its scope' },
]

/** Global admins only: the caller renders this for nobody else. The targets
 * are the caller's, already loaded for the grant form. */
export default function ApiTokens({ targets }: { targets: Target[] }) {
  const [tokens, setTokens] = useState<ApiToken[]>([])
  const [adding, setAdding] = useState(false)
  // The form replaces the button that opened it; give focus back when it closes.
  const addButton = useRef<HTMLButtonElement>(null)
  const wasAdding = useRef(false)
  // The plaintext, right after minting. Dismissing it is the only way it goes,
  // and nothing can bring it back.
  const [minted, setMinted] = useState<NewApiToken | null>(null)
  useEffect(() => {
    // After a mint the reveal takes the focus (its own effect runs first); this
    // one would take it straight back to the button.
    if (wasAdding.current && !adding && !minted) addButton.current?.focus()
    wasAdding.current = adding
  }, [adding, minted])

  const load = useCallback(async () => setTokens(await fetchApiTokens()), [])
  const { error, busy, run, attempt } = useAction(load)

  return (
    <section className="card section-card">
      <div className="section-card-head">
        <h2 className="section-card-title">API tokens</h2>
      </div>
      <p className="hint">
        An API token lets a monitoring integration read smokeng without signing in. It is a viewer
        on one target and everything beneath it, or on the whole tree, and it can do only what its
        capabilities say: with ack it can also acknowledge firing alerts there. Only the last four
        characters are kept visible: the token itself is shown once, when it is created.
      </p>
      {error && <ErrorText>{error}</ErrorText>}
      {tokens.length === 0 ? (
        <p className="hint">No API tokens.</p>
      ) : (
        <table className="alerts">
          <caption className="visually-hidden">API tokens</caption>
          <thead className="visually-hidden">
            <tr>
              <th scope="col">Name</th>
              <th scope="col">Scope</th>
              <th scope="col">Capability</th>
              <th scope="col">Last four characters</th>
              <th scope="col">Created</th>
              <th scope="col">Expires</th>
              <th scope="col">Last used</th>
              <th scope="col">Actions</th>
            </tr>
          </thead>
          <tbody>
            {tokens.map((t) => (
              <TokenRow
                key={t.id}
                token={t}
                busy={busy}
                onRevoke={() => run(() => deleteApiToken(t.id), `API token ${t.name} revoked`)}
              />
            ))}
          </tbody>
        </table>
      )}

      {adding ? (
        <MintForm
          targets={targets}
          busy={busy}
          onCancel={() => setAdding(false)}
          onSubmit={async (body) => {
            const err = await attempt(async () => setMinted(await createApiToken(body)), `API token ${body.name} created`)
            if (!err) setAdding(false)
            return err
          }}
        />
      ) : (
        <div className="pill-row">
          {/* Not while a token is on show: a second mint would replace it before
              it was saved, and nothing can show it again. */}
          <button ref={addButton} className="pill accent" disabled={busy || minted !== null} onClick={() => setAdding(true)}>
            Add an API token…
          </button>
        </div>
      )}

      {minted && (
        <Reveal
          token={minted}
          onDismiss={() => {
            setMinted(null)
            addButton.current?.focus()
          }}
        />
      )}
    </section>
  )
}

function TokenRow({ token, busy, onRevoke }: { token: ApiToken; busy: boolean; onRevoke: () => Promise<boolean> }) {
  return (
    <tr className={token.expired ? 'disabled-row' : ''}>
      <td>{token.name}</td>
      <td>{token.target_id === null ? 'Whole tree' : <code>{token.target_path || '/'}</code>}</td>
      <td className="mono">{token.caps.join(', ')}</td>
      <td className="mono dim">
        <span className="visually-hidden">ends in </span>
        <span aria-hidden="true">…</span>
        {token.last4}
      </td>
      <td className="dim">
        created {fmtDate(token.created_at)}
        {token.created_by && ` by ${token.created_by}`}
      </td>
      <td className="dim">
        {token.expired ? (
          <>
            <span className="badge">expired</span> {fmtDate(token.expires_at ?? 0)}
          </>
        ) : token.expires_at === null ? (
          'never expires'
        ) : (
          `expires ${fmtDate(token.expires_at)}`
        )}
      </td>
      <td className="dim">{token.last_used_at === null ? 'never used' : `last used ${relativeTime(token.last_used_at)}`}</td>
      <td>
        <ConfirmButton busy={busy} label="Revoke" subject={token.name} onConfirm={onRevoke} />
      </td>
    </tr>
  )
}

function MintForm({
  targets,
  busy,
  onSubmit,
  onCancel,
}: {
  targets: Target[]
  busy: boolean
  onSubmit: (body: { name: string; caps: string[]; target_id?: number; expires_at?: number }) => Promise<string | null>
  onCancel: () => void
}) {
  const ordered = orderedTargets(targets)
  const capsLabel = useId()
  const [name, setName] = useState('')
  // '' is the whole tree.
  const [scope, setScope] = useState('')
  // Reading only, until someone ticks more: ack is a change.
  const [caps, setCaps] = useState<string[]>(['status'])
  const [expiry, setExpiry] = useState('')
  // A date input reports '' for a half-typed date; without this check that
  // would mint a token that never expires.
  const expiryInput = useRef<HTMLInputElement>(null)
  const { error, setError, errorProps, describedBy, onChange, field } = useFormError('apitoken')
  const now = new Date()
  const today = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-${String(now.getDate()).padStart(2, '0')}`

  return (
    <form
      className="card rule-form"
      onChange={onChange}
      onSubmit={async (e) => {
        e.preventDefault()
        setError(null)
        let expires_at: number | undefined
        if (expiryInput.current?.validity.badInput) return setError('Enter the expiry as a whole date, or clear it.')
        if (expiry) {
          const r = expiryFromDate(expiry)
          if ('error' in r) return setError(r.error)
          expires_at = r.at
        }
        if (caps.length === 0) return setError('Choose at least one capability.')
        setError(
          await onSubmit({
            name: name.trim(),
            caps,
            ...(scope === '' ? {} : { target_id: Number(scope) }),
            ...(expires_at === undefined ? {} : { expires_at }),
          }),
        )
      }}
    >
      <label className="field">
        <span>Name <span className="note">(required)</span></span>
        <input value={name} autoFocus required onChange={(e) => setName(e.target.value)} {...field('name')} />
      </label>
      <label className="field">
        <span>Scope</span>
        <select value={scope} onChange={(e) => setScope(e.target.value)}>
          <option value="">Whole tree</option>
          {/* The root is the whole tree, already the first option. */}
          {ordered.filter(({ target }) => target.parent_id !== null).map(({ target, depth }) => (
            <option key={target.id} value={target.id}>
              {'  '.repeat(depth)}
              {target.path === '' ? '/' : target.path}
            </option>
          ))}
        </select>
      </label>
      <div className="field" role="group" aria-labelledby={capsLabel}>
        <span id={capsLabel}>Capability</span>
        <div>
          {CAPABILITIES.map((c) => (
            <label key={c.value} className="field checkbox">
              <input
                type="checkbox"
                checked={caps.includes(c.value)}
                onChange={(e) => setCaps(e.target.checked ? [...caps, c.value] : caps.filter((v) => v !== c.value))}
              />
              <span>{c.label}</span>
            </label>
          ))}
        </div>
      </div>
      <label className="field">
        <span>Expires <span className="note">(optional)</span></span>
        <input ref={expiryInput} type="date" value={expiry} min={today} onChange={(e) => setExpiry(e.target.value)} />
      </label>
      <p className="hint">
        An expiry date works to the end of that day, in your time zone. Leave it empty for a token
        that never expires; revoking it stops it at once either way.
      </p>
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

function Reveal({ token, onDismiss }: { token: NewApiToken; onDismiss: () => void }) {
  const dismissed = useParkedFocus()
  const [copied, copy] = useCopy(token.token)
  // The form that held the focus has just closed; bring it to what replaced it.
  const heading = useRef<HTMLHeadingElement>(null)
  useEffect(() => {
    heading.current?.focus()
  }, [])
  return (
    <div className="token-reveal">
      <h3 ref={heading} tabIndex={-1}>Token for “{token.name}”</h3>
      <p className="hint">
        This token is shown once, here. It will not be shown again and cannot be retrieved: if it
        is lost, revoke it and create a new one. Send it as <code>Authorization: Bearer …</code>.
      </p>
      <div className="command">
        <code>{token.token}</code>
      </div>
      <div className="pill-row">
        <button className="pill accent" onClick={() => void copy()}>
          {copied ? 'Copied' : 'Copy token'}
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
