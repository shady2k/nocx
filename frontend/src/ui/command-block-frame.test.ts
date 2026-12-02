// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, it, expect } from 'vitest'
import { createCommandBlockFrame, setCommandBlockFrameVariant } from './command-block-frame'

const CSS = readFileSync(
  resolve(import.meta.dirname ?? '.', '../styles/components/command-block-frame.css'),
  'utf8',
).replace(/\/\*[\s\S]*?\*\//g, '')

/** The declaration block of the first rule whose selector is exactly `selector`. */
function ruleFor(selector: string): string {
  for (const block of CSS.split('}')) {
    const [head, body] = block.split('{')
    if (head?.trim() === selector && body !== undefined) return body
  }
  throw new Error(`no rule for ${selector}`)
}

describe('CommandBlockFrame running variance', () => {
  it('keeps frozen layout as the default and explicitly opts running headers in', () => {
    const frozen = createCommandBlockFrame()
    expect(frozen.header.hasAttribute('data-variant')).toBe(false)
    const running = createCommandBlockFrame({ variant: 'running' })
    expect(running.header.dataset.variant).toBe('running')
    expect(running.header.classList.contains('ui-command-block-frame')).toBe(true)
    setCommandBlockFrameVariant(running.header, undefined)
    expect(running.header.hasAttribute('data-variant')).toBe(false)
  })
})

// The connection head's one line, and what it gives way to (nocx-61bl1).
describe('the connection head’s line', () => {
  it('lays the mark and the sentence out as one flex line, with the gap they need', () => {
    // The defect this pins was read off a screenshot: both children are
    // inline-level, so the mark and the text sat on the baseline with no gap
    // at all and the owner read `⚠Connection ended`, `🔌Plain SSH` as one
    // glued token. The gap alone would not have fixed it — the line itself
    // had to become a flex row.
    const line = ruleFor('.ui-connection-head__line')
    expect(line).toMatch(/display:\s*flex/)
    expect(line).toMatch(/align-items:\s*center/)
    expect(line).toMatch(/gap:\s*var\(--space-2\)/)
  })

  it('gives way to the pane’s danger band instead of saying the same failure twice', () => {
    // `display: none` rather than the `hidden` attribute: the frame declares
    // `display: flex`, an author rule the user agent’s `[hidden]` loses to.
    expect(ruleFor(".ui-command-block-frame[data-variant='connection'][data-covered]")).toMatch(
      /display:\s*none/,
    )
  })
})
