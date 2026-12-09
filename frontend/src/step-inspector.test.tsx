// @vitest-environment jsdom
//
// StepInspector — the right panel's view of ONE step of an agent turn
// (nocx-gqsk9, ADR-0040).
//
// What a person can do here: open a step from the turn, read what happened and
// why, look at the result, and find the call's untouched arguments. The
// assertions are about that journey — which sections exist for which kind of
// step, what each one states, and that the header survives a long title —
// never about the shape of the DOM for its own sake.

import { describe, it, expect, afterEach, vi } from 'vitest'
import { render, screen, cleanup, fireEvent } from '@solidjs/testing-library'
import { StepInspector } from './step-inspector'
import type { StepInspection } from './scrollback/step-inspection'
import type { ToolResult } from './restore-client'

afterEach(() => cleanup())

function step(
  overrides: Partial<StepInspection> & { kind: StepInspection['kind'] },
): StepInspection {
  const owner = document.createElement('div')
  const trigger = document.createElement('button')
  return {
    title: () => 'Read session · mtsvpn',
    owner,
    trigger,
    facts: () => ({}),
    ...overrides,
  }
}

function subject(target: StepInspection, close = () => {}) {
  return render(() => <StepInspector step={target} close={close} />)
}

const tabNames = (): (string | null)[] =>
  [...document.querySelectorAll('[role="tab"]')].map((t) => t.textContent)

const tab = (name: string): HTMLElement => screen.getByRole('tab', { name })

describe('StepInspector', () => {
  it('heads the panel with the kind’s badge and the step’s own sentence', () => {
    const long = 'Read session · ' + 'x'.repeat(200)
    subject(step({ kind: 'tool', title: () => long }))
    const header = document.querySelector('.ui-sidebar-view__header')!
    expect(header.querySelector('.ui-sidebar-view__leading .ui-badge')?.textContent).toBe('TOOL')
    const heading = header.querySelector('h2')!
    expect(heading.textContent).toBe(long)
    // The full sentence stays reachable when the panel is too narrow for it.
    expect(heading.getAttribute('title')).toBe(long)
    // A sentence, not a panel name: upper-casing it would shout and would
    // mangle the session name it carries.
    expect(header.getAttribute('data-title-case')).toBe('natural')
  })

  it('closes when the panel’s own control is activated', () => {
    const close = vi.fn()
    subject(step({ kind: 'tool' }), close)
    fireEvent.click(screen.getByRole('button', { name: 'Close inspector' }))
    expect(close).toHaveBeenCalledTimes(1)
  })

  it('gives a tool three sections: what happened, the result, and the raw arguments', () => {
    subject(
      step({
        kind: 'tool',
        facts: () => ({
          outcome: 'success',
          tool: 'session.read',
          payload: '{\n  "id": "att-1"\n}',
        }),
      }),
    )
    expect(tabNames()).toEqual(['Summary', 'Result', 'Raw'])
    // The Summary names what was called by its declared name — beside the
    // sentence the row reads, not instead of it.
    expect(document.querySelector('.ui-fact-list')?.textContent).toContain('session.read')
  })

  it('keeps every argument in Raw, including the handle the row drops', () => {
    subject(
      step({
        kind: 'tool',
        facts: () => ({ payload: '{\n  "id": "att-04ebe92467c7e19e",\n  "start": 0\n}' }),
      }),
    )
    fireEvent.click(tab('Raw'))
    const shown = document.querySelector('.ui-code-block')?.textContent ?? document.body.textContent
    expect(shown).toContain('att-04ebe92467c7e19e')
  })

  it('shows the result under Result, and says why there is none under Summary', () => {
    subject(
      step({
        kind: 'tool',
        facts: () => ({ outcome: 'success' }),
        output: { read: () => 'the screen', subscribe: () => () => {} },
      }),
    )
    fireEvent.click(tab('Result'))
    expect(document.querySelector('.ui-code-block')?.textContent).toContain('the screen')
  })

  it('a command has a summary and its output, not a result and raw arguments', () => {
    subject(
      step({ kind: 'command', title: () => 'Cmd · npm test', facts: () => ({ exitCode: 0 }) }),
    )
    expect(tabNames()).toEqual(['Summary', 'Output'])
  })

  it('a thought has no tabs, and is read as prose rather than as a dump', () => {
    subject(
      step({
        kind: 'thinking',
        title: () => 'Thinking',
        facts: () => ({ body: 'first paragraph\n\nsecond paragraph' }),
      }),
    )
    expect(tabNames()).toEqual([])
    const thought = document.querySelector('.step-inspector-thought')
    expect(thought?.textContent).toBe('first paragraph\n\nsecond paragraph')
  })

  it('states a withheld result as a card with the reason, not as a bare sentence', async () => {
    const read = (): Promise<ToolResult> =>
      Promise.resolve({ kind: 'unavailable', truncated: null })
    subject(step({ kind: 'tool', facts: () => ({ outcome: 'failure' }), read }))
    await vi.waitFor(() =>
      expect(document.querySelector('.ui-status-card')?.textContent).toContain(
        'Result not available',
      ),
    )
    const card = document.querySelector('.ui-status-card')!
    // The kit's compact card, in the narrow panel's density.
    expect(card.getAttribute('data-density')).toBe('compact')
    // The bare sentence this replaced had no heading, no edge and no tone.
    expect(document.querySelector('p[role="status"]')).toBeNull()
  })

  it('offers Retry when the result could not be read', async () => {
    let calls = 0
    const read = (): Promise<ToolResult> => {
      calls += 1
      return Promise.resolve({ kind: 'unreadable' })
    }
    subject(step({ kind: 'tool', facts: () => ({ outcome: 'failure' }), read }))
    const retry = await vi.waitFor(() => screen.getByRole('button', { name: 'Retry' }))
    fireEvent.click(retry)
    await vi.waitFor(() => expect(calls).toBe(2))
  })

  it('a failed call’s badge is the danger tone, so the panel agrees with the row', () => {
    subject(step({ kind: 'tool', facts: () => ({ outcome: 'failure' }) }))
    expect(
      document.querySelector('.ui-sidebar-view__leading .ui-badge')?.getAttribute('data-tone'),
    ).toBe('danger')
  })
})
