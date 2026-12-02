import { useEffect, useRef, useState } from 'react'
import { announce, StatusDot, notify, NavLink } from './shared'
import { afterName, alertKey, alertName, countUnacked, firingAnnouncement, openTargetName, seriesLabel } from './util'
import { acknowledgeAlert, fetchFiringAlerts, type FiringAlert } from './api'
import { keepInView } from './shared'
import { fmtTime } from './format'

/**
 * What is firing, reachable from every page.
 *
 * The Alerts page already lists these, but an operator who is looking at a
 * graph should not have to go and ask whether anything is wrong — an alert
 * nobody navigated to is an alert nobody saw. The count sits on the icon so
 * the answer is visible without opening anything.
 *
 * The badge is absent rather than "0" when nothing is firing: a zero is a
 * number to read, and the useful state is the one that draws no attention at
 * all.
 */
export default function Bell({
  open,
  onOpenChange,
  onOpenAlerts,
  onOpenDetail,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  onOpenAlerts: () => void
  onOpenDetail: (targetId: number) => void
}) {
  const [alerts, setAlerts] = useState<FiringAlert[]>([])
  // Whether transitions are posted anywhere, not whether they are evaluated:
  // rules are always evaluated, and the firing list below is proof of it. The
  // only thing a missing webhook changes is that nothing is posted onward.
  const [delivering, setDelivering] = useState(true)

  // The unacknowledged count at the last poll; null until the first one.
  const lastCount = useRef<number | null>(null)

  const poll = () =>
    fetchFiringAlerts()
      .then((r) => {
        const n = countUnacked(r.alerts ?? [])
        const say = firingAnnouncement(lastCount.current, n)
        if (say) announce(say)
        lastCount.current = n
        setAlerts(r.alerts ?? [])
        setDelivering(r.delivering)
      })
      // A failed poll leaves the last known state rather than clearing it.
      // Showing "all quiet" because the request failed would be the one
      // wrong answer this control can give.
      .catch(() => undefined)

  useEffect(() => {
    void poll()
    const t = setInterval(() => void poll(), 30_000)
    return () => clearInterval(t)
    // poll closes over only setState setters, which are stable.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const ack = async (a: FiringAlert) => {
    await acknowledgeAlert(a, !a.acked)
    await poll() // reflect the new state at once rather than waiting 30s
    notify(`${a.acked ? 'Unacknowledged' : 'Acknowledged'} ${alertName(a)}`)
  }

  // The badge counts what still needs attention: alerts that are neither
  // acknowledged nor silenced. Both are still firing and still listed, just not
  // shouting.
  const unacked = countUnacked(alerts)

  return (
    <div className="bell">
      <button
        className="icon-button"
        aria-label={unacked ? `${unacked} alerts firing` : 'Firing alerts'}
        aria-expanded={open}
        aria-controls="bell-popover"
        onClick={() => onOpenChange(!open)}
      >
        <svg
          width="16"
          height="16"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          strokeWidth="1.5"
          strokeLinecap="round"
          strokeLinejoin="round"
          aria-hidden="true"
        >
          <path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9" />
          <path d="M10.3 21a1.94 1.94 0 0 0 3.4 0" />
        </svg>
        {unacked > 0 && <span className="bell-badge">{unacked}</span>}
      </button>
      {open && (
        <div id="bell-popover" className="popover bell-popover" ref={keepInView}>
          <p className="popover-title">Firing now</p>
          {!delivering && (
            <p className="hint small">
              Evaluated and recorded, but not posted anywhere: no <code>--alert-webhook</code>.
            </p>
          )}
          {alerts.length === 0 ? (
            <p className="hint small">All quiet — nothing is firing.</p>
          ) : (
            <ul className="plain-list" role="list">
              {alerts.map((a) => {
                const muted = a.acked || a.silenced
                const what = `${a.rule} — ${a.describes}`
                const where =
                  a.target +
                  afterName(seriesLabel(a.agent, a.family)) +
                  (a.since ? ` · since ${fmtTime(a.since)}` : '') +
                  (a.silenced ? ' · silenced' : a.acked && a.acked_by ? ` · ack ${a.acked_by}` : '')
                return (
                  <li key={alertKey(a)} className={muted ? 'bell-item acked' : 'bell-item'}>
                    {/* The name starts with what the row does and then carries the
                        visible text whole, with the state the dot only shows. */}
                    <NavLink
                      className="bell-row"
                      route={{ view: 'detail', detailId: a.target_id }}
                      aria-label={`${openTargetName(a.target)}: ${muted ? 'acknowledged or silenced' : 'firing'}, ${what}, ${where}`}
                      onGo={() => onOpenDetail(a.target_id)}
                    >
                      <span className="bell-rule">
                        <StatusDot className={muted ? 'dot' : 'dot firing'} label={muted ? 'acknowledged or silenced' : 'firing'} />
                        {what}
                      </span>
                      <span className="hint small mono">{where}</span>
                    </NavLink>
                    {/* A silence is managed on the Alerts page, so the bell only
                        offers the per-episode acknowledge. */}
                    {!a.silenced && (
                      <button
                        className="pill small"
                        title={a.acked ? 'Unacknowledge' : 'Acknowledge — still fires, just stops nagging'}
                        aria-label={`${a.acked ? 'Unacknowledge' : 'Acknowledge'} ${alertName(a)}`}
                        onClick={() => void ack(a)}
                      >
                        {a.acked ? 'unack' : 'ack'}
                      </button>
                    )}
                  </li>
                )
              })}
            </ul>
          )}
          <NavLink className="popover-item" route={{ view: 'alerts', detailId: null }} onGo={onOpenAlerts}>
            Open the Alerts page
          </NavLink>
        </div>
      )}
    </div>
  )
}
