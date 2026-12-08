/**
 * How measurements are written down. Shared, because the same number rendered
 * two ways in two places is how a screen ends up contradicting itself.
 */

/**
 * The time of day and the date with the time, as a person reads them in a
 * sentence. The date keeps the browser's own order and separators; the hour
 * cycle is fixed on 24 hours, so "since 23:22:20" can be set against a plot's
 * axis without converting. `h23`, not `hour12: false`: some engines write
 * midnight as 24:00 with the latter. Locale and zone are only passed by tests.
 * `seconds` is off where a row never showed them; `short` is the two-digit
 * year of a window label.
 */
export function fmtTime(unixSeconds: number, seconds = true, locale?: string, timeZone?: string): string {
  return new Date(unixSeconds * 1000).toLocaleTimeString(locale ?? [], {
    hour: '2-digit',
    minute: '2-digit',
    ...(seconds ? { second: '2-digit' } : {}),
    hourCycle: 'h23',
    timeZone,
  })
}

/** The day only, in the reader's locale and time zone. */
export function fmtDate(unixSeconds: number, locale?: string): string {
  return new Date(unixSeconds * 1000).toLocaleDateString(locale ?? [], { dateStyle: 'medium' })
}

export function fmtDateTime(unixSeconds: number, opts: { seconds?: boolean; short?: boolean; locale?: string; timeZone?: string } = {}): string {
  const { seconds = true, short = false, locale, timeZone } = opts
  const d = new Date(unixSeconds * 1000)
  const loc = locale ?? []
  if (short) return d.toLocaleString(loc, { dateStyle: 'short', timeStyle: seconds ? 'medium' : 'short', hourCycle: 'h23', timeZone })
  return d.toLocaleString(loc, {
    year: 'numeric',
    month: 'numeric',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    ...(seconds ? { second: '2-digit' } : {}),
    hourCycle: 'h23',
    timeZone,
  })
}

/** Microseconds, at the precision the magnitude deserves. */
export function fmtUs(us: number): string {
  if (us < 1000) return `${Math.round(us)}µs`
  if (us < 1_000_000) return `${(us / 1000).toFixed(us < 10_000 ? 1 : 0)}ms`
  return `${(us / 1_000_000).toFixed(1)}s`
}

/**
 * Loss as a percentage, never rounding a real loss down to nothing.
 *
 * One packet in seven thousand is 0.014%, which `toFixed(1)` writes as "0.0%"
 * — while the cell beside it was coloured red, because the underlying number
 * is not zero. The reader is then looking at a screen that says no loss and
 * means loss. Zero is zero; anything smaller than the precision on show says
 * so as an inequality.
 */
export function fmtLoss(pct: number): string {
  if (pct <= 0) return '0.0%'
  if (pct < 0.1) return '<0.1%'
  return `${pct.toFixed(1)}%`
}

/**
 * What the cursor readout says about the replies of one interval or pooled
 * column. An interval that sent nothing (the prober could not ask: no address,
 * no route) is not "0/0 replies" and not "no reply", which would say the target
 * was asked and did not answer; it is no data.
 */
export function replyLines(sent: number, received: number, median: number, loss: number): string[] {
  if (sent === 0) return ['no data']
  return [
    Number.isNaN(median) ? 'no reply' : `median ${fmtUs(median)}`,
    `${received}/${sent} replies${loss > 0 ? ` · ${fmtLoss(loss * 100)} loss` : ''}`,
  ]
}

/** The finite values, sorted ascending. */
function sortedFinite(values: ArrayLike<number>): number[] {
  return Array.from(values)
    .filter((x) => Number.isFinite(x))
    .sort((a, b) => a - b)
}

/**
 * The figures of one canvas plot: what a sighted reader takes from it at a
 * glance. They are the line of text under the plot and, behind the plot's name
 * and window, its text alternative. The median is given as the lowest and the
 * highest point of the median line: each is the true median of one row's
 * samples (an interval, or a pooled column), and no figure is taken over the
 * medians themselves, which a median of medians would be. `intervals` counts
 * probe intervals, which a pooled read has more of than rows. Loss is across
 * everything sent, when it is known.
 */
export function chartFigures(p: {
  medians: ArrayLike<number>
  intervals: number
  fmt?: (v: number) => string
  sent?: ArrayLike<number>
  received?: ArrayLike<number>
}): string {
  if (p.intervals === 0) return 'no data in this window'
  const fmt = p.fmt ?? fmtUs
  const parts = [`${p.intervals} interval${p.intervals === 1 ? '' : 's'}`]
  const v = sortedFinite(p.medians)
  if (v.length === 0) parts.push('no replies')
  else parts.push(medianRange(v, fmt))
  if (p.sent && p.received) {
    let sent = 0
    let received = 0
    for (let i = 0; i < p.sent.length; i++) {
      sent += p.sent[i]
      received += p.received[i]
    }
    parts.push(sent > 0 ? `loss ${fmtLoss((1 - received / sent) * 100)}` : 'nothing sent')
  }
  return parts.join(', ')
}

/** Where a median line runs, from ascending medians: one figure when both ends read the same. */
function medianRange(sorted: ArrayLike<number>, fmt: (v: number) => string): string {
  const lo = fmt(sorted[0])
  const hi = fmt(sorted[sorted.length - 1])
  return lo === hi ? `median ${lo}` : `median between ${lo} and ${hi}`
}

/** The text alternative of one canvas plot: its name, its window and its figures, in a sentence. */
export function chartSummary(name: string, when: string, figures: string): string {
  return `${name}, ${when}: ${figures}.`
}

/**
 * The compare graph's alternative: one clause per plotted line, with the range
 * of that line as chartFigures gives it, and no figure taken over the medians.
 * A line that sent nothing in the window has no data; "no replies" says probes went out.
 */
export function compareSummary(
  when: string,
  lines: { label: string; medians: (number | null)[]; sent: ArrayLike<number> }[],
): string {
  if (lines.length === 0) return `Compare, ${when}: no series selected.`
  const per = lines.map((l) => {
    const v = sortedFinite(l.medians.filter((x): x is number => x !== null))
    if (v.length === 0) return `${l.label}: ${Array.from(l.sent).some((n) => n > 0) ? 'no replies' : 'no data'}`
    return `${l.label}: ${medianRange(v, fmtUs)}`
  })
  return `Compare pooled medians, ${when}. ${per.join('. ')}.`
}

/**
 * Send positions (1-based, ascending) the way an operator reads them, runs as
 * ranges: [16, 17, 18, 19, 20] is "16–20", [4, 8, 12] is "4, 8, 12". The same
 * notation `smokeng diag loss-pattern` prints.
 */
export function fmtPositions(at: readonly number[]): string {
  const parts: string[] = []
  for (let i = 0; i < at.length; i++) {
    let j = i
    while (j + 1 < at.length && at[j + 1] === at[j] + 1) j++
    parts.push(j > i ? `${at[i]}–${at[j]}` : `${at[i]}`)
    i = j
  }
  return parts.join(', ')
}

/**
 * What the positional-loss badge says on hover, for one flagged interval's
 * finding. Deliberately a statement about the pattern, not its cause: the test
 * says the loss does not fall where chance would put it, and rate limiting by
 * the target is one thing that fits that, not something established.
 */
export function positionalTitle(positions: readonly number[], window: number): string {
  const where =
    positions.length > 0
      ? `Loss concentrated at probes ${fmtPositions(positions)} of each interval`
      : 'Loss leans to one end of the send order'
  return (
    `${where}, over the last ${window} intervals with loss. That does not fit loss that falls ` +
    'where it happens to: it is consistent with rate limiting by the target, and not necessarily network loss.'
  )
}

/**
 * Which field of a form a server error is about, by the field's name in the
 * message, or null when the message does not name one unambiguously.
 *
 * Known ceiling: matching on message text is brittle. A reworded message in
 * internal/ falls through to null (no field is marked, and the error line is
 * announced as it was before). The upgrade path is a field name in the API
 * response.
 */
const FIELD_ERRORS = {
  // The tree wraps a node's error as "target 8 (name): …". The messages are
  // matched as the API sends them, without the Go package prefix (see
  // withoutPackagePrefixes in internal/api/server.go). The UI is embedded in
  // the binary, so it never talks to a master that still sends the prefix.
  target: {
    name: /^(target \d+ \(.*\): )?(name\b|duplicate sibling name)/,
    // "host and address_family must be set together" names both fields.
    host: /^(target \d+ \(.*\): )?host\b(?! and address_family)/,
    family: /^(target \d+ \(.*\): )?address_family\b/,
  },
  rule: {
    name: /^(name is required|a rule with this name already exists on this node)/,
    threshold: /^(loss )?threshold must be/,
    for: /^`for_intervals`/,
    clear: /^`clear_intervals`/,
  },
  // The end is the duration in "now" mode and Until in "window" mode; the form
  // knows which of the two it shows.
  silence: { end: /^(a silence needs an end after its start|silence must end after it starts)/ },
  grant: { group: /^a grant needs a group name/ },
  apitoken: {
    name: /^an API token (needs a name|name may|named ".*" already exists|with that name already exists)/,
  },
  agent: {
    name: /^(".*" is not a usable agent name|an agent name is at most|agent name ".*" contains|an agent named ".*" already exists$|an agent with that name already exists$)/,
  },
} as const

export type ErrorForm = keyof typeof FIELD_ERRORS

export function errorField(form: ErrorForm, message: string): string | null {
  const hits = Object.entries(FIELD_ERRORS[form]).filter(([, re]) => re.test(message))
  return hits.length === 1 ? hits[0][0] : null
}

// A setting's name in the API, its label on the row and, where the number in a
// refusal has one, its unit. Keep in step with SETTINGS in Admin.tsx.
const SETTING_NAMES: Record<string, [label: string, unit?: string]> = {
  probe_type: ['Probe type'],
  interval_s: ['Interval', 'seconds'],
  pings_per_interval: ['Pings per interval'],
  probe_mode: ['Probe mode'],
  burst_gap_ms: ['Burst gap', 'ms'],
  timeout_ms: ['Timeout', 'ms'],
  packet_size: ['Packet size', 'bytes'],
  probe_port: ['Port'],
  dns_query: ['DNS query'],
  dns_rr_type: ['DNS record type'],
  http_path: ['HTTP path'],
  dscp: ['DSCP'],
  agents: ['Agents'],
  trace_interval_s: ['Path discovery', 'seconds'],
  retention_s: ['Retention', 'seconds'],
  graph_series: ['Extra graphs'],
  positional_loss: ['Positional loss'],
}

const SETTING_KEYS = Object.keys(SETTING_NAMES).join('|')

// A refused value: the bounds are sent in the API's unit, so the unit is said.
const BOUNDS = new RegExp(`^(${SETTING_KEYS}) (must be (?:0 or )?between \\d+ and \\d+), got (-?\\d+)$`)
// Any other message that starts with a setting's API name.
const LEADS_WITH_SETTING = new RegExp(`^(${SETTING_KEYS}) (.+)$`)

// Messages that are right for someone calling the API and name things the form
// does not have. Each pattern is the server's text, copied from the Go source
// named beside it (format.test.ts holds the same strings); a message not listed
// here, or reworded there, is shown as it comes.
const FORM_MESSAGES: [RegExp, (m: RegExpExecArray) => string][] = [
  // internal/api/silences.go
  [
    /^a silence needs an end after its start: set ends_at, or duration_s$/,
    () => 'Give the silence an end after its start: a duration above zero, or an end time later than the start.',
  ],
  // internal/alert/alert.go, Rule.Validate (the "alert: " the Go package puts in front is dropped on the way out)
  [/^name is required$/, () => 'Type a name.'],
  [/^`for_intervals` must be at least 1 interval$/, () => 'Consecutive intervals before firing must be at least 1.'],
  [/^`clear_intervals` must be at least 1 interval$/, () => 'Intervals before clearing must be at least 1.'],
  // internal/store/grants.go
  [/^a grant needs a group name$/, () => 'Give the group this grant is for.'],
  // internal/tree/tree.go: the sibling's id means nothing on the form.
  [
    /^duplicate sibling name (".*") under target \d+$/,
    (m) => `A target named ${m[1]} already exists here. Choose another name.`,
  ],
  [
    /^host and address_family must be set together/,
    () => 'Give the target both a host and an address family, or neither to make it a group.',
  ],
  // internal/tree/limits.go, checkDNSName
  [
    /^host (".*") contains (.+), which is not part of a DNS name$/,
    (m) => `The host ${m[1]} contains ${m[2]}. Use letters, digits, hyphens and dots.`,
  ],
  // internal/tree/limits.go, bound and zeroOr; the setting's name becomes its label.
  [BOUNDS, (m) => `${SETTING_NAMES[m[1]][0]} ${m[2]}${SETTING_NAMES[m[1]][1] ? ' ' + SETTING_NAMES[m[1]][1] : ''}, got ${m[3]}.`],
  // internal/tree/tree.go, Validate: the number is milliseconds.
  [
    /^timeout_ms must be at most (\d+) \((.*)\)$/,
    (m) => `Timeout must be at most ${m[1]} ms (${m[2]}).`,
  ],
  // internal/tree/limits.go, resolvedLimits: milliseconds against seconds.
  [
    /^timeout_ms (\d+) is longer than the (\d+)s interval$/,
    (m) => `A timeout of ${m[1]} ms is longer than the interval of ${m[2]} seconds. Shorten the timeout or lengthen the interval.`,
  ],
  // internal/tree/tree.go and limits.go, other refusals of a setting.
  [LEADS_WITH_SETTING, (m) => `${SETTING_NAMES[m[1]][0]} ${m[2]}`],
]

// The tree puts "target <id> (<name>): " in front of a refusal it finds while
// checking one node: its own fields (Target.Validate, in internal/tree/tree.go,
// which is where "timeout_ms must be at most 600000" comes from), the timing of
// its resolved values and the load it puts on probing (internal/tree/limits.go,
// resolvedLimits). A refusal of a changed field (CheckLimits: the bounds,
// "must be between", the host and text checks) and the tree-wide ones come
// without it. The node can be another than the one edited, so the wrapper stays,
// but as the UI names nodes: by name, and the root, whose name is empty, as "/".
// It holds the id and the name, not the path, so two nodes with the same name
// under different parents read the same here; the path needs a server change.
const NODE_WRAPPER = /^target \d+ \((.*)\): (.*)$/s

/** What a form shows for a server message: the sentence for the form when the table has one, else the message as it came. */
export function formMessage(message: string): string {
  const wrapped = NODE_WRAPPER.exec(message)
  const inner = wrapped ? wrapped[2] : message
  let shown = inner
  for (const [re, say] of FORM_MESSAGES) {
    const m = re.exec(inner)
    if (m) {
      shown = say(m)
      break
    }
  }
  return wrapped ? `Target ${wrapped[1] || '/'}: ${shown}` : shown
}

// Durations in the settings are stored and sent as seconds; the units are only
// for the person typing or reading. A week is the largest unit because a month
// is not a fixed number of seconds.
const DURATION_UNITS: [string, number][] = [['w', 604800], ['d', 86400], ['h', 3600], ['m', 60], ['s', 1]]

/** A whole number with an optional unit (`90`, `5m`, `30 d`) as seconds, or null. A bare number is seconds. */
export function parseDuration(text: string): number | null {
  const m = /^(\d+)\s*([smhdw]?)$/i.exec(text.trim())
  if (!m) return null
  const seconds = Number(m[1]) * (DURATION_UNITS.find(([u]) => u === m[2].toLowerCase())?.[1] ?? 1)
  return Number.isSafeInteger(seconds) ? seconds : null
}

/** Seconds in the largest unit that divides them exactly: 2592000 -> `30d`, 90 -> `90s`, 0 -> `0`. */
export function fmtDuration(seconds: number): string {
  if (seconds === 0) return '0'
  const [unit, size] = DURATION_UNITS.find(([, s]) => seconds % s === 0) ?? ['s', 1]
  return `${seconds / size}${unit}`
}

/** What a typed duration means for a field showing `effective` seconds: the seconds to save, `unchanged`, or an error to show. */
export function readDuration(draft: string, effective: number): number | 'unchanged' | { error: string } {
  const seconds = parseDuration(draft)
  if (seconds === null) {
    return { error: 'not a duration: type a whole number with an optional unit s, m, h, d or w, like 90, 90s, 5m, 12h or 30d' }
  }
  return seconds === effective ? 'unchanged' : seconds
}
