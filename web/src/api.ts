import { readMeasurements } from './arrow.ts'

export interface Me {
  /** The master's own version. */
  version?: string
  /** Where agents reach this instance, when a proxy sits in front. */
  external_url?: string
  /** Only present for an admin: what an authenticated user with no grant may do. */
  default_role?: 'viewer' | 'none'
  authenticated: boolean
  auth_enabled: boolean
  role?: 'viewer' | 'admin'
  email?: string
  name?: string
  subject?: string
}

/** What a proxy answers, or the browser fails with, while smokeng is restarting. */
const away = (status: number) => status === 502 || status === 503 || status === 504

/** How long a read waits for smokeng to come back before it fails as before. */
const AWAY_MAX_MS = 60_000

let back: Promise<void> | null = null
const awayListeners = new Set<(away: boolean, back: boolean) => void>()

/**
 * Whether reads are waiting for smokeng now. A live refresh skips its tick
 * meanwhile: every skipped tick would otherwise be one more set of reads that
 * all fire at once at a server that has just started.
 */
export const serverAway = () => back !== null

/**
 * Calls fn with away true while reads are waiting for smokeng to answer again,
 * and false once they stop: with back true when it answered, false when they gave up.
 */
export function onServerAway(fn: (away: boolean, back: boolean) => void): () => void {
  awayListeners.add(fn)
  return () => awayListeners.delete(fn)
}

/**
 * One poll shared by every waiting read: resolves once smokeng answers again,
 * rejects after AWAY_MAX_MS. Polling once, not per read, keeps a screen of
 * twenty plots from retrying twenty times.
 */
function serverBack(): Promise<void> {
  back ??= (async () => {
    awayListeners.forEach((f) => f(true, false))
    const until = Date.now() + AWAY_MAX_MS
    let answered = false
    try {
      while (Date.now() < until) {
        await new Promise((r) => setTimeout(r, 2000))
        try {
          if (!away((await fetch('/api/v1/me', { cache: 'no-store', signal: AbortSignal.timeout(5000) })).status)) {
            answered = true
            return
          }
        } catch {
          // Still away, or a connection that hangs: the timeout keeps the
          // minute a minute.
        }
      }
      throw new Error('smokeng is not answering')
    } finally {
      back = null
      awayListeners.forEach((f) => f(false, answered))
    }
  })()
  return back
}

/**
 * A read that waits out a restart: when smokeng is away, it waits until it
 * answers and asks again, so a screen keeps its last figures for those seconds
 * instead of filling with errors. Only for reads: a change is not repeated.
 */
async function read(url: string): Promise<Response> {
  try {
    const r = await fetch(url, { cache: 'no-store' })
    if (!away(r.status)) return r
  } catch (e) {
    if (!(e instanceof TypeError)) throw e
  }
  await serverBack()
  return fetch(url, { cache: 'no-store' })
}

async function get<T>(url: string, what: string): Promise<T> {
  const r = await read(url)
  if (!r.ok) throw new Error(`${what}: HTTP ${r.status}`)
  return (await r.json()) as T
}

export async function fetchMe(): Promise<Me> {
  return get<Me>('/api/v1/me', 'me')
}

export async function logout(): Promise<void> {
  await fetch('/auth/logout', { method: 'POST' })
}

export interface AlertRule {
  id: number
  target_id: number
  name: string
  metric: 'loss' | 'median' | 'p95' | 'spread' | 'shape' | 'bimodality'
  op: '>' | '<'
  threshold: number
  for_intervals: number
  clear_intervals: number
  enabled: boolean
  /** Shape metrics only: 'auto' self-calibrates, 'tunable' uses the threshold. */
  mode?: 'auto' | 'tunable' | ''
  /** Shape metric only: 'rolling' recent history, or 'golden' captured reference. */
  baseline?: 'rolling' | 'golden' | ''
  /** The webhook's severity label. */
  severity: 'critical' | 'warning' | 'info'
  describes: string
}

export interface FiringAlert {
  rule: string
  metric: string
  target: string
  host: string
  agent: string
  value: number
  since?: number
  describes: string
  /** Identifiers the acknowledge call needs — names alone cannot address one. */
  rule_id: number
  target_id: number
  agent_id: number
  /** Address family of the series (v4, v6 or unknown); with the three ids it names one alert. */
  family: string
  /** Acknowledged: still firing, but marked seen so it stops demanding attention. */
  acked: boolean
  acked_by?: string
  acked_at?: number
  /** Silenced: still firing, but delivery is suppressed and the UI shows it muted. */
  silenced: boolean
  silenced_until?: number
}

/** A silence: matching alerts are suppressed over [starts_at, ends_at). */
export interface Silence {
  id: number
  /** Scope. Absent means every target/agent/rule; target_id covers a subtree. */
  target_id?: number
  target?: string
  agent_id?: number
  /** Absent means every family. */
  family?: string
  rule_id?: number
  starts_at: number
  ends_at: number
  reason: string
  created_by: string
  created_at: number
  /** Derived: the window covers now, or is still in the future. */
  active: boolean
  upcoming: boolean
}

export async function fetchSilences(): Promise<Silence[]> {
  return (await get<{ silences: Silence[] }>('/api/v1/silences', 'silences')).silences ?? []
}

/**
 * Book a silence. Give a `duration_s` for the quick "silence for N hours" from
 * now, or an explicit `starts_at`/`ends_at` window for a maintenance window.
 */
export function createSilence(body: {
  target_id?: number
  agent_id?: number
  family?: string
  rule_id?: number
  starts_at?: number
  ends_at?: number
  duration_s?: number
  reason?: string
}): Promise<unknown> {
  return mutate('/api/v1/silences', 'POST', body)
}

export function deleteSilence(id: number): Promise<unknown> {
  return mutate(`/api/v1/silences/${id}`, 'DELETE')
}

/** A captured reference distribution for a golden-baseline shape rule. */
export interface AlertBaseline {
  rule_id: number
  target_id: number
  agent_id: number
  from_ts: number
  to_ts: number
  intervals: number
  samples: number
  captured_at: number
  captured_by: string
}

export async function fetchAlertBaselines(): Promise<AlertBaseline[]> {
  return (await get<{ baselines: AlertBaseline[] }>('/api/v1/alert-baselines', 'baselines')).baselines ?? []
}

/** Capture what a window measured as a shape rule's reference. */
export function captureBaseline(
  ruleId: number,
  body: { target_id?: number; agent_id?: number; from?: number; to?: number },
): Promise<unknown> {
  return mutate(`/api/v1/alert-rules/${ruleId}/baseline`, 'POST', body)
}

export function clearBaseline(ruleId: number): Promise<unknown> {
  return mutate(`/api/v1/alert-rules/${ruleId}/baseline`, 'DELETE')
}

/** The two distributions a fired shape alert is about, for the overlay. */
export interface ShapeReference {
  rule_id: number
  target_id: number
  agent_id: number
  kind: 'golden' | 'rolling' | ''
  available: boolean
  reference: number[] | null
  current: number[] | null
}

export async function fetchShapeReference(
  ruleId: number,
  targetId: number,
  agentId: number,
  family: string,
): Promise<ShapeReference> {
  const p = new URLSearchParams({
    rule_id: String(ruleId),
    target_id: String(targetId),
    agent_id: String(agentId),
    family,
  })
  return get<ShapeReference>(`/api/v1/shape-reference?${p.toString()}`, 'shape reference')
}

/** One outage in an availability report: a contiguous run of down intervals. */
export interface DowntimeEpisode {
  start_ts: number
  end_ts: number
  duration_s: number
  intervals: number
}

/** Availability over a window, with coverage kept separate from availability. */
export interface AvailabilityReport {
  from: number
  to: number
  interval_s: number
  down_threshold_pct: number
  window_s: number
  up_s: number
  down_s: number
  unknown_s: number
  covered_s: number
  up_intervals: number
  down_intervals: number
  has_data: boolean
  /** up_s / covered_s — over measured time only. 0 when there is no data. */
  availability: number
  /** covered_s / window_s — how much of the window was actually measured. */
  coverage: number
  downtime: DowntimeEpisode[]
}

export interface AvailabilityResponse {
  target: string
  target_id: number
  from: number
  to: number
  interval_s: number
  down_threshold_pct: number
  agents: { agent_id: number; agent: string; report: AvailabilityReport }[]
}

/**
 * `family` is sent only when set: without it the server answers for the IPv4
 * series of a target measured over both, which is also the only series of any
 * other target.
 */
export function availabilityURL(
  targetId: number,
  from: number,
  to: number,
  downThreshold?: number,
  family?: string,
): string {
  const p = new URLSearchParams({
    target_id: String(targetId),
    from: String(from),
    to: String(to),
  })
  if (downThreshold !== undefined) p.set('down_threshold', String(downThreshold))
  if (family) p.set('family', family)
  return `/api/v1/availability?${p.toString()}`
}

export async function fetchAvailability(
  targetId: number,
  from: number,
  to: number,
  downThreshold?: number,
  family?: string,
): Promise<AvailabilityResponse> {
  return get<AvailabilityResponse>(availabilityURL(targetId, from, to, downThreshold, family), 'availability')
}

/**
 * Acknowledge a firing alert, or clear the acknowledgement with `ack: false`.
 * The alert keeps firing; this only quiets the UI's attention.
 */
export function acknowledgeAlert(
  a: Pick<FiringAlert, 'rule_id' | 'target_id' | 'agent_id' | 'family'>,
  ack: boolean,
): Promise<unknown> {
  return mutate('/api/v1/alerts/ack', 'POST', {
    rule_id: a.rule_id,
    target_id: a.target_id,
    agent_id: a.agent_id,
    family: a.family,
    ack,
  })
}

export async function fetchAlertRules(): Promise<AlertRule[]> {
  return (await get<{ rules: AlertRule[] }>('/api/v1/alert-rules', 'alert rules')).rules ?? []
}

/** The webhook's delivery record since the master started (alert.DeliveryStats). */
export interface DeliveryStatus {
  ok: number
  failed: number
  dropped: number
  /** A delivery failed or a batch was dropped, and none has gone through since. */
  failing: boolean
  last_ok?: number
  last_failed_at?: number
  /** As the server worded it, with the webhook URL reduced to its host. */
  last_error?: string
  last_dropped_at?: number
}

export async function fetchFiringAlerts(): Promise<{
  alerts: FiringAlert[]
  /** Rules are being evaluated. */
  enabled: boolean
  /** Transitions are posted somewhere as well as recorded. */
  delivering: boolean
  /** How the webhook is doing since start; for a global admin only. */
  delivery?: DeliveryStatus
}> {
  return get('/api/v1/alerts', 'alerts')
}

/** One transition: a rule started firing, or stopped. */
export interface AlertEvent {
  id: number
  ts: number
  firing: boolean
  rule: string
  describes: string
  value: number
  target: string
  /** Absent when the target has since been deleted. */
  target_id?: number
  agent_id: number
  family: string
}

/** The newest `limit` events, of one target when `targetId` is given. */
export async function fetchAlertEvents(limit = 50, targetId?: number): Promise<AlertEvent[]> {
  const only = targetId === undefined ? '' : `&target_id=${targetId}`
  const r = await read(`/api/v1/alert-events?limit=${limit}${only}`)
  // Absent on an instance whose store cannot keep history; an empty list reads
  // the same as "nothing has happened yet", which is the honest fallback.
  if (r.status === 404) return []
  if (!r.ok) throw new Error(`alert events: HTTP ${r.status}`)
  return ((await r.json()) as { events: AlertEvent[] }).events ?? []
}

export function createAlertRule(body: Partial<AlertRule>): Promise<unknown> {
  return mutate('/api/v1/alert-rules', 'POST', body)
}

export function updateAlertRule(id: number, body: Partial<AlertRule>): Promise<unknown> {
  return mutate(`/api/v1/alert-rules/${id}`, 'PATCH', body)
}

export function deleteAlertRule(id: number): Promise<unknown> {
  return mutate(`/api/v1/alert-rules/${id}`, 'DELETE')
}

/**
 * Where an effective setting came from: this node, the ancestor that set it,
 * or — for a caller scoped to a subtree — an ancestor above their scope, whose
 * path they may not know (DESIGN.md §7.4). The value is still reported; only
 * the path it came from is withheld.
 */
export type Provenance = 'local' | 'outside' | { id: number; name: string; path: string }

/**
 * True when no node in the tree sets this value at all.
 *
 * Only the optional per-probe-type settings can be in this state — the root is
 * required to set every other inheritable default — and it arrives as a zero
 * provenance with no id and no path. Rendering that as "inherited from" would
 * name an ancestor that does not exist, so the two cases are told apart here
 * rather than in each screen that shows a setting.
 */
export function isUnset(v: SettingValue<unknown>): boolean {
  return v.local === null && typeof v.source === 'object' && v.source.id === 0
}

/**
 * One resolved setting (DESIGN.md §4.2). `local` is null when the value is
 * inherited, which is exactly what the override and revert controls act on —
 * the server never flattens this away.
 */
export interface SettingValue<T> {
  local: T | null
  effective: T
  source: Provenance
}

export interface TargetSettings {
  interval_s: SettingValue<number>
  trace_interval_s: SettingValue<number>
  /** How long raw measurements are kept, in seconds; 0 keeps them forever. */
  retention_s: SettingValue<number>
  pings_per_interval: SettingValue<number>
  probe_mode: SettingValue<string>
  burst_gap_ms: SettingValue<number>
  timeout_ms: SettingValue<number>
  packet_size: SettingValue<number>
  dscp: SettingValue<number>
  agents: SettingValue<string>
  /** What the N probes of an interval are: icmp, dns, tcp, http, https, irtt, ntp, doh, stamp, quic. */
  probe_type: SettingValue<string>
  /** 0 means "the default for this probe type"; tcp has none and requires one. */
  probe_port: SettingValue<number>
  dns_query: SettingValue<string>
  dns_rr_type: SettingValue<string>
  http_path: SettingValue<string>
  /** Off by default; trusting the issuing CA is the better answer. */
  tls_skip_verify: SettingValue<boolean>
  /**
   * Which extra per-packet distributions are drawn: a space-separated list of
   * series names, "all" for every one that has data, or "" for none. Display
   * only — everything measured is kept whatever this says, so switching a
   * graph on shows its history rather than starting it from that moment.
   */
  graph_series: SettingValue<string>
  /**
   * Whether alert rules on loss count intervals flagged as losing at fixed send
   * positions: "exclude" (the default) or "flag_only".
   */
  positional_loss: SettingValue<string>
}

export type SettingKey = keyof TargetSettings

export interface Target {
  id: number
  parent_id: number | null
  name: string
  path: string
  host: string | null
  address_family: string | null
  title: string | null
  notes: string | null
  hidden: boolean
  enabled: boolean
  sort_order: number
  is_group: boolean
  /**
   * Why the prober refuses this target as configured (a tcp target with no
   * port, an ntp target whose probes are under 2 s apart), in the words the
   * log uses and without a full stop. Absent when it is measured, and for a
   * group. A target in this state has no data, so it is the reason a graph is empty.
   */
  not_measured?: string
  /** Whether the caller may change this node: a grant is per subtree. */
  writable: boolean
  settings: TargetSettings
}

export async function fetchTargets(): Promise<Target[]> {
  return (await get<{ targets: Target[] }>('/api/v1/targets', 'targets')).targets
}

/** Surfaces the server's validation message, which names the offending field. */
async function mutate(url: string, method: string, body?: unknown): Promise<unknown> {
  const r = await fetch(url, {
    method,
    headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  const text = await r.text()
  const parsed: unknown = text ? JSON.parse(text) : null
  if (!r.ok) {
    const msg = (parsed as { error?: string } | null)?.error
    throw new Error(msg ?? `HTTP ${r.status}`)
  }
  return parsed
}

export interface TargetPatch {
  parent_id?: number
  name?: string
  host?: string | null
  address_family?: string | null
  title?: string | null
  notes?: string | null
  hidden?: boolean
  enabled?: boolean
  sort_order?: number
  // A setting set to null is cleared, reverting the node to inheritance.
  settings?: Partial<Record<SettingKey, number | string | boolean | null>>
}

export function createTarget(body: TargetPatch): Promise<unknown> {
  return mutate('/api/v1/targets', 'POST', body)
}

export function updateTarget(id: number, body: TargetPatch): Promise<unknown> {
  return mutate(`/api/v1/targets/${id}`, 'PATCH', body)
}

/** Where an irtt endpoint's HMAC key comes from; `key` only when it is stored here. */
export interface IrttKey {
  endpoint: string
  source: 'db' | 'keyfile' | 'none'
  key?: string
}

const irttKeyURL = (endpoint: string) => `/api/v1/irtt-keys/${encodeURIComponent(endpoint)}`

export function fetchIrttKey(endpoint: string): Promise<IrttKey> {
  return get<IrttKey>(irttKeyURL(endpoint), 'irtt key')
}

export function putIrttKey(endpoint: string, body: { key: string } | { generate: true }): Promise<IrttKey> {
  return mutate(irttKeyURL(endpoint), 'PUT', body) as Promise<IrttKey>
}

export function deleteIrttKey(endpoint: string): Promise<unknown> {
  return mutate(irttKeyURL(endpoint), 'DELETE')
}

export function deleteTarget(id: number, recursive: boolean): Promise<unknown> {
  return mutate(`/api/v1/targets/${id}${recursive ? '?recursive=true' : ''}`, 'DELETE')
}

/**
 * A grant gives an OIDC group a role on `target_id` and everything beneath
 * it — isolation is total, so a group scoped to a subtree cannot learn that
 * anything outside it exists. `path` is the target's full path, for display.
 * The global `admin` role is separate: it comes from the identity provider
 * and is never granted here.
 */
export interface Grant {
  id: number
  group: string
  target_id: number
  role: 'viewer' | 'editor'
  path: string
}

export async function fetchGrants(): Promise<Grant[]> {
  return (await get<{ grants: Grant[] }>('/api/v1/grants', 'grants')).grants ?? []
}

/** Posting the same (group, target_id) again re-roles the existing grant rather than duplicating it. */
export function createGrant(body: {
  group: string
  target_id: number
  role: 'viewer' | 'editor'
}): Promise<unknown> {
  return mutate('/api/v1/grants', 'POST', body)
}

export function deleteGrant(id: number): Promise<unknown> {
  return mutate(`/api/v1/grants/${id}`, 'DELETE')
}

/**
 * One series, columnar and worker-transferable: parallel arrays plus a
 * flattened samples buffer with row offsets (offsets[i]..offsets[i+1]).
 * RTTs are microseconds, sorted ascending within each row.
 */
export interface Series {
  ts: Float64Array // unix seconds, interval start
  sent: Float64Array
  received: Float64Array
  flags: Uint8Array
  offsets: Uint32Array // length rows+1
  values: Uint32Array // all samples, concatenated
  /**
   * ICMP type<<8|code per row, or null where nothing was refused. Of a pooled
   * read, as with sendErrors and probeErrors, each column's commonest.
   */
  icmpErrors: (number | null)[]
  /**
   * Why the local side could not send, per row, or null where it sent
   * everything. The quality flags say a send failed; this says what failed.
   */
  sendErrors: (number | null)[]
  /**
   * Per row: null unless the master found this series to lose its probes at
   * fixed places in the send order, as of this interval. Then the send positions
   * (from 1) that lost clearly more than their share, which is an empty list
   * when the loss leans to one end without a position standing out.
   */
  lossPositions: (number[] | null)[]
  /** Per row, with lossPositions: how many intervals the finding rests on. */
  lossWindows: (number | null)[]
  /**
   * Why the far end gave the row's failed probes no successful answer — a
   * refused connection, an HTTP status, a DNS rcode (store.ProbeError) — or null
   * where none failed that way. Of a pooled read, each column's commonest.
   */
  probeErrors: (number | null)[]
  /**
   * The extra per-packet distributions measured beside the round trip, keyed
   * by series name. Absent from the map when no interval in the window carried
   * one, which is how "this target does not measure it" reads.
   */
  extra: Record<string, ExtraSeries>
  /**
   * Present when the server pooled the window per pixel column (a read with
   * `columns`): each row is then a column [ts, ends), sent and received are
   * sums over it, and the samples are the pooled quantiles (docs/api.md).
   */
  pooled?: PooledColumns
}

/** What only a pooled column has. */
export interface PooledColumns {
  ends: Float64Array
  /** Intervals stored in the column; against the target's interval, coverage. */
  rounds: Float64Array
  /** Intervals in the column that carried any quality flag. */
  flagged: Float64Array
  /** Intervals in the column flagged as losing probes at fixed send positions. */
  positional: Float64Array
}

/**
 * One extra per-packet distribution, in the same columnar shape as the round
 * trip. Values are signed: inter-packet delay variation is negative exactly
 * when a packet arrived sooner than the one before it.
 */
export interface ExtraSeries {
  offsets: Uint32Array // length rows+1
  values: Int32Array // all samples, concatenated, µs
  /**
   * 1 where this interval measured the series, 0 where it did not. Without it
   * a row the peer returned no timestamps for would be indistinguishable from
   * one where every packet arrived on schedule — both hold zero samples, and
   * only one of them is a measurement.
   */
  measured: Uint8Array
}

export { SERIES_LABELS, SERIES_NAMES, seriesFor, type SeriesName } from './series.ts'

/**
 * Why a probe could not be put on the wire (store.SendReason* in Go). An
 * unknown code is shown as itself rather than guessed at, so data from a newer
 * prober stays legible.
 */
const SEND_REASONS: Record<number, string> = {
  1: 'the socket refused the write',
  2: 'connection refused — the far end, or a router speaking for it, rejected the traffic',
  3: 'no route to the target',
  4: 'no address to send to',
  5: 'the session was refused',
  6: 'the session broke part-way',
  7: 'the session sent fewer probes than asked — this prober fell short, not the network',
  8: 'the session got no reply — silence, which is not the same as refusal',
  9: "this prober's own deadline expired before sending — nothing was asked of the target",
}

export function sendReasonName(code: number): string {
  return SEND_REASONS[code] ?? `reason ${code}`
}

/** The same reasons in a few words, for a note that names many things at once. */
const SEND_REASON_LABELS: Record<number, string> = {
  1: 'write refused',
  2: 'refused by the far end',
  3: 'no route',
  4: 'no address',
  5: 'session refused',
  6: 'session broke',
  7: 'session fell short',
  8: 'session got no reply',
  9: 'prober deadline',
}

export function sendReasonLabel(code: number): string {
  return SEND_REASON_LABELS[code] ?? `reason ${code}`
}

/**
 * Names for the ICMP errors worth telling apart. Anything else is shown as
 * its raw type and code rather than guessed at.
 */
const ICMP_NAMES: Record<number, string> = {
  0x0300: 'network unreachable',
  0x0301: 'host unreachable',
  0x0302: 'protocol unreachable',
  0x0303: 'port unreachable',
  0x0304: 'fragmentation needed',
  0x0309: 'network prohibited',
  0x030a: 'host prohibited',
  0x030d: 'administratively filtered',
  0x0500: 'redirect',
  0x0b00: 'TTL exceeded',
  0x0b01: 'fragment reassembly timeout',
}

/**
 * The same for ICMPv6, whose types are numbered differently: the prober stores
 * the raw ICMPv6 type and code for a v6 series, so 3/0 there is "hop limit
 * exceeded", not "network unreachable".
 */
const ICMP6_NAMES: Record<number, string> = {
  0x0100: 'no route to destination',
  0x0101: 'administratively prohibited',
  0x0103: 'address unreachable',
  0x0104: 'port unreachable',
  0x0200: 'packet too big',
  0x0300: 'hop limit exceeded',
  0x0301: 'fragment reassembly time exceeded',
}

/** An ICMP error by name, read as ICMPv6 for a v6 series. */
export function icmpErrorName(packed: number, v6 = false): string {
  const type = packed >> 8
  const code = packed & 0xff
  if (v6) return ICMP6_NAMES[packed] ?? (type === 4 ? `parameter problem (code ${code})` : `ICMPv6 type ${type} code ${code}`)
  return ICMP_NAMES[packed] ?? `ICMP type ${type} code ${code}`
}

/** store.ProbeConn*: why a connection to the service gave no answer. */
const PROBE_CONN: Record<number, string> = {
  1: 'connection refused',
  2: 'connection reset',
  3: 'timed out',
  4: 'TLS or certificate rejected',
  5: 'connection failed',
  6: 'closed without a response',
  7: 'no route to host',
  8: 'answered, but not what was asked',
}

/** store.ProbeNTP*: why an NTP server's reply is not a time. */
const NTP_REASONS: Record<number, string> = {
  1: 'rate limited (RATE)',
  2: 'access denied (DENY)',
  3: 'access restricted (RSTR)',
  4: 'kiss-o\'-death',
  5: 'unsynchronised',
}

/** The DNS response codes, by number (RFC 1035 and 2136). */
const DNS_RCODES: Record<number, string> = {
  1: 'FORMERR',
  2: 'SERVFAIL',
  3: 'NXDOMAIN',
  4: 'NOTIMP',
  5: 'REFUSED',
  6: 'YXDOMAIN',
  7: 'YXRRSET',
  8: 'NXRRSET',
  9: 'NOTAUTH',
  10: 'NOTZONE',
}

/**
 * A probe error (store.ProbeError: kind in the top four bits, detail below) in
 * words. An unknown one is shown as its parts rather than guessed at, so data
 * from a newer prober stays legible.
 */
export function probeErrorName(code: number): string {
  const kind = code >> 12
  const detail = code & 0xfff
  if (kind === 1) return PROBE_CONN[detail] ?? `connection error ${detail}`
  if (kind === 2) return `HTTP ${detail}`
  if (kind === 3) return `DNS ${DNS_RCODES[detail] ?? `rcode ${detail}`}`
  if (kind === 4) return `NTP ${NTP_REASONS[detail] ?? `reason ${detail}`}`
  return `probe error ${code}`
}

/** One recorded route, and when it took effect. */
export interface PathChange {
  ts: number
  hops: string[]
}

export function pathsURL(targetId: number, agentId: number, from: number, to: number, family?: string): string {
  return `/api/v1/paths?target_id=${targetId}&agent_id=${agentId}&from=${from}&to=${to}${family ? `&family=${family}` : ''}`
}

export async function fetchPathChanges(
  targetId: number,
  agentId: number,
  from: number,
  to: number,
  family?: string,
): Promise<PathChange[]> {
  const url = pathsURL(targetId, agentId, from, to, family)
  return (await get<{ changes: PathChange[] }>(url, 'paths')).changes ?? []
}

export interface AgentInfo {
  /** What the agent said it was running when it last reported. */
  version?: string
  id: number
  name: string
  enabled: boolean
  is_local: boolean
  last_seen?: number
  pubkey?: string
  /**
   * How often it should be heard from: its shortest target interval plus the
   * push cadence. Absent for the local prober, a disabled agent, and one that
   * measures nothing.
   */
  report_every_s?: number
  /** Whether it has been, with report_every_s: late past two cadences, silent past ten. */
  state?: 'reporting' | 'late' | 'silent' | 'never'
  /**
   * The probe types of targets assigned to it that it did not announce it can
   * measure (it predates them). The master does not send those, so nothing
   * arrives for them. Absent when there are none, and for the local prober.
   */
  cannot_measure?: string[]
}

export async function fetchAgents(): Promise<AgentInfo[]> {
  return (await get<{ agents: AgentInfo[] }>('/api/v1/agents', 'agents')).agents ?? []
}

/** The local prober (id 0) refuses both fields — the UI should not offer them for it. */
export function updateAgent(id: number, body: { name?: string; enabled?: boolean }): Promise<unknown> {
  return mutate(`/api/v1/agents/${id}`, 'PATCH', body)
}

/** Refused, with an explanatory error, if the agent has ever reported a measurement. */
export function deleteAgent(id: number): Promise<unknown> {
  return mutate(`/api/v1/agents/${id}`, 'DELETE')
}

export interface AgentToken {
  id: number
  name: string
  created_at: number
  expires_at: number
  used: boolean
  expired: boolean
  used_at?: number
  agent_id?: number
}

export async function fetchAgentTokens(): Promise<AgentToken[]> {
  return (await get<{ tokens: AgentToken[] }>('/api/v1/agent-tokens', 'agent tokens')).tokens ?? []
}

/** The plaintext `token` is returned only in this response — it is never shown again. */
export interface NewAgentToken {
  id: number
  name: string
  token: string
  created_at: number
  expires_at: number
}

export function createAgentToken(name: string, ttlS?: number): Promise<NewAgentToken> {
  return mutate('/api/v1/agent-tokens', 'POST', ttlS ? { name, ttl_s: ttlS } : { name }) as Promise<NewAgentToken>
}

/** Only an unspent token can be revoked. */
export function deleteAgentToken(id: number): Promise<unknown> {
  return mutate(`/api/v1/agent-tokens/${id}`, 'DELETE')
}

/** A credential for a monitoring integration; admin-only. */
export interface ApiToken {
  id: number
  name: string
  target_id: number | null
  /** Absent for the whole tree. */
  target_path?: string
  caps: string[]
  last4: string
  created_at: number
  created_by: string
  expires_at: number | null
  last_used_at: number | null
  expired: boolean
}

export async function fetchApiTokens(): Promise<ApiToken[]> {
  return (await get<{ tokens: ApiToken[] }>('/api/v1/api-tokens', 'API tokens')).tokens ?? []
}

/** The plaintext `token` is returned only in this response — it is never shown again. */
export interface NewApiToken extends ApiToken {
  token: string
}

export function createApiToken(body: {
  name: string
  caps: string[]
  target_id?: number
  /** Unix seconds. */
  expires_at?: number
}): Promise<NewApiToken> {
  return mutate('/api/v1/api-tokens', 'POST', body) as Promise<NewApiToken>
}

export function deleteApiToken(id: number): Promise<unknown> {
  return mutate(`/api/v1/api-tokens/${id}`, 'DELETE')
}

/**
 * Requests for the same window that are already in flight, so the detail page
 * asks once instead of once per plot.
 *
 * A target drawing the round trip and three extra series mounts four
 * components, each of which fetched and decoded the whole Arrow payload —
 * four identical requests, four full decodes, for one window. Only *concurrent*
 * requests are shared: nothing is cached after it settles, so a refresh or a
 * range change still goes to the server and there is no staleness to reason
 * about.
 *
 * Each caller gets its own copy of the buffers. They are transferred to a
 * render worker, which neuters them, so handing the same arrays to four
 * consumers would leave three of them holding empty views.
 */
const inFlight = new Map<string, { at: number; p: Promise<Series> }>()

/**
 * How long a request stays shareable, measured from when it was *started*, not
 * from when it settled.
 *
 * Sharing only strictly concurrent requests was not enough: the four plots
 * mount a few milliseconds apart, so the first often settles before the last
 * asks, and the page still made two round trips.
 *
 * Timing from the start rather than the settle bounds how old the data can be
 * when it is handed out, at the cost of not sharing a request that itself took
 * longer than this — which is the right way round. The key carries the exact
 * time range, and the shortest interval a target can be configured with is ten
 * seconds, so a window this brief cannot serve anything a caller would not have
 * received from its own request.
 */
const SHARE_MS = 2000

/**
 * One series over [from, to). With `columns`, the width of the plot in device
 * pixels, a window holding more intervals than that comes back pooled per column
 * (Series.pooled); without it, the window comes back interval by interval, and a
 * long one is refused.
 */
export function fetchSeries(
  targetId: number,
  agentId: number,
  from: number,
  to: number,
  columns?: number,
  family?: string,
): Promise<Series> {
  // The request itself is the key, so everything that makes two requests
  // different, the family included, makes two entries: the v4 and the v6 plot
  // of one target mount together and must not be handed each other's data.
  const key = seriesURL(targetId, agentId, from, to, columns, family)
  const now = Date.now()
  const hit = inFlight.get(key)
  if (hit && now - hit.at < SHARE_MS) return hit.p.then((s) => structuredClone(s))
  const p = fetchSeriesUncached(key).catch((e: unknown) => {
    // A failure is never shared: the next caller must be able to try again.
    // Guarded like the timeout below, and for the same reason — a slow request
    // that has already been evicted must not delete the entry that replaced
    // it, which would cost the next caller its coalescing.
    if (inFlight.get(key)?.p === p) inFlight.delete(key)
    throw e
  })
  inFlight.set(key, { at: now, p })
  // Bounded: entries are dropped once they can no longer be shared, so a long
  // session scrubbing through ranges does not accumulate them.
  setTimeout(() => {
    if (inFlight.get(key)?.p === p) inFlight.delete(key)
  }, SHARE_MS)
  return p.then((s) => structuredClone(s))
}

/** The measurements request; `family` is sent only when set, as for availabilityURL. */
export function seriesURL(
  targetId: number,
  agentId: number,
  from: number,
  to: number,
  columns?: number,
  family?: string,
): string {
  const cols = columns === undefined ? '' : `&columns=${columns}`
  const fam = family ? `&family=${family}` : ''
  return `/api/v1/measurements?target_id=${targetId}&agent_id=${agentId}&from=${from}&to=${to}${cols}${fam}`
}

async function fetchSeriesUncached(url: string): Promise<Series> {
  const r = await read(url)
  if (!r.ok) {
    // A 400 says what to change (a window too large for one read); that is
    // worth showing, where a status code alone is not.
    const msg = r.status === 400 ? ((await r.json().catch(() => null)) as { error?: string } | null)?.error : undefined
    throw new Error(msg ? `measurements: ${msg}` : `measurements: HTTP ${r.status}`)
  }
  return decodeSeries(new Uint8Array(await r.arrayBuffer()))
}

/**
 * Decode the Arrow stream a measurements request answers with (see arrow.ts for
 * what it accepts and why it is not a library). Whatever is wrong with the bytes
 * (not Arrow at all, a stream cut short, a length that is not true, a proxy's
 * error page) comes out as one Error that begins "measurements:", the way the
 * HTTP failure does, because that is what the page shows the reader.
 */
export function decodeSeries(bytes: Uint8Array): Series {
  try {
    return readMeasurements(bytes)
  } catch (e) {
    if (e instanceof Error && e.message.startsWith('measurements: ')) throw e
    throw new Error(
      `measurements: the response is not a valid measurement table (${e instanceof Error ? e.name : 'unknown error'})`,
    )
  }
}

/** The whole target tree as TOML — the same text `config export` writes. */
export async function exportConfig(): Promise<string> {
  const r = await read('/api/v1/config')
  if (!r.ok) throw new Error(`config export: HTTP ${r.status}`)
  return r.text()
}

export interface ImportResult {
  summary: string
  warnings?: string[]
}

/**
 * Apply a TOML file declaratively. Never prunes: absence disables here, which
 * is recoverable by importing again. Pruning deletes, and stays on the command
 * line.
 */
export async function importConfig(toml: string): Promise<ImportResult> {
  const r = await fetch('/api/v1/config', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/toml' },
    body: toml,
    cache: 'no-store',
  })
  const body = (await r.json().catch(() => ({}))) as { error?: string } & ImportResult
  if (!r.ok) throw new Error(body.error ?? `config import: HTTP ${r.status}`)
  return body
}
