import { test, expect, promptReady } from './harness'

// A LOCAL PANE KEEPS ITS NERD FONT GLYPHS — BYTES AND INK (nocx-15b13).
//
// The owner's local omp (18.12.6) drew its prompt and status-line icons as
// empty boxes, while the same tool over ssh (18.14.0) drew them in the same
// window. Two readings were on the table and this spec decides them:
//
//   (a) the tool emits Nerd Font private-use codepoints (U+E000-U+F8FF,
//       U+F0000 and up, powerline U+E0A0-E0D7) and no font the pane renders
//       with carries them;
//   (b) UTF-8 sequences are split across frames on the local path and decoded
//       as U+FFFD.
//
// The first half answers (b): the codepoints are written ONE BYTE AT A TIME, so
// every byte is its own PTY write and every frame the emulator publishes lands
// on a partial sequence, and they must still arrive in the cell model whole.
// They do — and did on the shipping tree too, which is what ruled (b) out and
// left (a).
//
// The second half is (a): the shipped private-use fallback puts a real glyph in
// that cell. It is measured as INK, because that is the difference the owner
// saw: the same codepoint drawn with the fallback in the chain against the same
// codepoint drawn without it is a glyph against the .notdef box.

// window.__nocxPaneScreen is declared ONCE for the e2e project, in
// e2e/pane-screen.ts (PaneScreenReading); this spec reads the same seam and
// declares nothing of its own (nocx-15b13).

/** Powerline separator — U+E0B0, three UTF-8 bytes, carried by the fallback. */
const POWERLINE = '\ue0b0'
/** Material Design, supplementary private use — U+F0001, four UTF-8 bytes,
 *  also carried by the fallback. */
const SUPPLEMENTARY = '\u{f0001}'
/** A private-use codepoint the shipped fallback does NOT carry: the control
 *  that says a box means "not in this face", not "the mechanism failed". */
const ABSENT = '\uf600'

const MARKER = 'ICONS-'

/** The codepoint written one byte per write, with a pause so the emulator
 *  really sees them as separate reads. */
function byteByByte(codepoint: string, pause = 0.06): string {
  return Array.from(new TextEncoder().encode(codepoint))
    .map((byte) => `printf '\\x${byte.toString(16).padStart(2, '0')}'`)
    .join(`; sleep ${pause}; `)
}

/** Wait until the two faces the ink chains name have loaded, and say so.
 *
 *  A canvas draw resolves the chain against the faces loaded AT THAT MOMENT, so
 *  a measurement taken while `font-display: swap` still has a face on the wire
 *  draws a different glyph: with `Nordwand Mono` unavailable, `"Nordwand Mono",
 *  "Nerd Symbols Mono", monospace` falls through to the fallback's own .notdef
 *  box (hash 1360615394) while the chain without it draws another box at all
 *  (3367802413), and once the face lands both chains draw Nordwand's box
 *  (722212611). The negative control below compares two chains for equality, so
 *  a pair of measurements straddling that moment disagreed and the spec failed
 *  for a reason that had nothing to do with the glyph it measures (ALX-3388,
 *  `ci-e2e (chromium, 1)` run 48286824345: expected 722212611, received
 *  1360615394).
 *
 *  The premise is asserted, not assumed: a face that never loads fails here by
 *  name instead of turning the ink comparison into a different question.
 *
 *  `document.fonts.check` ALONE DOES NOT ANSWER IT (ALX-3390's review). With no
 *  matching `@font-face` rule at all it answers true, because it has nothing to
 *  load — the chains would resolve to `monospace` on both sides, the negative
 *  control would compare two identical fallbacks and pass, and the spec would
 *  stop measuring the glyph it exists for. So the faces `document.fonts.load`
 *  hands back are read too, the way `frontend/src/terminal-font.ts` reads them:
 *  an empty list is a face the document does not declare, and a face that is not
 *  `loaded` is one that came back broken. A rejection is the third way, and
 *  `allSettled` keeps it to the face it happened to instead of failing the
 *  measurement without a name. */
async function fontsSettled(page: import('@playwright/test').Page) {
  const faces = await page.evaluate(async () => {
    const wanted = [
      { key: 'nordwand', family: 'Nordwand Mono', sample: 'A' },
      { key: 'nerd', family: 'Nerd Symbols Mono', sample: '\ue0b0' },
    ]
    const loaded = await Promise.allSettled(
      wanted.map((face) => document.fonts.load(`32px "${face.family}"`, face.sample)),
    )
    await document.fonts.ready
    const verdict: Record<string, string> = {}
    wanted.forEach((face, index) => {
      const result = loaded[index]
      if (result.status === 'rejected') {
        verdict[face.key] = `not loadable: ${String(result.reason)}`
      } else if (result.value.length === 0) {
        verdict[face.key] = `no @font-face rule in the document matches it and "${face.sample}"`
      } else if (result.value.some((one) => one.status !== 'loaded')) {
        verdict[face.key] = `came back ${result.value.map((one) => one.status).join(', ')}`
      } else if (!document.fonts.check(`32px "${face.family}"`, face.sample)) {
        verdict[face.key] = 'is loaded but the document does not resolve it for the sample'
      } else {
        verdict[face.key] = 'loaded'
      }
    })
    return verdict
  })
  expect(faces, 'both faces the ink chains name are loaded before measuring').toEqual({
    nordwand: 'loaded',
    nerd: 'loaded',
  })
}

/** The ink of one codepoint drawn with one font chain: a hash of the canvas's
 *  alpha channel, so two chains that draw the same shape hash the same. */
async function ink(page: import('@playwright/test').Page, family: string, ch: string) {
  return page.evaluate(
    ({ family, ch }) => {
      const canvas = document.createElement('canvas')
      canvas.width = 64
      canvas.height = 64
      const ctx = canvas.getContext('2d')
      if (!ctx) throw new Error('no 2d context')
      ctx.font = `32px ${family}`
      ctx.fillStyle = '#000'
      ctx.fillText(ch, 4, 44)
      const data = ctx.getImageData(0, 0, 64, 64).data
      let hash = 2166136261
      for (let i = 0; i < data.length; i += 4) {
        hash ^= data[i + 3]
        hash = Math.imul(hash, 16777619) >>> 0
      }
      return hash
    },
    { family, ch },
  )
}

test('a local pane keeps Nerd Font private-use codepoints whole, and paints them', async ({
  page,
}) => {
  await page.goto('/')
  await promptReady(page)

  // 1. THE BYTES. Both codepoints, one byte per write, then a newline.
  // The prefix is written as two shell strings, so the text the model must
  // carry exists ONLY in the output: the echoed command line spells it
  // `ICONS''-`, and no contiguous match can come from the echo.
  await page.keyboard.type(
    `printf 'ICONS''-'; ${byteByByte(POWERLINE)}; ${byteByByte(SUPPLEMENTARY)}; printf '\\n'`,
  )
  await page.keyboard.press('Enter')

  const rows = () => page.evaluate(() => window.__nocxPaneScreen?.()?.rows ?? [])
  const iconRow = async (): Promise<string> =>
    (await rows()).find((row) => row.startsWith(MARKER)) ?? ''

  // A split sequence is ONE codepoint in the model, not replacement characters
  // and not a gap: this is (b) answered.
  await expect
    .poll(async () => iconRow(), { timeout: 20_000 })
    .toContain(`${MARKER}${POWERLINE}${SUPPLEMENTARY}`)

  // 2. THE PAINT. The row the painter drew carries both glyphs, and it is drawn
  //    in the terminal's chain — the app's mono stack plus the private-use
  //    fallback.
  const painted = () =>
    page.evaluate((marker) => {
      const rows = Array.from(document.querySelectorAll('.pane.active .term-grid-row'))
      const row = rows.find((candidate) => (candidate.textContent ?? '').startsWith(marker))
      if (!row) return null
      const grid = document.querySelector('.pane.active .term-grid')
      return {
        text: row.textContent ?? '',
        chain: grid === null ? '' : getComputedStyle(grid).fontFamily,
      }
    }, MARKER)
  await expect
    .poll(async () => (await painted())?.text ?? '', { timeout: 20_000 })
    .toContain(`${MARKER}${POWERLINE}${SUPPLEMENTARY}`)
  const shown = await painted()
  expect(shown?.chain ?? '').toContain('Nerd Symbols Mono')

  // 3. THE INK. The chain with the fallback draws a glyph for a codepoint the
  //    plain chain draws as .notdef — and for a codepoint the fallback does not
  //    carry, the two chains agree, which is what makes the first measurement
  //    mean "this face has the glyph" rather than "something moved".
  // Both chains are measured in ONE font state, and the premise that state
  // rests on is asserted: a chain measured while a face is still loading draws
  // a different .notdef box, which is the equality failing for a reason that
  // has nothing to do with the glyph it measures.
  await fontsSettled(page)
  const withFallback = '"Nordwand Mono", "Nerd Symbols Mono", monospace'
  const withoutFallback = '"Nordwand Mono", monospace'
  for (const codepoint of [POWERLINE, SUPPLEMENTARY]) {
    await expect
      .poll(
        async () =>
          (await ink(page, withFallback, codepoint)) !==
          (await ink(page, withoutFallback, codepoint)),
        {
          timeout: 10_000,
          message: `the fallback draws no glyph for U+${codepoint.codePointAt(0)!.toString(16)}`,
        },
      )
      .toBe(true)
  }
  expect(await ink(page, withFallback, ABSENT)).toBe(await ink(page, withoutFallback, ABSENT))
})
