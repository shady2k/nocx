// @vitest-environment jsdom
/**
 * Terminal agents → Installed & Launch: what a person can do.
 *
 * The page is a LIST of records and one dialog for the record they opened —
 * the same manager shape Connections and Snippets use. These tests reach it
 * the way a person does: the row is there, the control is enabled from the
 * state the page loads in, pressing it reaches the record client, and the
 * outcome shows afterwards.
 *
 * The wall of always-open forms this replaced is the reason several
 * assertions are about what is NOT on the page: five agents' worth of
 * two-textarea cards, with the Add form permanently open under them, was
 * 2500px of scroll before anything could be edited.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@solidjs/testing-library'
import { AgentRecordsSection } from './agent-records-section'
import type { Agent } from './generated/agentRecords.list'
import type { AgentRecordDraft, AgentRecordsClient } from './agent-records-client'

const toasts: { message: string; level?: string }[] = []
vi.mock('./ui/toast', () => ({
  showToast: (t: { message: string; level?: string }) => {
    toasts.push(t)
  },
}))

let confirmAnswer = true
const confirmations: string[] = []
vi.mock('./ui/dialog', async (importOriginal) => ({
  ...(await importOriginal<typeof import('./ui/dialog')>()),
  showConfirm: (message: string) => {
    confirmations.push(message)
    return Promise.resolve(confirmAnswer)
  },
}))

const CLAUDE: Agent = {
  id: 'claude',
  builtin: true,
  state: 'shipped',
  problem: '',
  displayName: 'Claude Code',
  command: 'claude',
  args: ['--print'],
  icon: '',
  colour: '',
  disabled: false,
  env: [],
  resume: {
    sessionIdArgs: ['--session-id', '{UUID}'],
    resumeIdArgs: ['--resume', '{UUID}'],
    resumeCwdArgs: [],
  },
}

const custom = (draft: AgentRecordDraft): Agent => ({
  ...draft,
  builtin: false,
  state: 'user',
  problem: '',
})

function client(overrides: Partial<AgentRecordsClient> = {}): AgentRecordsClient {
  return {
    list: vi.fn().mockResolvedValue({ agents: [CLAUDE] }),
    save: vi.fn((draft: AgentRecordDraft) =>
      Promise.resolve({
        agent:
          draft.id === CLAUDE.id ? { ...CLAUDE, ...draft, state: 'user' as const } : custom(draft),
      }),
    ),
    remove: vi.fn().mockResolvedValue({ removed: true }),
    ...overrides,
  } as unknown as AgentRecordsClient
}

/** The footer of the dialog titled `title` — the row a person reads before
 *  answering it. */
function footerOf(container: HTMLElement, title: string): HTMLElement {
  const dialog = [...container.querySelectorAll<HTMLElement>('.nocx-dialog')].find((element) =>
    element.querySelector('.nocx-dialog__title')?.textContent?.includes(title),
  )
  if (!dialog) throw new Error(`no dialog titled ${title}`)
  return dialog.querySelector('.nocx-dialog__actions') as HTMLElement
}

/** What the footer reads, left to right, with the leading slot named. */
function footerOrder(footer: HTMLElement): string[] {
  return [...footer.children].map((element) =>
    element.classList.contains('nocx-dialog__actions-start')
      ? `start:${element.querySelector('button')?.textContent?.trim() ?? ''}`
      : (element.textContent?.trim() ?? ''),
  )
}

/** The disclosure-free row for one agent, found by its name. */
function row(container: HTMLElement, name: string): HTMLElement {
  const el = [...container.querySelectorAll<HTMLElement>('.ui-collection-row')].find((item) =>
    item.textContent?.includes(name),
  )
  if (!el) throw new Error(`no row for ${name}`)
  return el
}

afterEach(() => {
  cleanup()
  toasts.length = 0
  confirmations.length = 0
  confirmAnswer = true
})

describe('AgentRecordsSection', () => {
  it('lists each agent as a compact record, not as an open form', async () => {
    const view = render(() => <AgentRecordsSection client={client()} />)
    await waitFor(() => expect(view.container.textContent).toContain('Claude Code'))
    const record = row(view.container, 'Claude Code')
    expect(record.querySelector('.ui-record-row__heading .ui-badge')?.textContent).toBe('Built-in')
    expect(record.querySelector('.ui-record-row__meta-text')?.textContent).toBe('claude')
    // One divided stack, so the rows are separated by the kit's hairline
    // rather than by each card's own border.
    expect(record.closest('.ui-stack[data-divided="true"]')).toBeTruthy()
    // The form belongs to the dialog a person opens, and the dialog starts
    // closed: there is one editor on the page, not one per agent.
    expect((view.container.querySelector('dialog') as HTMLDialogElement).open).toBe(false)
    expect(screen.getByRole('switch', { name: /Offer this agent in new shells/ })).toBeTruthy()
  })

  it('lets a person add an agent through the dialog, including args and environment', async () => {
    const list = vi.fn().mockResolvedValue({ agents: [] })
    const save = vi.fn((draft: AgentRecordDraft) => Promise.resolve({ agent: custom(draft) }))
    const api = client({ list, save })
    const view = render(() => <AgentRecordsSection client={api} />)
    await waitFor(() => expect(list).toHaveBeenCalled())

    // The page offers Add twice while the list is empty — in the section's
    // actions and in the empty state's — and either one opens the dialog.
    fireEvent.click(screen.getAllByRole('button', { name: '+ Add agent' })[0])
    fireEvent.input(screen.getByLabelText(/^Agent ID/), { target: { value: 'reviewer' } })
    fireEvent.input(screen.getByLabelText('Display name'), { target: { value: 'Review agent' } })
    fireEvent.input(screen.getByLabelText(/^Command/), { target: { value: '/usr/bin/reviewer' } })
    fireEvent.input(screen.getByLabelText('Arguments (one per line)'), {
      target: { value: '--task\n{WORKSPACE_NAME}' },
    })
    fireEvent.input(screen.getByLabelText('Environment (KEY=VALUE, one per line)'), {
      target: { value: 'MODE=review' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Add agent' }))
    await waitFor(() =>
      expect(save).toHaveBeenCalledWith(
        expect.objectContaining({
          id: 'reviewer',
          displayName: 'Review agent',
          command: '/usr/bin/reviewer',
          args: ['--task', '{WORKSPACE_NAME}'],
          env: ['MODE=review'],
          disabled: false,
        }),
      ),
    )
    await waitFor(() => expect(view.container.textContent).toContain('Review agent'))
    expect((view.container.querySelector('dialog') as HTMLDialogElement).open).toBe(false)
  })

  it('edits a built-in agent in the dialog and never offers to remove it', async () => {
    const save = vi.fn((draft: AgentRecordDraft) =>
      Promise.resolve({ agent: { ...CLAUDE, ...draft, state: 'user' as const } }),
    )
    const api = client({ save })
    const view = render(() => <AgentRecordsSection client={api} />)
    await waitFor(() => expect(view.container.textContent).toContain('Claude Code'))

    fireEvent.click(screen.getByRole('button', { name: 'Edit Claude Code' }))
    fireEvent.input(screen.getByLabelText(/^Command/), { target: { value: '/opt/claude' } })
    fireEvent.input(screen.getByLabelText('Arguments (one per line)'), {
      target: { value: '--resume\n{UUID}' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Save agent' }))

    await waitFor(() =>
      expect(save).toHaveBeenCalledWith(
        expect.objectContaining({
          id: 'claude',
          command: '/opt/claude',
          args: ['--resume', '{UUID}'],
          resume: CLAUDE.resume,
        }),
      ),
    )
    expect(screen.queryByRole('button', { name: 'Remove' })).toBeNull()
  })

  it('writes the offering switch immediately through the record API', async () => {
    const save = vi.fn((draft: AgentRecordDraft) =>
      Promise.resolve({ agent: { ...CLAUDE, ...draft, state: 'user' as const } }),
    )
    const view = render(() => <AgentRecordsSection client={client({ save })} />)
    await waitFor(() => expect(row(view.container, 'Claude Code')).toBeTruthy())
    // The switch is the kit's input; the row is where it lives.
    const offering = () =>
      row(view.container, 'Claude Code').querySelector<HTMLInputElement>('input[role="switch"]')!
    expect(within(row(view.container, 'Claude Code')).getByRole('switch')).toBeTruthy()
    await waitFor(() => expect(offering().checked).toBe(true))
    fireEvent.click(offering())
    await waitFor(() =>
      expect(save).toHaveBeenCalledWith(expect.objectContaining({ id: 'claude', disabled: true })),
    )
    await waitFor(() => expect(offering().checked).toBe(false))
    expect(row(view.container, 'Claude Code').textContent).toContain('Not offered')
  })

  it('removes a custom record only after a confirmation', async () => {
    const own = custom({
      id: 'reviewer',
      displayName: 'Review agent',
      command: 'reviewer',
      args: [],
      icon: '',
      colour: '',
      disabled: false,
      env: [],
      resume: { sessionIdArgs: [], resumeIdArgs: [], resumeCwdArgs: [] },
    })
    const list = vi.fn().mockResolvedValue({ agents: [own, CLAUDE] })
    const remove = vi.fn().mockResolvedValue({ removed: true })
    const view = render(() => <AgentRecordsSection client={client({ list, remove })} />)
    await waitFor(() => expect(view.container.textContent).toContain('Review agent'))

    // Declining the question writes nothing — removal used to happen on one
    // click, with no way back.
    confirmAnswer = false
    fireEvent.click(screen.getByRole('button', { name: 'Remove Review agent' }))
    await waitFor(() => expect(confirmations.length).toBe(1))
    expect(remove).not.toHaveBeenCalled()
    expect(view.container.textContent).toContain('Review agent')

    confirmAnswer = true
    fireEvent.click(screen.getByRole('button', { name: 'Remove Review agent' }))
    await waitFor(() => expect(remove).toHaveBeenCalledWith('reviewer'))
    await waitFor(() => expect(view.container.textContent).not.toContain('Review agent'))
  })

  it('keeps an unreadable built-in repairable, but not offered or removable', async () => {
    const unreadable: Agent = {
      ...CLAUDE,
      state: 'unreadable',
      command: '',
      problem: 'invalid document',
    }
    const view = render(() => (
      <AgentRecordsSection
        client={client({ list: vi.fn().mockResolvedValue({ agents: [unreadable] }) })}
      />
    ))
    await waitFor(() => expect(view.container.textContent).toContain('Cannot be read'))
    expect(view.container.textContent).toContain('invalid document')
    const offering = row(view.container, 'Claude Code').querySelector<HTMLInputElement>(
      'input[role="switch"]',
    )!
    expect(offering.disabled).toBe(true)
    expect(offering.checked).toBe(false)
    expect(screen.queryByRole('button', { name: /^Remove/ })).toBeNull()
    // Still repairable: the record opens for editing.
    expect(screen.getByRole('button', { name: 'Edit Claude Code' })).toBeTruthy()
  })

  it('says a save failed inside the dialog, and keeps the draft', async () => {
    const save = vi.fn(() => Promise.reject(new Error('the command is not executable')))
    const view = render(() => <AgentRecordsSection client={client({ save })} />)
    await waitFor(() => expect(view.container.textContent).toContain('Claude Code'))
    fireEvent.click(screen.getByRole('button', { name: 'Edit Claude Code' }))
    fireEvent.input(screen.getByLabelText(/^Command/), { target: { value: '/nope' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save agent' }))
    await waitFor(() =>
      expect(view.container.textContent).toContain('the command is not executable'),
    )
    // The dialog is still open with the person's text in it.
    expect(screen.getByLabelText<HTMLInputElement>(/^Command/).value).toBe('/nope')
  })

  // The editor's footer follows the kit's one order: the answer at the
  // trailing end, the action that is NOT the answer at the opposite edge —
  // never between Save and Cancel, where it is pressed on the way to Save
  // (ALX-3571). The built-in case has no leading control at all.
  it('puts Remove at the opposite edge of the editor footer', async () => {
    const own = custom({
      id: 'reviewer',
      displayName: 'Review agent',
      command: 'reviewer',
      args: [],
      icon: '',
      colour: '',
      disabled: false,
      env: [],
      resume: { sessionIdArgs: [], resumeIdArgs: [], resumeCwdArgs: [] },
    })
    const view = render(() => (
      <AgentRecordsSection
        client={client({ list: vi.fn().mockResolvedValue({ agents: [own, CLAUDE] }) })}
      />
    ))
    await waitFor(() => expect(view.container.textContent).toContain('Review agent'))

    fireEvent.click(screen.getByRole('button', { name: 'Edit Review agent' }))
    await waitFor(() => expect(footerOf(view.container, 'Edit Review agent')).toBeTruthy())
    expect(footerOrder(footerOf(view.container, 'Edit Review agent'))).toEqual([
      'start:Remove',
      'Cancel',
      'Save agent',
    ])

    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Save agent' })).toBeNull())
    fireEvent.click(screen.getByRole('button', { name: 'Edit Claude Code' }))
    await waitFor(() => expect(footerOf(view.container, 'Edit Claude Code')).toBeTruthy())
    // A built-in record can be edited but never removed: no leading control,
    // and no empty strip where one would have been.
    expect(footerOrder(footerOf(view.container, 'Edit Claude Code'))).toEqual([
      'Cancel',
      'Save agent',
    ])
  })

  it('makes an unavailable record list visible instead of drawing an empty registry', async () => {
    const view = render(() => (
      <AgentRecordsSection
        client={client({
          list: vi.fn().mockRejectedValue(new Error('record directory unavailable')),
        })}
      />
    ))
    await waitFor(() =>
      expect(view.container.textContent).toContain('record directory unavailable'),
    )
    expect(view.container.textContent).not.toContain('No agents yet')
    // The title says WHAT failed and the description says WHY: the same
    // sentence twice over one card reads like a stutter (ALX-3571).
    expect(view.container.querySelector('.ui-status-card__title')?.textContent).toBe(
      'The agent records could not be read',
    )
    expect(view.container.querySelector('.ui-status-card__desc')?.textContent).toBe(
      'record directory unavailable',
    )
  })
})
