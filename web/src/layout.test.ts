import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import {
  INK,
  SMOKE,
  compareColumns,
  compareReadout,
  contrastAlpha,
  fmtSignedStep,
  gapsBefore,
  lineStyle,
  lossColour,
  signedRange,
  stepRow,
  timeParts,
} from './layout.ts'

test('the keyboard steps one row, stops at the ends and starts from the right side', () => {
  assert.equal(stepRow('ArrowRight', 2, 5), 3)
  assert.equal(stepRow('ArrowRight', 4, 5), 4)
  assert.equal(stepRow('ArrowLeft', 0, 5), 0)
  assert.equal(stepRow('ArrowLeft', 3, 5), 2)
  assert.equal(stepRow('ArrowRight', -1, 5), 0)
  assert.equal(stepRow('ArrowLeft', -1, 5), 4)
  assert.equal(stepRow('Home', 3, 5), 0)
  assert.equal(stepRow('End', 1, 5), 4)
  assert.equal(stepRow('ArrowRight', -1, 0), null)
  assert.equal(stepRow('a', 1, 5), null)
})

const at = (gaps: boolean[]) => gaps.flatMap((g, j) => (g ? [j] : []))

test('a raw read breaks across missed intervals, not across jitter', () => {
  // 60 s intervals with a few seconds of jitter, then six hours with no rows.
  const ts = [0, 61, 119, 181, 240, 240 + 6 * 3600, 240 + 6 * 3600 + 59]
  assert.deepEqual(at(gapsBefore(ts)), [5])
  // One missed interval is a gap too.
  assert.deepEqual(at(gapsBefore([0, 60, 180, 240, 300])), [2])
})

test('a pooled read breaks where the server omitted columns', () => {
  // Contiguous 36-minute columns; the two after 4320 hold no interval.
  assert.deepEqual(at(gapsBefore([0, 2160, 4320, 10800, 12960])), [3])
})

test('a pooled read with fewer intervals than columns joins neighbours', () => {
  // Pooled for its sample count: one 300 s interval per 100 s column, so two
  // empty columns lie between neighbours. Only the missed interval breaks.
  assert.deepEqual(at(gapsBefore([0, 300, 600, 1200, 1500])), [3])
})

test('the first Compare line is solid and no two of the eight share a colour or a dash', () => {
  assert.deepEqual(lineStyle(0).dash, [])
  const seen = (f: (i: number) => string) => new Set(Array.from({ length: 8 }, (_, i) => f(i))).size
  assert.equal(seen((i) => lineStyle(i).prop), 8)
  assert.equal(seen((i) => lineStyle(i).dash.join()), 8)
  assert.deepEqual(lineStyle(8), lineStyle(0))
  // Each property is defined in the stylesheet, for both themes, with a pair of its own.
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
  const values = Array.from({ length: 8 }, (_, i) => {
    const m = css.match(new RegExp(`${lineStyle(i).prop}: (light-dark\\(#\\w+, #\\w+\\));`))
    assert.ok(m, `${lineStyle(i).prop} is not defined with light-dark()`)
    return m[1]
  })
  assert.equal(new Set(values).size, 8)
})

test('the Compare cursor visits a column one series lacks and reads it as no data, not zero', () => {
  const a = { label: 'A', ts: [0, 60, 120, 180, 240, 300], med: [10000, null, 14000, 9000, 8000, 7000], sent: [20, 20, 20, 20, 20, 20] }
  const b = { label: 'B', ts: [0, 60, 120, 180, 300], med: [5000, 6000, 7000, 8000, 9000], sent: [20, 20, 20, 20, 20] }
  assert.deepEqual(compareColumns([a.ts, b.ts]), [0, 60, 120, 180, 240, 300])
  assert.ok(compareReadout(240, [a, b]).endsWith(' · A: median 8.0ms · B: no data'))
  assert.ok(compareReadout(60, [a, b]).endsWith(' · A: no replies · B: median 6.0ms'))
})

test('the Compare columns are ascending when the series do not start in order', () => {
  assert.deepEqual(compareColumns([[120, 180], [0, 60, 120]]), [0, 60, 120, 180])
})

test('the Compare readout tells a median, no replies, nothing sent and no row apart', () => {
  const s = { label: 'S', ts: [60, 120, 180], med: [4000, null, null], sent: [20, 20, 0] }
  assert.ok(compareReadout(60, [s]).endsWith(' · S: median 4.0ms'))
  assert.ok(compareReadout(120, [s]).endsWith(' · S: no replies'))
  assert.ok(compareReadout(180, [s]).endsWith(' · S: no data'))
  // Before the series' first row, and past the end of its last interval.
  assert.ok(compareReadout(0, [s]).endsWith(' · S: no data'))
  assert.ok(compareReadout(240, [s]).endsWith(' · S: no data'))
})

// WCAG 2.x contrast ratio of two #rrggbb colours.
function contrast(a: string, b: string): number {
  const lum = (hex: string) => {
    const [r, g, bl] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255)
    const lin = (c: number) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
    return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(bl)
  }
  const [hi, lo] = [lum(a), lum(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}

test('each Compare line is at least 3:1 against the card, in both themes', () => {
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
  const pair = (prop: string) => {
    const m = css.match(new RegExp(`${prop}: light-dark\\((#\\w{6}), (#\\w{6})\\);`))
    assert.ok(m, `${prop} is not a light-dark() pair of #rrggbb`)
    return [m[1], m[2]]
  }
  const [cardLight, cardDark] = pair('--card')
  assert.ok(Math.abs(contrast('#000000', '#ffffff') - 21) < 1e-9)
  for (let i = 0; i < 8; i++) {
    const [light, dark] = pair(lineStyle(i).prop)
    assert.ok(contrast(light, cardLight) >= 3, `${lineStyle(i).prop} light: ${contrast(light, cardLight).toFixed(2)}`)
    assert.ok(contrast(dark, cardDark) >= 3, `${lineStyle(i).prop} dark: ${contrast(dark, cardDark).toFixed(2)}`)
  }
})

test('text on a --bad or --accent-text fill is at least 4.5:1 in both themes, in every palette', () => {
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
  const on = css.match(/--on-fill: light-dark\((#\w{6}), (#\w{6})\);/)
  assert.ok(on, '--on-fill is not a light-dark() pair of #rrggbb')
  // Every definition of the two fills: the default ones and the colour-blind-safe --bad.
  const fills = [...css.matchAll(/--(bad|accent-text): light-dark\((#\w{6}), (#\w{6})\);/g)]
  assert.equal(fills.length, 3)
  for (const [, name, light, dark] of fills) {
    assert.ok(contrast(on[1], light) >= 4.5, `--${name} light, on ${light}: ${contrast(on[1], light).toFixed(2)}`)
    assert.ok(contrast(on[2], dark) >= 4.5, `--${name} dark, on ${dark}: ${contrast(on[2], dark).toFixed(2)}`)
  }
  // The two rules that put text on those fills use the token and the fill it was computed for.
  const rule = (selector: string) => css.match(new RegExp(`\\n${selector} \\{[^}]*\\}`))?.[0] ?? ''
  assert.match(rule('\\.bell-badge'), /background: var\(--bad\);[^}]*color: var\(--on-fill\);/)
  assert.match(rule('\\.button\\.primary'), /background: var\(--accent-text\);[^}]*color: var\(--on-fill\);/)
})

test('the loss rail is at least 3:1 against the card at every loss, and moves away from it as loss grows', () => {
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
  const m = css.match(/--card: light-dark\((#\w{6}), (#\w{6})\);/)
  assert.ok(m, '--card is not a light-dark() pair of #rrggbb')
  const hex = (c: number[]) => '#' + c.map((v) => Math.round(v).toString(16).padStart(2, '0')).join('')
  for (const [dark, card] of [[false, m[1]], [true, m[2]]] as const) {
    const at = (loss: number) => contrast(hex(lossColour(loss, dark)), card)
    // From one lost probe in a thousand to all of them.
    for (let k = 1; k <= 1000; k++) {
      assert.ok(at(k / 1000) >= 3, `${dark ? 'dark' : 'light'}, loss ${k / 10}%: ${at(k / 1000).toFixed(2)}`)
    }
    // In steps a reader could tell apart; between them a colour rounded to
    // whole channels can dip by a hundredth.
    for (let k = 2; k <= 20; k++) {
      assert.ok(at(k / 20) > at((k - 1) / 20), `${dark ? 'dark' : 'light'}, loss ${k * 5}%: ${at(k / 20).toFixed(2)}`)
    }
  }
})

test('a clock offset axis follows the data, a jitter axis stays symmetric about zero', () => {
  // Steady at +2000 µs with ±20 µs spread: about 1950..2050 (the 100 µs
  // minimum span makes it 1935..2065), not ±2300.
  const steady = Int32Array.from({ length: 1000 }, (_, i) => 1980 + (i % 41)).sort()
  const data = signedRange(steady, 'data')
  assert.ok(data.ymin > 1920 && data.ymin < 1980, String(data.ymin))
  assert.ok(data.ymax > 2020 && data.ymax < 2080, String(data.ymax))
  // Jitter: exactly what the old worker computed, 1.15 times the larger tail.
  const jitter = Int32Array.from([-300, -10, 0, 5, 40, 200]).sort()
  assert.deepEqual(signedRange(jitter, 'zero'), { ymin: -300 * 1.15, ymax: 300 * 1.15 })
  assert.deepEqual(signedRange(new Int32Array(0), 'zero'), { ymin: -100, ymax: 100 })
  // A flat window still gets an axis, centred on the value, 100 µs plus padding.
  const flat = signedRange(Int32Array.from([2000, 2000, 2000]), 'data')
  assert.ok(Math.abs(flat.ymax - flat.ymin - 130) < 1e-9)
  assert.ok(Math.abs((flat.ymax + flat.ymin) / 2 - 2000) < 1e-9)
})

test('gridlines 25 µs apart do not all read as the same figure', () => {
  const labels = [1950, 1975, 2000, 2025, 2050].map((v) => fmtSignedStep(v, 25))
  assert.equal(new Set(labels).size, 5, labels.join(' '))
  assert.equal(fmtSignedStep(0, 25), '0')
  assert.equal(fmtSignedStep(-40, 25), '\u221240µs')
})

test('with more contrast the faintest smoke is 3:1 against the card, in four steps that only darken', () => {
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
  const m = css.match(/--card: light-dark\((#\w{6}), (#\w{6})\);/)
  assert.ok(m, '--card is not a light-dark() pair of #rrggbb')
  const rgb = (hex: string) => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16))
  const hex = (c: number[]) => '#' + c.map((v) => Math.round(v).toString(16).padStart(2, '0')).join('')
  for (const [dark, card] of [[false, m[1]], [true, m[2]]] as const) {
    const over = (alpha: number) => hex(rgb(card).map((c, i) => c + (SMOKE[dark ? 'dark' : 'light'][i] - c) * alpha))
    const steps = new Set<number>()
    let last = 0
    // From the least density that is drawn to the most.
    for (let k = 1; k <= 100; k++) {
      const a = contrastAlpha(k / 100, dark)
      assert.ok(contrast(over(a), card) >= 3, `${dark ? 'dark' : 'light'}, ${k}%: ${contrast(over(a), card).toFixed(2)}`)
      assert.ok(a >= last, `${dark ? 'dark' : 'light'}, ${k}%: ${a} after ${last}`)
      steps.add(a)
      last = a
    }
    assert.equal(steps.size, 4)
    assert.equal(last, 1)
  }
  // Under one percent the plain curve cannot be seen either: not drawn.
  assert.equal(contrastAlpha(0.009, false), 0)
  assert.equal(contrastAlpha(0, true), 0)
  assert.equal(contrastAlpha(NaN, true), 0)
})

test('the time axis has as many labels as fit beside each other', () => {
  assert.equal(timeParts(800, 27, 8, 18), 4)
  // A phone: a clock time in the plain size fits five times, a date in the
  // larger size does not, because the first one stands 22 px inside the plot.
  assert.equal(timeParts(256, 27, 8, 18), 4)
  assert.equal(timeParts(256, 40, 8, 22), 2)
  // At 400 percent zoom the plot is 188 px wide.
  assert.equal(timeParts(188, 27, 8, 18), 2)
  assert.equal(timeParts(100, 64, 8, 34), 1)
})

test("the system's request for more contrast sets the tokens the setting sets", () => {
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
  const decls = (block: string) =>
    [...block.matchAll(/^\s*(--[\w-]+): (.+);$/gm)].map((d) => `${d[1]}: ${d[2]}`).sort()
  const setting = css.match(/:root\[data-contrast="high"\] \{([^}]+)\}/)
  const system = css.match(/@media \(prefers-contrast: more\) \{\s*:root \{([^}]+)\}/)
  assert.ok(setting && system, 'one of the two blocks is gone')
  assert.ok(decls(setting[1]).length >= 6)
  assert.deepEqual(decls(system[1]), decls(setting[1]))
})

test('the ink a canvas uses with more contrast is the --fg of that setting', () => {
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
  const m = css.match(/:root\[data-contrast="high"\] \{\s*--fg: light-dark\((#\w{6}), (#\w{6})\);/)
  assert.ok(m, '--fg is no longer the first token of the contrast setting, as a light-dark() pair')
  assert.deepEqual(INK, { light: m[1], dark: m[2] })
})

test('the target list stops sticking at the width where it wraps above the plots', () => {
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
  const px = (re: RegExp) => {
    const m = css.match(re)
    assert.ok(m, `${re} matches nothing in styles.css`)
    return Number(m[1])
  }
  // The row wraps when it is narrower than the list's outer width, the gap and
  // the plots' basis together; the list and the card are content-box.
  const wraps =
    px(/\.sidebar \{\s*flex: 0 1 (\d+)px;/) +
    2 * px(/\.sidebar \{[^}]*?padding: (\d+)px;/) +
    2 * px(/\.card \{[^}]*?border: (\d+)px /) +
    px(/\.graphs \{[^}]*?gap: (\d+)px;/) +
    px(/\.graphs-main \{\s*flex: 1 1 (\d+)px;/)
  assert.equal(px(/@container \(width < (\d+)px\) \{\s*\.graphs \.sidebar \{/), wraps)
  assert.doesNotMatch(css, /^(\*[^{]*|\.card|\.sidebar) \{[^}]*box-sizing/m)
})
