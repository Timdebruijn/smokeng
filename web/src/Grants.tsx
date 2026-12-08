import { Fragment, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  createGrant,
  deleteGrant,
  fetchGrants,
  fetchTargets,
  type Grant,
  type Target,
} from './api'
import { ConfirmButton, useAction, useFormError, ErrorText } from './shared'
import ApiTokens from './ApiTokens'
import { orderedTargets } from './util'

const ROLES: { value: Grant['role']; label: string }[] = [
  { value: 'viewer', label: 'viewer — read' },
  { value: 'editor', label: 'editor — read and write' },
]

export default function Grants({
  readOnly = false,
  defaultRole,
  authEnabled = true,
}: {
  readOnly?: boolean
  defaultRole?: 'viewer' | 'none'
  authEnabled?: boolean
}) {
  const [grants, setGrants] = useState<Grant[]>([])
  const [targets, setTargets] = useState<Target[]>([])
  const [adding, setAdding] = useState(false)
  // The form replaces the button that opened it; give focus back when it closes.
  const addButton = useRef<HTMLButtonElement>(null)
  const wasAdding = useRef(false)
  useEffect(() => {
    if (wasAdding.current && !adding) addButton.current?.focus()
    wasAdding.current = adding
  }, [adding])

  const load = useCallback(async () => {
    const [g, t] = await Promise.all([fetchGrants(), fetchTargets()])
    setGrants(g)
    setTargets(t)
  }, [])
  const { error, busy, run, attempt } = useAction(load)

  // Grouped by OIDC group name — the list should read as "who can reach
  // what", not as a flat table of unrelated rows.
  const grouped = useMemo(() => {
    const byGroup = new Map<string, Grant[]>()
    for (const g of grants) {
      const list = byGroup.get(g.group) ?? []
      list.push(g)
      byGroup.set(g.group, list)
    }
    for (const list of byGroup.values()) list.sort((a, b) => a.path.localeCompare(b.path))
    return [...byGroup.entries()].sort(([a], [b]) => a.localeCompare(b))
  }, [grants])

  return (
    <>
      <h1 className="visually-hidden">Access</h1>
      {error && <ErrorText>{error}</ErrorText>}

      <section className="card section-card">
        <div className="section-card-head">
          <h2 className="section-card-title">Access</h2>
        </div>
        <p className="hint">
          A grant gives a group from your identity provider (an OIDC group) a role on one target
          and on everything beneath it. A group that only has such grants sees its part of the
          tree as if it were the whole installation: it cannot find out that anything else
          exists. <code>admin</code> is not offered as a role here. It is a global role that the
          identity provider assigns, not one that is granted per target.
        </p>
        {!authEnabled && (
          <p className="hint warn">
            This instance runs without authentication, so there is nobody to grant anything to:
            every request is treated as an admin. Grants written here are stored and have no
            effect until <code>--oidc-issuer</code> is configured.
          </p>
        )}
        {authEnabled && defaultRole === 'viewer' && (
          <p className="hint warn">
            These grants are not in force yet. This instance runs with{' '}
            <code>--default-role viewer</code>, so every signed-in user can already read
            everything, and a grant can only add to that. Write the grants you want and check
            them. Then restart with <code>--default-role none</code>: from then on, access
            comes from this list alone.
          </p>
        )}

        {grouped.length === 0 ? (
          <p className="hint">No grants.</p>
        ) : (
          <table className="alerts">
            <caption className="visually-hidden">Access grants</caption>
            <thead className="visually-hidden">
              <tr>
                <th scope="col">Target</th>
                <th scope="col">Role</th>
                <th scope="col">Actions</th>
              </tr>
            </thead>
            <tbody>
              {grouped.map(([group, list]) => (
                <Fragment key={group}>
                  <tr>
                    <th colSpan={3} className="group-heading">
                      {group}
                    </th>
                  </tr>
                  {list.map((g) => (
                    <GrantRow
                      key={g.id}
                      grant={g}
                      readOnly={readOnly}
                      busy={busy}
                      onRemove={() => run(() => deleteGrant(g.id), `Grant for ${g.group} on ${g.path === '' ? '/' : g.path} removed`)}
                      onRerole={(role) =>
                        run(() => createGrant({ group: g.group, target_id: g.target_id, role }), `Grant for ${g.group} on ${g.path === '' ? '/' : g.path} set to ${role}`)
                      }
                    />
                  ))}
                </Fragment>
              ))}
            </tbody>
          </table>
        )}

        {!readOnly &&
          (adding ? (
            <AddGrantForm
              targets={targets}
              busy={busy}
              onCancel={() => setAdding(false)}
              onSubmit={async (group, targetId, role) => {
                const err = await attempt(() => createGrant({ group, target_id: targetId, role }), `Grant for ${group} created`)
                if (!err) setAdding(false)
                return err
              }}
            />
          ) : (
            <div className="pill-row">
              <button ref={addButton} className="pill accent" disabled={busy} onClick={() => setAdding(true)}>
                Add a grant…
              </button>
            </div>
          ))}
      </section>

      {!readOnly && <ApiTokens targets={targets} />}
    </>
  )
}

function GrantRow({
  grant,
  readOnly,
  busy,
  onRemove,
  onRerole,
}: {
  grant: Grant
  readOnly: boolean
  busy: boolean
  onRemove: () => Promise<boolean>
  onRerole: (role: Grant['role']) => void
}) {
  return (
    <tr>
      <td>
        <code>{grant.path === '' ? '/' : grant.path}</code>{' '}
        <span className="badge">+ subtree</span>
      </td>
      <td>
        {/* The role is the one part of a grant that can change in place: the
            group and the path are what identifies it, so changing either is a
            different grant. Editing here rather than only in the add form
            means narrowing someone's access never goes through a state where
            they have none. */}
        {readOnly ? (
          <span className="badge">{grant.role}</span>
        ) : (
          <select
            value={grant.role}
            disabled={busy}
            aria-label={`role for ${grant.group} on ${grant.path === '' ? '/' : grant.path}`}
            onChange={(e) => onRerole(e.target.value as Grant['role'])}
          >
            {ROLES.map((r) => (
              <option key={r.value} value={r.value}>
                {r.label}
              </option>
            ))}
          </select>
        )}
      </td>
      <td>
        {!readOnly && (
          <ConfirmButton
            busy={busy}
            subject={`${grant.group} on ${grant.path === '' ? '/' : grant.path}`}
            onConfirm={onRemove}
          />
        )}
      </td>
    </tr>
  )
}

function AddGrantForm({
  targets,
  busy,
  onSubmit,
  onCancel,
}: {
  targets: Target[]
  busy: boolean
  onSubmit: (group: string, targetId: number, role: Grant['role']) => Promise<string | null>
  onCancel: () => void
}) {
  const ordered = orderedTargets(targets)
  const [group, setGroup] = useState('')
  const [pick, setPick] = useState<number | null>(null)
  // Until the user chooses, the first target.
  const targetId = pick ?? ordered[0]?.target.id
  const [role, setRole] = useState<Grant['role']>('viewer')
  const { error, setError, errorProps, describedBy, onChange, field } = useFormError('grant')

  return (
    <form
      className="card rule-form"
      onChange={onChange}
      onSubmit={async (e) => {
        e.preventDefault()
        const trimmed = group.trim()
        if (targetId === undefined) return
        setError(null)
        setError(await onSubmit(trimmed, targetId, role))
      }}
    >
      <label className="field">
        <span>Group <span className="note">(required)</span></span>
        <input
          value={group}
          autoFocus
          placeholder="OIDC group name"
          onChange={(e) => setGroup(e.target.value)}
          required
          {...field('group')}
        />
      </label>
      <label className="field">
        <span>Target</span>
        <select
          value={targetId ?? ''}
          onChange={(e) => setPick(Number(e.target.value))}
        >
          {ordered.map(({ target, depth }) => (
            <option key={target.id} value={target.id}>
              {'  '.repeat(depth)}
              {target.path === '' ? '/' : target.path}
            </option>
          ))}
        </select>
      </label>
      <label className="field">
        <span>Role</span>
        <select value={role} onChange={(e) => setRole(e.target.value as Grant['role'])}>
          {ROLES.map((r) => (
            <option key={r.value} value={r.value}>
              {r.label}
            </option>
          ))}
        </select>
      </label>
      <p className="hint">
        Applies to the target and everything beneath it. If the group already has a grant on
        this target, the new one replaces its role; it does not add a second grant.
      </p>
      {error && <ErrorText {...errorProps}>{error}</ErrorText>}
      <div className="pill-row">
        <button className="pill accent" type="submit" aria-describedby={describedBy} disabled={busy || targetId === undefined}>
          Add grant
        </button>
        <button className="pill" type="button" disabled={busy} onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  )
}
