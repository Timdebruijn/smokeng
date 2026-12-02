import IrttKeyPanel from './IrttKey'
import TomlDialog from './TomlDialog'
import { useCallback, useEffect, useId, useRef, useState } from 'react'
import {
  SERIES_LABELS,
  SERIES_NAMES,
  seriesFor,
  createTarget,
  deleteTarget,
  fetchTargets,
  updateTarget,
  type SettingKey,
  type AgentInfo,
  fetchAgents,
  isUnset,
  type SettingValue,
  type Target,
  type TargetPatch,
} from './api'
import { ConfirmButton, useAction, useFormError, ErrorText, announce, NavLink } from './shared'
import { fmtDuration, readDuration } from './format'
import { SERIES_PROBE_TYPES } from './series'
import { mayChange, moveTargets, orderedTargets } from './util'

interface SettingDef {
  key: SettingKey
  label: string
  unit?: string
  /** A duration is a number of seconds that is typed and shown with a unit (30d). */
  kind: 'number' | 'duration' | 'text' | 'choice' | 'agents' | 'bool' | 'series'
  min?: number
  max?: number
  choices?: { value: string; label: string }[]
  /** Which probe types this setting does anything for; absent means all. */
  types?: string[]
  hint?: string
  /** Refused to anyone but a global admin, on any node: its effect leaves the subtree. */
  adminOnly?: boolean
}

// Said beside every duration field, in text that stays visible: the format is
// not guessable, and a placeholder would be gone once something is typed.
const DURATION_FORMAT = 'e.g. 90s, 5m, 12h, 30d'

// The bounds and choices here are the ones the server enforces. Stating them
// twice is deliberate: a value the server will refuse should be refused while
// the operator is still looking at the field, not after a round trip.
const SETTINGS: SettingDef[] = [
  {
    key: 'probe_type',
    label: 'Probe type',
    kind: 'choice',
    choices: [
      { value: 'icmp', label: 'icmp — echo request, the default' },
      { value: 'dns', label: 'dns — a query against this host as a resolver' },
      { value: 'tcp', label: 'tcp — handshake against a port' },
      { value: 'http', label: 'http — request, timed to the first byte' },
      { value: 'https', label: 'https — as http, including the TLS handshake' },
      { value: 'irtt', label: 'irtt — UDP session; needs irtt server at the far end' },
      { value: 'ntp', label: 'ntp — time request to a server you run; needs probes at least 2 s apart' },
      { value: 'doh', label: 'doh — DNS over HTTPS; every probe is a cold connection with two handshakes' },
      { value: 'stamp', label: 'stamp — STAMP session (RFC 8762); needs a STAMP or TWAMP Light reflector at the far end' },
      { value: 'quic', label: 'quic — one QUIC Version Negotiation round trip on UDP; no handshake is made, and a server that does not answer one reads as loss' },
    ],
  },
  { key: 'interval_s', label: 'Interval', unit: DURATION_FORMAT, kind: 'duration', min: 1 },
  { key: 'pings_per_interval', label: 'Pings per interval', kind: 'number', min: 1 },
  {
    key: 'probe_mode',
    label: 'Probe mode',
    kind: 'choice',
    choices: [
      { value: 'burst', label: 'burst — back to back, one moment in time' },
      { value: 'spread', label: 'spread — evenly across the interval' },
    ],
  },
  { key: 'burst_gap_ms', label: 'Burst gap', unit: 'ms', kind: 'number', min: 0 },
  { key: 'timeout_ms', label: 'Timeout', unit: 'ms', kind: 'number', min: 1 },
  {
    key: 'packet_size',
    label: 'Packet size',
    unit: 'bytes',
    kind: 'number',
    min: 12,
    max: 65000,
    // The other types send whatever their protocol sends; showing a size
    // control that changes nothing would be a lie about what is configurable.
    types: ['icmp', 'irtt'],
  },
  {
    key: 'probe_port',
    label: 'Port',
    kind: 'number',
    min: 1,
    max: 65535,
    types: ['dns', 'tcp', 'http', 'https', 'irtt', 'ntp', 'doh', 'stamp', 'quic'],
    hint: 'Unset uses the default for the type — 53, 80, 443, 2112, 123, 443 for doh, 862 for stamp, 443 for quic. tcp has no default and needs one.',
  },
  {
    key: 'dns_query',
    label: 'DNS query',
    kind: 'text',
    types: ['dns', 'doh'],
    hint: 'The name to ask for. Unset asks the root for its NS records, the smallest question every resolver can answer.',
  },
  {
    key: 'dns_rr_type',
    label: 'DNS record type',
    kind: 'choice',
    types: ['dns', 'doh'],
    choices: ['A', 'AAAA', 'CNAME', 'MX', 'NS', 'PTR', 'SOA', 'SRV', 'TXT'].map((v) => ({
      value: v,
      label: v,
    })),
  },
  {
    key: 'http_path',
    label: 'HTTP path',
    kind: 'text',
    types: ['http', 'https', 'doh'],
    hint: 'Unset requests / (/dns-query for doh). Redirects are not followed: a 3xx is one round trip to this host, and chasing it would report two as one.',
  },
  {
    key: 'tls_skip_verify',
    label: 'Skip TLS verification',
    kind: 'bool',
    types: ['https', 'doh'],
    hint: 'Leave off. An internal certificate is better handled by trusting its CA with --tls-ca-file, which keeps verification on; turning this off measures a service without establishing it is the right one.',
  },
  { key: 'dscp', label: 'DSCP', kind: 'number', min: 0, max: 63, adminOnly: true },
  { key: 'agents', label: 'Agents', kind: 'agents' },
  { key: 'trace_interval_s', label: 'Path discovery', unit: DURATION_FORMAT + ' · 0 = off', kind: 'duration', min: 0 },
  {
    key: 'retention_s',
    label: 'Retention',
    unit: DURATION_FORMAT + ' · 0 = forever',
    kind: 'duration',
    min: 0,
    adminOnly: true,
    hint: 'How long to keep this target’s raw measurements. 0 keeps them forever, at full resolution. A positive value deletes whole intervals older than it — never averaging them away, so history before the horizon reads as absent.',
  },
  {
    key: 'graph_series',
    label: 'Extra graphs',
    kind: 'series',
    types: SERIES_PROBE_TYPES,
    hint: 'Which of the per-packet distributions measured beside the round trip are drawn. This changes what is shown, never what is kept — everything measured is stored regardless, so switching one on later shows its history rather than starting it from today. irtt targets measure jitter per direction and the time the far end held a packet, where the far end returns timestamps; http and https targets measure where the time of a request went; ntp targets measure the time the server held a request and the offset of its clock; stamp targets measure the time the reflector held a packet.',
  },
  {
    key: 'positional_loss',
    label: 'Positional loss',
    kind: 'choice',
    choices: [
      { value: 'exclude', label: 'exclude from loss rules' },
      { value: 'flag_only', label: 'flag only' },
    ],
    hint: 'Whether loss at fixed send positions (the positional loss badge) counts for alert rules on loss.',
  },
]

/**
 * The settings that do something for the type this node actually uses.
 *
 * Hiding the rest is the point: a DNS query field on an ICMP target invites
 * someone to fill it in and then wonder why nothing changed. The effective
 * type is what matters here, not the local one — a node inheriting `dns` from
 * its parent needs the DNS fields just as much as one that sets it itself.
 */
function settingsFor(target: Target): SettingDef[] {
  const type = String(target.settings.probe_type.effective || 'icmp')
  return SETTINGS.filter((s) => !s.types || s.types.includes(type))
}

// Added to the usual hint on a node the caller may otherwise change: a disabled
// field among enabled ones needs its reason in text, not in a title.
const ADMIN_ONLY_HINT = 'Only a global administrator may change this: its effect reaches beyond this part of the tree.'

// The types the Port setting applies to, from the setting itself.
const PORT_TYPES = SETTINGS.find((s) => s.key === 'probe_port')!.types!

/** host:port as the probe looks the key up: IPv6 literals in brackets. */
function irttEndpoint(host: string, port: number): string {
  return host.includes(':') && !host.startsWith('[') ? `[${host}]:${port}` : `${host}:${port}`
}

export default function Admin({
  isAdmin = false,
  initialId = null,
  onOpenDetail,
}: {
  isAdmin?: boolean
  // The node to open on instead of the root: set when the detail screen sends
  // the user here to edit that target. Read once, on the first render.
  initialId?: number | null
  onOpenDetail: (id: number) => void
}) {
  const [targets, setTargets] = useState<Target[]>([])
  const [agents, setAgents] = useState<AgentInfo[]>([])
  const [selectedId, setSelectedId] = useState<number | null>(initialId)
  const [toml, setToml] = useState<'export' | 'import' | null>(null)
  const load = useCallback(async () => {
    const [list, enrolled] = await Promise.all([fetchTargets(), fetchAgents()])
    setTargets(list)
    setAgents(enrolled)
    setSelectedId((cur) => (cur !== null && list.some((t) => t.id === cur) ? cur : (list[0]?.id ?? null)))
  }, [])
  const { error, busy, reload, run, attempt } = useAction(load)
  // Every field is disabled while a save runs, which drops keyboard focus on
  // the page. Put it back where it was once the save is done, unless the
  // element is gone (Reset removes its own button and refocuses its field).
  const focused = useRef<HTMLElement | null>(null)
  useEffect(() => {
    if (busy) {
      focused.current = document.activeElement as HTMLElement | null
      return
    }
    const el = focused.current
    focused.current = null
    if (el?.isConnected && document.activeElement === document.body) el.focus()
  }, [busy])

  const ordered = orderedTargets(targets)
  // A stable callback runs when the row first appears, not on every render, so
  // later selections by hand do not pull the page back to this row.
  // A block body: what scrollIntoView returns (a promise in current Chrome)
  // must not become the ref callback's return value, which React keeps as a cleanup.
  const scrollToInitial = useCallback((el: HTMLElement | null) => {
    el?.scrollIntoView({ block: 'nearest' })
  }, [])

  const selected = targets.find((t) => t.id === selectedId) ?? null

  return (
    <>
      <div className="page-head">
        <h1>Targets</h1>
        {/* TOML import and export cover the whole tree, which a grant never does. */}
        {isAdmin && (
          <div className="pill-row">
            <button className="pill" onClick={() => setToml('export')}>
              Export TOML
            </button>
            <button className="pill" onClick={() => setToml('import')}>
              Import TOML
            </button>
          </div>
        )}
      </div>
      {toml && (
        <TomlDialog
          mode={toml}
          onClose={() => setToml(null)}
          onImported={() => void reload()}
        />
      )}
      <div className="admin">
      <aside className="tree" aria-label="Target tree">
        <ul className="tree-list" role="list">
        {ordered.map(({ target, depth }) => (
          <li key={target.id}>
          <button
            ref={target.id === initialId ? scrollToInitial : undefined}
            className={`tree-row${target.id === selectedId ? ' selected' : ''}`}
            aria-current={target.id === selectedId ? 'true' : undefined}
            style={{ paddingLeft: 8 + depth * 14 }}
            onClick={() => {
              setSelectedId(target.id)
              announce(`Selected ${target.path}`)
            }}
          >
            <span className={target.is_group ? 'group' : 'leaf'}>
              {target.parent_id === null ? '/' : target.name}
            </span>
            {!target.enabled && <span className="badge">disabled</span>}
            {target.hidden && <span className="badge">hidden</span>}
            {target.host && <span className="dim">{target.host}</span>}
            <span className="visually-hidden">
              {`, ${target.is_group ? 'group' : 'target'}, level ${depth + 1}`}
            </span>
          </button>
          </li>
        ))}
        </ul>
      </aside>
      <section className="detail">
        {error && <ErrorText>{error}</ErrorText>}
        {selected ? (
          <TargetDetail
            key={selected.id}
            target={selected}
            targets={targets}
            agents={agents}
            // Per node, not per user: an editor of one subtree is a viewer above
            // and beside it. The server enforces this regardless; disabling the
            // controls only saves a refused request.
            busy={busy || !mayChange(selected, isAdmin)}
            isAdmin={isAdmin}
            onOpenDetail={onOpenDetail}
            onPatch={(body, done) => run(() => updateTarget(selected.id, body), done)}
            onDelete={(recursive) =>
              run(() => deleteTarget(selected.id, recursive), `Target ${selected.path} deleted`).then((ok) => {
                if (ok) setSelectedId(null)
                return ok
              })
            }
            onAddChild={(body) => attempt(() => createTarget({ ...body, parent_id: selected.id }), `Target ${body.name} created`)}
          />
        ) : (
          <p>Select a target.</p>
        )}
      </section>
    </div>
    </>
  )
}

// validateSetting catches what a single field cannot see on its own. The burst
// rule is a relationship between three settings, and the server rejects the
// combination rather than any one of them — so without this the operator gets
// a refusal on a field that is not the one they would need to change.
function validateSetting(
  target: Target,
  def: SettingDef,
  next: number | string | boolean | null,
): string | null {
  if (next === null) return null
  if (def.kind === 'number' || def.kind === 'duration') {
    const v = Number(next)
    if (!Number.isInteger(v)) return 'must be a whole number'
    if (def.min !== undefined && v < def.min) return `must be at least ${def.min}`
    if (def.max !== undefined && v > def.max) return `must be at most ${def.max}`
  }
  if (def.key === 'agents' && String(next).trim() === '') {
    return 'a target measured by nobody is not a configuration; disable it instead'
  }

  // A target the prober refuses (tcp with no port, ntp with probes too close
  // together) is not blocked here: the port field only appears once the type
  // is tcp, so refusing the switch would make the combination unreachable
  // rather than invalid. The banner on the panel gives the server's reason
  // instead, which leaves the target visibly misconfigured rather than
  // unspellable.

  const eff = (k: SettingKey) => Number(target.settings[k].effective)
  const proposed = (k: SettingKey) => (k === def.key ? Number(next) : eff(k))
  const mode = def.key === 'probe_mode' ? String(next) : String(target.settings.probe_mode.effective)
  if (mode === 'burst' && ['interval_s', 'pings_per_interval', 'burst_gap_ms', 'probe_mode'].includes(def.key)) {
    const span = proposed('pings_per_interval') * proposed('burst_gap_ms')
    const interval = proposed('interval_s') * 1000
    if (span >= interval) {
      return `${proposed('pings_per_interval')} pings ${proposed('burst_gap_ms')}ms apart take ${span / 1000}s, which does not fit in a ${fmtDuration(proposed('interval_s'))} interval`
    }
  }
  return null
}

interface DetailProps {
  target: Target
  /** The whole tree, for the places this node can be moved to. */
  targets: Target[]
  agents: AgentInfo[]
  busy: boolean
  isAdmin: boolean
  onOpenDetail: (id: number) => void
  onPatch: (body: Parameters<typeof updateTarget>[1], done: string) => Promise<boolean>
  onDelete: (recursive: boolean) => Promise<boolean>
  onAddChild: (body: TargetPatch) => Promise<string | null>
}

function TargetDetail({ target, targets, agents, busy, isAdmin, onOpenDetail, onPatch, onDelete, onAddChild }: DetailProps) {
  const isRoot = target.parent_id === null
  const [adding, setAdding] = useState<'target' | 'group' | null>(null)
  // The form replaces the button that opened it; give focus back when it closes.
  const addTarget = useRef<HTMLButtonElement>(null)
  const addGroup = useRef<HTMLButtonElement>(null)
  const wasAdding = useRef<'target' | 'group' | null>(null)
  const moveHint = useId()
  const moveSelect = useId()
  // A move changes which alert rules and grants cover the node, so it is a button
  // and not the select's change event: stepping through a closed select with the
  // arrow keys would otherwise move the node through every group on the way.
  // After a refused move the select keeps the choice, so the user sees what was
  // tried next to the error and can fix it (or pick again) without starting over.
  const [dest, setDest] = useState(target.parent_id)
  useEffect(() => setDest(target.parent_id), [target.id, target.parent_id])
  const destNode = targets.find((t) => t.id === dest)
  // The button is disabled again once the move is done, which would leave the
  // focus on the page. Put it on the select, which stays enabled and in place.
  const select = useRef<HTMLSelectElement>(null)
  const [moved, setMoved] = useState(false)
  useEffect(() => {
    if (moved && !busy) {
      setMoved(false)
      select.current?.focus()
    }
  }, [moved, busy])
  useEffect(() => {
    if (wasAdding.current && !adding) (wasAdding.current === 'group' ? addGroup : addTarget).current?.focus()
    wasAdding.current = adding
  }, [adding])

  return (
    <>
      <div className="pane-head">
        <h2>
          <code>{target.path}</code>
          <span className="dim">{target.is_group ? 'group' : `${target.host} · ${target.address_family}`}</span>
        </h2>
        {/* A group has no graphs; a disabled or hidden target still has a detail screen. */}
        {target.host && (
          <NavLink
            className="pill"
            route={{ view: 'detail', detailId: target.id }}
            onGo={() => onOpenDetail(target.id)}
            aria-label={`Graphs of ${target.path}`}
          >
            Graphs
          </NavLink>
        )}
      </div>
      {!target.writable && <p className="hint">You may read this part of the tree but not change it.</p>}

      <div className="fields">
        {!isRoot && (
          <TextField label="Name" value={target.name} busy={busy} onSave={(v) => onPatch({ name: v }, 'Name saved')} />
        )}
        {!isRoot && (
          <>
            <div className="field">
              <label htmlFor={moveSelect}>Group</label>
              <div className="move">
                <select
                  id={moveSelect}
                  ref={select}
                  value={dest ?? ''}
                  disabled={busy}
                  aria-describedby={moveHint}
                  onChange={(e) => setDest(Number(e.target.value))}
                >
                  {moveTargets(targets, target).map((t) => (
                    <option key={t.id} value={t.id}>
                      {t.path}
                    </option>
                  ))}
                </select>
                <button
                  disabled={busy || !destNode || dest === target.parent_id}
                  aria-label={destNode ? `Move ${target.name} to ${destNode.path}` : 'Move'}
                  onClick={() => {
                    if (destNode)
                      void onPatch({ parent_id: destNode.id }, `Moved ${target.name} to ${destNode.path}`).then(
                        (ok) => ok && setMoved(true),
                      )
                  }}
                >
                  Move
                </button>
              </div>
            </div>
            <p className="hint" id={moveHint}>
              Moving changes what this {target.is_group ? 'group' : 'target'} inherits from the groups above it: settings,
              alert rules and access. Its measurements move with it.
            </p>
          </>
        )}
        <TextField
          label="Title"
          value={target.title ?? ''}
          busy={busy}
          placeholder="(display name)"
          onSave={(v) => onPatch({ title: v === '' ? null : v }, 'Title saved')}
        />
        <TextField
          label="Notes"
          value={target.notes ?? ''}
          busy={busy}
          onSave={(v) => onPatch({ notes: v === '' ? null : v }, 'Notes saved')}
        />
        {!isRoot && (
          <>
            <TextField
              label="Host"
              value={target.host ?? ''}
              busy={busy}
              placeholder="(empty = group node)"
              onSave={(v) =>
                // Host and address family are set together or not at all.
                onPatch(v === '' ? { host: null, address_family: null } : { host: v }, 'Host saved')
              }
            />
            <label className="field">
              <span>Address family</span>
              <select
                value={target.address_family ?? ''}
                disabled={busy || target.host === null}
                onChange={(e) => void onPatch({ address_family: e.target.value }, `Address family set to ${e.target.value}`)}
              >
                <option value="v4">v4</option>
                <option value="v6">v6</option>
                <option value="both">v4 + v6</option>
              </select>
            </label>
          </>
        )}
        <label className="field checkbox">
          <input
            type="checkbox"
            checked={target.enabled}
            disabled={busy}
            onChange={(e) => void onPatch({ enabled: e.target.checked }, `${target.path} ${e.target.checked ? 'enabled' : 'disabled'}`)}
          />
          <span>Enabled — measured by the prober</span>
        </label>
        <label className="field checkbox">
          <input
            type="checkbox"
            checked={target.hidden}
            disabled={busy}
            onChange={(e) => void onPatch({ hidden: e.target.checked }, `${target.path} ${e.target.checked ? 'hidden from' : 'shown on'} the graphs page`)}
          />
          <span>Hidden — measured, but not shown on the graphs page</span>
        </label>
      </div>

      {/* Above the settings, below what the node is: on the root, the first thing
          anyone does here is add a child, and below twelve rows of settings that
          sat off the screen. */}
      <h3>Structure</h3>
      <div className="actions">
        {adding ? (
          <AddChildForm
            kind={adding}
            inheritedType={String(target.settings.probe_type.effective || 'icmp')}
            busy={busy}
            onCancel={() => setAdding(null)}
            onSubmit={async (body) => {
              const err = await onAddChild(body)
              if (!err) setAdding(null)
              return err
            }}
          />
        ) : (
          <>
            <button ref={addTarget} onClick={() => setAdding('target')} disabled={busy}>
              Add target…
            </button>
            <button ref={addGroup} onClick={() => setAdding('group')} disabled={busy}>
              Add group…
            </button>
          </>
        )}
        {!isRoot && (
          <>
            <ConfirmButton className="" busy={busy} label="Delete" subject={target.name} onConfirm={() => onDelete(false)} />
            <ConfirmButton className="" busy={busy} label="Delete with descendants" subject={target.name} onConfirm={() => onDelete(true)} />
          </>
        )}
      </div>
      <p className="hint">Deleting a target never deletes its measurements.</p>

      <h3>Settings</h3>
      <p className="hint">
        Settings come from the group above unless you change them here. A change applies to
        this node and to anything under it that does not set its own; Reset makes a setting
        follow the group above again.
      </p>
      {/* The prober skips this target entirely and says so in the log. Saying
          it here too is the difference between a flat graph someone eventually
          notices and a problem they can see while they are causing it. The
          reason is the server's, so every kind of refusal shows up here
          without this screen knowing about it. */}
      {target.not_measured && (
        <p className="field-error">This target is not being measured: {target.not_measured}.</p>
      )}
      {/* Not an error, but not something to discover by reading a settings
          table either: these measurements say a service answered, not that it
          was the right service. */}
      {!target.is_group &&
        ['https', 'doh'].includes(String(target.settings.probe_type.effective)) &&
        target.settings.tls_skip_verify.effective === true && (
          <p className="hint warn-line">
            Certificates are not verified for this target. A measurement here shows that
            something answered, not that it was the right service. Trusting the issuing CA with{' '}
            <code>--tls-ca-file</code> does the same job with verification left on.
          </p>
        )}
      <table className="settings">
        <caption className="visually-hidden">Target settings</caption>
        <tbody>
          {settingsFor(target).map((s) => (
            <SettingRow
              key={s.key}
              def={
                target.writable && !mayChange(target, isAdmin, s.adminOnly)
                  ? { ...s, hint: [s.hint, ADMIN_ONLY_HINT].filter(Boolean).join(' ') }
                  : s
              }
              value={target.settings[s.key] as SettingValue<number | string | boolean>}
              agents={agents}
              probeType={String(target.settings.probe_type.effective || 'icmp')}
              busy={busy || !mayChange(target, isAdmin, s.adminOnly)}
              root={isRoot}
              validate={(v) => validateSetting(target, s, v)}
              onSet={(v) => onPatch({ settings: { [s.key]: v } }, `${s.label} ${v === null ? 'reset to inherited' : 'saved'}`)}
            />
          ))}
        </tbody>
      </table>

      {/* The key belongs to the server the target measures, and its routes are
          for a global admin only: an editor through a grant does not see it. */}
      {isAdmin && !target.is_group && target.host && String(target.settings.probe_type.effective) === 'irtt' && (
        <IrttKeyPanel
          key={irttEndpoint(target.host, Number(target.settings.probe_port.effective) || 2112)}
          endpoint={irttEndpoint(target.host, Number(target.settings.probe_port.effective) || 2112)}
          agents={String(target.settings.agents.effective)}
        />
      )}

    </>
  )
}

function SettingRow({
  def,
  value,
  agents,
  probeType,
  busy,
  root,
  validate,
  onSet,
}: {
  def: SettingDef
  value: SettingValue<number | string | boolean>
  agents: AgentInfo[]
  /** The target's effective probe type, which decides which series the picker offers. */
  probeType: string
  busy: boolean
  /** The root has nothing above it to follow, so it has no Reset. */
  root: boolean
  validate: (v: number | string | boolean | null) => string | null
  onSet: (v: number | string | boolean | null) => Promise<boolean>
}) {
  const isLocal = value.local !== null
  // Reset removes its own button, which would drop keyboard focus on the page;
  // the field it just reset is where the operator is working.
  // The field is still disabled while the save runs, so focus waits for that.
  const row = useRef<HTMLTableRowElement>(null)
  const [refocus, setRefocus] = useState(false)
  useEffect(() => {
    if (!refocus || busy) return
    row.current?.querySelector<HTMLElement>('input, select')?.focus()
    setRefocus(false)
  }, [refocus, busy])
  // A setting no node in the tree sets is shown as empty rather than as its
  // zero value — printing "Port: 0" would name a port that does not exist and
  // hide that the type's default applies. isUnset is the one authority on that
  // question (it reads the server's provenance), so the display and the "not
  // set anywhere" chip below cannot drift apart.
  const shown = isUnset(value) ? '' : def.kind === 'duration' ? fmtDuration(Number(value.effective)) : String(value.effective)
  const [draft, setDraft] = useState(shown)
  const [problem, setProblem] = useState<string | null>(null)
  const id = useId()
  const label = { 'aria-labelledby': `${id}-l` }
  const duration = def.kind === 'duration'
  const describedBy = [duration && def.unit && `${id}-u`, def.hint && `${id}-h`, problem && `${id}-e`].filter(Boolean).join(' ') || undefined
  const field = { ...label, 'aria-describedby': describedBy, 'aria-invalid': problem ? true : undefined }
  useEffect(() => {
    setDraft(shown)
    setProblem(null)
  }, [shown])

  const set = (next: number | string | boolean | null) => {
    const bad = validate(next)
    setProblem(bad)
    if (bad !== null) return
    void onSet(next)
  }

  // Typing in a field sets it on this node; there is no separate step to unlock
  // it. Leaving it unchanged writes nothing, so tabbing through an inherited
  // value does not pin it here. Emptying a field set here hands it back to the
  // group above, the same as Reset.
  const commit = () => {
    // Whatever is shown is valid, so an earlier complaint no longer fits it.
    if (draft === shown) {
      setProblem(null)
      return
    }
    // "60.0" for an inherited 60 is not a change; writing it would pin 60 here.
    // The same for "300s" against an inherited 5m.
    if (def.kind === 'number' && draft.trim() !== '' && Number(draft) === Number(shown)) {
      setDraft(shown)
      setProblem(null)
      return
    }
    if (draft.trim() === '') {
      if (isLocal) void onSet(null)
      else {
        setDraft(shown)
        setProblem(null)
      }
      return
    }
    if (duration) {
      const read = readDuration(draft, Number(value.effective))
      if (typeof read === 'object') setProblem(read.error)
      else if (read === 'unchanged') {
        setDraft(shown)
        setProblem(null)
      } else set(read)
      return
    }
    set(def.kind === 'number' ? Number(draft) : draft)
  }

  return (
    <tr ref={row}>
      <th scope="row" id={`${id}-l`}>{def.label}</th>
      <td>
        {def.kind === 'series' ? (
          <SeriesPicker
            {...label}
            selected={String(value.effective)}
            probeType={probeType}
            disabled={busy}
            onChange={set}
          />
        ) : def.kind === 'agents' ? (
          <AgentPicker
            {...label}
            selected={String(value.effective)}
            agents={agents}
            disabled={busy}
            onChange={set}
          />
        ) : def.kind === 'bool' ? (
          <input
            {...field}
            type="checkbox"
            checked={value.effective === true}
            disabled={busy}
            onChange={(e) => set(e.target.checked)}
          />
        ) : def.kind === 'choice' ? (
          <select
            {...field}
            value={String(value.effective)}
            disabled={busy}
            onChange={(e) => set(e.target.value)}
          >
            {/* An unset choice (a record type nobody chose) has no option to
                show; without this the first option would look selected and
                picking it would change nothing. */}
            {shown === '' && <option value="">(default)</option>}
            {def.choices?.map((c) => (
              <option key={c.value} value={c.value}>
                {c.label}
              </option>
            ))}
          </select>
        ) : (
          <>
            <input
              {...field}
              value={draft}
              disabled={busy}
              size={10}
              type={def.kind === 'number' ? 'number' : 'text'}
              min={def.min}
              max={def.max}
              // Letters are part of the answer, so no numeric keypad; and no
              // capital, correction or spellcheck on a "5m".
              {...(duration && { inputMode: 'text', autoCapitalize: 'none', autoCorrect: 'off', spellCheck: false, autoComplete: 'off' })}
              onChange={(e) => setDraft(e.target.value)}
              onBlur={commit}
              // Saves without leaving the field, so the keyboard stays where it was.
              onKeyDown={(e) => e.key === 'Enter' && commit()}
            />
            {def.unit && <span id={`${id}-u`} className="unit">{def.unit}</span>}
          </>
        )}
        {def.hint && (
          <p id={`${id}-h`} className="hint small">
            {def.hint}
          </p>
        )}
        {problem && (
          <p id={`${id}-e`} className="field-error" role="alert">
            {problem}
          </p>
        )}
      </td>
      <td className="provenance">
        {isUnset(value) ? (
          <span className="chip">not set anywhere</span>
        ) : value.source === 'local' ? (
          <span className="chip local">set here</span>
        ) : value.source === 'outside' ? (
          // The ancestor that set this is above the caller's scope, so it has
          // no name they may be told. The value still applies, and saying so
          // is better than showing a number with no account of itself.
          <span className="chip">inherited from outside your scope</span>
        ) : (
          <span className="chip">
            inherited from <code>{value.source.path}</code>
          </span>
        )}
      </td>
      <td>
        {isLocal && !root && (
          <button disabled={busy} aria-label={`Reset ${def.label} to the group above`}
            onClick={async () => setRefocus(await onSet(null))}
          >
            Reset
          </button>
        )}
      </td>
    </tr>
  )
}

// AgentPicker replaces what used to be a free-text field. A name typed here
// that matched no enrolled agent meant the target was measured by nobody, with
// no error anywhere — an empty graph indistinguishable from one that is
// measured and never answers (DESIGN.md §4.4). Offering the enrolled names
// makes that unspellable.
//
// It is also why inheritance stays replace-not-accumulate: overriding
// pre-fills with the inherited set, so "everything from local, and this
// subtree also from ams-01" is one checkbox rather than a second inheritance
// mechanism to reason about.
function AgentPicker({
  'aria-labelledby': labelledBy,
  selected,
  agents,
  disabled,
  onChange,
}: {
  'aria-labelledby': string
  selected: string
  agents: AgentInfo[]
  disabled: boolean
  onChange: (v: string) => void
}) {
  const chosen = selected.trim().split(/\s+/).filter(Boolean)
  // What /api/v1/agents returned, local first. For an editor that is the agents
  // in their scope, the only ones the server lets them name; the local agent is
  // a row like any other and is listed only when it is one of those.
  const known = [...agents.filter((a) => a.is_local), ...agents.filter((a) => !a.is_local)].map((a) => a.name)
  // A name assigned before the agent was removed would otherwise vanish from
  // the list silently, and unchecking is not what happened to it.
  const orphaned = chosen.filter((n) => !known.includes(n))

  const toggle = (name: string, on: boolean) => {
    const next = on ? [...chosen, name] : chosen.filter((n) => n !== name)
    onChange(next.join(' '))
  }

  return (
    <div className="agent-picker" role="group" aria-labelledby={labelledBy}>
      {[...known, ...orphaned].map((name) => (
        <label key={name} className="agent-option">
          <input
            type="checkbox"
            checked={chosen.includes(name)}
            disabled={disabled}
            onChange={(e) => toggle(name, e.target.checked)}
          />
          <span>
            {name}
            {name === 'local' && <span className="unit">the master itself</span>}
            {orphaned.includes(name) && <span className="unit">not enrolled</span>}
          </span>
        </label>
      ))}
    </div>
  )
}

function TextField({
  label,
  value,
  busy,
  placeholder,
  onSave,
}: {
  label: string
  value: string
  busy: boolean
  placeholder?: string
  onSave: (v: string) => Promise<boolean>
}) {
  const [draft, setDraft] = useState(value)
  useEffect(() => setDraft(value), [value])
  return (
    <label className="field">
      <span>{label}</span>
      <input
        value={draft}
        disabled={busy}
        placeholder={placeholder}
        onChange={(e) => setDraft(e.target.value)}
        onBlur={() => draft !== value && void onSave(draft)}
        onKeyDown={(e) => e.key === 'Enter' && e.currentTarget.blur()}
      />
    </label>
  )
}

// One form for both kinds of node, because the only difference is whether a
// host is asked for. A target also gets its probe type here: picking it after
// creation meant finding it in the settings table first.
function AddChildForm({
  kind,
  inheritedType,
  busy,
  onSubmit,
  onCancel,
}: {
  kind: 'target' | 'group'
  /** The type the new node gets if none is chosen: its parent's. */
  inheritedType: string
  busy: boolean
  onSubmit: (body: TargetPatch) => Promise<string | null>
  onCancel: () => void
}) {
  const [name, setName] = useState('')
  const [host, setHost] = useState('')
  const [family, setFamily] = useState('v4')
  const [type, setType] = useState('')
  const [port, setPort] = useState('')
  const { error, setError, errorProps, describedBy, onChange, field } = useFormError('target')
  const effective = type || inheritedType
  const hasPort = PORT_TYPES.includes(effective)
  const typeChoices = SETTINGS.find((s) => s.key === 'probe_type')!.choices!
  // The autofocus brings the Name field into view, not the Create button under it.
  // A block body, on purpose: scrollIntoView returns a promise in current
  // Chrome (measured: Chrome 156 gives "[object Promise]"), and an effect that returns it has React call it as its cleanup.
  const formRef = useRef<HTMLFormElement>(null)
  useEffect(() => {
    formRef.current?.scrollIntoView({ block: 'nearest' })
  }, [])
  return (
    <form
      ref={formRef}
      className="add-child"
      onChange={onChange}
      onSubmit={async (e) => {
        e.preventDefault()
        setError(null)
        if (kind === 'group') {
          setError(await onSubmit({ name }))
          return
        }
        const settings: TargetPatch['settings'] = {}
        if (type) settings.probe_type = type
        if (hasPort && port) settings.probe_port = Number(port)
        setError(await onSubmit({ name, host, address_family: family, settings }))
      }}
    >
      <label>
        <span>
          Name <span className="note">(required)</span>
        </span>
        <input
          placeholder={kind === 'group' ? 'brabonet' : 'core-router'}
          autoFocus
          value={name}
          onChange={(e) => setName(e.target.value)}
          required
          {...field('name')}
        />
      </label>
      {kind === 'target' && (
        <>
          <label>
            <span>
              Host <span className="note">(required)</span>
            </span>
            <input
              placeholder="192.0.2.1 or example.org"
              value={host}
              onChange={(e) => setHost(e.target.value)}
              required
              {...field('host')}
            />
          </label>
          <label>
            <span>Address family</span>
            <select value={family} onChange={(e) => setFamily(e.target.value)} {...field('family')}>
              <option value="v4">v4</option>
              <option value="v6">v6</option>
              <option value="both">v4 + v6</option>
            </select>
          </label>
          <label>
            <span>Probe type</span>
            <select value={type} onChange={(e) => setType(e.target.value)} {...field('type')}>
              <option value="">{`same as above (${inheritedType})`}</option>
              {typeChoices.map((c) => (
                <option key={c.value} value={c.value}>
                  {c.label}
                </option>
              ))}
            </select>
          </label>
          {hasPort && (
            <label>
              <span>
                Port{' '}
                <span className="note">{effective === 'tcp' ? '(required)' : '(empty = the usual one)'}</span>
              </span>
              <input
                type="number"
                min={1}
                max={65535}
                size={6}
                value={port}
                onChange={(e) => setPort(e.target.value)}
                required={effective === 'tcp'}
                {...field('port')}
              />
            </label>
          )}
        </>
      )}
      {error && <ErrorText {...errorProps}>{error}</ErrorText>}
      <div className="add-child-buttons">
        <button type="submit" aria-describedby={describedBy} disabled={busy}>
          Create
        </button>
        <button type="button" onClick={onCancel} disabled={busy}>
          Cancel
        </button>
      </div>
    </form>
  )
}

/**
 * Which extra distributions to draw. "all" is its own choice rather than every
 * box ticked: the two mean different things over time — "all" picks up a series
 * added later, an explicit list does not — and collapsing them would silently
 * change a target's meaning on the next release that adds one.
 */
function SeriesPicker({
  'aria-labelledby': labelledBy,
  selected,
  probeType,
  disabled,
  onChange,
}: {
  'aria-labelledby': string
  selected: string
  probeType: string
  disabled: boolean
  onChange: (v: string) => void
}) {
  const all = selected.trim() === 'all'
  const offered = seriesFor(probeType)
  const chosen = new Set(all ? [] : selected.trim().split(/\s+/).filter(Boolean))
  const toggle = (name: string, on: boolean) => {
    const next = new Set(chosen)
    if (on) next.add(name)
    else next.delete(name)
    // Written from every known name, not only the ones offered here: a group
    // can hold names for a child of another probe type, and a toggle on this
    // node must not drop them.
    onChange(SERIES_NAMES.filter((n) => next.has(n)).join(' '))
  }
  return (
    <div className="series-picker" role="group" aria-labelledby={labelledBy}>
      <label>
        <input
          type="checkbox"
          checked={all}
          disabled={disabled}
          onChange={(e) => onChange(e.target.checked ? 'all' : '')}
        />{' '}
        every series that has data
      </label>
      {offered.map((n) => (
        <label key={n} className={all ? 'muted' : undefined}>
          <input
            type="checkbox"
            checked={all || chosen.has(n)}
            disabled={disabled || all}
            onChange={(e) => toggle(n, e.target.checked)}
          />{' '}
          {SERIES_LABELS[n]?.title ?? n}
        </label>
      ))}
    </div>
  )
}
