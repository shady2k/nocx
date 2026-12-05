// @vitest-environment jsdom
//
// A turn reads in the order it happened (ADR-0040), asserted on the LIVE
// path — the scrollback the ask surface actually drives.
//
// The owner's report, twice. First: he asked how much disk was free and got,
// in this order, the question, a bare `▸ run` line carrying neither arguments
// nor result, the finished answer, and THEN — below the whole turn — the
// `df -h` block with the twelve lines the answer was distilled from. One
// causal sequence drawn as a different one. Then, once the block had been
// moved into place: a turn that ran commands drew as several top-level
// blocks, each repeating the question in its header under a `continued`
// badge. Then, in the same week: four calls drawn as `readScreen home/dev`,
// `blocks.list home/dev`, `blocks.read home/dev`, `blocks.read home/dev` —
// two reads of different finished commands, indistinguishable.
//
// Every assertion here reads DOCUMENT ORDER and the text a person actually
// reads, because that is the claim the product is making.

import { afterEach, describe, it, expect } from 'vitest'
import { BlockManager, type AnswerBlockHandle, type BlockRecord } from './blocks'
import { CommandSnapshotStore } from '../command-snapshot'
import { closeRunningBlock } from '../test-support/block-close'
import type { StepInspection } from './step-inspection'
import { snapshotForRows } from './block-rows'
import { wireRowOf, type CellSpec } from '../painter/fixtures'
import { mintDomain } from '../lifecycle/domains'

// Every manager a test built is disposed after it: a block still running when
// the test ends keeps its 100ms duration ticker alive, and that timer would
// otherwise fire into a torn-down jsdom (`document is not defined`).
const managers: BlockManager[] = []
afterEach(() => {
  for (const m of managers.splice(0)) m.dispose()
})

function newManager(
  sessionName?: (id: string) => string | null,
  inspectStep?: (step: StepInspection) => void,
) {
  const inner = document.createElement('div')
  document.body.appendChild(inner)
  const liveContainer = document.createElement('div')
  inner.appendChild(liveContainer)
  const manager = new BlockManager(inner, liveContainer, {
    snapshotStore: new CommandSnapshotStore(),
    sessionName,
    inspectStep,
  })
  managers.push(manager)
  return { inner, manager }
}

/** Every TOP-LEVEL block in the scrollback, as "kind:header". */
function topLevel(root: HTMLElement): string[] {
  return Array.from(root.children)
    .filter((c): c is HTMLElement => c.classList.contains('cmd-block'))
    .map((b) => `${b.dataset.blockKind ?? 'command'}:${headerOf(b)}`)
}

function headerOf(el: Element): string {
  return el.querySelector(':scope > .cmd-header .cmd-header-text')?.textContent ?? ''
}

/**
 * The turn's children, in DOM order, as "kind:what a person reads".
 *
 * A prose child is read from its body, a tool child from its header, a
 * command child from its header — which is exactly how a person meets them.
 */
function childrenOf(turn: HTMLElement): string[] {
  const box = turn.querySelector(':scope > .cmd-children')
  return Array.from(box?.children ?? []).map((c) => {
    const el = c as HTMLElement
    if (!el.classList.contains('cmd-block')) return el.className
    const kind = el.dataset.blockKind ?? 'command'
    if (kind === 'text') {
      const rows = Array.from(el.querySelectorAll('.term-line')).map((r) => r.textContent ?? '')
      return `text:${rows.join('\n')}`
    }
    return `${kind}:${headerOf(el)}`
  })
}

/** The ordinary path one `run` call takes to its seat (ALX-2838): the turn
 *  announces the call AND the action entry it will be recorded under, the
 *  command's block opens through the same path a person's line takes, and the
 *  authenticated start proves the block is that action's — only then does it
 *  take the step's place. Returns the block the start opened. */
function runCall(
  manager: BlockManager,
  turn: AnswerBlockHandle,
  actionEntryId = 'act-1',
): BlockRecord {
  if (!turn.el.dataset.entryId) turn.el.dataset.entryId = 'turn-1'
  const turnEntryId = turn.el.dataset.entryId
  turn.toolCall({
    callId: `c-${actionEntryId}`,
    tool: 'run',
    effect: 'mutate-destructive',
    opensBlock: true,
    actionEntryId,
  })
  const rec = manager.startBlock(COMMAND, '/repo', 0, 'agent')
  manager.seatActionBlock(rec, turnEntryId, actionEntryId)
  return rec
}

const QUESTION = 'Как мне проверить сколько места на диске?'
const COMMAND = 'df -h'
const SESSION = '9bb9a7602c27e8ba0741972c7049b54b'

describe('a turn draws the blocks it caused, in order', () => {
  it('joins saved and live CMD rows at the screen boundary and never reads the next owner', () => {
    let selected: StepInspection | undefined
    const { manager } = newManager(undefined, (step) => (selected = step))
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    const rec = runCall(manager, turn)
    manager.bindAttempt('command-entry')
    rec.stepTrigger!.click()

    const rows = (from: number, text: string[]) =>
      text.map((line, i) => ({
        from: from + i,
        row: wireRowOf(Array.from(line, (char) => [char, 1, true] as CellSpec)),
      }))
    const showFrame = (baseRow: number, text: string[], generation = 5): void => {
      const frame = snapshotForRows(rows(0, text))!
      manager.setStepOutputFrame({ ...frame, state: { ...frame.state, baseRow } }, generation)
    }
    const outputLines = () =>
      selected?.output
        ?.read()
        ?.split('\n')
        .map((line) => line.trimEnd())

    manager.setOutputStartAnchor(
      'command-entry',
      {
        entryId: 'command-entry',
        row: 12,
        fromRow: 100,
        screenRevision: 1,
        bufferKind: 'normal',
        bufferInstance: '1',
        cols: 24,
        rows: 4,
      },
      5,
    )
    showFrame(11, ['previous', 'first', 'second'])
    expect(outputLines()).toEqual(['first', 'second'])
    manager.applyStoredRows('command-entry', {
      lines: rows(100, ['first', 'second', 'third']),
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
    })
    showFrame(13, ['second', 'third'])
    expect(outputLines()).toEqual(['first', 'second', 'third'])

    showFrame(13, ['different session'], 6)
    expect(outputLines()).toEqual(['first', 'second', 'third'])

    showFrame(14, ['third', 'closing'])
    const domain = mintDomain({ lane: 'lane', lifecycle: 'running', domain: 'domain', epoch: 1 })!
    manager.freezeFromAttempt(
      {
        id: 'command-entry',
        domain,
        state: 'completed',
        exitCode: 0,
        fence: 'f'.repeat(64),
      },
      0,
    )
    showFrame(14, ['a new prompt'])
    expect(outputLines()).toEqual(['first', 'second', 'third', 'closing'])
    manager.applyStoredRows('command-entry', {
      lines: rows(100, ['first', 'second', 'third', 'closing']),
      droppedRows: 0,
      lostRows: 0,
      truncated: null,
      sealed: true,
    })
    manager.blockClosed('command-entry')
    manager.startBlock('next command', '/repo', 13)
    showFrame(13, ['next command'])
    expect(outputLines()).toEqual(['first', 'second', 'third', 'closing'])
  })

  it('seats an authenticated CMD where it was announced even when prose arrived first', () => {
    const { manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.el.dataset.entryId = 'turn-1'
    turn.append('before', 'before')
    turn.toolCall({
      callId: 'run',
      tool: 'session.run',
      effect: 'mutate-destructive',
      opensBlock: true,
      actionEntryId: 'act-delayed',
    })
    turn.append('after', 'after')
    const command = manager.startBlock(COMMAND, '/repo', 0, 'agent')
    expect(manager.seatActionBlock(command, 'turn-1', 'act-delayed')).toBe(true)
    turn.close('success')
    expect(childrenOf(turn.el)).toEqual(['text:before', `command:${COMMAND}`, 'text:after'])
  })

  it('keeps an authenticated command standalone when the original turn has been removed', () => {
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.el.dataset.entryId = 'removed'
    turn.toolCall({
      callId: 'run',
      tool: 'session.run',
      effect: 'mutate-destructive',
      opensBlock: true,
      actionEntryId: 'act-removed',
    })
    turn.el.remove()
    const command = manager.startBlock(COMMAND, '/repo', 0, 'agent')
    expect(manager.seatActionBlock(command, 'removed', 'act-removed')).toBe(false)
    expect(command.el.parentElement).toBe(inner)
  })

  it('keeps the same inspected CMD through parking, turn close, and block freeze', () => {
    const selections: StepInspection[] = []
    const { manager } = newManager(undefined, (step) => selections.push(step))
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    const command = runCall(manager, turn)
    manager.bindAttempt('attempt-1')
    const trigger = command.el.querySelector<HTMLButtonElement>('button[aria-controls="sidebar"]')!
    trigger.click()
    const [selection] = selections
    expect(selection.facts().outcome).toBe('running')

    manager.parkBlock('attempt-1')
    expect(selection.facts().outcome).toBe('parked')
    expect(turn.el.contains(command.el)).toBe(true)
    manager.unparkBlock('attempt-1')
    expect(selection.facts().outcome).toBe('running')

    turn.close('success')
    const frozen = closeRunningBlock(manager)
    expect(frozen).toBe(command)
    expect(turn.el.contains(command.el)).toBe(true)
    expect(command.el.contains(trigger)).toBe(true)
    expect(selection.facts().outcome).toBe('success')
  })

  it('never seats a command in another pane’s turn with the same model call id', () => {
    const source = newManager()
    const target = newManager()
    const started = {
      callId: 'reused',
      tool: 'session.run',
      effect: 'mutate-destructive' as const,
      opensBlock: true,
    }
    const first = source.manager.addAnswerBlock(QUESTION, '/repo')
    first.el.dataset.entryId = 'source-turn'
    first.toolCall({ ...started, actionEntryId: 'source-action' })
    const second = target.manager.addAnswerBlock(QUESTION, '/repo')
    second.el.dataset.entryId = 'target-turn'
    second.toolCall({ ...started, actionEntryId: 'target-action' })
    const command = target.manager.startBlock(COMMAND, '/repo', 0, 'agent')
    expect(target.manager.seatActionBlock(command, 'source-turn', 'source-action')).toBe(false)
    expect(command.el.parentElement).toBe(target.inner)
    expect(first.el.contains(command.el)).toBe(false)
    expect(second.el.contains(command.el)).toBe(false)
  })

  // ── acceptance 1 ────────────────────────────────────────────────────────
  it('prose, the command block with its output, then the prose written from it', () => {
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.el.dataset.entryId = 'turn-1'
    turn.append('Сейчас посмотрю.', 'text-1')
    // The command really runs, through the ordinary path a person's line takes.
    const rec = runCall(manager, turn)
    rec.el.appendChild(
      Object.assign(document.createElement('div'), {
        className: 'cmd-output',
        textContent: '41G free',
      }),
    )
    turn.append('41G свободно, занято 79%', 'text-2')
    turn.close('success')

    // ONE top-level block: the turn. The command is inside it.
    expect(topLevel(inner)).toEqual([`ask:${QUESTION}`])
    expect(childrenOf(turn.el)).toEqual([
      'text:Сейчас посмотрю.',
      `command:${COMMAND}`,
      'text:41G свободно, занято 79%',
    ])
    // And the command's real output is in the command's own block.
    const cmd = turn.el.querySelectorAll<HTMLElement>('.cmd-block')[1]
    expect(cmd.querySelector('.cmd-output')?.textContent).toBe('41G free')
  })

  // ── acceptance 2 — the case this whole epic started from ────────────────
  it('two calls to one tool with different arguments read differently', () => {
    const { manager } = newManager(() => 'home/dev')
    const turn = manager.addAnswerBlock('what have I been doing?', '/repo')
    for (const blockId of ['3', '4']) {
      turn.toolCall({
        callId: `c${blockId}`,
        tool: 'blocks.read',
        effect: 'observe',
        opensBlock: false,
        args: { sessionId: SESSION, blockId },
        resource: { kind: 'session', id: SESSION },
      })
    }
    turn.close('success')

    expect(childrenOf(turn.el)).toEqual([
      'tool:blocks.read sessionId=home/dev blockId=3',
      'tool:blocks.read sessionId=home/dev blockId=4',
    ])
  })

  it('a run of calls is a run of blocks — five calls are five, never a summary', () => {
    const { manager } = newManager(() => 'home/dev')
    const turn = manager.addAnswerBlock('what have I been doing?', '/repo')
    for (const tool of ['readScreen', 'blocks.list', 'blocks.read', 'files.read', 'git.status']) {
      turn.toolCall({
        callId: tool,
        tool,
        effect: 'observe',
        opensBlock: false,
        args: { sessionId: SESSION },
        resource: { kind: 'session', id: SESSION },
      })
    }
    turn.append('you have been reading logs')
    turn.close('success')

    expect(childrenOf(turn.el)).toEqual([
      'tool:readScreen sessionId=home/dev',
      'tool:blocks.list sessionId=home/dev',
      'tool:blocks.read sessionId=home/dev',
      'tool:files.read sessionId=home/dev',
      'tool:git.status sessionId=home/dev',
      'text:you have been reading logs',
    ])
  })

  // ── acceptance 3 ────────────────────────────────────────────────────────
  it("the run's command block is a child of its turn and keeps everything a block has", () => {
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    const rec = runCall(manager, turn)
    turn.append('41G free')
    turn.close('success')

    const box = turn.el.querySelector(':scope > .cmd-children')!
    expect(box.contains(rec.el)).toBe(true)
    // Selection keeps its renderer-local numeric id internally; no such
    // counter is a backend identity.
    expect(rec.el.dataset.blockId).toBeUndefined()
    expect(rec.el.dataset.entryId).toBeUndefined()
    expect(rec.id).not.toBe(turn.id)
    // Who ran it: the assistant, said out loud.
    expect(rec.el.querySelector('.ui-badge[data-author="agent"]')?.textContent).toBe('agent')
    // Its own ⋮.
    expect(rec.el.querySelector(':scope > .cmd-header [data-block-actions]')).not.toBeNull()

    // And it freezes with its own exit status, in place.
    const frozen = closeRunningBlock(manager, 3)
    expect(frozen).not.toBeNull()
    const cmd = box.querySelector<HTMLElement>('.cmd-block[data-block-kind="command"]')!
    expect(cmd.dataset.outcome).toBe('failure')
    expect(
      cmd.querySelector(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])')
        ?.textContent,
    ).toBe('Exit 3')
    // Selecting it selects IT, not the turn that contains it.
    cmd.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    expect(inner.querySelectorAll('.cmd-block-selected')).toHaveLength(1)
    expect(cmd.classList.contains('cmd-block-selected')).toBe(true)
  })

  it('a run of prose is a real block: its own id, its own selection, no header', () => {
    // ADR-0040: the header is simply not drawn — there is nothing to name it,
    // because the intent was the question. Everything else a block has, it
    // has.
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.append('first', 'text-1')
    turn.toolCall({ callId: 'c1', tool: 'files.read', effect: 'observe', opensBlock: false })
    turn.append('second', 'text-2')
    turn.close('success')

    const prose = Array.from(
      turn.el.querySelectorAll<HTMLElement>('.cmd-block[data-block-kind="text"]'),
    )
    expect(prose).toHaveLength(2)
    const ids = prose.map((p) => p.dataset.entryId)
    expect(ids).toEqual(['text-1', 'text-2'])
    expect(prose.every((p) => p.dataset.blockId === undefined)).toBe(true)
    // No header, and therefore no ⋮ and no chips of its own.
    for (const p of prose) expect(p.querySelector('.cmd-header')).toBeNull()
    // And it selects, on its own, like any other block.
    prose[1].dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    expect(inner.querySelectorAll('.cmd-block-selected')).toHaveLength(1)
    expect(prose[1].classList.contains('cmd-block-selected')).toBe(true)
  })

  // ── acceptance 4 ────────────────────────────────────────────────────────
  it('the question appears exactly once — no fragment, no continued badge', () => {
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.el.dataset.entryId = 'turn-1'
    turn.append('first', 'text-1')
    runCall(manager, turn)
    turn.append('second', 'text-2')
    turn.close('success')

    const headers = Array.from(inner.querySelectorAll('.cmd-header-text')).map(
      (h) => h.textContent ?? '',
    )
    expect(headers.filter((h) => h === QUESTION)).toHaveLength(1)
    expect(inner.querySelector('[data-turn-continuation]')).toBeNull()
    expect(inner.querySelector('[data-turn-fragment]')).toBeNull()
    // Both runs of prose are there, in order, as blocks of their own.
    expect(childrenOf(turn.el)).toEqual(['text:first', `command:${COMMAND}`, 'text:second'])
  })

  it('the command text appears exactly once in the whole scrollback', () => {
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    runCall(manager, turn)
    turn.append('41G free')
    turn.close('success')

    const mentions = Array.from(inner.querySelectorAll('.cmd-header-text')).filter((h) =>
      (h.textContent ?? '').includes(COMMAND),
    )
    expect(mentions).toHaveLength(1)
  })

  // ── acceptance 5 ────────────────────────────────────────────────────────
  it('a turn that made no calls is a question and its prose, one block', () => {
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock('who are you?', '/repo')
    turn.append('an assistant', 'text-1')
    turn.close('success', undefined, 'a-model')

    expect(topLevel(inner)).toEqual(['ask:who are you?'])
    expect(childrenOf(turn.el)).toEqual(['text:an assistant', 'cmd-answer-provenance'])
    expect(turn.el.dataset.outcome).toBe('success')
    expect(inner.querySelector('.cmd-answer-typing')).toBeNull()
    expect(inner.querySelector('.cmd-header-waiting')).toBeNull()
  })

  // ── acceptance 6 ────────────────────────────────────────────────────────
  it('a call announced twice renders once', () => {
    const { manager } = newManager(() => 'home/dev')
    const turn = manager.addAnswerBlock('read it', '/repo')
    const call = {
      callId: 'c1',
      tool: 'files.read',
      effect: 'observe' as const,
      args: { path: '/repo/a.txt' },
      opensBlock: false,
    }
    turn.toolCall(call)
    // The approved egress resume puts the same call through the pipeline
    // again, and the backend announces the same callId.
    turn.toolCall(call)
    turn.close('success')

    expect(childrenOf(turn.el)).toEqual(['tool:files.read path=/repo/a.txt'])
  })

  it('a run announced twice adopts one block, not two', () => {
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.el.dataset.entryId = 'turn-1'
    const call = {
      callId: 'c1',
      tool: 'run',
      effect: 'mutate-destructive' as const,
      opensBlock: true,
      actionEntryId: 'act-1',
    }
    turn.toolCall(call)
    turn.toolCall(call)
    const rec = manager.startBlock(COMMAND, '/repo', 0, 'agent')
    manager.seatActionBlock(rec, 'turn-1', 'act-1')
    turn.close('success')

    expect(childrenOf(turn.el)).toEqual([`command:${COMMAND}`])
    expect(topLevel(inner)).toEqual([`ask:${QUESTION}`])
  })

  it('a step with no proved start never takes a block — not even its own', () => {
    // THE SEAT IS KEYED BY THE ACTION, NOT BY ORDER (ALX-2838). A `run`
    // announcement reserves ITS action's seat. Nothing fills it until the
    // authenticated start proves the block belongs to that submission, and a
    // command that merely opened next can never take it.
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.el.dataset.entryId = 'turn-1'
    turn.toolCall({
      callId: 'call-A',
      tool: 'run',
      effect: 'mutate-destructive',
      opensBlock: true,
      actionEntryId: 'act-A',
    })
    // The command opens, unproven; an unrelated one opens after it.
    const unproven = manager.startBlock(COMMAND, '/repo', 0, 'agent')
    manager.startBlock('ls', '/repo', 0, 'agent')
    const seated = (): string[] =>
      Array.from(turn.el.querySelectorAll<HTMLElement>(':scope > .cmd-children > .cmd-block')).map(
        (el) => el.dataset.blockKind ?? 'command',
      )
    expect(seated()).toEqual([])
    // Opening a block is not proof, whatever the order: nothing moved the
    // step, and the unrelated command stayed where a person's line goes.
    expect(topLevel(inner)).toEqual([`ask:${QUESTION}`, `command:${COMMAND}`, 'command:ls'])
    // The start's proof — the caller's fact, never this manager's guess —
    // fills the seat, and only for the action that reserved it.
    expect(manager.seatActionBlock(unproven, 'turn-1', 'act-OTHER')).toBe(false)
    expect(manager.seatActionBlock(unproven, 'turn-1', 'act-A')).toBe(true)
    expect(seated()).toEqual(['command'])
    expect(topLevel(inner)).toEqual([`ask:${QUESTION}`, 'command:ls'])
    turn.close('success')
  })

  // ── acceptance 7 ────────────────────────────────────────────────────────
  it('a session no pane can name does not print the id', () => {
    const { manager } = newManager(() => null)
    const turn = manager.addAnswerBlock('what is on screen?', '/repo')
    turn.toolCall({
      callId: 'c1',
      tool: 'readScreen',
      effect: 'observe',
      opensBlock: false,
      args: { sessionId: SESSION },
      resource: { kind: 'session', id: SESSION },
    })
    turn.close('success')

    expect(childrenOf(turn.el)).toEqual(['tool:readScreen'])
    expect(turn.el.textContent).not.toContain(SESSION)
  })

  it('a window with no pane list at all still never prints the id', () => {
    const { manager } = newManager()
    const turn = manager.addAnswerBlock('what is on screen?', '/repo')
    turn.toolCall({
      callId: 'c1',
      tool: 'blocks.read',
      effect: 'observe',
      opensBlock: false,
      args: { sessionId: SESSION, blockId: '7' },
      resource: { kind: 'session', id: SESSION },
    })
    turn.close('success')

    // The other arguments survive: what is dropped is the unnameable
    // session, not the call.
    expect(childrenOf(turn.el)).toEqual(['tool:blocks.read blockId=7'])
    expect(turn.el.textContent).not.toContain(SESSION)
  })

  // ── the boundary is the backend's ───────────────────────────────────────
  it('the backend decides where one run of prose ends: chunks of one block stay one block', () => {
    const { manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.append('one ', 'text-1')
    turn.append('sentence', 'text-1')
    turn.append('a second run', 'text-2')
    turn.close('success')

    expect(childrenOf(turn.el)).toEqual(['text:one sentence', 'text:a second run'])
  })

  it('text written before a call stays above the block; text written after lands below it', () => {
    const { manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.append('before the call', 'text-1')
    runCall(manager, turn)
    turn.append('while it was still running', 'text-2')
    turn.append(' and after', 'text-2')
    turn.close('success')

    expect(childrenOf(turn.el)).toEqual([
      'text:before the call',
      `command:${COMMAND}`,
      'text:while it was still running and after',
    ])
  })

  it('the effect rides the wire onto the block — never derived from the tool name', () => {
    const { manager } = newManager()
    const turn = manager.addAnswerBlock('delete it', '/repo')
    turn.toolCall({
      callId: 'c1',
      tool: 'files.read',
      effect: 'mutate-destructive',
      args: { path: '/repo/a.txt' },
      opensBlock: false,
    })
    turn.close('success')

    const call = turn.el.querySelector<HTMLElement>('.cmd-block[data-block-kind="tool"]')!
    expect(call.dataset.effect).toBe('mutate-destructive')
  })

  it('the typing dots do not outlive a turn whose first content was a call', () => {
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    runCall(manager, turn)
    turn.append('41G free')
    turn.close('success')
    // The TURN's dots are gone with the turn. The query names the turn's OWN
    // stand-in, a direct child of its `.cmd-children`: a still-RUNNING command
    // (this sequence closes the turn while its run call's block is live) carries
    // its own stand-in in the live region, and since ADR-0091 that region is
    // inside that command block — which is inside the turn when the turn
    // claimed it, so a bare `.cmd-answer-typing` search would find the
    // command's, not the turn's.
    expect(turn.el.querySelector(':scope > .cmd-children > .cmd-answer-typing')).toBeNull()
    expect(inner.querySelector('.cmd-header-waiting')).toBeNull()
  })

  it('a run that never reached a command does not adopt the next block a person opens', () => {
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.toolCall({
      callId: 'c1',
      tool: 'run',
      effect: 'mutate-destructive',
      opensBlock: true,
      actionEntryId: 'act-1',
    })
    // The call was announced and the command never arrived — the run failed
    // between the two. The turn closes, and its seats die with it.
    turn.close('failure', 'the run tool could not reach the session')
    manager.startBlock('ls', '/repo', 0, 'shell')

    expect(topLevel(inner)).toEqual([`ask:${QUESTION}`, 'command:ls'])
    expect(childrenOf(turn.el)).toEqual(['cmd-answer-error'])
  })

  it('clearing the scrollback takes a turn and everything inside it', () => {
    const { inner, manager } = newManager()
    const turn = manager.addAnswerBlock(QUESTION, '/repo')
    turn.append('some prose', 'text-1')
    runCall(manager, turn)
    turn.close('success')

    manager.clearAll()
    expect(inner.querySelectorAll('.cmd-block')).toHaveLength(0)
  })
})
