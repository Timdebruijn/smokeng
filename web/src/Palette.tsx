import { useEffect, useId, useRef, useState } from 'react'
import { fetchTargets, type Target } from './api'
import { announce, Modal } from './shared'
import { targetHint, targetMatches } from './util'

export interface PaletteAction {
  id: string
  label: string
  hint: string
  run: () => void
}

/**
 * Go straight to a target, or to a screen, without navigating there.
 *
 * A monitoring tool is read under time pressure, and a tree of any size makes
 * clicking to a target slow exactly when it matters. Everything here is
 * something the caller could already reach: the palette is a shortcut, never a
 * way past a permission.
 */
export default function Palette({
  actions,
  onClose,
  onOpenDetail,
}: {
  actions: PaletteAction[]
  onClose: () => void
  onOpenDetail: (id: number) => void
}) {
  const [query, setQuery] = useState('')
  const [cursor, setCursor] = useState(0)
  const [targets, setTargets] = useState<Target[]>([])
  const input = useRef<HTMLInputElement>(null)
  const listId = useId()

  useEffect(() => {
    input.current?.focus()
    void fetchTargets()
      .then(setTargets)
      .catch(() => setTargets([]))
  }, [])

  const q = query.trim().toLowerCase()
  const hit = (a: PaletteAction) => a.label.toLowerCase().includes(q) || a.hint.toLowerCase().includes(q)
  const targetItems: PaletteAction[] = targets
    .filter((t) => t.host !== null && targetMatches(t, q))
    .map((t) => ({
      id: `target-${t.id}`,
      label: t.title ?? t.path,
      hint: targetHint(t),
      run: () => onOpenDetail(t.id),
    }))
  const items = [...actions.filter(hit), ...targetItems].slice(0, 12)

  useEffect(() => setCursor(0), [query])

  // The line below the field says it to the eye; this says it to a screen
  // reader, and takes it back when there is something to choose from again.
  const empty = items.length === 0
  useEffect(() => {
    announce(empty ? 'Nothing matches' : '')
  }, [empty])

  const choose = (a: PaletteAction | undefined) => {
    if (!a) return
    a.run()
    onClose()
  }

  return (
    <Modal label="Search" onClose={onClose}>
      <div className="palette">
        <input
          ref={input}
          role="combobox"
          aria-expanded={items.length > 0}
          aria-controls={items.length > 0 ? listId : undefined}
          aria-activedescendant={items.length > 0 ? `${listId}-${cursor}` : undefined}
          aria-autocomplete="list"
          value={query}
          aria-label="Jump to a target or a screen"
          placeholder="Jump to a target or a screen…"
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'ArrowDown') {
              e.preventDefault()
              setCursor((c) => Math.min(c + 1, items.length - 1))
            } else if (e.key === 'ArrowUp') {
              e.preventDefault()
              setCursor((c) => Math.max(c - 1, 0))
            } else if (e.key === 'Enter') {
              e.preventDefault()
              choose(items[cursor])
            }
          }}
        />
        {items.length === 0 ? (
          <p className="hint small palette-empty">Nothing matches.</p>
        ) : (
          <div role="listbox" id={listId} aria-label="Results">
            {items.map((a, i) => (
              <button
                key={a.id}
                id={`${listId}-${i}`}
                role="option"
                aria-selected={i === cursor}
                tabIndex={-1}
                className={i === cursor ? 'palette-item active' : 'palette-item'}
                onMouseEnter={() => setCursor(i)}
                onClick={() => choose(a)}
              >
                <span>{a.label}</span>
                <span className="hint small mono">{a.hint}</span>
              </button>
            ))}
          </div>
        )}
      </div>
    </Modal>
  )
}
