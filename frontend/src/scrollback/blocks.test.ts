// Block manager tests — DOM creation, freeze lifecycle, clear behaviour.
// Updated for flat design (P0-1) and single-select model (P1-7, P1-8).

// @vitest-environment jsdom

import type { StepInspection } from './step-inspection'
import type { ToolResultSource } from './blocks'
import { describe, it, expect, vi, beforeEach, beforeAll, afterEach } from 'vitest'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import {
  BlockManager,
  createCommandBlock,
  createRunningBlock,
  freezeBlock,
  deselectAllBlocks,
  getSelectedBlock,
  openBlockMenuAt,
  blockOutputText,
  blockCommandText,
  blockKindRules,
  settleBlockOutcome,
  setBlockWhere,
  type BlockKind,
} from './blocks'
import { paintStoredRows, parseStoredBlockRows } from './block-rows'
import { restoredBlock } from './restored-block'
import type { Row } from '../generated/ledger.blockRows'
import { wireRowOf, type CellSpec } from '../painter/fixtures'
import { DEFAULT_SNAPSHOT } from './serializer'
import { clampMenuPosition } from '../ui/menu-geometry'
import { shellHighlightReady } from '../shell-highlight'
import { applyReasoningExpanded } from '../reasoning-expanded'
import { clearToasts, toasts } from '../ui/toast'
import { _resetThemeState } from '../renderers/theme-adapter'
import { CommandSnapshotStore } from '../command-snapshot'
import { mintDomain, type IntegrationDomain } from '../lifecycle/domains'
import type { ExecutionAttempt } from '../lifecycle/state'
import type { AppVisibility } from '../app-visible'
import { closeRunningBlock } from '../test-support/block-close'

/** Helper: returns a container supplier that references the given element. */
function makeContainer(el: HTMLElement): () => HTMLElement {
  return () => el
}

const noopSelect = (): void => {}

/** A fresh, empty store — verdicts default to "no snapshot" per test. */
const freshStore = (): CommandSnapshotStore => new CommandSnapshotStore()

/** Re-settle a built command block through the one outcome owner. */
function completeRestoredLike(el: HTMLElement, exitCode: number, durationMs: number): void {
  settleBlockOutcome(el, 'command', durationMs, {
    status: exitCode === 0 ? 'success' : 'failure',
    exitCode,
  })
}

describe('createRunningBlock', () => {
  it('creates a div with classes cmd-block and cmd-block-running', () => {
    const container = document.createElement('div')
    const el = createRunningBlock(1, 'ls -la', '~', '', () => container, noopSelect, freshStore())
    expect(el.tagName).toBe('DIV')
    expect(el.classList.contains('cmd-block')).toBe(true)
    expect(el.classList.contains('cmd-block-running')).toBe(true)
    expect(el.dataset.blockId).toBeUndefined()
    expect(el.dataset.entryId).toBeUndefined()
  })

  it('includes command text in header', () => {
    const container = document.createElement('div')
    const el = createRunningBlock(1, 'ls -la', '~', '', () => container, noopSelect, freshStore())
    const text = el.querySelector('.cmd-header-text')
    expect(text?.textContent).toBe('ls -la')
  })

  it('includes cwd in the header, as the prompt line’s own text (spec 2026-09-15 §2)', () => {
    const container = document.createElement('div')
    const el = createRunningBlock(
      1,
      'echo hi',
      '/home/dev/projects',
      '',
      () => container,
      noopSelect,
      freshStore(),
    )
    const where = el.querySelector<HTMLElement>(
      ':scope > .cmd-header > .cmd-header-meta > .ui-prompt-context',
    )
    // No home is known yet at this seam (nocx-9bpeq.13 wires one in), so the
    // path is shown in full rather than guessed short.
    expect(where?.textContent).toBe('/home/dev/projects')
  })

  it('shows a spinner for running state', () => {
    const container = document.createElement('div')
    const el = createRunningBlock(1, 'sleep 10', '~', '', () => container, noopSelect, freshStore())
    const spinner = el.querySelector('.ui-spinner')
    expect(spinner).not.toBeNull()
  })

  it('has no output area until freeze (P0-3)', () => {
    const container = document.createElement('div')
    const el = createRunningBlock(1, 'cmd', '~', '', () => container, noopSelect, freshStore())
    const output = el.querySelector('.cmd-output')
    expect(output).toBeNull()
  })

  it('includes overflow menu button (P2-9)', () => {
    const container = document.createElement('div')
    const el = createRunningBlock(1, 'cmd', '~', '', () => container, noopSelect, freshStore())
    const btn = el.querySelector('[data-block-actions]')
    expect(btn).not.toBeNull()
  })

  it('marks a block whose author is not the human — the kit badge in its info tone (nocx-iadtt)', () => {
    const container = document.createElement('div')
    const el = createRunningBlock(
      1,
      'ls -la',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
      'agent',
    )
    const mark = el.querySelector('.ui-badge[data-author="agent"]')
    expect(mark).not.toBeNull()
    expect(mark?.getAttribute('data-tone')).toBe('info')
    expect(mark?.textContent).toBe('agent')
  })

  it("a human's block carries no mark at all — the default author is the shell (nocx-iadtt)", () => {
    const container = document.createElement('div')
    const el = createRunningBlock(1, 'ls -la', '~', '', () => container, noopSelect, freshStore())
    expect(el.querySelector('.ui-badge[data-author]')).toBeNull()
  })
})

describe('createCommandBlock', () => {
  const c = (): HTMLElement => document.createElement('div')

  // THE THIRD STATE (nocx-k6p18.5). A restored block whose session nobody
  // could be asked about must claim nothing: no outcome chip in either
  // direction, and no spinner. A chip here would be the answer this build does
  // not have — and an exit code arriving later must not start painting one,
  // which is why the rule is keyed on the STATUS and not on the code.
  it('a block nobody could reconcile paints no outcome, whatever code it carries', () => {
    const el = createCommandBlock(
      'command',
      1,
      'make build',
      '~',
      '',
      'output',
      null,
      0,
      'unreconciled',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    expect(el.classList.contains('cmd-block-unreconciled')).toBe(true)
    expect(el.dataset.outcome).toBeUndefined()
    expect(
      el.querySelector(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])'),
    ).toBeNull()
    // Not running either: its rows are fixed, so there is no spinner. Neither
    // running nor finished is the whole of what it says.
    expect(el.querySelector('.ui-spinner')).toBeNull()
  })

  it('creates a frozen block with success status', () => {
    const el = createCommandBlock(
      'command',
      1,
      'echo hello',
      '~',
      '',
      'output',
      42,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    expect(el.classList.contains('cmd-block')).toBe(true)
    expect(el.dataset.outcome).toBe('success')
    expect(
      el.querySelector(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])'),
    ).toBeNull()
  })

  it('creates a frozen block with failure status', () => {
    const el = createCommandBlock(
      'command',
      2,
      'false',
      '~',
      '',
      '',
      5,
      1,
      'failure',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    expect(el.dataset.outcome).toBe('failure')
    const exit = el.querySelector(
      ':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])',
    )
    expect(exit?.textContent).toBe('Exit 1')
  })

  it('includes serialized output', () => {
    const el = createCommandBlock(
      'command',
      1,
      'ls',
      '~',
      '',
      '<span class="term-line">file.txt</span>',
      10,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    const output = el.querySelector('.cmd-output')
    expect(output?.innerHTML).toContain('file.txt')
  })

  it('a double-click applies the whole-token selection ONCE, at the second mousedown', () => {
    const el = createCommandBlock(
      'command',
      1,
      'ls',
      '~',
      '',
      '<span class="term-line">profile-usage.json</span>',
      10,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    document.body.appendChild(el)
    const line = el.querySelector<HTMLElement>('.term-line')
    const node = (line?.firstChild as Text | null) ?? null
    expect(node).not.toBeNull()
    // jsdom has no hit-testing; point caretRangeFromPoint inside the token
    // ('usage') so the handler's browser seam resolves like a real click.
    const proto = Object.getOwnPropertyDescriptor(document, 'caretRangeFromPoint')
    Object.defineProperty(document, 'caretRangeFromPoint', {
      configurable: true,
      value: () => {
        const r = document.createRange()
        r.setStart(node!, 8)
        r.collapse(true)
        return r
      },
    })
    try {
      const sel = window.getSelection()
      const addRangeSpy = vi.spyOn(sel!, 'addRange')
      // The browser creates its native word selection on the SECOND mousedown
      // (event.detail === 2), before the dblclick event fires. The handler
      // must prevent that default and apply OUR token range in one operation
      // — exactly one selection state, nothing for copy-on-select to race.
      const ev = new MouseEvent('mousedown', {
        bubbles: true,
        cancelable: true,
        detail: 2,
        clientX: 10,
        clientY: 10,
      })
      line?.dispatchEvent(ev)
      expect(ev.defaultPrevented).toBe(true) // native word-select stopped
      expect(addRangeSpy).toHaveBeenCalledTimes(1) // ours, and only ours
      expect(sel?.toString()).toBe('profile-usage.json')
      // No dblclick listener remains: the event does nothing further.
      line?.dispatchEvent(new MouseEvent('dblclick', { bubbles: true }))
      expect(addRangeSpy).toHaveBeenCalledTimes(1)
      expect(sel?.toString()).toBe('profile-usage.json')
    } finally {
      if (proto) {
        Object.defineProperty(document, 'caretRangeFromPoint', proto)
      } else {
        delete (document as { caretRangeFromPoint?: unknown }).caretRangeFromPoint
      }
      el.remove()
    }
  })

  it('a double click on a painted row selects the word and takes the whole-block selection back (nocx-zg3k3.15.6)', () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const selectSpy = vi.fn()
    const el = createCommandBlock(
      'command',
      1,
      'ls',
      '~',
      '',
      '<div class="term-grid-row"><span class="term-cell">profile-usage.json</span></div>',
      10,
      0,
      'success',
      makeContainer(container),
      selectSpy,
      freshStore(),
      'shell',
    )
    container.appendChild(el)
    // The row a COMMAND block is painted from is `.term-grid-row` — the
    // serializer's `.term-line` is the answer body's markup (paint-row.ts,
    // nocx-2v80t.3.19). The word rule must read both, or a double click on a
    // painted block cancels the native word selection and applies none of its
    // own.
    const row = el.querySelector<HTMLElement>('.term-grid-row')
    const node = (row?.querySelector('.term-cell')?.firstChild as Text | null) ?? null
    expect(row).not.toBeNull()
    expect(node).not.toBeNull()
    const proto = Object.getOwnPropertyDescriptor(document, 'caretRangeFromPoint')
    Object.defineProperty(document, 'caretRangeFromPoint', {
      configurable: true,
      value: () => {
        const r = document.createRange()
        r.setStart(node!, 8)
        r.collapse(true)
        return r
      },
    })
    try {
      const press = (type: string, detail: number): void => {
        el.dispatchEvent(
          new MouseEvent(type, {
            bubbles: true,
            cancelable: true,
            detail,
            clientX: 10,
            clientY: 10,
          }),
        )
      }
      // THE PERSON'S OWN SEQUENCE: the pair's first click is a click and
      // selects the block, as it always did (P1-7).
      press('mousedown', 1)
      press('mouseup', 1)
      expect(el.classList.contains('cmd-block-selected')).toBe(true)

      // The second press is where the double click becomes a double click, and
      // the word rule owns it: the whole-block selection goes back with it.
      press('mousedown', 2)
      expect(window.getSelection()?.toString()).toBe('profile-usage.json')
      expect(
        el.classList.contains('cmd-block-selected'),
        'the word is the selection, not the block',
      ).toBe(false)
      expect(selectSpy).toHaveBeenCalledWith(1, false)

      // And the release that ENDS the pair is not a click: it must not toggle
      // the block back on over the word.
      press('mouseup', 2)
      expect(el.classList.contains('cmd-block-selected')).toBe(false)
      expect(window.getSelection()?.toString()).toBe('profile-usage.json')
    } finally {
      if (proto) {
        Object.defineProperty(document, 'caretRangeFromPoint', proto)
      } else {
        delete (document as { caretRangeFromPoint?: unknown }).caretRangeFromPoint
      }
      container.remove()
    }
  })

  it("a press inside the LIVE REGION is the grid's, not the block's (ADR-0091)", () => {
    // While a command runs, the live region IS this block's body, so a press on
    // one of its rows reaches this block's own listeners. It is still the
    // terminal's press: the pane focuses its input on it and the painter
    // selects and words on it. The block answering too is what ate the next
    // character typed into the running program — the block-selection keyboard
    // branch stands in front of the grid — and what made an Escape deselect the
    // block instead of stopping a streaming answer (both measured in the real
    // browser: e2e/live-to-card-joined.spec.ts,
    // e2e/ask-about-a-running-command.spec.ts).
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    const selectSpy = vi.fn()
    const el = createCommandBlock(
      'command',
      1,
      'sleep 30',
      '~',
      '',
      '<span class="term-line">out</span>',
      10,
      0,
      'success',
      makeContainer(parent),
      selectSpy,
      freshStore(),
      'shell',
    )
    parent.appendChild(el)
    const live = document.createElement('div')
    live.className = 'terminal-live-container'
    const row = document.createElement('div')
    row.className = 'term-grid-row'
    row.innerHTML = '<span class="term-cell">painted</span>'
    live.appendChild(row)
    el.appendChild(live)
    try {
      // The person's whole click: press, release, no movement.
      row.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
      row.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
      expect(el.classList.contains('cmd-block-selected')).toBe(false)
      expect(selectSpy).not.toHaveBeenCalled()

      // ... and the rule is the LIVE REGION, not the block: the block's own
      // row selects it exactly as it always did.
      const own = el.querySelector<HTMLElement>('.term-line')
      own?.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
      own?.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
      expect(el.classList.contains('cmd-block-selected')).toBe(true)
    } finally {
      parent.remove()
    }
  })

  it('a double click on a live row leaves the word to the painter (ADR-0091)', () => {
    // The block's own rule reads the row's TEXT NODES. In painted output those
    // are runs of cells, so it cut the token at the run the pointer sat in:
    // `dbl` copied where the word was `~/dbl-mvf8dc0n.txt`
    // (e2e/clipboard.spec.ts). The painter's double click reads the CELL
    // SNAPSHOT, where a token is a run of cells — one rule, and it is the one
    // the live grid has always had. The block stands down before its
    // preventDefault, exactly as it did while the region sat outside every
    // block.
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    const el = createCommandBlock(
      'command',
      1,
      'sleep 30',
      '~',
      '',
      'out',
      10,
      0,
      'success',
      makeContainer(parent),
      noopSelect,
      freshStore(),
      'shell',
    )
    parent.appendChild(el)
    const live = document.createElement('div')
    live.className = 'terminal-live-container'
    const row = document.createElement('div')
    row.className = 'term-grid-row'
    const cell = document.createElement('span')
    cell.className = 'term-cell'
    const text = document.createTextNode('~/dbl-mvf8dc0n.txt')
    cell.appendChild(text)
    row.appendChild(cell)
    live.appendChild(row)
    el.appendChild(live)
    // jsdom has no hit-testing; aim the handler's browser seam at the live
    // row's text so a rule that ran would have something to select.
    const proto = Object.getOwnPropertyDescriptor(document, 'caretRangeFromPoint')
    Object.defineProperty(document, 'caretRangeFromPoint', {
      configurable: true,
      value: () => {
        const r = document.createRange()
        r.setStart(text, 5)
        r.collapse(true)
        return r
      },
    })
    try {
      const ev = new MouseEvent('mousedown', {
        bubbles: true,
        cancelable: true,
        detail: 2,
        clientX: 10,
        clientY: 10,
      })
      row.dispatchEvent(ev)
      expect(ev.defaultPrevented).toBe(false)
      expect(window.getSelection()?.toString() ?? '').toBe('')
    } finally {
      if (proto) Object.defineProperty(document, 'caretRangeFromPoint', proto)
      else delete (document as { caretRangeFromPoint?: unknown }).caretRangeFromPoint
      parent.remove()
    }
  })

  it('a single mousedown is not intercepted — native selection and click-to-select keep working', () => {
    const el = createCommandBlock(
      'command',
      1,
      'ls',
      '~',
      '',
      '<span class="term-line">profile-usage.json</span>',
      10,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    document.body.appendChild(el)
    const line = el.querySelector<HTMLElement>('.term-line')
    const ev = new MouseEvent('mousedown', {
      bubbles: true,
      cancelable: true,
      detail: 1,
      clientX: 10,
      clientY: 10,
    })
    line?.dispatchEvent(ev)
    expect(ev.defaultPrevented).toBe(false) // drag selection must survive
    el.remove()
  })

  it('includes duration', () => {
    const el = createCommandBlock(
      'command',
      1,
      'sleep 1',
      '~',
      '',
      'some output',
      1234,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    const dur = el.querySelector(
      ':scope > .cmd-header .cmd-header-right > .ui-meta[data-column="duration"]',
    )
    expect(dur?.textContent).toBe('1.2s')
  })

  it('omits the outcome when exitCode is null', () => {
    const el = createCommandBlock(
      'command',
      1,
      'cmd',
      '~',
      '',
      'out',
      null,
      null,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    expect(el.dataset.outcome).toBeUndefined()
    expect(
      el.querySelector(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])'),
    ).toBeNull()
  })

  it('omits .cmd-output when outputHtml is empty (P0-3)', () => {
    const el = createCommandBlock(
      'command',
      1,
      'cd repos',
      '~',
      '',
      '',
      3,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    expect(el.querySelector('.cmd-output')).toBeNull()
  })

  it('omits .cmd-output when outputHtml is only empty term-lines (P0-3)', () => {
    const el = createCommandBlock(
      'command',
      1,
      'cmd',
      '~',
      '',
      '<span class="term-line"></span>',
      1,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    expect(el.querySelector('.cmd-output')).toBeNull()
  })

  it('includes overflow menu button (P2-9)', () => {
    const el = createCommandBlock(
      'command',
      1,
      'ls',
      '~',
      '',
      'output',
      10,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    const btn = el.querySelector('[data-block-actions]')
    expect(btn).not.toBeNull()
  })

  it('cwd label uses plain text, no emoji (P0-1 flat pivot)', () => {
    const el = createCommandBlock(
      'command',
      1,
      'cmd',
      '/home/user/repos',
      '',
      'out',
      10,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    const where = el.querySelector<HTMLElement>(
      ':scope > .cmd-header > .cmd-header-meta > .ui-prompt-context',
    )
    expect(where?.textContent).toBe('/home/user/repos')
    expect(where?.textContent).not.toMatch(/\p{Extended_Pictographic}/u)
  })
})

describe('freezeBlock', () => {
  it('replaces a running block with a frozen one in the DOM', () => {
    const parent = document.createElement('div')
    const container = document.createElement('div')
    const running = createRunningBlock(
      1,
      'sleep 5',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
    )
    parent.appendChild(running)

    const frozen = freezeBlock(
      running,
      1,
      'sleep 5',
      '~',
      '',
      '<span>done</span>',
      5100,
      0,
      () => container,
      noopSelect,
      freshStore(),
      'success',
    )
    expect(parent.children.length).toBe(1)
    expect(parent.children[0]).toBe(frozen)
    expect(frozen.classList.contains('cmd-block')).toBe(true)
    expect(frozen.dataset.outcome).toBe('success')
    expect(frozen.querySelector('.cmd-output')?.innerHTML).toContain('done')
  })

  it('adds overflow menu to frozen block (P2-9)', () => {
    const parent = document.createElement('div')
    const container = document.createElement('div')
    const running = createRunningBlock(1, 'ls', '~', '', () => container, noopSelect, freshStore())
    parent.appendChild(running)
    const frozen = freezeBlock(
      running,
      1,
      'ls',
      '~',
      '',
      '<span>ok</span>',
      100,
      0,
      () => container,
      noopSelect,
      freshStore(),
      'success',
    )
    expect(frozen.querySelector('[data-block-actions]')).not.toBeNull()
  })
})

describe('block selection model (P1-7, P1-8)', () => {
  it('click selects a block', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    const el = createCommandBlock(
      'command',
      1,
      'cmd',
      '~',
      '',
      'out',
      10,
      0,
      'success',
      makeContainer(parent),
      noopSelect,
      freshStore(),
      'shell',
    )

    parent.appendChild(el)

    // Simulate click: mousedown + mouseup without movement
    el.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))

    expect(el.classList.contains('cmd-block-selected')).toBe(true)
    document.body.removeChild(parent)
  })

  it('clicking a second block deselects the first (P1-8: single-select)', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)

    const el1 = createCommandBlock(
      'command',
      1,
      'cmd1',
      '~',
      '',
      'out1',
      10,
      0,
      'success',
      makeContainer(parent),
      noopSelect,
      freshStore(),
      'shell',
    )
    const el2 = createCommandBlock(
      'command',
      2,
      'cmd2',
      '~',
      '',
      'out2',
      10,
      0,
      'success',
      makeContainer(parent),
      noopSelect,
      freshStore(),
      'shell',
    )
    parent.append(el1, el2)

    // Select first block
    el1.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    el1.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    expect(el1.classList.contains('cmd-block-selected')).toBe(true)

    // Select second block — should deselect first
    el2.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    el2.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    expect(el1.classList.contains('cmd-block-selected')).toBe(false)
    expect(el2.classList.contains('cmd-block-selected')).toBe(true)

    document.body.removeChild(parent)
  })

  it('clicking an already-selected block deselects it', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)

    const el = createCommandBlock(
      'command',
      1,
      'cmd',
      '~',
      '',
      'out',
      10,
      0,
      'success',
      makeContainer(parent),
      noopSelect,
      freshStore(),
      'shell',
    )
    parent.appendChild(el)

    // First click selects
    el.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    expect(el.classList.contains('cmd-block-selected')).toBe(true)

    // Second click deselects
    el.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    expect(el.classList.contains('cmd-block-selected')).toBe(false)

    document.body.removeChild(parent)
  })

  it('drag (mousedown+mousemove+mouseup) does NOT select block', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)

    const el = createCommandBlock(
      'command',
      1,
      'cmd',
      '~',
      '',
      'out',
      10,
      0,
      'success',
      makeContainer(parent),
      noopSelect,
      freshStore(),
      'shell',
    )
    parent.appendChild(el)

    el.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('mousemove', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))

    expect(el.classList.contains('cmd-block-selected')).toBe(false)

    document.body.removeChild(parent)
  })

  it('deselectAllBlocks removes selection', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)

    const el = createCommandBlock(
      'command',
      1,
      'cmd',
      '~',
      '',
      'out',
      10,
      0,
      'success',
      makeContainer(parent),
      noopSelect,
      freshStore(),
      'shell',
    )
    parent.appendChild(el)

    el.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    expect(el.classList.contains('cmd-block-selected')).toBe(true)

    deselectAllBlocks(parent)
    expect(el.classList.contains('cmd-block-selected')).toBe(false)
    expect(getSelectedBlock(parent)).toBeNull()

    document.body.removeChild(parent)
  })

  it('getSelectedBlock returns the selected element', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)

    const el = createCommandBlock(
      'command',
      1,
      'cmd',
      '~',
      '',
      'out',
      10,
      0,
      'success',
      makeContainer(parent),
      noopSelect,
      freshStore(),
      'shell',
    )
    parent.appendChild(el)

    el.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))

    expect(getSelectedBlock(parent)).toBe(el)

    document.body.removeChild(parent)
  })
})

describe('BlockManager', () => {
  let manager: BlockManager
  let inner: HTMLElement
  let liveContainer: HTMLElement
  let fixedNow: number

  beforeEach(() => {
    _resetThemeState()
    inner = document.createElement('div')
    liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    document.body.appendChild(inner)
    fixedNow = 1000
    manager = new BlockManager(inner, liveContainer, {
      now: () => fixedNow,
      snapshotStore: freshStore(),
    })
  })
  afterEach(() => {
    manager.dispose()
    inner.remove()
  })

  it('shows and advances a live duration without repainting the block', () => {
    vi.useFakeTimers()
    try {
      const rec = manager.startBlock('find /', '~', 10)
      const durationSelector =
        ':scope > .cmd-header .cmd-header-right > .ui-meta[data-column="duration"]'
      // The ticker paints immediately on start, at the current elapsed
      // time (zero) — below one tenth of a second the duration figure
      // does not exist yet at all, only the bare "Running" word (spec
      // 2026-09-15 §1.7 round 3).
      expect(rec.el.querySelector(durationSelector)).toBeNull()

      fixedNow = 66_250
      vi.advanceTimersByTime(1000)

      const duration = rec.el.querySelector<HTMLElement>(durationSelector)
      expect(duration?.textContent).toBe('1m 5s')
      expect(rec.el).toBe(inner.children[0])
      // ONE child: the running block, with the live region as its body
      // (ADR-0091). Repainting the duration does not re-seat either of them.
      expect(inner.children).toHaveLength(1)
    } finally {
      vi.useRealTimers()
    }
  })

  it('counts a long run in hours and days, and keeps that wording when it settles', () => {
    // nocx-ouru5.1.7: the owner saw "167m 36s" on a finished block. One
    // formatter answers for both states now, so the figure a person watches
    // and the figure it becomes when the command ends cannot be two
    // different wordings of one duration.
    vi.useFakeTimers()
    try {
      const rec = manager.startBlock('make it take a while', '~', 10)
      const durationSelector =
        ':scope > .cmd-header .cmd-header-right > .ui-meta[data-column="duration"]'
      const shown = () => rec.el.querySelector<HTMLElement>(durationSelector)?.textContent ?? null

      const started = fixedNow
      const tick = (elapsed: number): void => {
        fixedNow = started + elapsed
        vi.advanceTimersByTime(100)
      }

      tick(43 * 60_000 + 8_000)
      expect(shown()).toBe('43m 8s')
      tick(2 * 3_600_000 + 47 * 60_000)
      expect(shown()).toBe('2h 47m')
      tick(24 * 3_600_000 + 3 * 3_600_000)
      expect(shown()).toBe('1d 3h')

      closeRunningBlock(manager)
      expect(shown()).toBe('1d 3h')
    } finally {
      vi.useRealTimers()
    }
  })

  it('leaves no interval when the first duration paint finds a detached block', () => {
    vi.useFakeTimers()
    const inner = document.createElement('div')
    const live = inner.appendChild(document.createElement('div'))
    const detached = new BlockManager(inner, live, {
      snapshotStore: freshStore(),
      appVisibility: { visible: () => true, destroy: () => {} },
    })
    try {
      const before = vi.getTimerCount()
      detached.startBlock('find /', '~', 10)
      expect(vi.getTimerCount()).toBe(before)
    } finally {
      detached.dispose()
      vi.useRealTimers()
    }
  })

  // `document.hidden` has one owner, app-visible.ts (grant.test.ts's "keeps
  // direct document visibility reads in the app visibility module"), so the
  // ticker's pause/resume reads it through an injected `AppVisibility`
  // rather than the real `document` — which is what makes this behaviour
  // testable at all without redefining a read-only property on jsdom's
  // `document`.
  it('pauses the ticker while hidden and repaints once, immediately, on return', () => {
    vi.useFakeTimers()
    let localInner: HTMLElement | undefined
    let localManager: BlockManager | undefined
    try {
      let hidden = false
      const appVisibility: AppVisibility = {
        visible: () => !hidden,
        destroy: () => {},
      }
      localInner = document.createElement('div')
      const localLive = document.createElement('div')
      localInner.appendChild(localLive)
      document.body.appendChild(localInner)
      localManager = new BlockManager(localInner, localLive, {
        now: () => fixedNow,
        snapshotStore: freshStore(),
        appVisibility,
      })
      const rec = localManager.startBlock('find /', '~', 10)
      const durationSelector =
        ':scope > .cmd-header .cmd-header-right > .ui-meta[data-column="duration"]'

      hidden = true
      document.dispatchEvent(new Event('visibilitychange'))
      fixedNow = 5_000
      vi.advanceTimersByTime(5000)
      // A hidden tab gains nothing from repainting: the interval itself is
      // paused, not merely the paint inside it, so this never wrote a
      // duration a person would never have seen anyway.
      expect(rec.el.querySelector(durationSelector)).toBeNull()

      hidden = false
      fixedNow = 13_300 // started at 1000 (beforeEach) — 12.3s elapsed
      document.dispatchEvent(new Event('visibilitychange'))
      // Repaints immediately on return — before the next scheduled tick,
      // and at the CURRENT elapsed time, not a stale one from before the
      // tab was hidden.
      const duration = rec.el.querySelector<HTMLElement>(durationSelector)
      expect(duration?.textContent).toBe('12.3s')
    } finally {
      localManager?.dispose()
      localInner?.remove()
      vi.useRealTimers()
    }
  })

  it('stops the live duration timer when the block settles and when the pane is disposed', () => {
    vi.useFakeTimers()
    try {
      manager.startBlock('sleep 5', '~', 10)
      expect(vi.getTimerCount()).toBe(1)

      fixedNow = 2_250
      const frozen = closeRunningBlock(manager)
      expect(frozen?.durationMs).toBe(1_250)
      expect(vi.getTimerCount()).toBe(0)

      manager.startBlock('sleep 10', '~', 20)
      expect(vi.getTimerCount()).toBe(1)
      manager.dispose()
      expect(vi.getTimerCount()).toBe(0)
    } finally {
      vi.useRealTimers()
    }
  })

  it('starts a running block', () => {
    const rec = manager.startBlock('ls -la', '~', 10)
    expect(rec.command).toBe('ls -la')
    expect(rec.status).toBe('running')
    expect(rec.id).toBe(1)
    // ONE child: the running block, which holds the live region as its body
    // (ADR-0091). The stack itself holds no live surface while a command runs.
    expect(inner.children.length).toBe(1)
    expect(inner.children[0].classList.contains('cmd-block-running')).toBe(true)
    expect(manager.runningBlock).toBe(rec)
  })

  it("makes the live region the running block's own body (ADR-0091)", () => {
    // A running command's output is ONE block: the region that paints its live
    // rows is inside the block, so the block's box and its ground cover every
    // row the command has written. Before ADR-0091 it was a sibling, and the
    // block's surface ended one screenful in (nocx-zg3k3.14.26).
    manager.startBlock('cmd', '~', 5)
    expect(inner.children[0]).toBe(manager.blocks[0]?.el)
    expect(liveContainer.parentElement).toBe(manager.runningBlock?.el)
    expect(inner.children.length).toBe(1)
  })

  it('gives the live region back to the stack when the block freezes', () => {
    // The frozen element REPLACES the running one, so a child of it would
    // leave the document with it and take the terminal down at the freeze.
    const rec = manager.startBlock('cmd', '~', 5)
    expect(liveContainer.parentElement).toBe(rec.el)
    const frozen = closeRunningBlock(manager)
    expect(frozen).not.toBeNull()
    expect(liveContainer.parentElement).toBe(inner)
    // ... seated right after the block whose closing rows it still shows.
    expect(liveContainer.previousElementSibling).toBe(frozen?.el)
  })

  it('gives the live region back to the stack when the scrollback is cleared', () => {
    manager.startBlock('cmd', '~', 5)
    manager.clearAll()
    expect(liveContainer.parentElement).toBe(inner)
  })

  it('does not hand the live region to a later block while one holds it (ADR-0091)', () => {
    // The region belongs to the block whose output it is. An answer seated
    // during the run used to take it (the sibling rule), which would now mean
    // taking it out of that block's box.
    const rec = manager.startBlock('cmd', '~', 0)
    manager.addAnswerBlock('what is on my screen?', '~')
    expect(liveContainer.parentElement).toBe(rec.el)
  })

  it('a backend second start leaves the first attempt running until its own completion', () => {
    const domain = mintDomain({
      lane: 'test-lane',
      lifecycle: 'prompt_ready',
      domain: 'd-top',
      epoch: 1,
    }) as IntegrationDomain
    const first = manager.startBlock('top', '~', 0)
    manager.bindAttempt('att-top')
    const second = manager.startBlock('htop', '~', 4)
    manager.bindAttempt('att-htop')

    expect(first.status).toBe('running')
    expect(first.exitCode).toBeNull()
    expect(first.el.classList.contains('cmd-block-running')).toBe(true)
    expect(manager.runningBlock).toBe(second)

    manager.freezeFromAttempt(
      {
        id: 'att-top',
        domain,
        state: 'completed',
        exitCode: 0,
        fence: 'f'.repeat(64),
        startedAt: '2026-11-10T10:00:00.000Z',
        completedAt: '2026-11-10T10:00:03.400Z',
      },
      2,
    )
    expect(first.status).toBe('success')
    expect(first.durationMs).toBe(3400)
    // Rows close on the backend's own boundary, not the next command's start.
    expect(first.el.classList.contains('cmd-block-running')).toBe(true)
    manager.blockClosed('att-top')
    expect(first.el.classList.contains('cmd-block-running')).toBe(false)
    expect(first.el.dataset.outcome).toBe('success')
    expect(second.status).toBe('running')
    expect(second.exitCode).toBeNull()
    expect(manager.runningBlock).toBe(second)
  })

  it('a prior attempt becomes unknown only on its own backend abandonment', () => {
    const first = manager.startBlock('top', '~', 0)
    manager.bindAttempt('att-first')
    const second = manager.startBlock('htop', '~', 4)
    manager.bindAttempt('att-second')
    manager.blockClosed('att-first')
    expect(first.status).toBe('running')
    const domain = mintDomain({
      lane: 'test-lane',
      lifecycle: 'prompt_ready',
      domain: 'd-first',
      epoch: 1,
    }) as IntegrationDomain
    const frozen = manager.abandonAttempt({ id: 'att-first', domain, state: 'unknown' }, 3)
    expect(frozen).toBe(first)
    expect(first.status).toBe('unknown')
    expect(first.exitCode).toBeNull()
    expect(first.el.classList.contains('cmd-block-running')).toBe(false)
    expect(second.status).toBe('running')
    expect(manager.runningBlock).toBe(second)
    expect(liveContainer.parentElement).toBe(second.el)
  })

  it('opening a block keeps the keyboard in the live grid it seats as its body (nocx-askcb)', () => {
    // The authenticated start opens the card while the person may already be
    // typing into the running program: the grid took the keyboard at submit.
    // Seating the live region in the new block is a DOM move, and a move drops
    // the focus of anything inside it to <body> — every key typed between the
    // start and the next focus call was lost (CI run 36105113564: `read x` got
    // an empty line for a typed `hello`).
    const gridInput = document.createElement('textarea')
    liveContainer.appendChild(gridInput)
    gridInput.focus()
    expect(document.activeElement).toBe(gridInput)

    manager.startBlock('read x', '~', 0)

    expect(liveContainer.parentElement).toBe(manager.runningBlock?.el)
    expect(document.activeElement).toBe(gridInput)
  })

  it('opening a block leaves the focus alone when the grid does not hold it', () => {
    // The other half: the region is re-seated without claiming a focus it
    // never had — the editor, a menu, anything outside it keeps the keys.
    const gridInput = document.createElement('textarea')
    liveContainer.appendChild(gridInput)
    const elsewhere = document.createElement('input')
    document.body.appendChild(elsewhere)
    elsewhere.focus()

    manager.startBlock('read x', '~', 0)

    expect(document.activeElement).toBe(elsewhere)
    elsewhere.remove()
  })

  it('stores blocks in order', () => {
    manager.startBlock('a', '~', 0)
    manager.startBlock('b', '~', 0)
    expect(manager.blocks.length).toBe(2)
    expect(manager.blocks[0].command).toBe('a')
    expect(manager.blocks[1].command).toBe('b')
  })

  it('restorePast puts the past above everything, and clearAll takes it away again (nocx-0zb1m)', () => {
    // The restored past used to be inserted past this manager, so the list
    // clearAll walks could not name it. The manager owns it now: it goes in
    // here, and it comes out with everything else.
    manager.startBlock('live', '~', 0)
    const past = ['oldest', 'newest'].map((label) => {
      const el = document.createElement('div')
      el.className = 'cmd-block'
      el.dataset.restored = 'true'
      el.textContent = label
      return el
    })
    manager.restorePast(past)

    expect(
      Array.from(inner.children)
        .slice(0, 3)
        .map((k) => k.textContent),
    ).toEqual(['oldest', 'newest', 'Previous session'])
    expect(inner.querySelector('.scrollback-restore-boundary')).not.toBeNull()

    manager.clearAll()

    expect(inner.querySelectorAll('.cmd-block').length).toBe(0)
    expect(inner.querySelector('.scrollback-restore-boundary')).toBeNull()
    expect(inner.children.length).toBe(1) // only the live container remains
  })

  it('restorePast with nothing to draw adds no boundary — an empty past is not a past', () => {
    manager.restorePast([])
    expect(inner.querySelector('.scrollback-restore-boundary')).toBeNull()
  })

  it('restoring blocks from the still-live session does not label them previous', () => {
    const block = document.createElement('div')
    block.className = 'cmd-block'
    block.dataset.restored = 'true'

    manager.restorePast([block], { previousSession: false })

    expect(inner.querySelector('[data-restored="true"]')).toBe(block)
    expect(inner.querySelector('.scrollback-restore-boundary')).toBeNull()
  })

  it('completeRestoredBlock settles only the matching restored command and keeps its duration', () => {
    const restored = createCommandBlock(
      'command',
      1,
      'echo restored',
      '~',
      '',
      '',
      1_234,
      null,
      'unreconciled',
      () => inner,
      noopSelect,
      freshStore(),
      'shell',
      undefined,
      undefined,
      'entry-restored',
    )
    restored.dataset.restored = 'true'
    restored.dataset.restoredStatus = 'unreconciled'
    manager.restorePast([restored])
    manager.startBlock('live', '~', 0)

    const status = (el: HTMLElement) =>
      el.querySelector<HTMLElement>(
        ':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])',
      )
    const duration = (el: HTMLElement) =>
      el.querySelector<HTMLElement>(
        ':scope > .cmd-header .cmd-header-right > .ui-meta[data-column="duration"]',
      )

    expect(manager.completeRestoredBlock('missing', 'failure', 7, 9_999)).toBe(false)
    expect(restored.classList.contains('cmd-block-unreconciled')).toBe(true)
    expect(restored.dataset.outcome).toBeUndefined()
    expect(status(restored)).toBeNull()

    expect(manager.completeRestoredBlock('entry-restored', 'failure', 7, 1_234)).toBe(true)
    expect(restored.classList.contains('cmd-block-unreconciled')).toBe(false)
    expect(restored.dataset.restoredStatus).toBe('failure')
    expect(restored.dataset.outcome).toBe('failure')
    expect(status(restored)?.textContent).toBe('Exit 7')
    expect(duration(restored)?.textContent).toBe('1.2s')
    expect(manager.completeRestoredBlock('entry-restored', 'success', 0, 0)).toBe(false)
    expect(status(restored)?.textContent).toBe('Exit 7')

    expect(manager.completeRestoredBlock('1', 'success', 0, 0)).toBe(false)
    expect(manager.blocks.find((block) => block.command === 'live')?.status).toBe('running')
  })

  it('completeRestoredBlock reaches a command nested in a restored causal turn', () => {
    const turn = document.createElement('div')
    turn.className = 'cmd-block'
    turn.dataset.restored = 'true'
    turn.dataset.blockKind = 'ask'
    const children = document.createElement('div')
    children.className = 'cmd-children'
    const nested = createCommandBlock(
      'command',
      2,
      'echo nested',
      '~',
      '',
      '',
      2_000,
      null,
      'unreconciled',
      () => inner,
      noopSelect,
      freshStore(),
      'shell',
      undefined,
      undefined,
      'entry-nested',
    )
    nested.dataset.restored = 'true'
    nested.dataset.restoredStatus = 'unreconciled'
    children.appendChild(nested)
    turn.appendChild(children)
    manager.restorePast([turn])

    expect(manager.completeRestoredBlock('entry-nested', 'success', 0, 2_000)).toBe(true)
    expect(nested.classList.contains('cmd-block-unreconciled')).toBe(false)
    expect(nested.dataset.outcome).toBe('success')
    expect(
      nested.querySelector(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])'),
    ).toBeNull()
  })

  it('clearAll removes all blocks and resets state', () => {
    manager.startBlock('test', '~', 0)
    expect(inner.children.length).toBe(1) // the running block, holding the live region
    manager.clearAll()
    expect(inner.children.length).toBe(1) // only the live container remains
    expect(inner.children[0]).toBe(liveContainer)
    expect(manager.blocks.length).toBe(0)
    expect(manager.runningBlock).toBeNull()
  })

  it('freezeBlock returns null when no running block', () => {
    const result = closeRunningBlock(manager)
    expect(result).toBeNull()
  })

  it('the author mark survives the running → frozen replacement (nocx-iadtt)', () => {
    const rec = manager.startBlock('ls', '~', 0, 'agent')
    expect(rec.author).toBe('agent')
    expect(rec.el.querySelector('.ui-badge[data-author="agent"]')).not.toBeNull()
    closeRunningBlock(manager)
    const frozen = manager.blocks[0]
    expect(frozen?.author).toBe('agent')
    // The visual freeze REPLACES the element — the mark must be re-rendered
    // from the record, never carried over from the discarded running DOM.
    expect(frozen?.el.querySelector('.ui-badge[data-author="agent"]')).not.toBeNull()
  })

  it('dispose clears all', () => {
    manager.startBlock('test', '~', 0)
    manager.dispose()
    expect(manager.blocks.length).toBe(0)
    expect(inner.children.length).toBe(1)
  })

  it('selectedBlockId is null initially', () => {
    expect(manager.selectedBlockId).toBeNull()
  })

  it('deselectAll is safe when nothing is selected', () => {
    manager.startBlock('test', '~', 0)
    expect(() => manager.deselectAll()).not.toThrow()
  })

  it('deselectAll clears selectedBlockId', () => {
    const rec = manager.startBlock('test', '~', 0)
    // Programmatically select: add class + notify manager
    rec.el.classList.add('cmd-block-selected')
    manager._onBlockSelected(rec.id)
    expect(manager.selectedBlockId).toBe(rec.id)
    // Deselect
    manager.deselectAll()
    expect(manager.selectedBlockId).toBeNull()
    expect(rec.el.classList.contains('cmd-block-selected')).toBe(false)
  })
})

describe('overflow menu (P1-6)', () => {
  it('opens menu on ⋮ click', () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const el = createCommandBlock(
      'command',
      1,
      'echo hello',
      '~',
      '',
      'output',
      42,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    container.appendChild(el)

    const btn = el.querySelector('[data-block-actions]') as HTMLElement
    expect(btn).not.toBeNull()

    // Click the ⋮ button
    btn.click()

    // Menu should now exist in document.body
    const menu = document.body.querySelector('[data-testid="block-actions-menu"]')
    expect(menu).not.toBeNull()

    // Clean up
    menu?.remove()
    document.body.removeChild(container)
  })

  it('opens the SAME rows at the pointer — the pane’s right-click door (nocx-a9x6u)', () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const el = createCommandBlock(
      'command',
      1,
      'echo hello',
      '~',
      '',
      'output',
      42,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    container.appendChild(el)

    const rows = (menu: HTMLElement): (string | undefined)[] =>
      [...menu.querySelectorAll<HTMLElement>('.ui-context-menu__item')].map((r) => r.dataset.itemId)

    const fromButton = rows(openBlockMenu(el))
    // The pointer's door reports that a menu exists, so the pane can let the
    // event go when it does not.
    expect(openBlockMenuAt(el, 120, 40)).toBe(true)
    const menu = document.body.querySelector<HTMLElement>('[data-testid="block-actions-menu"]')!
    // ONE LIST: the ⋮'s rows, not a second table written for the pointer.
    expect(rows(menu)).toEqual(fromButton)
    expect(fromButton).toContain('copy-command')
    // AT THE POINTER: the kit places its own left/top from the point it is
    // given (context-menu.tsx), and this asks for the top-left corner.
    expect(menu.style.left).toBe('120px')
    expect(menu.style.top).toBe('40px')

    menu.remove()
    document.body.removeChild(container)
  })

  it('offers no menu to open on a kind that draws no header', () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const el = createCommandBlock(
      'text',
      2,
      '',
      '~',
      '',
      'a run of prose',
      0,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    container.appendChild(el)
    expect(el.querySelector('[data-block-actions]')).toBeNull()
    expect(openBlockMenuAt(el, 120, 40)).toBe(false)
    expect(document.body.querySelector('[data-testid="block-actions-menu"]')).toBeNull()
    document.body.removeChild(container)
  })

  it('closes menu on outside click', () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const el = createCommandBlock(
      'command',
      1,
      'echo hello',
      '~',
      '',
      'output',
      42,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    container.appendChild(el)

    const btn = el.querySelector('[data-block-actions]') as HTMLElement
    btn.click()

    // Menu should exist
    expect(document.body.querySelector('[data-testid="block-actions-menu"]')).not.toBeNull()

    // Pointerdown outside (the kit closes on pointerdown, not click)
    document.body.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))

    // Menu should be removed
    expect(document.body.querySelector('[data-testid="block-actions-menu"]')).toBeNull()

    document.body.removeChild(container)
  })

  it('closes menu on Escape key', () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const el = createCommandBlock(
      'command',
      1,
      'echo hello',
      '~',
      '',
      'output',
      42,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    container.appendChild(el)

    const btn = el.querySelector('[data-block-actions]') as HTMLElement
    btn.click()

    expect(document.body.querySelector('[data-testid="block-actions-menu"]')).not.toBeNull()

    // Press Escape
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))

    expect(document.body.querySelector('[data-testid="block-actions-menu"]')).toBeNull()

    document.body.removeChild(container)
  })

  it('toggles menu closed on second ⋮ click', () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const el = createCommandBlock(
      'command',
      1,
      'echo hello',
      '~',
      '',
      'output',
      42,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    container.appendChild(el)

    const btn = el.querySelector('[data-block-actions]') as HTMLElement

    // First click opens
    btn.click()
    expect(document.body.querySelector('[data-testid="block-actions-menu"]')).not.toBeNull()

    // Second click closes
    btn.click()
    expect(document.body.querySelector('[data-testid="block-actions-menu"]')).toBeNull()

    document.body.removeChild(container)
  })
  it('highlights the frozen header with the same token classes as the live editor', () => {
    const container = document.createElement('div')
    const el = createCommandBlock(
      'command',
      1,
      'ls -la | grep foo > out.txt',
      '~',
      '',
      '<div></div>',
      100,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    const byClass = new Map<string, string[]>()
    for (const span of el.querySelectorAll<HTMLElement>('.cmd-header-text [class^="tok-"]')) {
      const cls = span.className
      byClass.set(cls, [...(byClass.get(cls) ?? []), span.textContent ?? ''])
    }
    expect(byClass.get('tok-command')).toEqual(['ls', 'grep'])
    expect(byClass.get('tok-flag')).toEqual(['-la'])
    expect(byClass.get('tok-operator')).toEqual(['|', '>'])
    // Bare words after the command are unquoted arguments in the VS Code
    // grammar, so `foo` shares the path role with the redirect target.
    expect(byClass.get('tok-path')).toEqual(['foo', 'out.txt'])
    // The visible text is unchanged by the highlight pass.
    expect(el.querySelector('.cmd-header-text')?.textContent).toBe('ls -la | grep foo > out.txt')
  })

  it('highlights the running header before the block freezes', async () => {
    await shellHighlightReady
    const container = document.createElement('div')
    const running = createRunningBlock(
      1,
      'ls -la | grep foo > out.txt',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
    )
    const proposedMarkup = running.querySelector<HTMLElement>('.cmd-header-text')?.innerHTML
    const frozen = freezeBlock(
      running,
      1,
      'ls -la | grep foo > out.txt',
      '~',
      '',
      '<div></div>',
      100,
      0,
      () => container,
      noopSelect,
      freshStore(),
      'success',
    )
    expect(proposedMarkup).toContain('tok-command')
    expect(frozen.querySelector<HTMLElement>('.cmd-header-text')?.innerHTML).toBe(proposedMarkup)
  })
})

// ── Frozen headers carry backend command-existence verdicts ───────────────
// The verdict is read at freeze time from the session snapshot: a header
// frozen before the snapshot arrives keeps no verdict (the one-shot snapshot
// never changes, so a frozen verdict can never go stale).

describe('frozen headers and the command snapshot', () => {
  beforeAll(async () => {
    await shellHighlightReady
  })

  const c = (): HTMLElement => document.createElement('div')
  /** A fresh tab store seeded with the given names (or left empty). */
  const makeStore = (names?: string[]): CommandSnapshotStore => {
    const store = freshStore()
    if (names) {
      store.applyBackendSnapshot(names)
      // The shared PATH half is present and empty, so the store can judge
      // names absent from the backend's session-local snapshot.
      store.applySharedNames({ state: 'ready', names: [], ageMs: 0, reason: '', truncated: false })
    }
    return store
  }

  it('a frozen header of an unknown command carries the underline class', () => {
    const el = createCommandBlock(
      'command',
      1,
      'sdfsdf',
      '~',
      '',
      'out',
      10,
      0,
      'success',
      c,
      noopSelect,
      makeStore(['pwd']),
      'shell',
    )
    const span = el.querySelector<HTMLElement>('.cmd-header-text span')
    expect(span?.className).toBe('tok-command tok-unresolved')
  })

  it('a frozen header of a known builtin keeps the plain command class', () => {
    const el = createCommandBlock(
      'command',
      2,
      'pwd',
      '~',
      '',
      'out',
      10,
      0,
      'success',
      c,
      noopSelect,
      makeStore(['pwd']),
      'shell',
    )
    const span = el.querySelector<HTMLElement>('.cmd-header-text span')
    expect(span?.className).toBe('tok-command')
  })

  it('with no snapshot a frozen header carries no verdict', () => {
    const el = createCommandBlock(
      'command',
      3,
      'sdfsdf',
      '~',
      '',
      'out',
      10,
      0,
      'success',
      c,
      noopSelect,
      makeStore(),
      'shell',
    )
    const span = el.querySelector<HTMLElement>('.cmd-header-text span')
    expect(span?.className).toBe('tok-command')
  })

  it("a header frozen against one tab's snapshot never sees another tab's names", () => {
    const other = makeStore(['kubectl']) // the sibling tab's session…
    const mine = makeStore(['pwd']) // …vs this tab's session
    expect(other.has('kubectl')).toBe(true)
    expect(mine.has('kubectl')).toBe(false)
    const el = createCommandBlock(
      'command',
      4,
      'kubectl',
      '~',
      '',
      'out',
      10,
      0,
      'success',
      c,
      noopSelect,
      mine,
      'shell',
    )
    const span = el.querySelector<HTMLElement>('.cmd-header-text span')
    expect(span?.className).toBe('tok-command tok-unresolved')
  })
})

describe('a vault reference in a block reads as a chip, not as its own syntax', () => {
  // The editor draws {{secret:NAME}} as a chip and the block drew it raw, so
  // the same command looked like two different things depending on whether
  // it had been submitted yet.
  it('renders the reference as the resolved chip and keeps the text for copy', () => {
    const command = 'curl -H "Authorization: Bearer {{secret:openrouter.ai}}" https://api'
    const container = document.createElement('div')
    const running = createRunningBlock(
      1,
      command,
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
    )
    const el = freezeBlock(
      running,
      1,
      command,
      '~',
      '',
      '<span>ok</span>',
      100,
      0,
      () => container,
      noopSelect,
      freshStore(),
      'success',
    )
    const chip = el.querySelector('.ui-secret-chip')
    expect(chip).not.toBeNull()
    expect(chip?.textContent).toContain('openrouter.ai')
    expect(el.querySelector('.cmd-header-text')?.textContent).not.toContain('{{secret:')
    // Copy still yields the command as typed — the chip is a label.
    expect(el.dataset.recordedCommand).toBe(command)
  })
})

describe('freezeBlock entered presentation (N6, nocx-y5v5)', () => {
  // When a hand-typed ssh enters a remote environment, its block freezes with
  // NO exit code and is painted as neither success nor failure — the bug this
  // must not inherit is freezeBlock deriving 'failure' from a null exit code.

  it('freezeBlock with status entered renders neither success nor failure and no exit code', () => {
    const parent = document.createElement('div')
    const container = document.createElement('div')
    const running = createRunningBlock(
      1,
      'ssh pi@192.0.2.93',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
    )
    parent.appendChild(running)

    const frozen = freezeBlock(
      running,
      1,
      'ssh pi@192.0.2.93',
      '~',
      '',
      '<span>host key prompt</span>',
      3200,
      null,
      () => container,
      noopSelect,
      freshStore(),
      'entered',
    )
    expect(frozen.dataset.outcome).toBeUndefined() // no exit code at all
    expect(
      frozen.querySelector(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])'),
    ).toBeNull()
    expect(frozen.querySelector('.ui-spinner')).toBeNull() // frozen, not running
    expect(frozen.classList.contains('cmd-block-entered')).toBe(true)
    expect(frozen.querySelector('.cmd-output')?.innerHTML).toContain('host key prompt')
  })

  it('freezeBlock with status entered never shows an exit chip even if a code were passed', () => {
    const parent = document.createElement('div')
    const container = document.createElement('div')
    const running = createRunningBlock(
      1,
      'ssh host',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
    )
    parent.appendChild(running)
    const frozen = freezeBlock(
      running,
      1,
      'ssh host',
      '~',
      '',
      '',
      100,
      255,
      () => container,
      noopSelect,
      freshStore(),
      'entered',
    )
    expect(frozen.dataset.outcome).toBeUndefined()
    expect(frozen.classList.contains('cmd-block-entered')).toBe(true)
  })
})

describe('BlockManager entered freeze (N6, nocx-y5v5)', () => {
  let manager: BlockManager
  let inner: HTMLElement
  let liveContainer: HTMLElement

  beforeEach(() => {
    _resetThemeState()
    inner = document.createElement('div')
    liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    document.body.appendChild(inner)
    manager = new BlockManager(inner, liveContainer, {
      now: () => 1000,
      snapshotStore: freshStore(),
    })
  })

  it('freezeEntered freezes the running block as entered with no exit code', () => {
    const rec = manager.startBlock('ssh pi@192.0.2.93', '~', 0)
    const entered = manager.freezeEntered(3)
    expect(entered).not.toBeNull()
    expect(entered!.id).toBe(rec.id)
    expect(entered!.status).toBe('entered')
    expect(entered!.exitCode).toBeNull()
    expect(manager.runningBlock).toBeNull()
    expect(manager.cmdStartTime).toBeNull()
    // The frozen block paints neither success nor failure.
    expect(entered!.el.dataset.outcome).toBeUndefined()
    expect(entered!.el.querySelector('.ui-spinner')).toBeNull()
    expect(entered!.el.classList.contains('cmd-block-entered')).toBe(true)
    // The running block element was replaced in the DOM.
    expect(inner.querySelectorAll('.cmd-block-running').length).toBe(0)
    expect(inner.querySelectorAll('.cmd-block-entered').length).toBe(1)
  })

  it('freezeEntered returns null when no block is running', () => {
    expect(manager.freezeEntered(0)).toBeNull()
  })

  it('after freezeEntered the next startBlock creates a new running block and leaves the entered one untouched', () => {
    manager.startBlock('ssh pi@192.0.2.93', '~', 0)
    const entered = manager.freezeEntered(3)
    expect(manager.runningBlock).toBeNull()

    const remote = manager.startBlock('pwd', '~', 5)
    expect(manager.runningBlock).toBe(remote)
    expect(remote.status).toBe('running')
    expect(entered!.status).toBe('entered') // not finalised by the new block
    expect(entered!.exitCode).toBeNull()
    expect(manager.blocks.length).toBe(2)
    expect(inner.querySelectorAll('.cmd-block-running').length).toBe(1)
    expect(inner.querySelectorAll('.cmd-block-entered').length).toBe(1)
  })

  it('a normal D freeze after an entered block still renders success/failure from the real code', () => {
    manager.startBlock('ssh pi@192.0.2.93', '~', 0)
    manager.freezeEntered(3)
    manager.startBlock('pwd', '~', 5)
    const done = closeRunningBlock(manager)
    expect(done!.status).toBe('success')
    expect(done!.exitCode).toBe(0)
    expect(done!.el.dataset.outcome).toBe('success')
    expect(manager.blocks[0].status).toBe('entered') // still untouched
  })
})

describe('BlockManager attempt projections (ADR-0024 §5, §7 — bead nocx-u7uh.7)', () => {
  let manager: BlockManager
  let inner: HTMLElement
  let liveContainer: HTMLElement

  beforeEach(() => {
    _resetThemeState()
    inner = document.createElement('div')
    liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    document.body.appendChild(inner)
    manager = new BlockManager(inner, liveContainer, {
      now: () => 1000,
      snapshotStore: freshStore(),
    })
  })

  const domain = mintDomain({
    lane: 'l',
    lifecycle: 'prompt_ready',
    domain: 'd1',
    epoch: 1,
  }) as IntegrationDomain
  const FENCE = 'a'.repeat(64)
  const attempt = (over: Partial<ExecutionAttempt> = {}): ExecutionAttempt => ({
    id: 'att-1',
    domain,
    state: 'completed',
    exitCode: 0,
    fence: FENCE,
    ...over,
  })

  const screenAnchor = (
    row: number,
    screenRevision: number,
    bufferKind: 'normal' | 'alternate' = 'normal',
    bufferInstance = '1',
    cols = 80,
    rows = 24,
  ) => ({ row, screenRevision, bufferKind, bufferInstance, cols, rows })

  it('uses the backend elapsed duration when UTC timestamps step backwards during a command', () => {
    const rec = manager.startBlock('sleep 2', '~', 0)
    manager.bindAttempt('att-1')
    manager.blockClosed('att-1')
    manager.freezeFromAttempt(
      attempt({
        startedAt: '2026-11-11T16:30:47.360Z',
        completedAt: '2026-11-11T16:30:49.286Z',
        durationMs: 2024,
      }),
      0,
    )
    expect(rec.durationMs).toBe(2024)
    expect(rec.el.querySelector('[title="2024ms"]')).not.toBeNull()
  })

  it('reclaims an alternate-seated header before a deferred visual freeze', () => {
    const rec = manager.startBlock('make', '~', 3)
    manager.bindAttempt('att-1')
    const header = rec.el.querySelector<HTMLElement>('.cmd-header')!
    inner.prepend(header)
    expect(manager.freezeFromAttempt(attempt(), 8)).toBeNull()
    expect(header.isConnected).toBe(true)
    manager.blockClosed('att-1')
    expect(header.isConnected).toBe(false)
    expect(inner.querySelectorAll('.cmd-header')).toHaveLength(1)
    expect(rec.el.querySelector('.cmd-header')?.hasAttribute('data-variant')).toBe(false)
  })

  it('removes an alternate-seated header when scrollback is cleared', () => {
    const rec = manager.startBlock('make', '~', 3)
    const header = rec.el.querySelector<HTMLElement>('.cmd-header')!
    inner.prepend(header)
    manager.clearAll()
    expect(header.isConnected).toBe(false)
  })

  it('bindAttempt ties the running block to the attempt; freezeFromAttempt freezes it with the authenticated status', () => {
    const start = screenAnchor(3, 1)
    const rec = manager.startBlock('make', '~', 3, 'shell', start)
    manager.bindAttempt('att-1')
    expect(rec.attemptId).toBe('att-1')
    expect(rec.el.dataset.entryId).toBe('att-1')
    expect(rec.el.dataset.blockId).toBeUndefined()
    expect(rec.el.getAttribute('data-entry-id')).toBe('att-1')
    expect(manager.blockForAttempt('att-1')).toBe(rec)

    // The backend's block.closed landed before the completion: the block
    // closes the moment the completion arrives.
    manager.blockClosed('att-1', screenAnchor(11, 2))
    const frozen = manager.freezeFromAttempt(attempt({ exitCode: 0 }), 8)
    expect(frozen).not.toBeNull()
    expect(frozen!.status).toBe('success')
    expect(frozen!.endLine).toBe(11)
    expect(frozen!.exitCode).toBe(0)
    expect(frozen!.attemptId).toBe('att-1')
    expect(manager.runningBlock).toBeNull()
    expect(manager.blockForAttempt('att-1')).toBe(frozen)
    expect(frozen!.el.dataset.entryId).toBe('att-1')
    expect(frozen!.el.dataset.blockId).toBeUndefined()
  })

  it('uses the accepted close-frame row when block.closed follows completion', () => {
    const rec = manager.startBlock('make', '~', 3, 'shell', screenAnchor(3, 1))
    manager.bindAttempt('att-1')
    expect(manager.freezeFromAttempt(attempt(), 8)).toBeNull()

    // The output can advance between the authenticated completion and the
    // backend's accepted block.closed notification. The close event's frame
    // row, not the earlier lifecycle cursor, owns the final boundary.
    manager.blockClosed('att-1', screenAnchor(23, 2))
    expect(rec.endLine).toBe(23)
    expect(rec.status).toBe('success')
  })

  it('uses the completion fallback when block.closed has no screen anchor', () => {
    const rec = manager.startBlock('make', '~', 3, 'shell', screenAnchor(3, 1))
    manager.bindAttempt('att-1')
    expect(manager.freezeFromAttempt(attempt(), 8)).toBeNull()

    manager.blockClosed('att-1', null)

    expect(rec.endLine).toBe(8)
  })

  it('uses the completion fallback when close-anchor geometry differs', () => {
    const rec = manager.startBlock('make', '~', 3, 'shell', screenAnchor(3, 1))
    manager.bindAttempt('att-1')
    expect(manager.freezeFromAttempt(attempt(), 8)).toBeNull()

    manager.blockClosed('att-1', screenAnchor(20, 2, 'normal', '1', 100, 30))

    expect(rec.endLine).toBe(8)
  })

  it('rejects a close anchor older than the block start revision', () => {
    const rec = manager.startBlock('make', '~', 3, 'shell', screenAnchor(3, 5))
    manager.bindAttempt('att-1')
    expect(manager.freezeFromAttempt(attempt(), 8)).toBeNull()

    manager.blockClosed('att-1', screenAnchor(20, 4))

    expect(rec.endLine).toBe(8)
  })

  it('never compares row numbers across normal and alternate buffer identities', () => {
    const rec = manager.startBlock('make', '~', 3, 'shell', screenAnchor(3, 1, 'normal', '40'))
    manager.bindAttempt('att-1')
    expect(manager.freezeFromAttempt(attempt(), 8)).toBeNull()

    manager.blockClosed('att-1', screenAnchor(4, 2, 'alternate', '41'))

    expect(rec.endLine).toBe(8)
  })

  it('a block whose outcome nothing recorded says so, and says it once (nocx-2vb9y)', () => {
    // The freeze is unconditional and the record is not, so a finished
    // command can show its authenticated exit status and exist nowhere else —
    // no history row, no notification. Absence is not a signal: an ordinary
    // shell-originated line is unrecorded BY DESIGN and looks identical. This
    // is what makes the difference readable on the block the person is
    // looking at, rather than only in a log.
    const rec = manager.startBlock('make deploy', '~', 0)
    manager.bindAttempt('att-1')
    manager.blockClosed('att-1')
    const frozen = manager.freezeFromAttempt(attempt({ exitCode: 1 }), 8)
    expect(frozen).toBe(rec)
    expect(rec.el.dataset.recorded).toBeUndefined()

    manager.markUnrecorded('att-1')
    expect(rec.el.dataset.recorded).toBe('no')
    const chips = rec.el.querySelectorAll('.cmd-header-unrecorded')
    expect(chips).toHaveLength(1)
    expect(chips[0].textContent).toBe('not recorded')
    // It sits with the other header chips, left of the ⋮, like every chip.
    expect(chips[0].parentElement?.className).toContain('cmd-header-right')

    // Idempotent: the report can arrive again (a re-settle, a second pump)
    // and a second chip would read as a second command.
    manager.markUnrecorded('att-1')
    expect(rec.el.querySelectorAll('.cmd-header-unrecorded')).toHaveLength(1)
  })

  it('marking an attempt no block is bound to changes nothing', () => {
    const rec = manager.startBlock('make', '~', 0)
    manager.markUnrecorded('att-nobody')
    expect(rec.el.dataset.recorded).toBeUndefined()
    expect(rec.el.querySelectorAll('.cmd-header-unrecorded')).toHaveLength(0)
  })

  it('a stop request turns a nonzero exit into cancelled, never failure (nocx-9bpeq.19)', () => {
    // The backend's own completion fact states only exitCode (contracts/
    // lifecycle.changed.schema.json's `attempt`), never a cause — SIGINT's
    // 130 reads exactly like a program's own failure otherwise.
    // `stopRequested` is set by terminal-content.ts's `signalActiveCommand`
    // at the moment of the gesture; this test sets it directly to isolate
    // freezeFromAttempt's OWN derivation from that wiring.
    const rec = manager.startBlock('sleep 30', '~', 0)
    manager.bindAttempt('att-1')
    rec.stopRequested = true
    manager.blockClosed('att-1')
    const frozen = manager.freezeFromAttempt(attempt({ exitCode: 130 }), 8)
    expect(frozen).not.toBeNull()
    expect(frozen!.status).toBe('cancelled')
    expect(frozen!.exitCode).toBe(130)
    expect(frozen!.el.dataset.outcome).not.toBe('failure')
    expect(frozen!.el.dataset.outcome).toBe('cancelled')
    expect(
      frozen!.el.querySelector(
        ':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])',
      )?.textContent,
    ).toBe('Stopped')
  })

  it('the SAME nonzero exit reads as failure when no stop was requested — the pairing case (nocx-9bpeq.19)', () => {
    const rec = manager.startBlock('sleep 30', '~', 0)
    manager.bindAttempt('att-1')
    expect(rec.stopRequested).toBe(false)
    manager.blockClosed('att-1')
    const frozen = manager.freezeFromAttempt(attempt({ exitCode: 130 }), 8)
    expect(frozen).not.toBeNull()
    expect(frozen!.status).toBe('failure')
    expect(frozen!.el.dataset.outcome).toBe('failure')
    expect(
      frozen!.el.querySelector(
        ':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])',
      )?.textContent,
    ).toBe('Exit 130')
  })

  it('freezeFromAttempt refuses a non-completed attempt — an open attempt cannot freeze a block', () => {
    manager.startBlock('make', '~', 0)
    manager.bindAttempt('att-1')
    expect(manager.freezeFromAttempt(attempt({ state: 'open' }), 8)).toBeNull()
    expect(manager.runningBlock?.status).toBe('running')
  })

  it('freezeFromAttempt refuses when the running block is bound to a different attempt', () => {
    manager.startBlock('make', '~', 0)
    manager.bindAttempt('att-1')
    expect(manager.freezeFromAttempt(attempt({ id: 'att-other' }), 8)).toBeNull()
    expect(manager.runningBlock?.status).toBe('running')
  })

  it('abandonAttempt freezes the bound block as unknown — never successful, no exit code', () => {
    const rec = manager.startBlock('sleep 100', '~', 0)
    manager.bindAttempt('att-1')
    manager.blockClosed('att-1')
    const frozen = manager.abandonAttempt(attempt({ state: 'unknown' }), 6)
    expect(frozen).not.toBeNull()
    expect(frozen!.status).toBe('unknown')
    expect(frozen!.exitCode).toBeNull()
    expect(frozen!.el.dataset.outcome).toBeUndefined()
    expect(manager.runningBlock).toBeNull()
    expect(rec.attemptId).toBe('att-1')
  })

  it('abandonAttempt leaves an armed Stop unread — a command that never started cannot be labelled', () => {
    // nocx-zas0d: a Stop accepted before the shell began the line keeps
    // `stopRequested`, because the backend took the request and the completion
    // it causes is SIGINT's 130 (terminal-content.test.ts's held case). This
    // is the other end of that decision. When the attempt closes WITHOUT ever
    // starting, the block freezes as `unknown`, draws no terminal chip at all
    // and never reads the flag — so an armed Stop cannot turn a command that
    // never ran into a "Stopped".
    const rec = manager.startBlock('sleep 100', '~', 0)
    manager.bindAttempt('att-1')
    rec.stopRequested = true
    manager.blockClosed('att-1')
    const frozen = manager.abandonAttempt(attempt({ state: 'unknown' }), 6)
    expect(frozen).not.toBeNull()
    expect(frozen!.status).toBe('unknown')
    expect(frozen!.el.dataset.outcome).toBeUndefined()
  })

  it('abandonAttempt refuses a completed attempt and a foreign binding', () => {
    manager.startBlock('make', '~', 0)
    manager.bindAttempt('att-1')
    expect(manager.abandonAttempt(attempt(), 6)).toBeNull()
    expect(manager.abandonAttempt(attempt({ id: 'att-other', state: 'unknown' }), 6)).toBeNull()
    expect(manager.runningBlock?.status).toBe('running')
  })

  it('clearAll drops the attempt binding', () => {
    manager.startBlock('make', '~', 0)
    manager.bindAttempt('att-1')
    manager.clearAll()
    expect(manager.blockForAttempt('att-1')).toBeNull()
  })
})

describe("the block's close: the completion and the backend's block.closed (nocx-2v80t.3.27)", () => {
  let manager: BlockManager
  let inner: HTMLElement
  let liveContainer: HTMLElement

  beforeEach(() => {
    _resetThemeState()
    inner = document.createElement('div')
    liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    document.body.appendChild(inner)
    manager = new BlockManager(inner, liveContainer, {
      now: () => 1000,
      snapshotStore: freshStore(),
      // The real composition root always hands these in (terminal-content's
      // `runningActions`), and a block's running dress is what ALX-2804 is
      // about: without them the fixture's running block never carries the
      // `Interrupt`/`Stop` controls a person's dead click landed on.
      runningActions: {
        stop: vi.fn(),
        interrupt: vi.fn(),
        isActive: (el) => manager.runningBlock?.el === el,
      },
    })
  })

  const domain = mintDomain({
    lane: 'l',
    lifecycle: 'prompt_ready',
    domain: 'd1',
    epoch: 1,
  }) as IntegrationDomain
  const attempt = (over: Partial<ExecutionAttempt> = {}): ExecutionAttempt => ({
    id: 'att-1',
    domain,
    state: 'completed',
    exitCode: 0,
    fence: 'a'.repeat(64),
    ...over,
  })
  const closedOnScreen = (id: string) =>
    !manager.blockForAttempt(id)!.el.classList.contains('cmd-block-running')
  /** What a header PRESENTS. `[hidden]` is `display: none` (base.css), so a
   *  hidden signal is one the person can neither see nor use — a parked
   *  block keeps the node and drops the claim (ALX-2804). */
  const presented = (node: Element | null): boolean => node !== null && !node.hasAttribute('hidden')

  it('a block whose completion landed stops presenting as running while its block.closed is missing (ALX-2804)', () => {
    // The far shell of an ssh zsh session returned its prompt and the
    // authenticated completion landed, but the backend's block.closed for
    // that entry never came. The block must not go on claiming that the
    // command is still executing: the running slot is already free, so the
    // spinner and the `Interrupt`/`Stop` controls are a claim nobody can act
    // on — the manager answers only for the block that owns the slot, so
    // every click was dropped in silence.
    const rec = manager.startBlock('for d in a b; do echo $d; done', '~', 0)
    manager.bindAttempt('att-1')
    expect(rec.el.querySelector('.ui-spinner')).not.toBeNull()
    expect(rec.el.querySelector('[data-control="stop"]')).not.toBeNull()

    expect(manager.freezeFromAttempt(attempt(), 4)).toBeNull()
    expect(manager.runningBlock).toBeNull()

    // The one owner of a settled header drew the outcome — no spinner, no
    // in-progress word, none of the running signal controls — and KEPT the
    // fixed one-line running frame, which is what the pane's terminal fit is
    // reserved against while the live region is still this block's body.
    expect(rec.el.querySelector('.ui-spinner')).toBeNull()
    expect(rec.el.querySelector('[data-control="stop"]')).toBeNull()
    expect(rec.el.querySelector('[data-control="interrupt"]')).toBeNull()
    const header = rec.el.querySelector<HTMLElement>(':scope > .cmd-header')!
    expect(header.dataset.variant).toBe('running')
    const right = header.querySelector<HTMLElement>(':scope > .cmd-header-right')!
    expect(right.textContent).not.toContain('Running')
    // The outcome the completion carried, drawn by the one owner of a
    // settled header (a successful command shows the check, not a word).
    expect(rec.el.dataset.outcome).toBe('success')
    expect(right.querySelector('.ui-command-block-frame__success')).not.toBeNull()
    // The block itself still waits for its seal — the boundary is the
    // backend's — and closes on block.closed as before, into the two-line
    // settled frame the visual freeze holds the reader through.
    expect(rec.el.classList.contains('cmd-block-running')).toBe(true)
    manager.blockClosed('att-1')
    expect(rec.el.classList.contains('cmd-block-running')).toBe(false)
    expect(
      rec.el.querySelector<HTMLElement>(':scope > .cmd-header')!.dataset.variant,
    ).toBeUndefined()
  })

  it('keeps the specific Stop refusal through parking and lifecycle replay until a retry lands', () => {
    const rec = manager.startBlock('sleep 30', '~', 0)
    manager.bindAttempt('att-1')
    manager.setStopDelivery('att-1', 'undelivered', 'Cannot identify the target')
    manager.parkBlock('att-1')
    manager.setStopDelivery('att-1', 'undelivered')
    manager.unparkBlock('att-1')
    const right = rec.el.querySelector('.cmd-header-right')!
    const failure = right.querySelector<HTMLElement>('.ui-meta[data-tone="danger"]')!
    expect(presented(failure)).toBe(true)
    expect(failure.textContent).toBe('Stop failed')
    expect(failure.title).toBe('Cannot identify the target')
    manager.setStopDelivery('att-1', 'delivered')
    expect(right.textContent).toContain('Running')
    expect(right.textContent).not.toContain('Stop failed')
    expect(right.querySelector('[title="Cannot identify the target"]')).toBeNull()
  })

  it('a block whose editor came back without a completion stops claiming to run, and says it has no result (ALX-2804)', () => {
    // `prompt_ready -> running(att-1, open) -> prompt_ready`, with no
    // completion and no block.closed. The kernel keeps the attempt open so a
    // delayed start can still attach to it, and this is the state a remote
    // zsh leaves behind when its completion never arrives. Neither claim the
    // running header makes is true here: the command is not known to be
    // executing, and it is not known to have finished.
    const rec = manager.startBlock('for d in a b; do echo $d; done', '~', 0)
    manager.bindAttempt('att-1')
    const header = rec.el.querySelector<HTMLElement>(':scope > .cmd-header')!
    const right = header.querySelector<HTMLElement>(':scope > .cmd-header-right')!
    expect(presented(rec.el.querySelector('.ui-spinner'))).toBe(true)
    // The keyboard is on Stop — the guarantee the parked dress must keep.
    const stop = rec.el.querySelector<HTMLElement>('[data-control="stop"]')!
    stop.focus()
    expect(document.activeElement).toBe(stop)

    manager.parkBlock('att-1')

    // The attempt is still the authority, so its status must not move — and
    // nothing may claim an outcome the backend never reported.
    expect(rec.status).toBe('running')
    expect(rec.exitCode).toBeNull()
    expect(rec.durationMs).toBeNull()
    expect(rec.el.dataset.outcome).toBeUndefined()
    // The claim leaves: spinner, word, and the controls that can only answer
    // for the block that owns the running slot. The nodes stay — a control
    // the keyboard is standing on is the same one on the way back — and are
    // hidden, which base.css makes `display: none`.
    expect(presented(rec.el.querySelector('.ui-spinner'))).toBe(false)
    expect(presented(rec.el.querySelector('[data-control="stop"]'))).toBe(false)
    expect(presented(rec.el.querySelector('[data-control="interrupt"]'))).toBe(false)
    expect(presented(right.querySelector('.ui-meta[data-tone="accent"]'))).toBe(false)
    // And the silence is spoken: no result, in the header's own muted
    // register, not as a success (a settled success says nothing at all).
    const chip = right.querySelector('.cmd-header-no-result')
    expect(chip?.textContent).toBe('no result')
    expect(presented(chip)).toBe(true)
    // The FRAME stays — the pane's terminal fit is reserved against this
    // 32px one-line header while the live region is still this block's body
    // (ADR-3kqrem7v) — and so does the boundary the seal owns.
    expect(header.dataset.variant).toBe('running')
    expect(rec.el.classList.contains('cmd-block-running')).toBe(true)

    // The delayed start: the same block, never a second one — and the
    // keyboard the person left on Stop comes back with it. A browser blurs a
    // control it hides, so the node the dress kept is re-focused: having the
    // command run again must not revoke the person's choice.
    ;(document.activeElement as HTMLElement | null)?.blur()
    expect(document.activeElement).not.toBe(stop)
    manager.unparkBlock('att-1')
    expect(document.activeElement).toBe(stop)
    expect(manager.blocks).toHaveLength(1)
    expect(manager.runningBlock).toBe(rec)
    expect(presented(rec.el.querySelector('.ui-spinner'))).toBe(true)
    expect(presented(right.querySelector('.ui-meta[data-tone="accent"]'))).toBe(true)
    expect(right.querySelector('.cmd-header-no-result')).toBeNull()
    expect(presented(rec.el.querySelector('[data-control="stop"]'))).toBe(true)
    expect(presented(rec.el.querySelector('[data-control="interrupt"]'))).toBe(true)
  })

  it('a parked block keeps no figure of its own, and its delayed start resumes the one ticker (ALX-2804)', () => {
    // The duration and its separator belong to the ticker, not to the parked
    // node set: parked and unparked must leave exactly one figure, measured
    // from the original start, or the header would show two.
    vi.useFakeTimers()
    let clock = 1000
    const host = document.createElement('div')
    const live = document.createElement('div')
    host.appendChild(live)
    document.body.appendChild(host)
    // `isActive` answers for the block that owns the slot, so the fixture's
    // callback needs the manager it is being built for.
    const seated: { current: BlockManager | null } = { current: null }
    const local = new BlockManager(host, live, {
      now: () => clock,
      snapshotStore: freshStore(),
      runningActions: {
        stop: vi.fn(),
        interrupt: vi.fn(),
        isActive: (el): boolean => seated.current?.runningBlock?.el === el,
      },
    })
    seated.current = local
    try {
      const rec = local.startBlock('brew install sing-box', '~', 0)
      local.bindAttempt('att-1')
      clock = 4600
      vi.advanceTimersByTime(200)
      const right = rec.el.querySelector<HTMLElement>(':scope > .cmd-header > .cmd-header-right')!
      expect(right.querySelectorAll('.ui-meta[data-column="duration"]')).toHaveLength(1)
      expect(right.textContent).toContain('3.6s')

      local.parkBlock('att-1')
      expect(right.querySelectorAll('.ui-meta[data-column="duration"]')).toHaveLength(0)
      expect(right.querySelectorAll('.ui-meta__sep')).toHaveLength(0)

      clock = 9000
      local.unparkBlock('att-1')
      vi.advanceTimersByTime(200)
      expect(right.querySelectorAll('.ui-meta[data-column="duration"]')).toHaveLength(1)
      expect(right.querySelectorAll('.ui-meta__sep')).toHaveLength(1)
      // Still the command's own start, not the moment it was unparked.
      expect(right.textContent).toContain('8.0s')
    } finally {
      local.dispose()
      host.remove()
      vi.useRealTimers()
    }
  })

  it('a parked block that later settles never gets its running signals back (ALX-2804)', () => {
    const rec = manager.startBlock('make', '~', 0)
    manager.bindAttempt('att-1')
    manager.parkBlock('att-1')
    expect(manager.freezeFromAttempt(attempt(), 1)).toBeNull()
    expect(rec.status).toBe('success')
    expect(rec.el.querySelector('.cmd-header-no-result')).toBeNull()
    // A running fact for the settled attempt is refused by the kernel; the
    // block's own bookkeeping drops it too, so the controls cannot return.
    manager.unparkBlock('att-1')
    expect(rec.el.querySelector('[data-control="stop"]')).toBeNull()
    expect(rec.el.querySelector('.ui-spinner')).toBeNull()
  })

  it('a block displaced by the next start loses the controls that can never act again (ALX-2804)', () => {
    // The attempt stays the authority — its own fact still decides how the
    // command ended, so the record stays `running` here (ADR-0024 §5, the
    // two tests that hold it) — but `Interrupt`/`Stop` answer through
    // `isActive`, which from this moment can only say "not this block".
    // Leaving them drew a button whose click was dropped in silence.
    const first = manager.startBlock('make', '~', 0)
    manager.bindAttempt('att-1')
    const second = manager.startBlock('make test', '~', 2)
    manager.bindAttempt('att-2')

    expect(manager.runningBlock).toBe(second)
    expect(first.status).toBe('running')
    // The displaced block is PARKED, not settled: it keeps the command, its
    // rows and the status only its own fact may settle, and loses the claim
    // — spinner, word and controls, not just the two buttons (ALX-2804).
    expect(presented(first.el.querySelector('[data-control="stop"]'))).toBe(false)
    expect(presented(first.el.querySelector('[data-control="interrupt"]'))).toBe(false)
    expect(presented(first.el.querySelector('.ui-spinner'))).toBe(false)
    expect(presented(first.el.querySelector('.cmd-header .ui-meta[data-tone="accent"]'))).toBe(
      false,
    )
    expect(presented(first.el.querySelector('.cmd-header-no-result'))).toBe(true)
    // The block that owns the slot keeps both.
    expect(second.el.querySelector('[data-control="stop"]')).not.toBeNull()
    expect(second.el.querySelector('[data-control="interrupt"]')).not.toBeNull()
  })

  it('the status lands on the completion, and the block closes on screen only on block.closed', () => {
    manager.startBlock('slow', '~', 0)
    manager.bindAttempt('att-1')

    // The completion: the LOGICAL freeze lands now — status, exit code, the
    // running slot freed. The deferred return tells the caller the close is
    // still to come.
    expect(manager.freezeFromAttempt(attempt(), 1)).toBeNull()
    expect(manager.runningBlock).toBeNull()
    const block = manager.blockForAttempt('att-1')!
    expect(block.status).toBe('success')
    expect(block.exitCode).toBe(0)
    expect(closedOnScreen('att-1')).toBe(false)

    manager.blockClosed('att-1')
    expect(closedOnScreen('att-1')).toBe(true)
    // The body is the backend's rows, painted when they are read — never
    // the terminal buffer.
    expect(blockOutputText(manager.blockForAttempt('att-1')!.el)).toBe('')
  })

  it('a block.closed before the completion does not end the command; the completion closes it at once', () => {
    manager.startBlock('cmd', '~', 0)
    manager.bindAttempt('att-1')
    manager.blockClosed('att-1')
    // Rows whole is not the command done: nothing but the completion says
    // how it ended.
    expect(manager.runningBlock?.status).toBe('running')

    const frozen = manager.freezeFromAttempt(attempt(), 4)
    expect(frozen).not.toBeNull()
    expect(closedOnScreen('att-1')).toBe(true)
  })

  it('keeps the leading marker across freezes and moves it when the leading block is cleared', () => {
    const first = manager.startBlock('first', '~', 0)
    manager.bindAttempt('first')
    expect(first.el.dataset.firstEntry).toBe('true')
    manager.blockClosed('first')
    manager.freezeFromAttempt(attempt({ id: 'first' }), 0)
    expect(first.el.dataset.firstEntry).toBe('true')

    const second = manager.startBlock('second', '~', 0)
    manager.bindAttempt('second')
    expect(second.el.dataset.firstEntry).toBeUndefined()
    manager.applyClearBoundary('second')
    expect(first.el.dataset.firstEntry).toBeUndefined()
    expect(second.el.dataset.firstEntry).toBe('true')
    manager.clearAll()
    expect(second.el.dataset.firstEntry).toBeUndefined()
    expect(manager.startBlock('third', '~', 0).el.dataset.firstEntry).toBe('true')
    manager.dispose()
  })

  it('a pasted burst keeps every early close until its authenticated completion', () => {
    vi.useFakeTimers()
    try {
      const ids = Array.from({ length: 501 }, (_, i) => `burst-${i}`)
      manager.startBlock(ids[0], '~', 0)
      manager.bindAttempt(ids[0])
      for (const id of ids) manager.blockClosed(id)
      expect(manager.freezeFromAttempt(attempt({ id: ids[0] }), 0)).not.toBeNull()
      expect(closedOnScreen(ids[0])).toBe(true)
      for (const id of ids.slice(1)) {
        manager.startBlock(id, '~', 0)
        manager.bindAttempt(id)
        manager.freezeFromAttempt(attempt({ id }), 0)
        expect(manager.runningBlock).toBeNull()
        expect(closedOnScreen(id), id).toBe(true)
      }
      expect(manager.blocks).toHaveLength(501)
      expect(vi.getTimerCount(), 'completed commands leave no duration ticker').toBe(0)
    } finally {
      manager.dispose()
      vi.useRealTimers()
    }
  })

  it('a block.closed for a block this pane does not hold, or one already closed, changes nothing', () => {
    manager.blockClosed('att-nobody')
    expect(manager.blocks).toHaveLength(0)

    manager.startBlock('cmd', '~', 0)
    manager.bindAttempt('att-1')
    manager.freezeFromAttempt(attempt(), 0)
    manager.blockClosed('att-1')
    const closedEl = manager.blockForAttempt('att-1')!.el
    manager.blockClosed('att-1')
    expect(manager.blockForAttempt('att-1')!.el).toBe(closedEl)
    expect(manager.blocks).toHaveLength(1)
  })

  it('no timer closes a block — however long the pane waits, only block.closed does', () => {
    vi.useFakeTimers()
    try {
      manager.startBlock('cmd', '~', 0)
      manager.bindAttempt('att-1')
      manager.freezeFromAttempt(attempt(), 0)
      vi.advanceTimersByTime(60_000)
      expect(closedOnScreen('att-1')).toBe(false)
      manager.blockClosed('att-1')
      expect(closedOnScreen('att-1')).toBe(true)
    } finally {
      vi.useRealTimers()
    }
  })

  it('two completed blocks each close on their own block.closed', () => {
    manager.startBlock('first', '~', 0)
    manager.bindAttempt('att-1')
    expect(manager.freezeFromAttempt(attempt({ id: 'att-1' }), 0)).toBeNull()
    manager.startBlock('second', '~', 3)
    manager.bindAttempt('att-2')
    expect(manager.freezeFromAttempt(attempt({ id: 'att-2', fence: 'b'.repeat(64) }), 3)).toBeNull()

    manager.blockClosed('att-2')
    expect(closedOnScreen('att-2')).toBe(true)
    expect(closedOnScreen('att-1')).toBe(false)
    manager.blockClosed('att-1')
    expect(closedOnScreen('att-1')).toBe(true)
  })

  it('a completion that carries no fence waits for block.closed like any other (nocx-2v80t.3.30)', () => {
    // Both kernels refuse a completion without its fence; an interval the
    // helper settles without SIGHTING it still ends in block.closed
    // (nocx-2v80t.3.29). There is no exception for the pane to take.
    manager.startBlock('cmd', '~', 0)
    manager.bindAttempt('att-1')
    expect(manager.freezeFromAttempt(attempt({ fence: undefined }), 0)).toBeNull()
    expect(manager.blockForAttempt('att-1')!.status).toBe('success')
    expect(closedOnScreen('att-1')).toBe(false)
    manager.blockClosed('att-1')
    expect(closedOnScreen('att-1')).toBe(true)
  })

  // ── every other end the backend knows about (nocx-2v80t.3.30) ──────────

  it('an environment entry frees the running slot now, and the block closes on screen only on block.closed', () => {
    manager.startBlock('ssh host', '~', 0)
    manager.bindAttempt('att-ssh')
    expect(manager.freezeEntered(3)).toBeNull()
    expect(manager.runningBlock).toBeNull()
    expect(manager.blockForAttempt('att-ssh')!.status).toBe('entered')
    expect(closedOnScreen('att-ssh')).toBe(false)

    manager.blockClosed('att-ssh')
    expect(closedOnScreen('att-ssh')).toBe(true)
  })

  it('an entered block is labelled where it ran, not where the pane stands by its block.closed', () => {
    manager.startBlock('ssh far', '~', 0)
    manager.bindAttempt('att-ssh')
    manager.freezeEntered(3)
    // The far session begins before the local block's close arrives.
    manager.setLocation('dev@far-host')
    manager.blockClosed('att-ssh')
    const header = manager.blockForAttempt('att-ssh')!.el.querySelector('.cmd-header')!
    expect(header.textContent).not.toContain('far-host')
  })

  it('an environment entry whose block.closed came first closes at once', () => {
    manager.startBlock('ssh host', '~', 0)
    manager.bindAttempt('att-ssh')
    manager.blockClosed('att-ssh')
    expect(manager.freezeEntered(3)).not.toBeNull()
    expect(closedOnScreen('att-ssh')).toBe(true)
  })

  it('an attempt gone unknown is never successful at once, and closes on screen only on block.closed', () => {
    manager.startBlock('sleep 100', '~', 0)
    manager.bindAttempt('att-1')
    expect(manager.abandonAttempt(attempt({ state: 'unknown' }), 6)).toBeNull()
    expect(manager.runningBlock).toBeNull()
    expect(manager.blockForAttempt('att-1')!.status).toBe('unknown')
    expect(closedOnScreen('att-1')).toBe(false)

    manager.blockClosed('att-1')
    expect(closedOnScreen('att-1')).toBe(true)
  })

  it('an attempt the pane abandons because it let its session go closes at once — nobody is left to say block.closed', () => {
    manager.startBlock('sleep 100', '~', 0)
    manager.bindAttempt('att-1')
    const frozen = manager.abandonAttempt(attempt({ state: 'unknown' }), 6, true)
    expect(frozen).not.toBeNull()
    expect(closedOnScreen('att-1')).toBe(true)
  })

  it('a block never bound to an attempt closes at once — the backend has no entry to name it by', () => {
    manager.startBlock('exit', '~', 0)
    const frozen = manager.abandonUnbound(2)
    expect(frozen).not.toBeNull()
    expect(frozen!.el.classList.contains('cmd-block-running')).toBe(false)
  })

  it('a session let go settles every block still waiting for its block.closed', () => {
    manager.startBlock('cmd', '~', 0)
    manager.bindAttempt('att-1')
    manager.freezeFromAttempt(attempt(), 0)
    expect(closedOnScreen('att-1')).toBe(false)
    manager.settleWithoutBackend()
    expect(closedOnScreen('att-1')).toBe(true)
  })

  it('onDeferredFreeze fires when block.closed closes a block whose completion was waiting', () => {
    const onDeferredFreeze = vi.fn()
    manager = new BlockManager(inner, liveContainer, {
      now: () => 1000,
      snapshotStore: freshStore(),
      onDeferredFreeze,
    })
    manager.startBlock('cmd', '~', 0)
    manager.bindAttempt('att-1')
    manager.freezeFromAttempt(attempt(), 0)
    expect(onDeferredFreeze).not.toHaveBeenCalled()
    manager.blockClosed('att-1')
    expect(onDeferredFreeze).toHaveBeenCalledTimes(1)
  })

  it('clearAll drops a block awaiting its close — a later block.closed closes nothing', () => {
    manager.startBlock('cmd', '~', 0)
    manager.bindAttempt('att-1')
    manager.freezeFromAttempt(attempt(), 0)
    manager.clearAll()
    manager.blockClosed('att-1')
    expect(manager.blocks).toHaveLength(0)
    expect(manager.runningBlock).toBeNull()
  })
})

// ── Answer blocks (nocx-x8s2.2) ───────────────────────────────────────────

// ── Menu and clipboard helpers, shared by the copy tests in both
// describes below (nocx-v13pd). One block, one menu, one recorder.
/** Records what reached the clipboard, and answers with the list. */
function captureClipboard(): string[] {
  const copied: string[] = []
  Object.defineProperty(navigator, 'clipboard', {
    value: {
      writeText: vi.fn((t: string) => {
        copied.push(t)
        return Promise.resolve()
      }),
    },
    configurable: true,
  })
  return copied
}

/** Open one block's ⋮ menu and return it.
 *
 *  `[data-block-actions]` is the ⋮'s identity alone (nocx-9bpeq.12 round 6):
 *  the running Stop control carries a SEPARATE, shared attribute
 *  (`data-block-control`) for the block-selection/focus-bounce escape hatch
 *  instead, so this plain attribute selector is unique again. */
function openBlockMenu(blockEl: HTMLElement): HTMLElement {
  blockEl
    .querySelector<HTMLElement>('[data-block-actions]')!
    .dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
  return document.body.querySelector<HTMLElement>('[data-testid="block-actions-menu"]')!
}

/** Open the menu and click the item with this label. */
function clickMenuItem(blockEl: HTMLElement, label: string): void {
  Array.from(openBlockMenu(blockEl).querySelectorAll<HTMLElement>('.ui-context-menu__item'))
    .find((b) => b.textContent === label)!
    .dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
}
function newManager(
  sessionName?: (id: string) => string | null,
  answerText?: (entryId: string) => Promise<string | null>,
  toolResult?: ToolResultSource,
  inspectStep?: (step: StepInspection) => void,
) {
  const inner = document.createElement('div')
  // Attached to the document, like the real scrollback: the settings
  // applier that opens the thinking notes already on screen walks the
  // document, and a detached tree is not on screen.
  document.body.appendChild(inner)
  const liveContainer = document.createElement('div')
  // The manager inserts blocks BEFORE the live container, so the
  // container must already be a child (the mount path attaches both).
  inner.appendChild(liveContainer)
  const manager = new BlockManager(inner, liveContainer, {
    snapshotStore: freshStore(),
    sessionName,
    answerText,
    toolResult,
    inspectStep,
  })
  return { inner, liveContainer, manager }
}

describe('BlockManager.addAnswerBlock', () => {
  // ── the turn's children, in order (ADR-0040, nocx-s92so) ────────────

  /** Everything a reader meets inside a turn, in DOM order, each as
   *  "kind:text" — the ORDER is the property these tests are about, so
   *  nothing is queried by class in isolation.
   *
   *  A turn's children are BLOCKS now, and a run of prose is one of them, so
   *  this flattens a `text` block into the rows it holds: what a person meets
   *  is a row of prose, not the box around it. */
  function flowOf(h: { el: HTMLElement }): string[] {
    const out: string[] = []
    const piece = (c: Element): void => {
      if (c.classList.contains('ui-disclosure')) {
        out.push(`thinking:${c.querySelector('.ui-disclosure__body')?.textContent ?? ''}`)
        return
      }
      if (c.classList.contains('term-line')) {
        out.push(`text:${c.textContent ?? ''}`)
        return
      }
      out.push(c.className)
    }
    const box = h.el.querySelector(':scope > .cmd-children')
    for (const child of Array.from(box?.children ?? [])) {
      const el = child as HTMLElement
      if (!el.classList.contains('cmd-block')) {
        // The working stand-in (cmd-answer-typing) is chrome, not content:
        // it stands in for the next output until that output lands, so it
        // is not a piece of the flow. Its presence and absence are the
        // dedicated tests' business (nocx-vnirv.1).
        if (el.classList.contains('cmd-answer-typing')) continue
        piece(el)
        continue
      }
      const kind = el.dataset.blockKind ?? 'command'
      const header = el.querySelector(':scope > .cmd-header .cmd-header-text')?.textContent ?? ''
      if (kind === 'tool') {
        out.push(`call:${header}`)
        continue
      }
      if (kind !== 'text') {
        out.push(`${kind}:${header}`)
        continue
      }
      for (const row of Array.from(el.querySelector('[data-answer-body]')?.children ?? [])) {
        piece(row)
      }
    }
    return out
  }

  it('draws a tool call WHERE IT ARRIVED, before the text written from it', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('what went wrong?', '/')
    h.append('let me look')
    h.toolCall({
      callId: 'call_1',
      tool: 'files.read',
      args: { path: '/repo/a.txt' },
      effect: 'observe',
      resource: { kind: 'path', id: '/repo/a.txt' },
      opensBlock: false,
    })
    h.append('line 3 is wrong')
    // Not "a call appears somewhere in the block": the call sits BETWEEN
    // the prose that preceded it and the prose written from its result.
    // That is the defect this fixes — the run tool's block used to land
    // below a finished answer written from its output.
    expect(flowOf(h)).toEqual([
      'text:let me look',
      'call:Read file · /repo/a.txt',
      'text:line 3 is wrong',
    ])
  })

  it('names the session a call touched by the PANE\u2019s name, never the id (nocx-vnzek)', () => {
    // The tab strip's derivation reaches the call's block through the
    // manager. The id is on the wire and stays there: what a person reads is
    // the pane.
    const { manager } = newManager((id) => (id === 'sess-9bb9' ? 'home/dev' : null))
    const h = manager.addAnswerBlock('what is on my screen?', '/')
    h.toolCall({
      callId: 'call_1',
      tool: 'readScreen',
      args: { sessionId: 'sess-9bb9' },
      effect: 'observe',
      resource: { kind: 'session', id: 'sess-9bb9' },
      opensBlock: false,
    })
    expect(flowOf(h)).toEqual(['call:readScreen · home/dev'])
    expect(h.el.textContent).not.toContain('sess-9bb9')
  })

  it('draws a person\u2019s message in the seat they sent it, and the answer goes on below', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('what went wrong?', '/')
    h.append('let me look')
    h.steer('also check the second log')
    h.append('line 3 is wrong')
    // The message is between the prose written before it and the prose written
    // after: one turn, one block, and the position in the flow is the claim
    // about when the person spoke (ADR-anntnxdj decision 4).
    expect(flowOf(h)).toEqual(['text:let me look', 'ui-person-message', 'text:line 3 is wrong'])
    expect(h.el.querySelector('.ui-person-message__text')?.textContent).toBe(
      'also check the second log',
    )
    // The label says whose words these are, so the line cannot be read as the
    // answer's own.
    expect(h.el.querySelector('.ui-person-message__label')?.textContent).toBe('You')
  })

  it('restates a message as waiting when the turn drops what its agent had queued', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('what is in the log?', '/')
    h.append('let me look')
    const line = h.steer('check the second log')
    // Taken by the agent: the words are in this turn, unmarked.
    expect(line.root.dataset.state).toBe('steered')
    expect(line.root.querySelector('.ui-person-message__note')).toBeNull()
    // The cancel dropped it: the SAME line says so — one line, one truth — and
    // the run of prose above it is not disturbed.
    line.markQueued()
    expect(line.root.dataset.state).toBe('next_question')
    expect(line.root.querySelector('.ui-person-message__note')?.textContent).toBe(
      'asked when this answer ends',
    )
    expect(flowOf(h)).toEqual(['text:let me look', 'ui-person-message'])
  })

  it('renders one child per call id, however many times the backend announces it', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    // A call that opens NO block, so its own child is what a repeat
    // announcement could duplicate — a `run` call draws none at all
    // (ADR-0040), and this test is about the idempotence, not about which
    // tool it was.
    const call = {
      callId: 'call_1',
      tool: 'files.read',
      effect: 'observe' as const,
      opensBlock: false,
    }
    h.toolCall(call)
    // An approved egress resume puts the SAME call through the pipeline a
    // second time, so the same announcement arrives twice.
    h.toolCall(call)
    expect(flowOf(h)).toEqual(['call:Read file'])
  })

  it('renders distinct actions when the model reuses a call id', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    const first = {
      callId: 'call_1',
      actionEntryId: 'read-action',
      tool: 'files.read',
      effect: 'observe' as const,
      opensBlock: false,
    }
    const second = {
      ...first,
      actionEntryId: 'edit-action',
      tool: 'files.edit',
      effect: 'mutate-reversible' as const,
    }
    h.toolCall(first)
    h.toolCall(second)
    h.toolCall(second)
    expect(flowOf(h)).toEqual(['call:Read file', 'call:Edit file'])
  })

  it('renders two calls when BOTH lack an id — an empty key is not an identity', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    // A provider that omits the id is not malformed (w-call-id-order): the
    // dedupe must not merge two distinct calls into one because their empty
    // keys collide.
    h.toolCall({ callId: '', tool: 'files.read', effect: 'observe', opensBlock: false })
    h.toolCall({ callId: '', tool: 'files.read', effect: 'observe', opensBlock: false })
    expect(flowOf(h)).toEqual(['call:Read file', 'call:Read file'])
  })

  it('puts the thinking in its own note and never in the answer text', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.reasoning('the user asks about ')
    h.reasoning('the screen')
    h.append('it says hello')
    expect(flowOf(h)).toEqual(['thinking:the user asks about the screen', 'text:it says hello'])
    const rows = Array.from(h.el.querySelectorAll('.term-line')).map((r) => r.textContent)
    expect(rows).toEqual(['it says hello'])
  })

  // THE ROW SHOWS THE FIRST LINE, WHOLE (nocx-gqsk9). It used to be cut in JS
  // at 96 characters with no ellipsis, so a person read `showing liter` — the
  // middle of a word, with nothing saying anything was missing. The row is as
  // wide as the stylesheet makes it and the ellipsis is CSS's.
  it('leaves a long first line of thinking whole for CSS to cut', () => {
    const { manager } = newManager(undefined, undefined, undefined, () => {})
    const h = manager.addAnswerBlock('q', '/')
    const line = 'the model keeps reasoning along one very long line '.repeat(6)
    h.reasoning(line)
    expect(h.el.querySelector('.cmd-step-preview')?.textContent).toBe(line)
  })

  it('the thinking row is the model’s first line only, not the rest of the paragraph', () => {
    const { manager } = newManager(undefined, undefined, undefined, () => {})
    const h = manager.addAnswerBlock('q', '/')
    h.reasoning('first line\nsecond line\nthird')
    expect(h.el.querySelector('.cmd-step-preview')?.textContent).toBe('first line')
  })

  // THE TURN'S FAILURE COMES ABOVE ITS FOOTER (nocx-gqsk9; ADR-0040 orders the
  // children and only the footer moves). The token counts are a caption on the
  // run, so they are last; the reason is why the run stopped, so it is what
  // the caption closes.
  it('puts the failure above the usage footer, never glued below it', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.toolCall({
      callId: 'c1',
      tool: 'files.read',
      args: { path: '/repo/a.txt' },
      effect: 'observe',
      opensBlock: false,
    })
    h.close('failure', 'the model returned no text', undefined, {
      input: 104,
      output: 27,
      cacheRead: 0,
      cacheWrite: 0,
    })
    const children = Array.from(h.el.querySelector('.cmd-children')!.children).map(
      (el) => el.className,
    )
    expect(children).toEqual(['cmd-block', 'ui-block-notice', 'cmd-agent-usage'])
    expect(h.el.querySelector('.ui-block-notice__title')?.textContent).toBe('The turn failed')
    expect(h.el.querySelector('.ui-block-notice__icon svg')).not.toBeNull()
  })
  it('closes a short answer without an empty row before its reasoning note', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')

    h.append('short\n')
    h.reasoning('the model is thinking')
    h.close('success')

    expect(Array.from(h.el.querySelectorAll('.term-line')).map((row) => row.textContent)).toEqual([
      'short',
    ])
  })

  it('keeps each Thinking fragment beside the step that followed it', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.reasoning('\n  ')
    h.reasoning('\nloading ')
    h.reasoning('the file\n\n')
    h.toolCall({ callId: 'read', tool: 'files.read', effect: 'observe', opensBlock: false })
    h.reasoning('\nnew thought\n')
    h.reasoning('\nsecond paragraph\n\n')
    h.append('answer', 'prose')
    h.reasoning('\n \n')
    h.close('success')

    expect(flowOf(h)).toEqual([
      'thinking:loading the file',
      'call:Read file',
      'thinking:new thought\n\nsecond paragraph',
      'text:answer',
    ])
  })

  it('opens the thinking note when the person asked for it, and only then (nocx-y9e88)', () => {
    const { manager } = newManager()
    applyReasoningExpanded(false)
    const shut = manager.addAnswerBlock('q', '/')
    shut.reasoning('weighing the two options')
    expect(
      shut.el.querySelector<HTMLDetailsElement>('.ui-disclosure[data-kind="reasoning"]')?.open,
    ).toBe(false)

    applyReasoningExpanded(true)
    const open = manager.addAnswerBlock('q', '/')
    open.reasoning('weighing the two options')
    expect(
      open.el.querySelector<HTMLDetailsElement>('.ui-disclosure[data-kind="reasoning"]')?.open,
    ).toBe(true)

    // The one already on screen follows the change too — a setting the
    // surface contradicts is the defect.
    expect(
      shut.el.querySelector<HTMLDetailsElement>('.ui-disclosure[data-kind="reasoning"]')?.open,
    ).toBe(true)
    applyReasoningExpanded(false)
  })

  it('leaves no empty seat across an escalated decline and resumed prose', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('what is on disk?', '/repo')

    h.append('Давайте проверю, что на самом деле находится в системе:', 'text-before')
    // The declined proposal has no agent.runToolCall notification: the call
    // never happened. The resumed stream may still expose a fresh text piece
    // whose only first chunk is whitespace before the answer continues.
    h.append(' \t', 'text-resume')
    h.append('Проверю наличие файла напрямую:', 'text-after')
    h.close('success')

    expect(flowOf(h)).toEqual([
      'text:Давайте проверю, что на самом деле находится в системе:',
      'text:Проверю наличие файла напрямую:',
    ])
    expect(h.el.querySelectorAll('.cmd-block[data-block-kind="text"]')).toHaveLength(2)
  })

  it('renders nothing at all for a model that thought nothing, with the setting ON', () => {
    const { manager } = newManager()
    applyReasoningExpanded(true)
    const h = manager.addAnswerBlock('q', '/')
    h.append('hello world')
    h.close('success')
    expect(h.el.querySelector('.ui-disclosure[data-kind="reasoning"]')).toBeNull()
    applyReasoningExpanded(false)
  })

  it('keeps the working marker until the answer closes', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('the answer')
    expect(h.el.querySelector('.cmd-answer-typing')).not.toBeNull()
    h.close('success')
    expect(h.el.querySelector('.cmd-answer-typing')).toBeNull()
  })

  it('a call in flight returns the stand-in where the answer will be written', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.toolCall({ callId: 'call_1', tool: 'readScreen', effect: 'observe', opensBlock: false })
    // A call writes no prose, so the stand-in is back where the next words
    // will land — the empty-body defect this fixes (nocx-vnirv.1)...
    expect(h.el.querySelector('.cmd-answer-typing')).not.toBeNull()
    // ...and the corner keeps saying the run is working, because it is: the
    // model has done something and it has not answered.
    // The marker belongs to the answer's WORK, not its first delta.
    h.append('the answer')
    expect(h.el.querySelector('.cmd-answer-typing')).not.toBeNull()
    h.close('success')
    expect(h.el.querySelector('.cmd-answer-typing')).toBeNull()
  })

  it('renders a selectable block with the question as its header', () => {
    const { inner, manager } = newManager()
    manager.addAnswerBlock('what does this mean?', '/repo')
    expect(inner.querySelector('.cmd-block')).not.toBeNull()
    const text = inner.querySelector('.cmd-header-text')?.textContent
    expect(text).toBe('what does this mean?')
    expect(manager.selectedBlockId).toBeNull()
  })

  it('appends streamed chunks, continuing the partial line across chunks', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('hello ')
    h.append('world')
    const rows = Array.from(h.el.querySelectorAll('.term-line')).map((r) => r.textContent)
    expect(rows).toEqual(['hello world'])
  })

  it('a chunk ending in \\n starts a NEW row; the next chunk does not merge ("a\\n" + "b" = two rows)', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('a\n')
    h.append('b')
    const rows = Array.from(h.el.querySelectorAll('.term-line')).map((r) => r.textContent)
    expect(rows).toEqual(['a', 'b'])
  })

  it('interior blank lines are preserved ("a\\n\\nb")', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('a\n\nb')
    const rows = Array.from(h.el.querySelectorAll('.term-line')).map((r) => r.textContent)
    expect(rows).toEqual(['a', '', 'b'])
  })

  it('close marks the status; failed appends the renderable reason; a trailing \\n trims the empty row', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('partial\n')
    h.close('failure', 'the model returned no text')
    const rows = Array.from(h.el.querySelectorAll('.term-line')).map((r) => r.textContent)
    expect(rows).toEqual(['partial'])
    // THE REASON IS A KIT NOTICE, NOT A PARAGRAPH (nocx-gqsk9): it has a
    // heading, an icon and its own leading edge, and it is announced as an
    // alert rather than read as one more thing the assistant said.
    expect(h.el.querySelector('.ui-block-notice__text')?.textContent).toBe(
      'the model returned no text',
    )
    expect(h.el.querySelector('.ui-block-notice')?.getAttribute('role')).toBe('alert')
    expect(h.el.dataset.outcome).toBe('failure')
    const chip = h.el.querySelector(
      ':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])',
    )
    expect(chip?.textContent).toBe('failed')
  })

  // nocx-kez4m: one header grammar for every kind. The overflow button is
  // appended when the block is BUILT, so anything a later lifecycle adds to
  // the header — the ask kind's terminal word is the only one today — lands
  // to the RIGHT of the ⋮ unless it is placed deliberately. The owner saw
  // "⋮ failed" above "50ms ok ⋮" and asked why one row read backwards.
  it('the overflow button stays last in the header, for a finished answer as for a command', () => {
    const { manager } = newManager()
    const cmd = createCommandBlock(
      'command',
      91,
      'echo hi',
      '~',
      '',
      'out',
      50,
      0,
      'success',
      () => document.createElement('div'),
      noopSelect,
      freshStore(),
      'shell',
    )
    const cmdRight = cmd.querySelector('.cmd-header-right')!
    expect(cmdRight.lastElementChild?.hasAttribute('data-block-actions')).toBe(true)

    const h = manager.addAnswerBlock('q', '/')
    h.append('the answer')
    h.close('failure', 'the model returned no text')
    const askRight = h.el.querySelector('.cmd-header-right')!
    expect(askRight.querySelector('.ui-meta:not([data-column])')?.textContent).toBe('failed')
    expect(askRight.lastElementChild?.hasAttribute('data-block-actions')).toBe(true)
  })

  // nocx-e6kn2 acceptance: the person must be able to tell which model
  // answered. The pinned model rides the ask result and close names it on
  // the block; a close without a model (failure, or an older caller) keeps
  // the block unadorned rather than inventing an attribution.
  it('close with the model renders the provenance line on success', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('the answer')
    h.close('success', undefined, 'gpt-4o')
    expect(h.el.querySelector('.cmd-answer-provenance')?.textContent).toBe('answered by gpt-4o')
  })

  it('a success close WITHOUT a model renders no provenance — nobody is named who did not answer', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('the answer')
    h.close('success')
    expect(h.el.querySelector('.cmd-answer-provenance')).toBeNull()
  })

  it.each([
    [
      { input: 104, output: 27, cacheRead: 40, cacheWrite: 8 },
      '104 input · 27 output · 40 from cache',
    ],
    [{ input: 0, output: 0, cacheRead: 0, cacheWrite: 0 }, '0 input · 0 output · 0 from cache'],
  ])('shows stated usage facts, including zero counts', (usage, expected) => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.close('success', undefined, 'test-model', usage)
    const row = h.el.querySelector('.cmd-agent-usage')
    expect(row?.textContent).toBe(expected)
    expect(row?.querySelector('.ui-meta')).not.toBeNull()
  })

  it('does not invent usage when the harness did not state any', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.close('success', undefined, 'test-model')
    expect(h.el.querySelector('.cmd-agent-usage')).toBeNull()
  })

  it('clearAll removes answer blocks too', () => {
    const { inner, manager } = newManager()
    manager.addAnswerBlock('q', '/')
    manager.addAnswerBlock('q2', '/')
    manager.clearAll()
    expect(inner.querySelectorAll('.cmd-block').length).toBe(0)
  })
  it('a live turn uses the shared overflow menu for Stop and settles it away', () => {
    const { manager } = newManager()
    const stop = vi.fn()
    const actions = { stop, isActive: () => true }
    const h = manager.addAnswerBlock('q', '/', actions)

    const menu = openBlockMenu(h.el)
    expect(menu.querySelector<HTMLElement>('[data-item-id="stop"]')?.textContent).toBe('Stop')
    menu.querySelector<HTMLElement>('[data-item-id="stop"]')!.click()
    expect(stop).toHaveBeenCalledTimes(1)

    const secondMenu = openBlockMenu(h.el)
    h.close('cancelled')
    expect(secondMenu.isConnected).toBe(false)
    expect(h.el.dataset.outcome).toBe('cancelled')
    expect(
      h.el.querySelector(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])')
        ?.textContent,
    ).toBe('stopped')
    expect(h.el.querySelector('.cmd-header-waiting')).toBeNull()
    expect(h.el.querySelector('.cmd-answer-typing')).toBeNull()
  })
})

// ── The answer turn's own time and its Stop (nocx-hf6ll) ────────────────
// A running command has shown `Running · 1h 34m` beside a live timer and a
// `□` Stop for a while; the header of a question being answered showed
// `◯ thinking` and nothing else — the state a person is most anxious about
// was the one with neither a figure nor a way out.
describe("the answer turn's header: a live duration and a Stop (nocx-hf6ll)", () => {
  /** A manager on its own clock, so the ticker's figure is the test's. */
  const build = () => {
    const inner = document.createElement('div')
    const liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    document.body.appendChild(inner)
    let clock = 1000
    const manager = new BlockManager(inner, liveContainer, {
      now: () => clock,
      snapshotStore: freshStore(),
    })
    /** Move the manager's clock, then let one tick land. */
    const at = (elapsedMs: number): void => {
      clock = 1000 + elapsedMs
      vi.advanceTimersByTime(100)
    }
    return { inner, liveContainer, manager, at }
  }

  const rightOf = (el: HTMLElement): HTMLElement =>
    el.querySelector<HTMLElement>(':scope > .cmd-header > .cmd-header-right')!

  const durationOf = (el: HTMLElement): HTMLElement | null =>
    rightOf(el).querySelector<HTMLElement>('.ui-meta[data-column="duration"]')

  const stopOf = (el: HTMLElement): HTMLButtonElement | null =>
    el.querySelector<HTMLButtonElement>(
      ':scope > .cmd-header > .cmd-header-right > [data-control="stop"]',
    )

  it('ticks the elapsed time beside thinking, from the command timer', () => {
    vi.useFakeTimers()
    const { manager, at } = build()
    try {
      const h = manager.addAnswerBlock('what is wrong?', '/', {
        stop: vi.fn(),
        isActive: () => true,
      })
      const right = rightOf(h.el)
      // Below the floor there is no figure at all: `0.0s` would say "took no
      // time" rather than "not yet measured" (spec 2026-09-15 §1.7 round 3).
      expect(durationOf(h.el)).toBeNull()
      // The waiting word is where it always was, and the figure joins it.
      expect(right.querySelector('.cmd-header-waiting')).not.toBeNull()

      at(65_000)
      expect(durationOf(h.el)?.textContent).toBe('1m 5s')
      expect(right.textContent).toContain('1m 5s')
      // Word, separator, duration — the same group a running command shows.
      expect(right.querySelector('.ui-meta__sep')).not.toBeNull()

      at(3_600_000 + 34 * 60_000)
      expect(durationOf(h.el)?.textContent).toBe('1h 34m')
    } finally {
      manager.dispose()
      vi.useRealTimers()
    }
  })

  it('drops the separator with the waiting word, and keeps the figure', () => {
    // Once the first delta lands the corner no longer says `thinking`, and a
    // separator in front of a figure with no word before it reads as half a
    // group. The duration stays — the turn is still running.
    vi.useFakeTimers()
    const { manager, at } = build()
    try {
      const h = manager.addAnswerBlock('q', '/', { stop: vi.fn(), isActive: () => true })
      at(65_000)
      const right = rightOf(h.el)
      expect(right.querySelector('.cmd-header-waiting')).not.toBeNull()
      expect(right.querySelector('.ui-meta__sep')).not.toBeNull()

      h.append('first delta')
      expect(right.querySelector('.cmd-header-waiting')).toBeNull()
      expect(right.querySelector('.ui-meta__sep')).toBeNull()
      expect(durationOf(h.el)?.textContent).toBe('1m 5s')
    } finally {
      manager.dispose()
      vi.useRealTimers()
    }
  })

  it('shows the figure without a leading separator when the word left before the floor', () => {
    // The other order: a fast model answers before the elapsed time has
    // crossed `DURATION_FLOOR_MS`, so `thinking` is gone by the time the
    // figure first appears. Nothing precedes it in the corner, and a
    // separator in front of a figure with no word before it reads as a
    // missing half of a group (`· 1m 5s [Stop]`).
    vi.useFakeTimers()
    const { manager, at } = build()
    try {
      const h = manager.addAnswerBlock('q', '/', { stop: vi.fn(), isActive: () => true })
      h.append('first delta')
      expect(rightOf(h.el).querySelector('.cmd-header-waiting')).toBeNull()

      at(65_000)
      expect(durationOf(h.el)?.textContent).toBe('1m 5s')
      expect(rightOf(h.el).querySelector('.ui-meta__sep')).toBeNull()
      expect(stopOf(h.el)).not.toBeNull()
    } finally {
      manager.dispose()
      vi.useRealTimers()
    }
  })

  it('keeps the kept turn’s timer when a clear boundary keeps it', () => {
    // The boundary removes every block but one, and that ONE goes on ticking
    // — whichever kind it is. Clearing the whole timer map on the "not the
    // running command" branch froze the turn a person was reading the moment
    // the program erased its display.
    vi.useFakeTimers()
    const { manager, at } = build()
    try {
      const h = manager.addAnswerBlock('q', '/', { stop: vi.fn(), isActive: () => true })
      h.el.dataset.entryId = 'keep-entry'
      at(65_000)
      expect(durationOf(h.el)?.textContent).toBe('1m 5s')

      manager.applyClearBoundary('keep-entry')
      expect(h.el.isConnected).toBe(true)

      at(125_000)
      expect(durationOf(h.el)?.textContent).toBe('2m 5s')
    } finally {
      manager.dispose()
      vi.useRealTimers()
    }
  })

  it('stops ticking when the turn terminalizes, leaving the settled figure', () => {
    vi.useFakeTimers()
    const { manager, at } = build()
    try {
      const h = manager.addAnswerBlock('q', '/', { stop: vi.fn(), isActive: () => true })
      at(65_000)
      expect(durationOf(h.el)?.textContent).toBe('1m 5s')

      h.close('cancelled')
      const settled = rightOf(h.el).textContent
      // ONE figure — the settle drew it and the ticker stopped, so it cannot
      // paint a second one or keep moving after the turn ended.
      expect(rightOf(h.el).querySelectorAll('.ui-meta[data-column="duration"]')).toHaveLength(1)
      at(300_000)
      expect(rightOf(h.el).textContent).toBe(settled)
    } finally {
      manager.dispose()
      vi.useRealTimers()
    }
  })

  it('shows a Stop beside thinking that calls the turn’s own stop exactly as Esc does', () => {
    const { manager } = build()
    try {
      const stop = vi.fn()
      // isActive is FALSE on purpose: the stop control must not be gated on
      // the ask surface's heuristic — a pre-ack turn (runId still null) is
      // running on screen and its Stop has to reach the one owner.
      const h = manager.addAnswerBlock('q', '/', { stop, isActive: () => false })
      const btn = stopOf(h.el)
      expect(btn).not.toBeNull()
      expect(btn?.getAttribute('aria-label')).toBe('Stop')
      expect(btn?.title).toBe('Stop')
      expect(btn?.dataset.size).toBe('sm')
      expect(btn?.classList.contains('ui-icon-button')).toBe(true)
      // The shared exclusion attribute the block header's controls carry, so
      // a click neither selects the block nor bounces the focus.
      expect(btn?.getAttribute('data-block-control')).toBe('stop')
      // It is not the ⋮'s identity (one control, one name).
      expect(btn?.hasAttribute('data-block-actions')).toBe(false)

      btn!.click()
      expect(stop).toHaveBeenCalledTimes(1)
    } finally {
      manager.dispose()
    }
  })

  it('drops the Stop once the turn has ended — absent, not disabled and mysterious', () => {
    const { manager } = build()
    try {
      const h = manager.addAnswerBlock('q', '/', { stop: vi.fn(), isActive: () => true })
      expect(stopOf(h.el)).not.toBeNull()
      h.close('success')
      expect(stopOf(h.el)).toBeNull()
      expect(rightOf(h.el).querySelector('[data-control="stop"]')).toBeNull()
    } finally {
      manager.dispose()
    }
  })

  it('keeps the turn’s Stop VISIBLE, not a hover discovery', () => {
    // jsdom computes no layout, so the contract is asserted on the shipped
    // stylesheet (the same discipline as the stand-in's own style test): the
    // header's icon buttons are revealed on hover, and a person waiting on a
    // turn that may be stuck must not have to find the Stop by hovering over
    // it — the running command's Stop is always on screen, and this is the
    // same control in the same place.
    const css = readFileSync(
      resolve(import.meta.dirname ?? '.', '..', 'styles/components/command-block-frame.css'),
      'utf8',
    )
    const rule = css.match(
      /\.cmd-block\[data-block-kind='ask'\]\s*>\s*\.cmd-header\s+\.cmd-header-right\s*>\s*\[data-control='stop'\]\s*\{([^}]*)\}/s,
    )
    expect(rule).not.toBeNull()
    expect(rule![1]).toContain('position: static')
    expect(rule![1]).toContain('opacity: 1')
  })

  it('keeps a running command’s timer and the turn’s timer at the same time', () => {
    // The pane can hold both: a question asked about a command that is still
    // going. One owner, one formatter, two blocks — never a second timer.
    vi.useFakeTimers()
    const { manager, at } = build()
    try {
      const rec = manager.startBlock('sleep 60', '~', 0)
      const h = manager.addAnswerBlock('q', '/', { stop: vi.fn(), isActive: () => true })
      at(65_000)
      expect(durationOf(rec.el)?.textContent).toBe('1m 5s')
      expect(durationOf(h.el)?.textContent).toBe('1m 5s')
    } finally {
      manager.dispose()
      vi.useRealTimers()
    }
  })
})

// ── The ONE "working, nothing written yet" stand-in (nocx-vnirv.1) ───────
// A turn and a running command are two hosts of ONE indicator: the same
// class, built by the same function, removed by output, by failure and by
// cancellation. The owner's words: "вообще поведение должно быть
// одинаковое" — the behavior should be the same.
describe('the working stand-in (nocx-vnirv.1)', () => {
  it('shows a running command indicator immediately', () => {
    const { liveContainer, inner, manager } = newManager()
    manager.startBlock('make', '~', 0)
    expect(liveContainer.querySelector('.cmd-answer-typing')).not.toBeNull()
    manager.dispose()
    inner.remove()
  })

  it('the turn and the running command wear the SAME indicator — one class, one owner', () => {
    const { inner, liveContainer, manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    manager.startBlock('make', '~', 0)
    expect(h.el.querySelector('.cmd-answer-typing')).not.toBeNull()
    expect(liveContainer.querySelector('.cmd-answer-typing')).not.toBeNull()

    const turn = h.el.querySelector('.cmd-answer-typing')
    const command = liveContainer.querySelector('.cmd-answer-typing')
    expect(command).not.toBeNull()
    // AD-8: NOT two indicators that merely look alike — the same class.
    expect(command!.className).toBe(turn!.className)
    manager.dispose()
    inner.remove()
  })

  it('a running command shows the stand-in immediately until the first byte', () => {
    const { liveContainer, inner, manager } = newManager()
    manager.startBlock('sleep 5', '~', 0)
    expect(liveContainer.querySelector('.cmd-answer-typing')).not.toBeNull()

    // The seam: the first parsed output byte stands it down. Idempotent —
    // every later chunk calls the seam again and nothing changes.
    manager.noteCommandOutput()
    expect(liveContainer.querySelector('.cmd-answer-typing')).toBeNull()
    expect(liveContainer.querySelector('.cmd-answer-typing')).toBeNull()
    manager.noteCommandOutput()
    expect(liveContainer.querySelector('.cmd-answer-typing')).toBeNull()
    manager.dispose()
    inner.remove()
  })

  it('a command that completes with no output leaves no dots behind', () => {
    const { liveContainer, inner, manager } = newManager()
    manager.startBlock('true', '~', 0)
    expect(liveContainer.querySelector('.cmd-answer-typing')).not.toBeNull()
    closeRunningBlock(manager)

    expect(liveContainer.querySelector('.cmd-answer-typing')).toBeNull()
    manager.dispose()
    inner.remove()
  })

  it('a terminal freeze removes an indicator after output has started', () => {
    const { liveContainer, inner, manager } = newManager()
    manager.startBlock('sleep 5', '~', 0)
    expect(liveContainer.querySelector('.cmd-answer-typing')).not.toBeNull()
    closeRunningBlock(manager)
    expect(liveContainer.querySelector('.cmd-answer-typing')).toBeNull()
    expect(liveContainer.querySelector('.cmd-answer-typing')).toBeNull()
    manager.dispose()
    inner.remove()
  })

  it('an abandoned command removes the stand-in too — cancellation is a close', () => {
    const { liveContainer, inner, manager } = newManager()
    manager.startBlock('ssh host', '~', 0)
    manager.bindAttempt('att-1')
    manager.abandonAttempt({ id: 'att-1', state: 'unknown' } as ExecutionAttempt, 6)
    expect(liveContainer.querySelector('.cmd-answer-typing')).toBeNull()
    manager.dispose()
    inner.remove()
  })

  it('clearAll removes the stand-in with everything else', () => {
    const { liveContainer, inner, manager } = newManager()
    manager.startBlock('make', '~', 0)
    manager.clearAll()
    expect(liveContainer.querySelector('.cmd-answer-typing')).toBeNull()
    manager.dispose()
    inner.remove()
  })

  it('a second command replaces the first stand-in rather than reviving it', () => {
    const { liveContainer, inner, manager } = newManager()
    manager.startBlock('one', '~', 0)
    manager.startBlock('two', '~', 1)

    expect(liveContainer.querySelectorAll('.cmd-answer-typing').length).toBe(1)
    manager.dispose()
    inner.remove()
  })

  it('keeps the stand-in for the whole turn, across deltas and calls', () => {
    const { inner, manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    expect(h.el.querySelector('.cmd-answer-typing')).not.toBeNull()
    h.append('let me look')
    expect(h.el.querySelector('.cmd-answer-typing')).not.toBeNull()
    const children = h.el.querySelector(':scope > .cmd-children')!
    expect(children.lastElementChild?.classList.contains('cmd-answer-typing')).toBe(true)
    expect(children.firstElementChild?.classList.contains('cmd-answer-typing')).toBe(false)
    // A call in flight writes no prose, so the stand-in remains the
    // answer's report while work continues.
    h.toolCall({ callId: 'call_1', tool: 'readScreen', effect: 'observe', opensBlock: false })
    expect(h.el.querySelector('.cmd-answer-typing')).not.toBeNull()
    h.append('line 3 is wrong')
    expect(h.el.querySelector('.cmd-answer-typing')).not.toBeNull()
    h.close('success')
    expect(h.el.querySelector('.cmd-answer-typing')).toBeNull()
    manager.dispose()
    inner.remove()
  })

  it('a run call’s command block lands ABOVE the stand-in, which keeps the tail', () => {
    const { inner, manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.el.dataset.entryId = 'turn-1'
    h.toolCall({
      callId: 'c1',
      tool: 'run',
      effect: 'mutate-destructive',
      opensBlock: true,
      actionEntryId: 'act-1',
    })
    const rec = manager.startBlock('make', '/repo', 0, 'agent')
    // The authenticated start proves the block is this action's, and only
    // then does it take the step's seat (ALX-2838).
    manager.seatActionBlock(rec, 'turn-1', 'act-1')
    const children = h.el.querySelector(':scope > .cmd-children')!
    // The stand-in marks where the answer will continue: after the block
    // the call opened, never pushed aside by it.
    expect(children.lastElementChild?.classList.contains('cmd-answer-typing')).toBe(true)
    expect(children.querySelector('.cmd-block-running')).not.toBeNull()
    manager.dispose()
    inner.remove()
  })

  it('a failing turn with no output leaves no dots typing an answer that will never arrive', () => {
    const { inner, manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.close('failure', 'the model returned no text')
    expect(h.el.querySelector('.cmd-answer-typing')).toBeNull()
    manager.dispose()
    inner.remove()
  })

  it('keeps the stand-in while reasoning, then removes it on close', () => {
    const { inner, manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.reasoning('weighing the two options')
    expect(h.el.querySelector('.cmd-answer-typing')).not.toBeNull()
    h.close('success')
    expect(h.el.querySelector('.cmd-answer-typing')).toBeNull()
    manager.dispose()
    inner.remove()
  })

  it('the live-region stand-in is OUT OF FLOW — the height constraint holds by construction', () => {
    // jsdom computes no layout, so the contract is asserted on the shipped
    // stylesheet (the same discipline as cmd-output-wrap.test.ts): the
    // stand-in is absolutely positioned inside the live container, which
    // is position:relative — so it adds no flow height to the box the
    // controller measures and sizes, and that box is exactly the frozen
    // body that replaces the region. Nothing moves at the swap.
    const css = readFileSync(resolve(import.meta.dirname ?? '.', '..', 'style.css'), 'utf8')
    const container = css.match(/\.terminal-live-container\.live-running\s*\{([^}]*)\}/)
    expect(container).not.toBeNull()
    expect(container![1]).toContain('position: relative')
    const standIn = css.match(
      /\.terminal-live-container\.live-running > \.cmd-answer-typing\s*\{([^}]*)\}/,
    )
    expect(standIn).not.toBeNull()
    expect(standIn![1]).toContain('position: absolute')
  })
})

// ── The ⋮ menu never leaves the viewport (nocx-vnirv.2) ───────────────────
// A running block sits at the bottom of the scrollback by construction, so
// an unclamped menu opened past the window's bottom edge and the two
describe('the block overflow menu stays in the viewport', () => {
  // The menu is a Solid render island portalled into document.body and
  // stays open until dismissed; a test that opens one and ends must close
  // it, or the NEXT describe's openBlockMenu finds THIS menu first (they
  // share the same body-level query) and clicks an item that belongs to a
  // dead test. Escape closes it through the component itself — removing
  // the portalled node by hand would leave its Solid root, and the
  // document listeners it owns, alive.
  afterEach(() => {
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
  })

  function openMenu(nearBottom: boolean): { menu: HTMLElement; buttonRect: DOMRect } {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const el = createRunningBlock(1, 'make', '~', '', () => container, noopSelect, freshStore())
    container.appendChild(el)
    const btn = el.querySelector<HTMLElement>('[data-block-actions]')!
    const rect = nearBottom
      ? { top: 743, bottom: 765, left: 950, right: 972, width: 22, height: 22 }
      : { top: 700, bottom: 722, left: 1000, right: 1022, width: 22, height: 22 }
    btn.getBoundingClientRect = () => rect as DOMRect
    btn.click()
    const menu = document.querySelector<HTMLElement>('[data-testid="block-actions-menu"]')!
    return { menu, buttonRect: rect as DOMRect }
  }

  it('clamps the menu inside the viewport when the ⋮ sits near the bottom edge', () => {
    const { menu, buttonRect } = openMenu(true)
    const menuRect = menu.getBoundingClientRect()
    const left = Number.parseFloat(menu.style.left)
    const top = Number.parseFloat(menu.style.top)
    expect(left).toBeGreaterThanOrEqual(8)
    expect(top).toBeGreaterThanOrEqual(8)
    expect(left + menuRect.width).toBeLessThanOrEqual(window.innerWidth - 8)
    expect(top + menuRect.height).toBeLessThanOrEqual(window.innerHeight - 8)
    // AND it is exactly the SHARED geometry's answer (the seam): the anchor
    // is below the button, right-aligned to it. This assertion fails if a
    // second, private copy of the clamp ever appears.
    const expected = clampMenuPosition(
      { x: buttonRect.right - menuRect.width, y: buttonRect.bottom + 2 },
      { width: menuRect.width, height: menuRect.height },
      { width: window.innerWidth, height: window.innerHeight },
    )
    expect({ left, top }).toEqual(expected)
  })

  it('clamps the menu back inside when the ⋮ hugs the right edge', () => {
    const { menu, buttonRect } = openMenu(false)
    const menuRect = menu.getBoundingClientRect()
    const left = Number.parseFloat(menu.style.left)
    const top = Number.parseFloat(menu.style.top)
    expect(left + menuRect.width).toBeLessThanOrEqual(window.innerWidth - 8)
    expect(top + menuRect.height).toBeLessThanOrEqual(window.innerHeight - 8)
    const expected = clampMenuPosition(
      { x: buttonRect.right - menuRect.width, y: buttonRect.bottom + 2 },
      { width: menuRect.width, height: menuRect.height },
      { width: window.innerWidth, height: window.innerHeight },
    )
    expect({ left, top }).toEqual(expected)
  })

  it('opens at body level with fixed positioning: nothing under it moves and nothing scrolls', () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const el = createRunningBlock(1, 'make', '~', '', () => container, noopSelect, freshStore())
    container.appendChild(el)
    const scrollTo = vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
    el.querySelector<HTMLElement>('[data-block-actions]')!.click()
    const menu = document.querySelector<HTMLElement>('[data-testid="block-actions-menu"]')!
    // Portalled at body level: out of flow, so the block underneath never
    // moves to make room, and nothing in the open path scrolls the page.
    // The kit sets no inline position — context-menu.css fixes the shell —
    // so the assertion is about WHERE it mounted, not its inline style.
    expect(menu.closest('body')).toBe(document.body)
    expect(menu.parentElement).not.toBe(el)
    expect(scrollTo).not.toHaveBeenCalled()
    scrollTo.mockRestore()
    container.remove()
  })
})

// ── The block kind (nocx-ex636) ────────────────────────────────────────────
// A block declares its kind once; highlighting, wrapping and the status
// vocabulary are read from it — a fourth kind must declare itself or fail,
// never inherit the command rules by accident.
describe('the block kind owns the grammar (nocx-ex636)', () => {
  beforeAll(async () => {
    await shellHighlightReady
  })

  function newManager(
    sessionName?: (id: string) => string | null,
    answerText?: (entryId: string) => Promise<string | null>,
  ) {
    const inner = document.createElement('div')
    const liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    // Attached to the document like the real scrollback: the ⋮ menu renders
    // at body level and is found from there.
    document.body.appendChild(inner)
    const manager = new BlockManager(inner, liveContainer, {
      snapshotStore: freshStore(),
      sessionName,
      answerText,
      paintStoredRows: (block, rows) =>
        paintStoredRows(block, rows, { metric: null, palette: DEFAULT_SNAPSHOT }),
    })
    return { inner, manager }
  }

  it('declares the kind on the block: ask vs command, distinguishable without reading the text', () => {
    const { manager } = newManager()
    const answer = manager.addAnswerBlock('question?', '/')
    manager.startBlock('ls', '~', 0)
    const frozen = closeRunningBlock(manager)
    expect(answer.el.dataset.blockKind).toBe('ask')
    expect(frozen!.el.dataset.blockKind).toBe('command')
    // The visible difference in the flow: the ask block's header names its
    // in-progress state; a command block's never does.
    expect(answer.el.querySelector('.cmd-header-waiting')).not.toBeNull()
    expect(frozen!.el.querySelector('.cmd-header-waiting')).toBeNull()
  })

  it('the kind rules are read from one table; a kind that declares nothing fails loudly', () => {
    const command = blockKindRules('command')
    const ask = blockKindRules('ask')
    expect(command.highlightHeader).toBe(true)
    expect(command.outputClass).toBe('cmd-output')
    expect(command.statusChips).toBeNull()
    expect(ask.highlightHeader).toBe(false)
    expect(ask.outputClass).toBe('cmd-output cmd-output-ask')
    expect(ask.statusChips).toEqual({
      inProgress: 'thinking',
      done: 'completed',
      failed: 'failed',
      cancelled: 'stopped',
    })
    expect(() => blockKindRules('diary' as BlockKind)).toThrow(/unknown block kind/)
  })

  it('a question renders as prose, never through the shell lexer (non-ASCII question)', () => {
    const { inner, manager } = newManager()
    // A highlighter that only knows shell tokens must not pass by accident:
    // «нужен какой-то индикатор?» would colour «нужен» as a command.
    const question = 'нужен какой-то индикатор? Подсветка — странное решение'
    manager.addAnswerBlock(question, '/')
    const text = inner.querySelector<HTMLElement>('.cmd-header-text')!
    expect(text.textContent).toBe(question)
    // The shell pass emits tok-* spans; prose must contain none.
    expect(text.querySelector('.tok-command, .tok-string, [class*="tok-"]')).toBeNull()
    expect(text.querySelector('span')).toBeNull()
  })

  it('a command header still runs through the shell lexer', () => {
    const container = document.createElement('div')
    const el = createCommandBlock(
      'command',
      1,
      'git push',
      '~',
      '',
      '<span class="term-line">ok</span>',
      10,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    expect(el.querySelector('.cmd-header-text')?.querySelector('.tok-command')).not.toBeNull()
  })

  it('a run of prose carries the wrapping class its kind declares', () => {
    // The body hangs on the `text` child now, not on the turn (ADR-0040) —
    // and the class still comes from the kind's rules, which own the wrap
    // policy: prose wraps, a command's grid does not (nocx-juau).
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('an answer')
    const body = h.el.querySelector('[data-answer-body]')
    expect(body?.className).toBe('cmd-output cmd-output-ask')
    expect(body?.closest('.cmd-block')?.getAttribute('data-block-kind')).toBe('text')
  })

  it('says it is thinking between submit and the first delta, and stops on the first delta', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    const waiting = h.el.querySelector('.cmd-header-waiting')
    expect(waiting?.textContent).toBe('thinking')
    h.append('first')
    expect(h.el.querySelector('.cmd-header-waiting')).toBeNull()
  })

  it('a run that fails before any delta stops waiting and says failed', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    expect(h.el.querySelector('.cmd-header-waiting')).not.toBeNull()
    h.close('failure', 'the model did not answer in time')
    expect(h.el.querySelector('.cmd-header-waiting')).toBeNull()
    expect(h.el.dataset.outcome).toBe('failure')
    expect(
      h.el.querySelector(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])')
        ?.textContent,
    ).toBe('failed')
    expect(h.el.querySelector('.ui-block-notice__text')?.textContent).toBe(
      'the model did not answer in time',
    )
  })

  it('terminal output inside an answer lands in a fenced, unwrapped container; prose stays outside', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('before\n```\nprintf "hi"\n```\nafter')
    h.close('success')
    const code = h.el.querySelector('.cmd-output-code')
    expect(code).not.toBeNull()
    // Both delimiters remain in the row model, but CSS hides them from the
    // rendered answer so the fence is one uninterrupted code unit.
    const codeRows = Array.from(code!.querySelectorAll<HTMLElement>('.term-line'))
    expect(codeRows.map((r) => r.textContent)).toEqual(['```', 'printf "hi"', '```'])
    expect(codeRows[0].dataset.fenceDelim).toBe('open')
    expect(codeRows[codeRows.length - 1]?.dataset.fenceDelim).toBe('close')
    // Prose rows are the body's own children, never inside the code block.
    const prose = Array.from(h.el.querySelectorAll('.cmd-output > .term-line')).map(
      (r) => r.textContent,
    )
    expect(prose).toEqual(['before', 'after'])
    // Copying the block returns the whole answer, fence markers included.
    expect(blockOutputText(h.el)).toBe('before\n```\nprintf "hi"\n```\nafter')
    const css = readFileSync(resolve(import.meta.dirname ?? '.', '..', 'style.css'), 'utf8')
    expect(css).toMatch(
      /\.cmd-output-code\s*>\s*\.term-line\[data-fence-delim\]\s*\{[^}]*display:\s*none/s,
    )
  })

  it('answer fences expose the kit copy control for code only', async () => {
    const copied = captureClipboard()
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('before\n```bash\nprintf "hi"\necho done\n```\nafter')
    h.close('success')

    const code = h.el.querySelector<HTMLElement>('.cmd-output-code')!
    const button = code.querySelector<HTMLButtonElement>('.ui-icon-button')
    expect(button).not.toBeNull()
    button!.click()

    await vi.waitFor(() => expect(copied).toEqual(['printf "hi"\necho done']))
  })

  it('keeps an unclosed fence stable within one answer run, then starts prose at the next answer boundary', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    // Policy: an unclosed fence owns every delta in its answer run; a new
    // run id is the backend's answer boundary and starts a fresh body.
    h.append('```\ncode', 'run-1')
    const firstBody = h.el.querySelector('[data-answer-body]')!
    const code = firstBody.querySelector('.cmd-output-code')!
    h.append('\nmore', 'run-1')
    expect(firstBody.querySelector('.cmd-output-code')).toBe(code)
    expect(Array.from(code.querySelectorAll('.term-line')).map((r) => r.textContent)).toEqual([
      '```',
      'code',
      'more',
    ])

    h.append('rest', 'run-2')
    const bodies = h.el.querySelectorAll('[data-answer-body]')
    expect(bodies.length).toBe(2)
    expect(bodies[1].querySelector('.term-line')?.textContent).toBe('rest')
    expect(bodies[1].textContent).toContain('rest')
    expect(bodies[1].querySelector('.cmd-output-code')).toBeNull()
  })

  it('highlights a shell fence with the SAME lexer the editor uses (nocx-swoje)', async () => {
    await shellHighlightReady
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('```bash\necho hi\n```\n')
    h.close('success')
    const code = h.el.querySelector('.cmd-output-code')!
    const rows = Array.from(code.querySelectorAll('.term-line'))
    // The delimiters stay plain — they mark the region, but CSS hides them.
    expect(rows[0].querySelector('span')).toBeNull()
    // The command line is tokenised, and the classes are the editor's own.
    expect(rows[1].querySelector('[class^="tok-"]')).not.toBeNull()
    // The bytes are unchanged: copying a fence still returns what arrived.
    expect(rows[1].textContent).toBe('echo hi')
  })

  it('renders a fence in another language plainly rather than colouring it wrongly', async () => {
    await shellHighlightReady
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('```python\nprint("hi")\n```\n')
    h.close('success')
    const rows = Array.from(h.el.querySelectorAll('.cmd-output-code .term-line'))
    expect(rows[1].querySelector('span')).toBeNull()
    expect(rows[1].textContent).toBe('print("hi")')
  })

  it('a fence with no language is shell — this is a terminal (nocx-swoje)', async () => {
    await shellHighlightReady
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('```\necho hi\n```\n')
    h.close('success')
    const rows = Array.from(h.el.querySelectorAll('.cmd-output-code .term-line'))
    expect(rows[1].querySelector('[class^="tok-"]')).not.toBeNull()
  })

  it('paints the markdown a model emits, and escapes every byte of it', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('## Findings\n- run `ls` in **the repo**\n<script>alert(1)</script>\n')
    h.close('success')
    const rows = Array.from(h.el.querySelectorAll<HTMLElement>('.cmd-output > .term-line'))
    expect(rows[0].dataset.md).toBe('h2')
    expect(rows[1].dataset.md).toBe('li')
    expect(rows[1].querySelector('code.ui-md-code')?.textContent).toBe('ls')
    expect(rows[1].querySelector('strong.ui-md-strong')?.textContent).toBe('the repo')
    // The model's tag is text, and the answer body grew no script element.
    expect(h.el.querySelector('script')).toBeNull()
    expect(rows[2].textContent).toBe('<script>alert(1)</script>')
  })

  it('an answer with no code and no structure renders exactly as it always did', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('the command exited with 1\nnothing else happened\n')
    h.close('success')
    const rows = Array.from(h.el.querySelectorAll<HTMLElement>('.cmd-output > .term-line'))
    expect(rows.map((r) => r.textContent)).toEqual([
      'the command exited with 1',
      'nothing else happened',
    ])
    for (const r of rows) {
      expect(r.dataset.md).toBeUndefined()
      expect(r.children.length).toBe(0)
    }
  })

  it('fence → prose → fence keeps each fence in its own container, after the prose', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('```\ncode1\n```\nbetween\n```\ncode2\n```')
    h.close('success')
    const codeBlocks = h.el.querySelectorAll('.cmd-output-code')
    expect(codeBlocks.length).toBe(2)
    expect(codeBlocks[0].querySelector('.cmd-output-code-copy-host')).not.toBeNull()
    expect(codeBlocks[1].querySelector('.cmd-output-code-copy-host')).not.toBeNull()
    expect(
      Array.from(codeBlocks[0].querySelectorAll('.term-line')).map((r) => r.textContent),
    ).toEqual(['```', 'code1', '```'])
    expect(
      Array.from(codeBlocks[1].querySelectorAll('.term-line')).map((r) => r.textContent),
    ).toEqual(['```', 'code2', '```'])
    expect(blockOutputText(h.el)).toBe('```\ncode1\n```\nbetween\n```\ncode2\n```')
  })

  it('a fence marker split across chunks still toggles', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('q', '/')
    h.append('``')
    h.append('`\ncode')
    h.close('success')
    expect(h.el.querySelector('.cmd-output-code')).not.toBeNull()
    expect(blockOutputText(h.el)).toBe('```\ncode')
  })

  it('Copy output on an ANSWER returns the STORED text, not the painted DOM (nocx-v13pd)', async () => {
    const copied = captureClipboard()
    // Delimiters remain as hidden rows so the DOM row model and Copy output
    // keep the original answer text in one place.
    const stored = '## Findings\n- run `ls` in **the repo**\n```\ncode\n```'
    const { manager } = newManager(undefined, () => Promise.resolve(stored))
    const h = manager.addAnswerBlock('question?', '/')
    h.el.dataset.entryId = 'entry-7'
    h.append('## Findings\n- run `ls` in **the repo**\n```\ncode\n```')
    h.close('success')
    // Markdown prose is painted for reading, but the fence rows are still
    // present in the copied DOM text.
    expect(blockOutputText(h.el)).toBe('Findings\n•run ls in the repo\n```\ncode\n```')

    clickMenuItem(h.el, 'Copy output')
    await vi.waitFor(() => expect(copied.length).toBe(1))
    expect(copied[0]).toBe(stored)

    clickMenuItem(h.el, 'Copy all')
    await vi.waitFor(() => expect(copied.length).toBe(2))
    expect(copied[1]).toBe(`question?\n${stored}`)
  })

  it('says so when the stored answer is gone, rather than copying the painted text', async () => {
    const copied = captureClipboard()
    clearToasts()
    // Null is retention AND an unreachable store — one refusal for both.
    const { manager } = newManager(undefined, () => Promise.resolve(null))
    const h = manager.addAnswerBlock('question?', '/')
    h.el.dataset.entryId = 'entry-7'
    h.append('some answer')
    h.close('success')

    clickMenuItem(h.el, 'Copy output')
    await vi.waitFor(() => expect(toasts().length).toBe(1))
    expect(toasts()[0].level).toBe('warning')
    // Nothing was copied: a copy that quietly differs from the record is
    // worse than a refusal.
    expect(copied).toEqual([])
    clearToasts()
  })

  it('says it is working while it fetches, so the menu never looks inert', async () => {
    captureClipboard()
    let release: (v: string | null) => void = () => {}
    const pending = new Promise<string | null>((resolve) => {
      release = resolve
    })
    const { manager } = newManager(undefined, () => pending)
    const h = manager.addAnswerBlock('question?', '/')
    h.el.dataset.entryId = 'entry-7'
    h.append('some answer')
    h.close('success')

    const menu = openBlockMenu(h.el)
    const item = Array.from(
      menu.querySelectorAll<HTMLButtonElement>('.ui-context-menu__item'),
    ).find((b) => b.textContent === 'Copy output')!
    item.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
    // The item reports the work rather than sitting there looking clicked.
    expect(item.dataset.busy).toBe('')
    expect(item.disabled).toBe(true)
    expect(item.textContent).not.toBe('Copy output')

    release('stored')
    await vi.waitFor(() =>
      expect(document.body.querySelector('[data-testid="block-actions-menu"]')).toBeNull(),
    )
  })

  it('a COMMAND block copies backend-stored rows, not the terminal buffer', () => {
    const copied = captureClipboard()
    const { manager } = newManager(undefined, () =>
      Promise.reject(new Error('a command must never reach the ledger for its copy')),
    )
    manager.startBlock('echo hi', '/repo', 0)
    manager.bindAttempt('entry-copy')
    manager.applyStoredRows('entry-copy', {
      lines: [
        {
          from: 0,
          row: wireRowOf([
            ['h', 1, true],
            ['i', 1, true],
            ['\n', 1, true],
          ]),
        },
      ],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    })
    const rec = closeRunningBlock(manager)!
    clickMenuItem(rec.el, 'Copy output')
    expect(copied[0]).toBe('hi\n')
    clickMenuItem(rec.el, 'Copy all')
    expect(copied[1]).toBe('echo hi\nhi\n')
  })

  // The wrap override lives in the ⋮ menu because it is the exception: the
  // kind is right nearly always, and this is for the one wide table or the
  // one answer somebody wants exactly as it arrived. It is a state on the
  // BLOCK, so the kind's own rule stays the default underneath it.
  it('the overflow menu toggles wrap per block, and the label says what the click will do', () => {
    const { manager } = newManager()
    const h = manager.addAnswerBlock('question?', '/')
    h.append('answer prose')
    h.close('success')

    const openMenu = () => {
      h.el
        .querySelector<HTMLElement>('[data-block-actions]')!
        .dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
      return document.body.querySelector<HTMLElement>('[data-testid="block-actions-menu"]')!
    }
    const item = (menu: HTMLElement, label: string) =>
      Array.from(menu.querySelectorAll<HTMLElement>('.ui-context-menu__item')).find(
        (b) => b.textContent === label,
      )

    // No override until somebody asks for one: the kind decides.
    expect(h.el.hasAttribute('data-wrap')).toBe(false)

    const menu = openMenu()
    const on = item(menu, 'Wrap lines')
    expect(on, 'the menu offers wrapping').toBeTruthy()
    on!.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
    expect(h.el.getAttribute('data-wrap')).toBe('on')

    // Re-opened, the item names the OTHER direction — a toggle whose label
    // does not change is a control you have to try to understand.
    const menu2 = openMenu()
    expect(item(menu2, 'Wrap lines')).toBeUndefined()
    const off = item(menu2, 'Do not wrap')
    expect(off).toBeTruthy()
    off!.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
    expect(h.el.getAttribute('data-wrap')).toBe('off')
  })
})

// ── No per-block ask control (nocx-4wtlh) ─────────────────────────────────
// The ask entry is the gesture at the prompt (⌘Enter + the caret
// indicator), not a button on every finished block. A finished block — the
// exact construction that used to carry `.cmd-ask-btn` — renders no ask
// control; running blocks and answer blocks never had one either.
describe('no finished block renders an ask control (nocx-4wtlh)', () => {
  it('a frozen block carries no ask control', () => {
    const container = document.createElement('div')
    const el = createCommandBlock(
      'command',
      1,
      'ls',
      '~',
      '',
      '<span class="term-line">out</span>',
      10,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    expect(el.querySelector('.cmd-ask-btn')).toBeNull()
    expect(el.querySelector('[aria-label="Ask about this block"]')).toBeNull()
  })

  it('running blocks and answer blocks carry no ask control either', () => {
    const container = document.createElement('div')
    const running = createRunningBlock(2, 'ls', '~', '', () => container, noopSelect, freshStore())
    expect(running.querySelector('.cmd-ask-btn')).toBeNull()

    const inner = document.createElement('div')
    const liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    const manager = new BlockManager(inner, liveContainer, { snapshotStore: freshStore() })
    manager.startBlock('ls', '~', 0)
    const frozen = closeRunningBlock(manager)
    expect(frozen).not.toBeNull()
    expect(frozen!.el.querySelector('.cmd-ask-btn')).toBeNull()
    const answer = manager.addAnswerBlock('a question', '/')
    expect(answer.el.querySelector('.cmd-ask-btn')).toBeNull()
  })
})

it('closes every body-level overflow menu when its pane is hidden', () => {
  const inner = document.createElement('div')
  const liveContainer = document.createElement('div')
  inner.appendChild(liveContainer)
  document.body.appendChild(inner)
  const manager = new BlockManager(inner, liveContainer, { snapshotStore: freshStore() })
  try {
    manager.startBlock('ls', '~', 0)
    const frozen = closeRunningBlock(manager)
    expect(frozen).not.toBeNull()
    const button = frozen!.el.querySelector<HTMLButtonElement>('[data-block-actions]')!

    button.click()
    expect(document.querySelector('[data-testid="block-actions-menu"]')).not.toBeNull()

    manager.closeOverflowMenus()

    expect(document.querySelector('[data-testid="block-actions-menu"]')).toBeNull()
    button.click()
    expect(document.querySelector('[data-testid="block-actions-menu"]')).not.toBeNull()
  } finally {
    manager.closeOverflowMenus()
    inner.remove()
  }
})

it('blockCommandText reads the header, and the recorded command when the ack landed', () => {
  const container = document.createElement('div')
  const el = createCommandBlock(
    'command',
    1,
    'ssh pi@host',
    '~',
    '',
    '',
    10,
    0,
    'success',
    () => container,
    noopSelect,
    freshStore(),
    'shell',
  )
  expect(blockCommandText(el)).toBe('ssh pi@host')
  el.dataset.recordedCommand = 'ssh pi@***'
  expect(blockCommandText(el)).toBe('ssh pi@***')
})

it('selectBlock is a non-toggle single-select: the id and the class move together', () => {
  const inner = document.createElement('div')
  const liveContainer = document.createElement('div')
  inner.appendChild(liveContainer)
  const manager = new BlockManager(inner, liveContainer, { snapshotStore: freshStore() })
  manager.startBlock('a', '~', 0)
  const a = closeRunningBlock(manager)!.el
  manager.startBlock('b', '~', 0)
  const b = closeRunningBlock(manager)!.el

  manager.selectBlock(a)
  expect(a.classList.contains('cmd-block-selected')).toBe(true)
  expect(manager.selectedBlockId).toBe(manager.blocks.find((r) => r.el === a)?.id ?? null)

  // Selecting the SAME block again does not toggle it off.
  manager.selectBlock(a)
  expect(a.classList.contains('cmd-block-selected')).toBe(true)

  // Selecting another moves the selection.
  manager.selectBlock(b)
  expect(a.classList.contains('cmd-block-selected')).toBe(false)
  expect(b.classList.contains('cmd-block-selected')).toBe(true)
  expect(manager.selectedBlockId).toBe(manager.blocks.find((r) => r.el === b)?.id ?? null)
})

// ── What the freeze keeps for the store (nocx-2f0f) ───────────────────────

// ── a block is a block, whoever submitted it (nocx-9sqii, criterion 3) ────
//
// The assistant's command stays an ORDINARY top-level block. That claim is
// only worth something if it is checked by the SAME assertions a person's
// block is checked by — a separate "and the agent's block also works" test
// is written from the implementation and passes for whatever was built.
//
// So this runs one set over both authors. What differs between them is the
// author badge and nothing else, and that difference is asserted here too so
// the sameness is not sameness by accident.
describe.each(['shell', 'agent'] as const)('a %s-authored block', (author) => {
  const build = (parent: HTMLElement, command = 'cat -n a.txt') =>
    createCommandBlock(
      'command',
      1,
      command,
      '/repo',
      '',
      '<span class="term-line">     1\tfirst</span><span class="term-line">     2\tsecond</span>',
      120,
      0,
      'success',
      makeContainer(parent),
      noopSelect,
      freshStore(),
      author,
    )

  it('is selectable by clicking it', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    const el = build(parent)
    parent.appendChild(el)
    el.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    expect(el.classList.contains('cmd-block-selected')).toBe(true)
    parent.remove()
  })

  it('says what was run — the "what did I run" reading, off the block itself', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    const el = build(parent)
    expect(blockCommandText(el)).toBe('cat -n a.txt')
    expect(el.querySelector('.cmd-header-text')?.textContent).toBe('cat -n a.txt')
    parent.remove()
  })

  it('gives its output back with the line breaks put back — the copy path', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    const el = build(parent)
    expect(blockOutputText(el)).toBe('     1\tfirst\n     2\tsecond')
    parent.remove()
  })

  it('offers the overflow menu, with the same items', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    const el = build(parent)
    parent.appendChild(el)
    const btn = el.querySelector('[data-block-actions]') as HTMLElement
    expect(btn).not.toBeNull()
    btn.click()
    const items = Array.from(
      document.body.querySelectorAll('[data-testid="block-actions-menu"] .ui-context-menu__item'),
    ).map((i) => i.textContent)
    expect(items).toContain('Copy command')
    expect(items).toContain('Copy output')
    expect(items).toContain('Copy all')
    document.body.querySelector('[data-testid="block-actions-menu"]')?.remove()
    parent.remove()
  })

  it('is a top-level block of the ordinary kind — never nested inside a turn', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    const el = build(parent)
    parent.appendChild(el)
    expect(el.classList.contains('cmd-block')).toBe(true)
    expect(el.dataset.blockKind).toBe('command')
    expect(el.parentElement).toBe(parent)
    expect(el.closest('[data-answer-body]')).toBeNull()
    parent.remove()
  })

  it('carries the author mark when it is not the human, and none when it is', () => {
    const parent = document.createElement('div')
    document.body.appendChild(parent)
    const el = build(parent)
    const mark = el.querySelector<HTMLElement>('.ui-badge[data-author]')
    if (author === 'shell') expect(mark).toBeNull()
    else expect(mark?.dataset.author).toBe('agent')
    parent.remove()
  })
})

// ── ONE OWNER FOR THE HEADER'S RIGHT-HAND GROUP (nocx-hoeq3) ───────────────
//
// The owner put a `df` block and an assistant turn side by side and asked why
// the chips differ — their number, their placement — when nothing about a
// header is supposed to be per-kind except the WORDS (nocx-ex636).
//
// Two constructions were standing. The command's exit chip was built in
// createHeader and carried its own ok/fail modifier classes; the turn's was built
// again in the answer flow's close and carried neither. And a turn was handed
// `durationMs = null` at build and never given one afterwards, so its group
// held one chip where a command's holds two.
//
// So the assertions below are COMPARISONS between the two kinds rather than
// snapshots of either: a second construction cannot agree with the first by
// accident, and a chip that only one kind emits shows up as a difference in
// the group.
describe('the header states an outcome only when it is news (nocx-9bpeq.6, nocx-hoeq3)', () => {
  beforeAll(async () => {
    await shellHighlightReady
  })

  /** A manager whose clock is ours, so a turn's duration is a number this
   *  test chose rather than however long jsdom took. */
  function newManager(now: () => number = () => 0) {
    const inner = document.createElement('div')
    const liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    document.body.appendChild(inner)
    const manager = new BlockManager(inner, liveContainer, {
      snapshotStore: freshStore(),
      now,
    })
    return { inner, manager }
  }

  /** A settled command block, built the way the freeze path builds one. */
  function settledCommand(durationMs: number, exitCode: number): HTMLElement {
    return createCommandBlock(
      'command',
      1,
      'df -h',
      '/home/dev',
      '',
      '<span class="term-line">out</span>',
      durationMs,
      exitCode,
      exitCode === 0 ? 'success' : 'failure',
      () => document.createElement('div'),
      noopSelect,
      freshStore(),
      'shell',
    )
  }

  /** A turn driven to its close, on a clock that makes it take `ms`. */
  function closedTurn(ms: number, status: 'success' | 'failure' | 'cancelled' = 'success') {
    let t = 0
    const { manager } = newManager(() => t)
    const turn = manager.addAnswerBlock('how much disk is free?', '/home/dev')
    turn.append('41G free')
    t = ms
    turn.close(status, status === 'failure' ? 'the model did not answer' : undefined)
    return turn.el
  }

  const status = (el: HTMLElement) =>
    el.querySelector<HTMLElement>(
      ':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])',
    )
  const duration = (el: HTMLElement) =>
    el.querySelector<HTMLElement>(
      ':scope > .cmd-header .cmd-header-right > .ui-meta[data-column="duration"]',
    )

  it('a command that succeeded shows a check and its measured duration', () => {
    const el = settledCommand(27, 0)
    expect(el.dataset.outcome).toBe('success')
    expect(status(el)).toBeNull()
    expect(el.querySelector('[aria-label="Succeeded"]')).not.toBeNull()
    // Below a tenth of a second the figure reads `<0.1s` (spec 2026-09-15
    // §1.7 round 3) — `0.0s` read as "took no time" or "the timer is
    // broken" to a person watching it. The precise millisecond figure
    // this rounds away is the Meta's `title` instead.
    expect(duration(el)?.textContent).toBe('27ms')
    expect(duration(el)?.title).toBe('27ms')
  })

  it('a command that failed says so in the danger tone, and the row is marked failed', () => {
    const el = settledCommand(5, 1)
    expect(el.dataset.outcome).toBe('failure')
    expect(status(el)?.textContent).toBe('Exit 1')
    expect(status(el)?.dataset.tone).toBe('danger')
  })

  it('a command the person stopped reads cancelled, dim, with no danger tint (nocx-9bpeq.19)', () => {
    // Built with status 'cancelled' directly — BlockManager.freezeFromAttempt
    // is what derives it from `stopRequested` (see its own tests); this
    // isolates BLOCK_KIND_RULES.command's own reading of that status, spec
    // 2026-09-14 §3.1/§3.3: a cancelled command is something the person did,
    // never the danger tint a program's own failure gets.
    const el = createCommandBlock(
      'command',
      1,
      'sleep 30',
      '~',
      '',
      '',
      1200,
      130,
      'cancelled',
      () => document.createElement('div'),
      noopSelect,
      freshStore(),
      'shell',
    )
    expect(el.dataset.outcome).not.toBe('failure')
    expect(el.dataset.outcome).toBe('cancelled')
    expect(status(el)?.textContent).toBe('Stopped')
    expect(status(el)?.dataset.tone).toBe('dim')
  })

  it('a turn uses its own words through the same function', () => {
    const ok = closedTurn(1200, 'success')
    expect(ok.dataset.outcome).toBe('success')
    expect(status(ok)).toBeNull()
    expect(duration(ok)?.textContent).toBe('1.2s')

    const failed = closedTurn(10, 'failure')
    expect(failed.dataset.outcome).toBe('failure')
    expect(status(failed)?.textContent).toBe('failed')
    expect(status(failed)?.dataset.tone).toBe('danger')

    const stopped = closedTurn(10, 'cancelled')
    expect(stopped.dataset.outcome).toBe('cancelled')
    expect(status(stopped)?.textContent).toBe('stopped')
    expect(status(stopped)?.dataset.tone).toBe('dim')
  })

  it('a block with no outcome of its own states none, and carries no data-outcome', () => {
    for (const s of ['entered', 'unreconciled'] as const) {
      const el = createCommandBlock(
        'command',
        1,
        'ssh box',
        '~',
        '',
        '',
        null,
        null,
        s,
        () => document.createElement('div'),
        noopSelect,
        freshStore(),
        'shell',
      )
      expect(el.dataset.outcome).toBeUndefined()
      expect(status(el)).toBeNull()
      expect(el.querySelector('.ui-spinner')).toBeNull()
    }
  })

  it('settling twice restates the group rather than growing a second copy', () => {
    const el = settledCommand(27, 0)
    completeRestoredLike(el, 2, 40)
    expect(el.dataset.outcome).toBe('failure')
    expect(el.querySelectorAll(':scope > .cmd-header .cmd-header-right > .ui-meta').length).toBe(2)
    expect(status(el)?.textContent).toBe('Exit 2')
  })

  it('the ⋮ stays last in the group whatever settles after it', () => {
    const turn = closedTurn(1234)
    const right = turn.querySelector(':scope > .cmd-header .cmd-header-right')!
    expect(right.lastElementChild?.classList.contains('ui-icon-button')).toBe(true)
  })

  it('the prompt line names host and path as one element, and never an emoji (spec 2026-09-15 §2)', () => {
    const el = createCommandBlock(
      'command',
      1,
      'ls',
      '/srv/app/current',
      'dev@staging',
      '',
      3,
      0,
      'success',
      () => document.createElement('div'),
      noopSelect,
      freshStore(),
      'shell',
    )
    const where = el.querySelector<HTMLElement>(
      ':scope > .cmd-header > .cmd-header-meta > .ui-prompt-context',
    )!
    expect(
      [...where.querySelectorAll('.ui-prompt-context__part')].map((p) => p.textContent),
    ).toEqual(['dev@staging', '/srv/app/current'])
    expect(where.textContent).not.toMatch(/\p{Extended_Pictographic}/u)
  })

  it('a running block shows the kit spinner and no duration figure yet', () => {
    const el = createRunningBlock(
      1,
      'sleep 10',
      '~',
      '',
      () => document.createElement('div'),
      noopSelect,
      freshStore(),
    )
    const spinner = el.querySelector(':scope > .cmd-header .cmd-header-right > .ui-spinner')
    expect(spinner?.getAttribute('data-size')).toBe('sm')
    // Built with no ticker attached, so elapsed time never advances past
    // the one-tenth-of-a-second floor (BlockManager._startTicker is what
    // adds the duration once it does) — a figure that can only ever read
    // `0.0s` would say "this took no time" rather than "not yet measured"
    // (spec 2026-09-15 §1.7 round 3).
    expect(duration(el)).toBeNull()
    expect(el.dataset.outcome).toBeUndefined()
  })

  // ── The group's DOM order: word, a muted separator, duration — never
  // duration first (spec 2026-09-15 §4, nocx-9bpeq.12 round 5). Every test
  // above checked the word's and the duration's OWN text and tone but never
  // their order relative to each other, which is exactly how a block
  // reading "1.2s Exit 1" shipped unnoticed.
  const metaAndSepChildren = (right: HTMLElement): Element[] =>
    [...right.children].filter(
      (c) => c.classList.contains('ui-meta') || c.classList.contains('ui-meta__sep'),
    )

  it('a failed command reads Exit N, a separator, then the duration', () => {
    const el = settledCommand(1200, 1)
    const right = el.querySelector<HTMLElement>(':scope > .cmd-header .cmd-header-right')!
    const kids = metaAndSepChildren(right)
    expect(kids.map((c) => c.className)).toEqual(['ui-meta', 'ui-meta__sep', 'ui-meta'])
    expect(kids[0].textContent).toBe('Exit 1')
    expect((kids[0] as HTMLElement).dataset.tone).toBe('danger')
    // Meta's own separator vocabulary — never a raw `·` typed into the
    // surface — so it carries the same hidden-from-AT contract Meta's
    // internal separator does.
    expect(kids[1].getAttribute('aria-hidden')).toBe('true')
    expect(kids[1].textContent?.trim()).toBe('·')
    expect(kids[2].textContent).toBe('1.2s')
    expect((kids[2] as HTMLElement).dataset.column).toBe('duration')
  })

  it('a cancelled turn reads its dim word, a separator, then the duration — the same shape a failure uses', () => {
    const stopped = closedTurn(1500, 'cancelled')
    const right = stopped.querySelector<HTMLElement>(':scope > .cmd-header .cmd-header-right')!
    const kids = metaAndSepChildren(right)
    expect(kids.map((c) => c.className)).toEqual(['ui-meta', 'ui-meta__sep', 'ui-meta'])
    expect(kids[0].textContent).toBe('stopped')
    expect((kids[0] as HTMLElement).dataset.tone).toBe('dim')
    expect(kids[2].textContent).toBe('1.5s')
  })

  it('a successful command pairs a check with duration, without a separator', () => {
    const el = settledCommand(27, 0)
    const right = el.querySelector<HTMLElement>(':scope > .cmd-header .cmd-header-right')!
    expect(right.querySelector('.ui-meta__sep')).toBeNull()
    const kids = metaAndSepChildren(right)
    expect(kids).toHaveLength(1)
    // Below a tenth of a second: `<0.1s`, not `0.0s` (spec 2026-09-15 §1.7
    // round 3).
    expect(kids[0].textContent).toBe('27ms')
  })

  it('a running block reads bare "Running" until the first tenth of a second elapses', () => {
    // Built with no ticker attached (BlockManager._startTicker owns the
    // elapsed clock), so this is exactly the "not yet reached 0.1s" state
    // (spec 2026-09-15 §1.7 round 3): the word alone, no separator and no
    // figure that could only ever read `0.0s`.
    const el = createRunningBlock(
      1,
      'sleep 30',
      '~',
      '',
      () => document.createElement('div'),
      noopSelect,
      freshStore(),
    )
    const right = el.querySelector<HTMLElement>(':scope > .cmd-header .cmd-header-right')!
    const kids = metaAndSepChildren(right)
    expect(kids.map((c) => c.className)).toEqual(['ui-meta'])
    expect(kids[0].textContent).toBe('Running')
    expect((kids[0] as HTMLElement).dataset.tone).toBe('accent')
  })
})

describe('the block grant menu action', () => {
  // `[data-block-actions]` is the ⋮'s identity alone (nocx-9bpeq.12 round
  // 6): the running Stop control carries a separate, shared attribute
  // (`data-block-control`) for the block-selection/focus-bounce escape
  // hatch instead, so this plain selector is unique again.
  const menuItems = (el: HTMLElement): HTMLElement[] => {
    el.querySelector<HTMLElement>('[data-block-actions]')!.click()
    return Array.from(
      document.querySelectorAll<HTMLElement>(
        '[data-testid="block-actions-menu"] .ui-context-menu__item',
      ),
    )
  }

  afterEach(() => {
    // Escape closes the kit menu through the component itself; removing the
    // portalled node by hand would leave its Solid root, and the document
    // listeners it owns, alive.
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
  })

  it('marks running and finished blocks through one liveness-free action', () => {
    const container = document.createElement('div')
    const toggleGrant = vi.fn()
    const isActive = vi.fn(() => true)
    const running = createRunningBlock(
      1,
      'git status',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      { stop: vi.fn(), isActive, toggleGrant },
    )
    const finished = createCommandBlock(
      'command',
      2,
      'npm test',
      '~',
      '',
      '<span class="term-line">ok</span>',
      120,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      undefined,
      { stop: vi.fn(), isActive, toggleGrant },
    )
    document.body.append(running, finished)
    try {
      const runningGrant = menuItems(running).find((item) => item.dataset.itemId === 'grant')
      expect(runningGrant?.textContent).toBe('Ask about this block')
      isActive.mockClear()
      runningGrant?.click()
      expect(toggleGrant).toHaveBeenCalledWith(running)
      expect(isActive).not.toHaveBeenCalled()

      const finishedGrant = menuItems(finished).find((item) => item.dataset.itemId === 'grant')
      expect(finishedGrant?.textContent).toBe('Ask about this block')
      isActive.mockClear()
      finishedGrant?.click()
      expect(toggleGrant).toHaveBeenCalledWith(finished)
      expect(isActive).not.toHaveBeenCalled()
    } finally {
      running.remove()
      finished.remove()
    }
  })

  it('labels the same item unmark when the block is already granted', () => {
    const container = document.createElement('div')
    const el = createCommandBlock(
      'command',
      3,
      'pwd',
      '~',
      '',
      '<span class="term-line">/tmp</span>',
      120,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      undefined,
      {
        stop: vi.fn(),
        isActive: vi.fn(),
        isGranted: () => true,
        toggleGrant: vi.fn(),
      },
    )
    document.body.append(el)
    try {
      const grant = menuItems(el).find((item) => item.dataset.itemId === 'grant')
      expect(grant?.textContent).toBe('Unmark')
    } finally {
      el.remove()
    }
  })

  it('omits the grant action when the active target cannot consume grants', () => {
    const container = document.createElement('div')
    let available = false
    const grantsAvailable = vi.fn(() => available)
    const el = createCommandBlock(
      'command',
      30,
      'pwd',
      '~',
      '',
      '<span class="term-line">/tmp</span>',
      120,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      undefined,
      {
        stop: vi.fn(),
        isActive: vi.fn(),
        isGranted: () => true,
        grantsAvailable,
        toggleGrant: vi.fn(),
      },
    )
    document.body.append(el)
    try {
      const unavailableItems = menuItems(el)
      expect(unavailableItems.find((item) => item.dataset.itemId === 'grant')).toBeUndefined()
      expect(unavailableItems.map((item) => item.textContent)).toContain('Copy command')
      expect(grantsAvailable).toHaveBeenLastCalledWith()

      el.querySelector<HTMLButtonElement>('[data-block-actions]')!.click()
      available = true
      const availableItems = menuItems(el)
      expect(availableItems.find((item) => item.dataset.itemId === 'grant')?.textContent).toBe(
        'Unmark',
      )
    } finally {
      el.remove()
    }
  })

  it("a running block's Stop action calls the host once and closes its menu", () => {
    const container = document.createElement('div')
    const stop = vi.fn()
    const el = createRunningBlock(
      4,
      'npm test',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      { stop, isActive: vi.fn(() => true) },
    )
    document.body.append(el)
    try {
      const stopItem = menuItems(el).find((item) => item.dataset.itemId === 'stop')
      expect(stopItem?.textContent).toBe('Stop')
      stopItem!.click()
      expect(stop).toHaveBeenCalledTimes(1)
      expect(document.querySelector('[data-testid="block-actions-menu"]')).toBeNull()
    } finally {
      el.remove()
    }
  })

  it('rechecks liveness before Stop fires', () => {
    const container = document.createElement('div')
    const stop = vi.fn()
    let active = true
    const el = createRunningBlock(
      5,
      'npm test',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      { stop, isActive: () => active },
    )
    document.body.append(el)
    try {
      const stopItem = menuItems(el).find((item) => item.dataset.itemId === 'stop')
      active = false
      stopItem!.click()
      expect(stop).not.toHaveBeenCalled()
      expect(document.querySelector('[data-testid="block-actions-menu"]')).toBeNull()
    } finally {
      el.remove()
    }
  })

  it('uses supplied block liveness to gate Stop', () => {
    const container = document.createElement('div')
    const isActive = vi.fn(() => false)
    const el = createRunningBlock(
      6,
      'npm test',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      { stop: vi.fn(), isActive },
    )
    document.body.append(el)
    try {
      const items = menuItems(el)
      expect(items.find((item) => item.dataset.itemId === 'stop')).toBeUndefined()
      expect(isActive).toHaveBeenCalledWith(el)
    } finally {
      el.remove()
    }
  })

  it('a frozen block offers no Stop action', () => {
    const container = document.createElement('div')
    const el = createCommandBlock(
      'command',
      7,
      'npm test',
      '~',
      '',
      '<span class="term-line">ok</span>',
      120,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    document.body.append(el)
    try {
      expect(menuItems(el).find((item) => item.dataset.itemId === 'stop')).toBeUndefined()
    } finally {
      el.remove()
    }
  })

  it('rechecks the block before Stop fires when another command starts', () => {
    const container = document.createElement('div')
    const stop = vi.fn()
    let activeBlock: HTMLElement | null = null
    const actions = {
      stop,
      isActive: vi.fn((blockEl: HTMLElement) => blockEl === activeBlock),
    }
    const first = createRunningBlock(
      4,
      'npm test',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      actions,
    )
    const second = createRunningBlock(
      5,
      'git status',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      actions,
    )
    activeBlock = first
    document.body.append(first, second)
    try {
      const menu = menuItems(first)
      const stopItem = menu.find((item) => item.dataset.itemId === 'stop')
      expect(stopItem?.textContent).toBe('Stop')
      expect(actions.isActive).toHaveBeenCalledWith(first)

      activeBlock = second
      stopItem?.click()

      expect(actions.isActive).toHaveBeenLastCalledWith(first)
      expect(stop).not.toHaveBeenCalled()
    } finally {
      first.remove()
      second.remove()
    }
  })

  it('keeps an unwired host on its ordinary copy and wrap menu', () => {
    const container = document.createElement('div')
    const el = createCommandBlock(
      'command',
      6,
      'pwd',
      '~',
      '',
      '<span class="term-line">/repo</span>',
      10,
      0,
      'success',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
    )
    document.body.appendChild(el)
    try {
      const items = menuItems(el)
      const labels = items.map((item) => item.textContent)
      expect(labels).toEqual(
        expect.arrayContaining(['Copy command', 'Copy output', 'Copy all', 'Wrap lines']),
      )
      expect(items.find((item) => item.dataset.itemId === 'grant')).toBeUndefined()
      expect(items.find((item) => item.dataset.itemId === 'stop')).toBeUndefined()
    } finally {
      el.remove()
    }
  })
})

describe('tool step inspection', () => {
  it('opens the selected action reader only on demand', async () => {
    const read = vi.fn().mockResolvedValue({ kind: 'text', body: 'saved output', truncated: null })
    const inspect = vi.fn<(step: StepInspection) => void>()
    const { manager } = newManager(undefined, undefined, read, inspect)
    const turn = manager.addAnswerBlock('question', '/')
    turn.toolCall({
      tool: 'files.read',
      callId: 'call_1',
      actionEntryId: 'act-1',
      args: { path: 'file.txt' },
      effect: 'observe',
      opensBlock: false,
    })
    expect(read).not.toHaveBeenCalled()
    turn.el.querySelector<HTMLButtonElement>('button[aria-controls="sidebar"]')!.click()
    const [step] = inspect.mock.calls[0]
    expect(step.facts().payload).toContain('file.txt')
    expect(read).not.toHaveBeenCalled()
    expect(await step.read?.()).toMatchObject({ body: 'saved output' })
    expect(read).toHaveBeenCalledOnce()
    expect(read).toHaveBeenCalledWith('act-1')
  })
})

// ── The command row's sigil (spec 2026-09-15 §4, nocx-9bpeq.12) ───────────
describe('the command row sigil', () => {
  const c = (): HTMLElement => document.createElement('div')

  it('a command block draws the sigil before the command text, as a decorative glyph', () => {
    const el = createCommandBlock(
      'command',
      1,
      'go test ./internal/session',
      '~',
      '',
      '',
      10,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    const row = el.querySelector<HTMLElement>(':scope > .cmd-header > .cmd-header-command')
    expect(row).not.toBeNull()
    const children = [...row!.children]
    const sigil = row!.querySelector('svg')
    const text = row!.querySelector('.cmd-header-text')
    expect(sigil).not.toBeNull()
    expect(sigil?.getAttribute('aria-hidden')).toBe('true')
    expect(children.indexOf(sigil!)).toBeLessThan(children.indexOf(text!))
  })

  it('ask and tool kinds keep their row as it was — no sigil, no wrapper', () => {
    const inner = document.createElement('div')
    document.body.appendChild(inner)
    const manager = new BlockManager(inner, document.createElement('div'), {
      snapshotStore: freshStore(),
    })
    const h = manager.addAnswerBlock('q', '/')
    expect(h.el.querySelector('.cmd-header-command')).toBeNull()
    expect(h.el.querySelector('.cmd-header-sigil')).toBeNull()
  })

  it('the sigil never changes what blockCommandText reads', () => {
    const el = createCommandBlock(
      'command',
      1,
      'echo hello',
      '~',
      '',
      '',
      10,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    expect(blockCommandText(el)).toBe('echo hello')
    expect(el.querySelector('.cmd-header-text')?.textContent).toBe('echo hello')
  })
})

// ── The running block's Stop control (spec 2026-09-15 §4, nocx-9bpeq.12) ──
describe('the running block header controls', () => {
  it('is absent when no running actions were injected', () => {
    const container = document.createElement('div')
    const el = createRunningBlock(1, 'sleep 10', '~', '', () => container, noopSelect, freshStore())
    expect(
      el.querySelector(':scope > .cmd-header .cmd-header-right > [data-control="stop"]'),
    ).toBeNull()
  })

  it('is a native small IconButton with the Stop name while active', () => {
    const container = document.createElement('div')
    const stop = vi.fn()
    const el = createRunningBlock(
      1,
      'sleep 10',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      { stop, isActive: () => true },
    )
    const right = el.querySelector<HTMLElement>(':scope > .cmd-header .cmd-header-right')!
    const btn = right.querySelector<HTMLButtonElement>('[data-control="stop"]')
    expect(btn).not.toBeNull()
    expect(btn?.querySelector('svg')).not.toBeNull()
    expect(btn?.getAttribute('aria-label')).toBe('Stop')
    expect(btn?.dataset.size).toBe('sm')
    expect(btn?.tabIndex).toBe(0)
    expect(btn?.classList.contains('ui-icon-button')).toBe(true)
  })

  it('is present even when isActive is false AT CONSTRUCTION — the real manager assigns runningBlock only after this call returns (round 4, nocx-9bpeq.12)', () => {
    // terminal-content.ts's real `runningActions.isActive` reads
    // `blockManager.runningBlock`, and `BlockManager.startBlock` assigns
    // that only AFTER `createRunningBlock` returns (scrollback/blocks.ts).
    // So the real app's isActive is UNCONDITIONALLY false for the very
    // block being built, right up until construction finishes — an
    // `isActive: () => true` fixture never exercises that, and a `sleep 30`
    // in e2e showed the button never appearing because of exactly this: the
    // button's presence must not be gated on isActive at construction.
    const container = document.createElement('div')
    const stop = vi.fn()
    let assigned = false
    const el = createRunningBlock(
      1,
      'sleep 30',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      { stop, isActive: () => assigned },
    )
    // The moment `startBlock` would assign `this._runningBlock = rec`.
    assigned = true

    const btn = el.querySelector<HTMLButtonElement>(
      ':scope > .cmd-header .cmd-header-right > [data-control="stop"]',
    )
    expect(btn).not.toBeNull()
    btn!.click()
    expect(stop).toHaveBeenCalledTimes(1)
  })

  it('calls stop() only while the block is still active, and never selects the block', () => {
    const container = document.createElement('div')
    const stop = vi.fn()
    let active = true
    const el = createRunningBlock(
      1,
      'sleep 10',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
      'shell',
      { stop, isActive: () => active },
    )
    document.body.appendChild(el)
    const btn = el.querySelector<HTMLButtonElement>(
      ':scope > .cmd-header .cmd-header-right > [data-control="stop"]',
    )!

    // The same escape hatch the ⋮ button uses (blocks.ts wireBlockSelection,
    // terminal-content.ts's focus-bounce exception) — reused, not
    // duplicated — through the shared `data-block-control` attribute, never
    // `data-block-actions`, which is the ⋮'s own identity alone
    // (nocx-9bpeq.12 round 6).
    expect(btn.getAttribute('data-block-control')).toBe('stop')
    expect(btn.hasAttribute('data-block-actions')).toBe(false)
    btn.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    btn.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    expect(el.classList.contains('cmd-block-selected')).toBe(false)

    btn.click()
    expect(stop).toHaveBeenCalledTimes(1)

    active = false
    btn.click()
    expect(stop).toHaveBeenCalledTimes(1)
    el.remove()
  })

  it('is removed once the block settles, whatever settles it (round 4, nocx-9bpeq.12)', () => {
    const el = createRunningBlock(
      1,
      'sleep 30',
      '~',
      '',
      () => document.createElement('div'),
      noopSelect,
      freshStore(),
      'shell',
      { stop: vi.fn(), isActive: () => true },
    )
    const right = el.querySelector<HTMLElement>(':scope > .cmd-header .cmd-header-right')!
    expect(right.querySelector('[data-control="stop"]')).not.toBeNull()

    settleBlockOutcome(el, 'command', 1200, { status: 'success', exitCode: 0 })

    expect(right.querySelector('[data-control="stop"]')).toBeNull()
    expect(right.querySelector('[data-control="interrupt"]')).toBeNull()
    expect(el.querySelector('.cmd-header')?.hasAttribute('data-variant')).toBe(false)
  })

  it('keeps overflow identity unique and gives every running control the focus-bounce exclusion', () => {
    // Round 4 gave Stop the ⋮'s OWN identity (`data-block-actions`), which
    // made a bare `querySelector('[data-block-actions]')` — how the rest of
    // the repo (a dozen e2e specs, restored-block.test.ts,
    // turn-children.test.ts, terminal-content.ts's focus-bounce check) names
    // "the block's ⋮" — return Stop instead, since it is appended first.
    // Fixed at the source: `data-block-actions` names the ⋮ alone again;
    // Stop and the ⋮ share a SEPARATE attribute, `data-block-control`, for
    // the one thing they actually have in common (leave selection and
    // focus-bounce alone).
    const el = createRunningBlock(
      1,
      'sleep 30',
      '~',
      '',
      () => document.createElement('div'),
      noopSelect,
      freshStore(),
      'shell',
      { stop: vi.fn(), isActive: () => true },
    )
    document.body.appendChild(el)

    const withActions = el.querySelectorAll('[data-block-actions]')
    expect(withActions).toHaveLength(1)
    expect((withActions[0] as HTMLElement).classList.contains('ui-icon-button')).toBe(true)
    expect((withActions[0] as HTMLElement).getAttribute('aria-label')).toBe('Block actions')

    const withControl = el.querySelectorAll('[data-block-control]')
    expect(withControl).toHaveLength(2)
    expect(
      [...withControl].every(
        (c) =>
          (c as HTMLElement).classList.contains('ui-icon-button') ||
          (c as HTMLElement).classList.contains('ui-button'),
      ),
    ).toBe(true)

    // Clicking Stop stays inert to selection (blocks.ts's own mechanism,
    // `wireBlockSelection`'s `mine()`) — and carries the exact attribute the
    // pane's focus-bounce listener (terminal-content.ts) keys on, which is
    // as far as this file can assert that mechanism without terminal-
    // content.ts's own owner.
    const stopBtn = el.querySelector<HTMLButtonElement>(
      ':scope > .cmd-header .cmd-header-right > [data-control="stop"]',
    )!
    expect(stopBtn.getAttribute('data-block-control')).toBe('stop')
    stopBtn.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    stopBtn.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    expect(el.classList.contains('cmd-block-selected')).toBe(false)

    el.remove()
  })
})

// ── setBlockWhere — the prompt line restated in place (spec 2026-09-15 §3
// seam, nocx-9bpeq.12) ─────────────────────────────────────────────────────
describe('setBlockWhere', () => {
  const c = (): HTMLElement => document.createElement('div')

  it('re-renders the prompt line with a home and a branch, on the SAME element', () => {
    const el = createCommandBlock(
      'command',
      1,
      'git status',
      '/home/dev/repos/nocx',
      '',
      '',
      10,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    const before = el.querySelector('.ui-prompt-context')
    expect(before?.textContent).toBe('/home/dev/repos/nocx')

    setBlockWhere(el, { home: '/home/dev', branch: 'main' })

    const after = el.querySelector('.ui-prompt-context')
    expect(after).toBe(before) // restated in place, not replaced
    expect(after?.textContent).toBe('~/repos/nocx')
    expect(after?.querySelector('[data-part="path"]')?.textContent).toBe('~/repos/nocx')
    // A finished block keeps its branch in the prompt line's title, not
    // inline: the history reads path-only, as the reference screen does.
    expect(after?.getAttribute('title')).toBe('~/repos/nocx · main')
  })

  it('keeps the location it was built with when restating for a home', () => {
    const el = createCommandBlock(
      'command',
      1,
      'deploy',
      '/srv/www',
      'user@server',
      '',
      10,
      0,
      'success',
      c,
      noopSelect,
      freshStore(),
      'shell',
    )
    setBlockWhere(el, { branch: 'release' })
    const where = el.querySelector('.ui-prompt-context')!
    expect(where.querySelector('[data-part="host"]')?.textContent).toBe('user@server')
    expect(where.querySelector('[data-part="branch"]')).toBeNull()
  })

  it('does nothing to a block with no prompt line to restate', () => {
    const el = document.createElement('div')
    el.className = 'cmd-block'
    expect(() => setBlockWhere(el, { branch: 'main' })).not.toThrow()
  })
})

describe('backend-owned block rows', () => {
  const row = (text: string): Row =>
    wireRowOf(Array.from(text, (char) => [char, 1, true] as CellSpec))

  function newManager(reserve?: boolean) {
    const inner = document.createElement('div')
    const liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    document.body.appendChild(inner)
    const manager = new BlockManager(inner, liveContainer, {
      snapshotStore: freshStore(),
      paintStoredRows: (block, rows) =>
        paintStoredRows(block, rows, { metric: null, palette: DEFAULT_SNAPSHOT, reserve }),
    })
    return { inner, manager, liveContainer }
  }

  it('accepts an advancing output mark that removes all echo without accepting its stale predecessor', () => {
    const { manager, inner } = newManager()
    const rec = manager.startBlock('echo', '~', 0)
    manager.bindAttempt('echo-only')
    const body = [0, 1].map((from) => JSON.stringify({ from, row: { text: 'echo' } })).join('\n')
    const previous = parseStoredBlockRows(body, { truncated: null, payload: {} }, 'same')
    const next = parseStoredBlockRows(
      body,
      { truncated: null, payload: { outputStartRow: 2 } },
      'same',
    )
    try {
      manager.applyStoredRows('echo-only', previous)
      manager.applyStoredRows('echo-only', next)
      expect(rec.storedRows).toBe(next)
      expect(rec.el.querySelector('.cmd-output')).toBeNull()
      manager.applyStoredRows('echo-only', previous)
      expect(rec.storedRows).toBe(next)
    } finally {
      manager.dispose()
      inner.remove()
    }
  })

  it.each([false, true])(
    'accepts full retention eviction with unchanged durable end (pending=%s)',
    (pending) => {
      const { manager, inner } = newManager()
      const previous = {
        lines: [0, 1].map((from) => ({ from, row: row(`retained-${from}`) })),
        artifactVersion: 'same',
        droppedRows: 0,
        lostRows: 0,
        truncated: null,
        firstRow: 0,
        lastRow: 1,
        endRow: 2,
        rowCount: 2,
        retainedRanges: [{ from: 0, to: 2 }],
      }
      const evicted = {
        ...previous,
        lines: [],
        firstRow: 0,
        lastRow: 0,
        rowCount: 0,
        retainedRanges: [],
      }
      let rec
      try {
        if (!pending) {
          rec = manager.startBlock('stream', '~', 0)
          manager.bindAttempt('evicted')
        }
        manager.applyStoredRows('evicted', previous)
        if (rec) expect(blockOutputText(rec.el)).toBe('retained-0\nretained-1')
        manager.applyStoredRows('evicted', evicted)
        if (!rec) {
          rec = manager.startBlock('stream', '~', 0)
          manager.bindAttempt('evicted')
        }
        expect(rec.storedRows?.lines).toEqual([])
        expect(rec.storedRows?.retainedRanges).toEqual([])
        expect(blockOutputText(rec.el)).toBe('')
        expect(rec.el.querySelector('.cmd-output')).toBeNull()
      } finally {
        manager.dispose()
        inner.remove()
      }
    },
  )

  it('clears evicted live ink while preserving an unloaded retained body', () => {
    const { manager, inner } = newManager(false)
    const rec = manager.startBlock('stream', '~', 0)
    manager.bindAttempt('unloaded')
    const previous = {
      lines: [0, 1].map((from) => ({ from, row: row(`old-${from}`) })),
      artifactVersion: 'same',
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
      firstRow: 0,
      lastRow: 1,
      endRow: 2,
      rowCount: 2,
      retainedRanges: [{ from: 0, to: 2 }],
    }
    const unloaded = {
      ...previous,
      lines: [],
      firstRow: 2,
      lastRow: 3,
      endRow: 4,
      retainedRanges: [{ from: 2, to: 4 }],
    }
    try {
      manager.applyStoredRows('unloaded', previous)
      const body = rec.el.querySelector('.cmd-output')
      expect(body?.textContent).toBe('old-0old-1')
      manager.applyStoredRows('unloaded', unloaded)
      expect(rec.el.querySelector('.cmd-output')).toBe(body)
      expect(body?.textContent).toBe('')
      expect(body?.getAttribute('data-rows-count')).toBe('2')
      expect(rec.storedRows?.lines).toEqual([])
      expect(blockOutputText(rec.el)).toBe('')
      expect(rec.el.querySelector('[data-output-empty]')).toBeNull()
      manager.applyStoredRows('unloaded', previous)
      expect(rec.storedRows?.endRow).toBe(4)
      expect(body?.textContent).toBe('')
      manager.applyStoredRows('unloaded', {
        ...unloaded,
        lines: [2, 3].map((from) => ({ from, row: row(`new-${from}`) })),
      })
      expect(blockOutputText(rec.el)).toBe('new-2\nnew-3')
      expect(body?.textContent).toBe('new-2new-3')
    } finally {
      manager.dispose()
      inner.remove()
    }
  })

  it('paints a replacement artifact that holds fewer rows instead of keeping a stale cache', () => {
    const { manager, inner } = newManager()
    const rec = manager.startBlock('stream', '~', 0)
    manager.bindAttempt('replaced')
    const artifact = (count: number, label: string, version: string) =>
      parseStoredBlockRows(
        Array.from({ length: count }, (_, from) =>
          JSON.stringify({ from, row: row(`${label}-${from}`) }),
        ).join('\n'),
        { state: 'sealed', truncated: null, payload: {} },
        version,
      )
    try {
      manager.applyStoredRows('replaced', artifact(4, 'old', 'old-artifact'))
      expect(blockOutputText(rec.el)).toBe('old-0\nold-1\nold-2\nold-3')
      // A replacement artifact's rows share no index with the cache it
      // replaces, so a shorter one is what the store holds now — not an older
      // read of the same rows.
      manager.applyStoredRows('replaced', artifact(2, 'new', 'new-artifact'))
      expect(rec.storedRows?.lines.map((line) => line.from)).toEqual([0, 1])
      expect(blockOutputText(rec.el)).toBe('new-0\nnew-1')
    } finally {
      manager.dispose()
      inner.remove()
    }
  })

  it('keeps the real input focused without focus transitions while retained output grows', () => {
    const { manager, inner, liveContainer } = newManager()
    const input = document.createElement('textarea')
    liveContainer.append(input)
    manager.startBlock('printf rows', '~', 0)
    manager.bindAttempt('entry-focus')
    input.focus()
    const focus = vi.fn()
    const blur = vi.fn()
    input.addEventListener('focus', focus)
    input.addEventListener('blur', blur)
    try {
      for (let count = 1; count <= 4; count += 1) {
        manager.applyStoredRows('entry-focus', {
          lines: Array.from({ length: count }, (_, from) => ({ from, row: row(`row ${from}`) })),
          droppedRows: count > 2 ? 1 : 0,
          lostRows: 0,
          truncated: null,
        })
        expect(document.activeElement).toBe(input)
        expect(manager.runningBlock!.el.lastChild).toBe(liveContainer)
      }
      expect(focus).not.toHaveBeenCalled()
      expect(blur).not.toHaveBeenCalled()
      const other = document.createElement('button')
      inner.append(other)
      other.focus()
      expect(document.activeElement).toBe(other)
      expect(blur).toHaveBeenCalledOnce()
      input.focus()
      expect(focus).toHaveBeenCalledOnce()
    } finally {
      manager.dispose()
      inner.remove()
    }
  })

  it('accepts pending and newer rows while hidden, then paints only the latest on the current owner', () => {
    const { manager, inner } = newManager()
    const earlier = {
      lines: [{ from: 0, row: row('earlier') }],
      artifactVersion: 'grew',
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
      firstRow: 0,
      lastRow: 0,
      endRow: 1,
      rowCount: 1,
      retainedRanges: [{ from: 0, to: 1 }],
    }
    const latest = {
      ...earlier,
      lines: [...earlier.lines, { from: 1, row: row('latest') }],
      lastRow: 1,
      endRow: 2,
      rowCount: 2,
      retainedRanges: [{ from: 0, to: 2 }],
    }
    try {
      manager.setVisible(false)
      manager.applyStoredRows('entry-hidden', earlier)
      const rec = manager.startBlock('printf rows', '~', 0)
      manager.bindAttempt('entry-hidden')
      expect(rec.storedRows).toBe(earlier)
      expect(rec.el.querySelector('.cmd-output')).toBeNull()
      manager.applyStoredRows('entry-hidden', latest)
      manager.applyStoredRows('entry-hidden', earlier)
      expect(rec.storedRows).toBe(latest)
      const old = rec.el
      closeRunningBlock(manager)
      expect(rec.el).not.toBe(old)
      expect(rec.el.querySelector('.cmd-output')).toBeNull()
      manager.setVisible(true)
      expect(
        blockOutputText(rec.el)
          .split('\n')
          .map((line) => line.trimEnd()),
      ).toEqual(['earlier', 'latest'])
      expect(old.querySelector('.cmd-output')).toBeNull()
    } finally {
      manager.dispose()
      inner.remove()
    }
  })

  it("releases the live region only when it is the freezing block's own (nocx-3wmve)", () => {
    const inner = document.createElement('div')
    const liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    document.body.appendChild(inner)
    const manager = new BlockManager(inner, liveContainer, {
      snapshotStore: freshStore(),
      paintStoredRows: (block, rows) =>
        paintStoredRows(block, rows, { metric: null, palette: DEFAULT_SNAPSHOT }),
    })
    const completed = {
      id: 'att-a',
      domain: mintDomain({
        lane: 'test-lane',
        lifecycle: 'prompt_ready',
        domain: 'test-domain',
        epoch: 1,
      }) as IntegrationDomain,
      state: 'completed' as const,
      exitCode: 0,
      fence: 'a'.repeat(64),
    }
    try {
      // A runs, completes, and waits for its block.closed (the sealed rows are
      // still on the wire, which is what the freeze now waits for).
      manager.startBlock('printf a', '~', 0)
      manager.bindAttempt('att-a')
      manager.freezeFromAttempt(completed, 0)
      // B starts and the live region becomes B's body.
      const b = manager.startBlock('printf b', '~', 0)
      manager.bindAttempt('att-b')
      expect(liveContainer.parentElement).toBe(b.el)

      // A's close lands while B owns the grid. It may not take B's region.
      manager.blockClosed('att-a')

      expect(liveContainer.parentElement).toBe(b.el)
      expect(b.el.contains(liveContainer)).toBe(true)
    } finally {
      inner.remove()
      manager.dispose()
    }
  })

  it('enters the reader hold before any DOM change of the freeze (nocx-3wmve)', () => {
    const inner = document.createElement('div')
    const liveContainer = document.createElement('div')
    inner.appendChild(liveContainer)
    document.body.appendChild(inner)
    const order: string[] = []
    const manager = new BlockManager(inner, liveContainer, {
      snapshotStore: freshStore(),
      paintStoredRows: (block, rows) =>
        paintStoredRows(block, rows, { metric: null, palette: DEFAULT_SNAPSHOT }),
      holdReaderPlace: (mutate) => {
        order.push('hold')
        mutate()
      },
    })
    const insert = inner.insertBefore.bind(inner)
    inner.insertBefore = ((node: Node, child: Node | null) => {
      order.push('dom')
      return insert(node, child)
    }) as typeof inner.insertBefore
    const replace = inner.replaceChild.bind(inner)
    inner.replaceChild = ((node: Node, old: Node) => {
      order.push('dom')
      return replace(node, old)
    }) as typeof inner.replaceChild
    try {
      manager.startBlock('printf rows', '~', 0)
      manager.bindAttempt('entry-order')
      order.length = 0
      closeRunningBlock(manager)
      // The region leaving its block, the header going back and the element
      // swap are ONE change: every DOM move of the freeze happens inside the
      // hold, so the anchor is taken before the first of them.
      expect(order[0]).toBe('hold')
      expect(order).toContain('dom')
    } finally {
      inner.remove()
      manager.dispose()
    }
  })

  it('freezes a block whole: the element that arrives already carries its rows', () => {
    const { manager, inner } = newManager()
    manager.startBlock('printf rows', '~', 0)
    manager.bindAttempt('entry-whole')
    manager.applyStoredRows('entry-whole', {
      lines: [
        { from: 0, row: row('first line') },
        { from: 1, row: row('second line') },
      ],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    })
    try {
      // THE NODE THE SWAP HANDS OVER, AS IT ARRIVED. A reader scrolled into a
      // running command's output is reading rows of exactly this block, so a
      // block that arrives bodyless takes their place in the transcript away
      // for as long as the paint takes — and the first layout read in that
      // window clamps them to the top of the history (nocx-3wmve; measured in
      // e2e/scroll-anchor-while-running.spec.ts at scrollTop 5956 -> 2672).
      const arrived: Array<{ node: HTMLElement; body: boolean }> = []
      const replaceChild = inner.replaceChild.bind(inner)
      inner.replaceChild = ((node: Node, old: Node) => {
        if (node instanceof HTMLElement) {
          arrived.push({ node, body: node.querySelector('.cmd-output') !== null })
        }
        return replaceChild(node, old)
      }) as typeof inner.replaceChild
      closeRunningBlock(manager)
      expect(arrived).toHaveLength(1)
      expect(arrived[0].body, 'the frozen block arrived without its rows').toBe(true)
      expect(blockOutputText(arrived[0].node)).toContain('second line')
    } finally {
      manager.dispose()
      inner.remove()
    }
  })

  it('forgets hidden output after clear and disposal but keeps the clear-boundary owner', () => {
    const { manager, inner } = newManager()
    const rows = {
      lines: [{ from: 0, row: row('kept') }],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    }
    try {
      manager.setVisible(false)
      const removed = manager.startBlock('old', '~', 0)
      manager.bindAttempt('old')
      manager.applyStoredRows('old', rows)
      closeRunningBlock(manager)
      const kept = manager.startBlock('clear', '~', 1)
      manager.bindAttempt('keep')
      manager.applyStoredRows('keep', rows)
      manager.applyClearBoundary('keep')
      manager.setVisible(true)
      expect(removed.el.querySelector('.cmd-output')).toBeNull()
      expect(blockOutputText(kept.el)).toBe('kept')
      manager.setVisible(false)
      manager.applyStoredRows('keep', { ...rows, lines: [{ from: 1, row: row('unpainted') }] })
      manager.dispose()
      manager.setVisible(true)
      expect(blockOutputText(kept.el)).toBe('kept')
      expect(inner.querySelector('.cmd-output')).toBeNull()
    } finally {
      inner.remove()
    }
  })

  it('defers restored nested rows and unreadable notices until their pane returns', () => {
    const { manager, inner } = newManager()
    const restored = document.createElement('div')
    restored.className = 'cmd-block'
    const turn = document.createElement('div')
    turn.className = 'cmd-block'
    turn.append(restored)
    try {
      manager.setVisible(false)
      manager.paintStoredRows(restored, {
        lines: [{ from: 0, row: row('restored') }],
        droppedRows: 0,
        lostRows: 0,
        truncated: null,
      })
      manager.restorePast([turn])
      const rec = manager.startBlock('unreadable', '~', 0)
      manager.bindAttempt('unreadable')
      manager.markRowsUnreadable('unreadable', 'socket closed')
      expect(rec.rowsUnreadable).toBe('socket closed')
      expect(rec.el.querySelector('[data-output-unreadable]')).toBeNull()
      expect(restored.querySelector('.cmd-output')).toBeNull()
      manager.setVisible(true)
      expect(blockOutputText(restored)).toBe('restored')
      expect(rec.el.querySelector('[data-output-unreadable]')).not.toBeNull()
    } finally {
      manager.dispose()
      inner.remove()
    }
  })

  it('paints deferred restoration when ownership arrives after the pane was shown', () => {
    const { manager, inner } = newManager()
    const restored = document.createElement('div')
    restored.className = 'cmd-block'
    try {
      manager.setVisible(false)
      manager.paintStoredRows(restored, {
        lines: [{ from: 0, row: row('late restore') }],
        droppedRows: 0,
        lostRows: 0,
        truncated: null,
      })
      manager.setVisible(true)
      expect(restored.querySelector('.cmd-output')).toBeNull()
      manager.restorePast([restored])
      expect(blockOutputText(restored)).toBe('late restore')
    } finally {
      manager.dispose()
      inner.remove()
    }
  })

  it('replaces a restored eviction sentence when deferred rows paint', () => {
    const { manager, inner } = newManager()
    const restored = restoredBlock(
      {
        id: 1,
        command: 'printf rows',
        cwd: '~',
        location: '',
        durationMs: 10,
        exitCode: 0,
        status: 'success',
        body: null,
        author: 'shell',
        kind: 'command',
        entryId: 'entry-deferred',
      },
      DEFAULT_SNAPSHOT,
      () => inner,
      () => {},
      freshStore(),
    )
    try {
      manager.setVisible(false)
      manager.paintStoredRows(restored, {
        lines: [{ from: 0, row: row('real output') }],
        droppedRows: 0,
        lostRows: 0,
        truncated: null,
      })
      manager.restorePast([restored])
      expect(restored.querySelectorAll('.cmd-output')).toHaveLength(2)

      manager.setVisible(true)

      const outputs = [...restored.querySelectorAll('.cmd-output')]
      expect(outputs).toHaveLength(1)
      expect(outputs[0].textContent?.trimEnd()).toBe('real output')
      expect(restored.dataset.outputEvicted).toBeUndefined()
    } finally {
      manager.dispose()
      inner.remove()
    }
  })

  it('paints streamed rows while running and replaces them as history grows', () => {
    // A real row never carries a literal '\n' cell — the grid has no such
    // glyph, the break is the ROW BOUNDARY itself — so the fixture holds
    // plain row text and the newline blockOutputText must supply comes only
    // from joining `.term-grid-row` elements, never from an embedded
    // character (nocx-2v80t.3.19: a fixture that folded '\n' into the row
    // text let this pass through the untested `.term-line`-only fallback
    // while the painter's own rows went unread).
    const { manager } = newManager()
    manager.startBlock('printf rows', '/repo', 0)
    manager.applyStoredRows('entry-stream', {
      lines: [{ from: 0, row: row('first ') }],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    })
    manager.bindAttempt('entry-stream')
    expect(blockOutputText(manager.runningBlock!.el)).toBe('first ')

    manager.applyStoredRows('entry-stream', {
      lines: [
        { from: 0, row: row('first ') },
        { from: 1, row: row('second') },
      ],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    })
    expect(blockOutputText(manager.runningBlock!.el)).toBe('first \nsecond')

    const frozen = closeRunningBlock(manager, 1)!
    expect(blockOutputText(frozen.el)).toBe('first \nsecond')
  })

  it('a screen that grows takes its rows back out of the body (nocx-4y82c.1.1)', () => {
    // A pane that GROWS pulls rows back out of history onto the top of the
    // screen, so the painted screen has passed two fewer rows of the block.
    // The body must stop painting them — the grid shows them again, and a
    // hold that only ever widened left the same two lines in both bodies for
    // a frame (measured on webkit under load: `GET-207, GET-208` in the body
    // and the same two rows at the top of the grid).
    const { manager } = newManager()
    manager.startBlock('printf rows', '/repo', 0)
    manager.bindAttempt('entry-stream')
    const four = {
      lines: [
        { from: 0, row: row('first ') },
        { from: 1, row: row('second') },
        { from: 2, row: row('third ') },
        { from: 3, row: row('fourth') },
      ],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    }
    manager.applyStoredRows('entry-stream', four, 4)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('first \nsecond\nthird \nfourth')

    // The screen grew by two rows: two rows are back on it, and the body is
    // one continuous run again only if it stops at the row the screen's top
    // now names.
    expect(manager.holdStoredRows('entry-stream', 2)).toBe(true)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('first \nsecond')

    // And the screen departing them again paints them back in the same task.
    expect(manager.holdStoredRows('entry-stream', 4)).toBe(true)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('first \nsecond\nthird \nfourth')
    // A count that did not move is not a paint.
    expect(manager.holdStoredRows('entry-stream', 4)).toBe(false)
  })

  it('a paint handed the whole artifact shows only what the screen passed (nocx-4y82c.1.1)', () => {
    // The binding and the deferred-visibility flush both arrive at the one
    // paint door with the whole artifact — not the slice a delivery carries —
    // and a running block may show only the rows the painted screen has
    // passed. Measured on webkit under load: a late binding painted the full
    // 208 rows while the hold said 207, and the body showed the two rows the
    // grid still had.
    const { manager } = newManager()
    manager.startBlock('printf rows', '/repo', 0)
    manager.bindAttempt('entry-stream')
    const four = {
      lines: [
        { from: 0, row: row('first ') },
        { from: 1, row: row('second') },
        { from: 2, row: row('third ') },
        { from: 3, row: row('fourth') },
      ],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    }
    manager.applyStoredRows('entry-stream', four, 4)
    expect(manager.holdStoredRows('entry-stream', 2)).toBe(true)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('first \nsecond')

    manager.paintStoredRows(manager.runningBlock!.el, four)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('first \nsecond')
  })

  it("maps the hold through the artifact's own first row (nocx-4y82c.1.1)", () => {
    // `from` counts from the block's first output row, but a record whose head
    // was lost starts later: `from: 2` is the block's third row. Slicing by
    // the hold alone paints two rows past the painted screen, and the body
    // and the grid show the same lines — the overlap the gate's chromium run
    // caught as GET-207, GET-208 twice.
    const { manager } = newManager()
    manager.startBlock('printf rows', '/repo', 0)
    manager.bindAttempt('entry-stream')
    const late = {
      lines: [
        { from: 2, row: row('third ') },
        { from: 3, row: row('fourth') },
        { from: 4, row: row('fifth ') },
        { from: 5, row: row('sixth ') },
      ],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    }
    manager.applyStoredRows('entry-stream', late, 4)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('third \nfourth')

    expect(manager.holdStoredRows('entry-stream', 5)).toBe(true)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('third \nfourth\nfifth ')
  })

  it('places the hold in the stream coordinate the record uses (nocx-4y82c.1.10)', () => {
    // The block's first output row is `fromRow` in the ordered rows stream —
    // the coordinate a stored row's `from` uses — so a record numbered from a
    // later stream row must not be sliced as if it started at zero, and one
    // whose head was lost must still stop where the painted screen stops.
    const { manager } = newManager()
    manager.startBlock('printf rows', '/repo', 0)
    manager.bindAttempt('entry-stream')
    manager.setOutputStartAnchor(
      'entry-stream',
      {
        entryId: 'entry-stream',
        row: 2,
        fromRow: 5,
        screenRevision: 1,
        bufferKind: 'normal',
        bufferInstance: '1',
        cols: 80,
        rows: 24,
      },
      0,
    )
    const rows = (from: number, texts: string[]) => ({
      lines: texts.map((text, i) => ({ from: from + i, row: row(text) })),
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    })
    manager.applyStoredRows('entry-stream', rows(5, ['a', 'b', 'c', 'd', 'e']), 4)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('a\nb\nc\nd')

    // The head was lost: the record starts at stream row 7, two block rows on.
    manager.applyStoredRows('entry-stream', rows(7, ['c', 'd', 'e']), 4)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('c\nd')
  })

  it('a response parked before the binding keeps its hold (nocx-4y82c.1.1)', () => {
    // The delivery arrives before the attempt is bound: `blockForAttempt`
    // finds nothing, so the rows are parked — with the hold the painted frame
    // gave them. Draining the parking without it painted the whole artifact
    // over rows the grid still showed, and a quiet command kept the overlap
    // until its next frame, because binding never widens the hold.
    const { manager } = newManager()
    manager.startBlock('printf rows', '/repo', 0)
    const four = {
      lines: [
        { from: 0, row: row('first ') },
        { from: 1, row: row('second') },
        { from: 2, row: row('third ') },
        { from: 3, row: row('fourth') },
      ],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    }
    manager.applyStoredRows('entry-stream', four, 2)
    manager.bindAttempt('entry-stream')
    expect(blockOutputText(manager.runningBlock!.el)).toBe('first \nsecond')
  })

  it('a gapped artifact paints only the rows the screen passed (nocx-4y82c.1.1)', () => {
    // A capped artifact keeps a head and a tail with a gap (from 0, 1, 900,
    // 901). A pane that grew pulled 900-901 back onto the grid, so the hold is
    // 900; slicing by array length painted all four and duplicated the tail
    // over rows the grid was showing.
    const { manager } = newManager()
    manager.startBlock('printf rows', '/repo', 0)
    manager.bindAttempt('entry-stream')
    const gapped = {
      lines: [
        { from: 0, row: row('a') },
        { from: 1, row: row('b') },
        { from: 900, row: row('y') },
        { from: 901, row: row('z') },
      ],
      droppedRows: 898,
      lostRows: 0,
      truncated: 'cap' as const,
    }
    manager.applyStoredRows('entry-stream', gapped, 900)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('a\nb')

    // The tail comes back as the screen departs it.
    expect(manager.holdStoredRows('entry-stream', 901)).toBe(true)
    expect(blockOutputText(manager.runningBlock!.el)).toBe('a\nb\ny')
  })

  it('places a block from the anchor row, which is already absolute (nocx-4y82c.1.10)', () => {
    // A session that had scrolled before the command: the backend's
    // `screenRowAnchorLocked` emits `Row = base + cursorRow`, so `row` is
    // already absolute in the shared screen coordinate and adding the stream
    // counter (`fromRow`) again would place the block 80 rows too low.
    const { manager } = newManager()
    manager.startBlock('printf rows', '/repo', 0)
    manager.bindAttempt('entry-stream')
    manager.setOutputStartAnchor(
      'entry-stream',
      {
        entryId: 'entry-stream',
        row: 105,
        fromRow: 80,
        screenRevision: 5,
        bufferKind: 'normal',
        bufferInstance: '1',
        cols: 80,
        rows: 24,
      },
      0,
    )
    const emptyRow = { cells: [], wrap: false }
    const snapshot = {
      revision: 10,
      geometry: { cols: 80, rows: 24, cellWidthPx: 8, cellHeightPx: 17, revision: 10 },
      state: {
        bufferKind: 'normal',
        bufferInstance: '1',
        baseRow: 100,
        bracketedPaste: false,
        mouseTracking: false,
        pointerShape: null,
        title: null,
        cwd: null,
      },
      rows: [],
      rowAt: () => emptyRow,
    } as unknown as Parameters<typeof manager.acceptOutputStartFrame>[0]
    manager.acceptOutputStartFrame(snapshot)
    expect(manager.runningBlock!.outputStart).toBe(105)
  })

  it("keeps the body's order: its rows above the live region, on every growth (ADR-0091)", () => {
    // `paintStoredRows` replaces `.cmd-output` on each block.grew, so the rows
    // it appends land after the live region unless the seat is restored with
    // them — and then the command's older rows would be painted below its
    // newest, inside a block that is supposed to read top to bottom.
    const { manager, inner, liveContainer } = newManager()
    manager.startBlock('printf rows', '~', 0)
    manager.bindAttempt('entry-stream')
    manager.applyStoredRows('entry-stream', {
      lines: [
        { from: 0, row: row('first ') },
        { from: 1, row: row('second') },
      ],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    })
    const el = manager.runningBlock!.el
    expect(liveContainer.parentElement).toBe(el)
    expect(inner.children).toHaveLength(1)
    expect(el.lastElementChild).toBe(liveContainer)
    expect(el.querySelector(':scope > .cmd-output')?.nextElementSibling).toBe(liveContainer)
    // A second growth replaces the output element; the order is restored with it.
    manager.applyStoredRows('entry-stream', {
      lines: [
        { from: 0, row: row('first ') },
        { from: 1, row: row('second') },
        { from: 2, row: row('third ') },
      ],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    })
    expect(el.lastElementChild).toBe(liveContainer)
    expect(el.querySelectorAll(':scope > .cmd-output .term-grid-row')).toHaveLength(3)
    // And the freeze gives the region back to the stack, right after the block.
    const frozen = closeRunningBlock(manager)!
    expect(liveContainer.parentElement).toBe(inner)
    expect(liveContainer.previousElementSibling).toBe(frozen.el)
  })

  it('never lets a delivery whose durable end is behind the accepted one shrink a painted block', () => {
    // A block never shrinks below the rows it has accepted: the durable end a
    // delivery reports is what makes it the newer of the two, so a delivery
    // whose end is behind the accepted one can only be an older read.
    const { manager } = newManager()
    manager.startBlock('printf rows', '/repo', 0)
    manager.bindAttempt('entry-stream')

    manager.applyStoredRows('entry-stream', {
      lines: [
        { from: 0, row: row('first ') },
        { from: 1, row: row('second') },
      ],
      artifactVersion: 'grew',
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
      firstRow: 0,
      lastRow: 1,
      endRow: 2,
      rowCount: 2,
      retainedRanges: [{ from: 0, to: 2 }],
    })
    expect(blockOutputText(manager.runningBlock!.el)).toBe('first \nsecond')

    // The stale response: only the first row, as read before the second one
    // had appended.
    manager.applyStoredRows('entry-stream', {
      lines: [{ from: 0, row: row('first ') }],
      artifactVersion: 'grew',
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
      firstRow: 0,
      lastRow: 0,
      endRow: 1,
      rowCount: 1,
      retainedRanges: [{ from: 0, to: 1 }],
    })

    expect(blockOutputText(manager.runningBlock!.el)).toBe('first \nsecond')
  })

  it('bounds how many never-adopted entries it remembers, evicting the oldest (a lost running fact must not leak forever)', () => {
    // A block.grew/closed notification can arrive before bindAttempt names
    // the block it belongs to, and applyStoredRows stashes it pending.
    // Ordinarily bindAttempt drains it the moment binding happens — but
    // binding never happens for an attempt whose running fact is refused,
    // lost, or never reaches this pane, and nothing else visits the entry
    // to remove it. Nine such orphans, one past the ring's bound (8, same
    // as _fences): the oldest must be gone, the newest must still be here.
    const { manager } = newManager()
    const orphanIds = Array.from({ length: 9 }, (_, i) => `orphan-${i}`)
    for (const id of orphanIds) {
      manager.applyStoredRows(id, {
        lines: [{ from: 0, row: row(id) }],
        droppedRows: 0,
        lostRows: 0,
        truncated: null,
      })
    }

    manager.startBlock('printf rows', '/repo', 0)
    manager.bindAttempt(orphanIds[0])
    expect(manager.runningBlock!.storedRows).toBeUndefined()

    manager.startBlock('printf rows', '/repo', 1)
    manager.bindAttempt(orphanIds[orphanIds.length - 1])
    expect(manager.runningBlock!.storedRows?.lines).toEqual([
      { from: 0, row: row(orphanIds[orphanIds.length - 1]) },
    ])
  })

  it('a block whose rows could not be read keeps saying so across its freeze, and a later read takes it back (nocx-2v80t.3.27)', () => {
    const { manager } = newManager()
    manager.startBlock('printf rows', '/repo', 0)
    manager.bindAttempt('entry-unreadable')
    manager.markRowsUnreadable('entry-unreadable', 'socket closed')
    expect(
      manager.runningBlock!.el.querySelector('[data-output-unreadable]')?.textContent,
    ).toContain('could not be read')

    const frozen = closeRunningBlock(manager)!
    expect(frozen.el.querySelector('[data-output-unreadable]')).not.toBeNull()
    // Said once, however many reads failed.
    manager.markRowsUnreadable('entry-unreadable', 'socket closed again')
    expect(frozen.el.querySelectorAll('[data-output-unreadable]')).toHaveLength(1)

    manager.applyStoredRows('entry-unreadable', {
      lines: [{ from: 0, row: row('read at last') }],
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    })
    expect(frozen.rowsUnreadable).toBeUndefined()
  })

  it('does not paint terminal-buffer text when backend history is absent', () => {
    const { manager } = newManager()
    manager.startBlock('echo local', '/repo', 0)
    const frozen = closeRunningBlock(manager)!
    expect(frozen.el.querySelector('.cmd-output')).toBeNull()
  })
})

describe('accessible block structure (nocx-zg3k3.4.2)', () => {
  it('exposes each block as a named, keyboard-focusable group', () => {
    const container = document.createElement('div')
    const block = createRunningBlock(
      1,
      'echo hello',
      '~',
      '',
      () => container,
      noopSelect,
      freshStore(),
    )
    expect(block.getAttribute('role')).toBe('group')
    expect(block.tabIndex).toBe(0)
    expect(block.getAttribute('aria-label')).toContain('echo hello')
  })
})

// ADR-3kqrem7v: one header owns running controls in either DOM seat.
describe('running header keyboard ownership', () => {
  function runningHeader() {
    const grid = document.createElement('input')
    const interrupt = vi.fn()
    const stop = vi.fn()
    let active = true
    const returnToGrid = vi.fn(() => grid.focus())
    const el = createRunningBlock(
      1,
      'sleep 30',
      '~',
      '',
      () => document.body,
      noopSelect,
      freshStore(),
      'shell',
      {
        interrupt,
        stop,
        returnToGrid,
        isActive: () => active,
      },
    )
    document.body.append(grid, el)
    const header = el.querySelector<HTMLElement>('.cmd-header')!
    const controls = [...header.querySelectorAll<HTMLButtonElement>('[data-block-control]')]
    return {
      el,
      header,
      grid,
      controls,
      interrupt,
      stop,
      returnToGrid,
      deactivate: () => {
        active = false
      },
      dispose: () => {
        el.remove()
        grid.remove()
      },
    }
  }

  it('exposes one running header with Interrupt, Stop and overflow in native order', () => {
    const f = runningHeader()
    expect(f.header.dataset.variant).toBe('running')
    expect(f.controls.map((button) => button.getAttribute('aria-label'))).toEqual([
      'Interrupt',
      'Stop',
      'Block actions',
    ])
    expect(
      f.controls.every((button) => button.dataset.size === 'sm' && button.tabIndex === 0),
    ).toBe(true)
    expect(f.controls[0].getAttribute('aria-keyshortcuts')).toBe('Alt+F10')
    expect(f.controls[0].title).toContain('Ctrl+C')
    expect(f.header.querySelector('.cmd-header-text')?.getAttribute('title')).toBe('sleep 30')
    f.dispose()
  })

  it('interrupts separately from Stop and returns focus only while still active', () => {
    const f = runningHeader()
    f.controls[0].click()
    expect(f.interrupt).toHaveBeenCalledTimes(1)
    expect(f.stop).not.toHaveBeenCalled()
    expect(document.activeElement).toBe(f.grid)
    f.controls[1].click()
    expect(f.stop).toHaveBeenCalledTimes(1)
    f.deactivate()
    f.controls[0].click()
    expect(f.interrupt).toHaveBeenCalledTimes(1)
    f.dispose()
  })

  it('returns Escape and boundary Tab to grid but leaves inner Tab native, even when reseated', () => {
    const f = runningHeader()
    document.body.append(f.header)
    const press = (index: number, key: string, shiftKey = false) => {
      f.controls[index].focus()
      const event = new KeyboardEvent('keydown', { key, shiftKey, bubbles: true, cancelable: true })
      f.controls[index].dispatchEvent(event)
      return event.defaultPrevented
    }
    expect(press(0, 'Tab')).toBe(false)
    expect(press(1, 'Tab')).toBe(false)
    expect(press(1, 'Tab', true)).toBe(false)
    expect(press(2, 'Tab', true)).toBe(false)
    expect(f.returnToGrid).not.toHaveBeenCalled()
    expect(press(0, 'Tab', true)).toBe(true)
    expect(document.activeElement).toBe(f.grid)
    expect(press(2, 'Tab')).toBe(true)
    expect(document.activeElement).toBe(f.grid)
    expect(press(1, 'Escape')).toBe(true)
    expect(document.activeElement).toBe(f.grid)
    f.el.prepend(f.header)
    settleBlockOutcome(f.el, 'command', 1200, { status: 'success', exitCode: 0 })
    const calls = f.returnToGrid.mock.calls.length
    f.header
      .querySelector('[data-block-actions]')!
      .dispatchEvent(
        new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
      )
    expect(f.returnToGrid).toHaveBeenCalledTimes(calls)
    f.dispose()
  })
})
