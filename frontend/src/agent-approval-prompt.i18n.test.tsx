// @vitest-environment jsdom
/**
 * i18n tests for the approval question (nocx-dej6.3.8's review, defect 1).
 *
 * The surface built its title map and its scope list as module-level
 * literals, so every string in them was resolved once — while the module was
 * imported, which is before main.tsx bootstraps the locale from the persisted
 * setting. A window that starts in Russian therefore showed an English
 * question, and the only way to see it is to switch the catalogue BEFORE the
 * first render, which is what these tests do.
 */
import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest'
import { cleanup, render } from '@solidjs/testing-library'
import { AgentApprovalPrompt } from './agent-approval-prompt'
import type { AgentApprovalRequested } from './generated/agent.approvalRequested'
import { setActiveLocale } from './i18n/locale-model'

const ASK: AgentApprovalRequested = {
  runId: '7',
  attempt: 1,
  tool: 'files.read',
  callId: 'call_1',
  argHash: 'hash-a',
  arguments: '{"path":"/repo/a.txt"}',
  reason: 'policy',
  effect: 'observe',
  standing: { available: true, rule: 'df -h', code: '' },
  resource: { kind: 'path', id: '/repo/a.txt' },
}

function renderPrompt() {
  return render(() => <AgentApprovalPrompt open={true} ask={ASK} busy={false} onDecide={vi.fn()} />)
}

beforeEach(() => setActiveLocale('en'))
afterEach(() => {
  cleanup()
  setActiveLocale('en')
})

describe('the approval question is resolved in the language it is asked in', () => {
  it('names itself and its widths in Russian on a Russian start', () => {
    // A Russian start: the catalogue is switched before the first render, the
    // way main.tsx switches it before mounting anything.
    setActiveLocale('ru')
    const { container } = renderPrompt()
    expect(container.querySelector('.ui-prompt__title')?.textContent).toBe(
      'Это действие требует вашего согласия',
    )
    // The widths come from the same list: `once` first, then the standing one.
    const buttons = Array.from(container.querySelectorAll('button')).map((b) => b.textContent ?? '')
    expect(buttons.some((b) => b.includes('один раз'))).toBe(true)
    expect(buttons.some((b) => b.includes('в этом сеансе'))).toBe(true)
    expect(buttons.some((b) => b.includes('always'))).toBe(false)
  })

  it('and in English under English', () => {
    const { container } = renderPrompt()
    expect(container.querySelector('.ui-prompt__title')?.textContent).toBe(
      'This action needs your approval',
    )
    const buttons = Array.from(container.querySelectorAll('button')).map((b) => b.textContent ?? '')
    expect(buttons.some((b) => b.includes('once'))).toBe(true)
  })
})

// ── THE VERB, THE COVERAGE AND THE FIXED FACTS (ALX-3501 round 4) ────────
//
// The title and the widths were translated; the VERB in front of them and the
// sentence after them were English literals, so a Russian question read
// `Allow один раз — this proposal only` — half a sentence in each language.
// The same builder also reports a SAVED answer back to the person who gave it
// (`standingAnswerReceipt`), so English has to keep saying what it said.
describe('the answers and the facts are in the question’s language', () => {
  const buttons = (container: HTMLElement): string =>
    Array.from(container.querySelectorAll('.ui-prompt__actions .ui-button'))
      .map((button) => button.textContent ?? '')
      .join('\n')

  const factNames = (container: HTMLElement): string[] =>
    Array.from(container.querySelectorAll('.ui-fact-list__name')).map((n) => n.textContent ?? '')

  it('answers in Russian: the verb, the width and what the answer covers', () => {
    setActiveLocale('ru')
    const { container } = renderPrompt()
    const words = buttons(container)
    expect(words).toContain('Разрешить один раз')
    expect(words).toContain('Разрешить всегда')
    expect(words).toContain('Отклонить один раз')
    expect(words).toContain('только этот вызов')
    expect(words).toContain('до конца этого сеанса терминала')
    for (const latin of ['Allow', 'Deny', 'this proposal only', 'until this terminal session']) {
      expect(words).not.toContain(latin)
    }
  })

  it('names the fixed facts and the effect in Russian, and the arguments as the model named them', () => {
    setActiveLocale('ru')
    // A session resource, so the pane's machine/tab/cwd rows exist beside the
    // effect: those four are the words this surface owns.
    const { container } = render(() => (
      <AgentApprovalPrompt
        open={true}
        ask={{
          ...ASK,
          tool: 'session.read',
          arguments: '{"sessionId":"abc"}',
          resource: { kind: 'session', id: 'abc' },
        }}
        busy={false}
        onDecide={vi.fn()}
        sessionWhere={() => ({
          tab: 'home/dev',
          machine: '',
          cwd: '/home/dev',
          cwdVerified: true,
        })}
      />
    ))
    expect(factNames(container)).toEqual(['Хост', 'Источник', 'Каталог', 'Эффект'])
    expect(container.textContent ?? '').toContain('читать и просматривать')
  })

  it('widens in Russian too — the visible words and the accessible name', () => {
    setActiveLocale('ru')
    // The widening answer's resource fell outside a row selector, so the
    // backend offers the fourth answer; its verb used to be a literal 'Allow'
    // glued to the translated rest.
    const { container } = render(() => (
      <AgentApprovalPrompt
        open={true}
        ask={{
          ...ASK,
          arguments: '{"path":"/repo/secrets/b.txt"}',
          resource: { kind: 'path', id: '/repo/secrets/b.txt' },
          outOfScope: {
            cause: 'row-scope',
            resource: { kind: 'path', id: '/repo/secrets/b.txt' },
            widening: { available: true, reason: '' },
          },
        }}
        busy={false}
        onDecide={vi.fn()}
      />
    ))
    const widen = Array.from(container.querySelectorAll('.ui-button')).find((button) =>
      (button.textContent ?? '').startsWith('Разрешить и расширить до'),
    )
    expect(widen).toBeTruthy()
    expect(widen!.getAttribute('aria-label')).toBe(
      'Разрешить и расширить до /repo/secrets/b.txt — читать и просматривать — теперь и для него, во всех сеансах, с этого момента',
    )
  })

  it('answers an egress question in Russian: the visible words and the accessible names', () => {
    setActiveLocale('ru')
    // Egress keeps two answers, both `once`, and its aria labels were built
    // from literal 'Allow'/'Deny' too.
    const { container } = render(() => (
      <AgentApprovalPrompt
        open={true}
        ask={{ ...ASK, reason: 'egress', findings: [] }}
        busy={false}
        onDecide={vi.fn()}
      />
    ))
    const buttons = Array.from(container.querySelectorAll('.ui-button'))
    const visible = buttons.map((button) => button.textContent ?? '').join('\n')
    expect(visible).toContain('Разрешить один раз')
    expect(visible).toContain('Отклонить один раз')
    expect(visible).not.toContain('Allow')
    expect(visible).not.toContain('Deny')
    const names = buttons.map((button) => button.getAttribute('aria-label') ?? '')
    expect(names).toContain('Разрешить один раз — только этот вызов')
    expect(names).toContain('Отклонить один раз — только этот вызов')
  })

  it('keeps the English wording exactly — a saved answer repeats it character for character', () => {
    const { container } = renderPrompt()
    const words = buttons(container)
    expect(words).toContain('Allow once')
    expect(words).toContain('this proposal only')
    expect(words).toContain('until this terminal session ends')
    expect(words).not.toContain('Разрешить')
  })
})

// ── WHY NO STANDING ANSWER CAN BE OFFERED (nocx-0mvpy.10) ────────────────
//
// The backend used to send the sentence itself, so this row read
// `standing   the command uses an indirect wrapper or shell feature` inside
// a Russian question and no catalogue could reach it. The wire now carries a
// code and this surface owns the words, in the question's language.
describe('the refusal of a standing answer is in the question’s language', () => {
  const REFUSED: AgentApprovalRequested = {
    ...ASK,
    tool: 'session.run',
    arguments: '{"command":"sudo df -h"}',
    standing: { available: false, rule: '', code: 'indirect-wrapper' },
  }

  const factRows = (container: HTMLElement): Array<[string, string]> =>
    Array.from(container.querySelectorAll('.ui-fact-list__row')).map((row) => [
      row.querySelector('.ui-fact-list__name')?.textContent ?? '',
      row.querySelector('.ui-fact-list__value')?.textContent ?? '',
    ])

  const renderRefused = (ask: AgentApprovalRequested) =>
    render(() => <AgentApprovalPrompt open={true} ask={ask} busy={false} onDecide={vi.fn()} />)

  it('shows the Russian sentence, and never the English the backend logs', () => {
    setActiveLocale('ru')
    const { container } = renderRefused(REFUSED)
    expect(factRows(container)).toContainEqual([
      'Постоянный ответ',
      'команда использует косвенную обёртку или возможность оболочки',
    ])
    expect(container.textContent ?? '').not.toContain(
      'the command uses an indirect wrapper or shell feature',
    )
  })

  it('answers a code this build does not know with a translated generic line, never prose', () => {
    setActiveLocale('ru')
    const fromANewerBackend = 'from-a-newer-backend' as AgentApprovalRequested['standing']['code']
    const { container } = renderRefused({
      ...REFUSED,
      standing: { available: false, rule: '', code: fromANewerBackend },
    })
    expect(factRows(container)).toContainEqual([
      'Постоянный ответ',
      'для этого вопроса нельзя предложить постоянный ответ',
    ])
  })

  it('keeps the English row exactly as it was', () => {
    const { container } = renderRefused(REFUSED)
    expect(factRows(container)).toContainEqual([
      'Standing answer',
      'the command uses an indirect wrapper or shell feature',
    ])
  })
})
