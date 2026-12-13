// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, screen, waitFor } from '@solidjs/testing-library'
import { mountSudoPasswordCard, mountSudoPasswordRequests } from './sudo-password-card'
import { Dispatcher } from './dispatcher'
import { fixedEndpoint } from './endpoint'
import type { SessionSudoPasswordRequested } from './generated/session.sudoPasswordRequested'
import type { SessionSudoPasswordResolvedParams } from './generated/session.sudoPasswordResolved.params'

afterEach(() => {
  cleanup()
  // The card mounts into a host this test appends itself, which cleanup does
  // not own; leaving it behind would let one test's card answer the next.
  document.body.replaceChildren()
})

function prompt(extra: Partial<SessionSudoPasswordRequested> = {}): SessionSudoPasswordRequested {
  return {
    requestId: 'abcdefghijklmnopqrstuvwxyz',
    attemptId: 'attempt-1',
    host: 'build.example',
    command: 'sudo -A id -u',
    sessionId: 'session-1',
    ...extra,
  }
}

function mount(card: SessionSudoPasswordRequested) {
  const answers: SessionSudoPasswordResolvedParams[] = []
  const send = vi.fn((answer: SessionSudoPasswordResolvedParams) => {
    answers.push(answer)
    return Promise.resolve()
  })
  const host = document.createElement('div')
  document.body.append(host)
  const close = mountSudoPasswordCard(host, card, send)
  return { answers, send, close }
}

function cardElement(): HTMLElement {
  return document.querySelector('[data-block-control="sudo-password"]') as HTMLElement
}

// The card's form is labelled with the same text as the field, so the field is
// addressed by its role in the DOM rather than by label text.
function passwordField(): HTMLInputElement | null {
  return cardElement().querySelector('input[type="password"]')
}

// Without a stored password there is nothing to confirm: the dialog is the
// field, exactly as the protected prompt was before stored secrets existed.
describe('sudo password card without a stored password', () => {
  it('asks for the password and submits what the person typed', async () => {
    const { answers, close } = mount(prompt())
    expect(cardElement()).not.toBeNull()
    expect(cardElement().textContent).toContain('sudo -A id -u')
    expect(cardElement().textContent).toContain('build.example')
    expect(screen.queryByRole('button', { name: 'Use saved password' })).toBeNull()
    expect(passwordField()).not.toBeNull()
    fireEvent.input(passwordField()!, { target: { value: 'typed-secret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Submit' }))
    await Promise.resolve()
    expect(answers).toEqual([
      { requestId: 'abcdefghijklmnopqrstuvwxyz', outcome: 'submit', password: 'typed-secret' },
    ])
    close()
  })

  it('cancels without a password', async () => {
    const { answers, close } = mount(prompt())
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await Promise.resolve()
    expect(answers).toEqual([{ requestId: 'abcdefghijklmnopqrstuvwxyz', outcome: 'cancel' }])
    close()
  })
})

// A stored password turns the prompt into a confirmation: the card shows the
// command that will run and the row it would use, and the person chooses.
describe('sudo password card offering a saved password', () => {
  const saved = prompt({
    savedPassword: { account: 'deploy', host: 'build.example', port: 2222 },
  })

  it('shows the command and the stored account, and answers only when confirmed', async () => {
    const { answers, close } = mount(saved)
    expect(cardElement().textContent).toContain('sudo -A id -u')
    expect(cardElement().textContent).toContain('build.example')
    expect(cardElement().textContent).toContain('deploy@build.example:2222')
    expect(passwordField()).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Use saved password' }))
    await Promise.resolve()
    expect(answers).toEqual([{ requestId: 'abcdefghijklmnopqrstuvwxyz', outcome: 'saved' }])
    close()
  })

  it('switches to manual entry on request and never sends the stored answer', async () => {
    const { answers, close } = mount(saved)
    fireEvent.click(screen.getByRole('button', { name: 'Enter password manually' }))
    expect(passwordField()).not.toBeNull()
    fireEvent.input(passwordField()!, { target: { value: 'manual-secret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Submit' }))
    await Promise.resolve()
    expect(answers).toEqual([
      { requestId: 'abcdefghijklmnopqrstuvwxyz', outcome: 'submit', password: 'manual-secret' },
    ])
    close()
  })

  it('cancels a confirmation without using the stored password', async () => {
    const { answers, close } = mount(saved)
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await Promise.resolve()
    expect(answers).toEqual([{ requestId: 'abcdefghijklmnopqrstuvwxyz', outcome: 'cancel' }])
    close()
  })
})

it('answers a server panel challenge in the window without a terminal block', async () => {
  const dispatcher = new Dispatcher(fixedEndpoint(9876))
  const subscriptions = new Map<string, (params: unknown) => void>()
  vi.spyOn(dispatcher, 'subscribe').mockImplementation((method, handler) => {
    subscriptions.set(method, handler)
    return () => subscriptions.delete(method)
  })
  const answer = vi.spyOn(dispatcher, 'call').mockResolvedValue({})
  const findTerminal = vi.fn(() => null)
  mountSudoPasswordRequests(dispatcher, findTerminal)

  const request = prompt({ attemptId: 'panel-0123456789abcdef0123456789abcdef' })
  subscriptions.get('session.sudoPasswordRequested')!(request)
  const dialog = await screen.findByRole('dialog', { name: 'Sudo password' })
  const input = dialog.querySelector('input[type="password"]')
  expect(input).not.toBeNull()
  expect(findTerminal).not.toHaveBeenCalled()
  fireEvent.input(input!, { target: { value: 'typed-secret' } })
  fireEvent.click(screen.getByRole('button', { name: 'Submit' }))
  expect(answer).toHaveBeenCalledWith('session.sudoPasswordResolved', {
    requestId: request.requestId,
    outcome: 'submit',
    password: 'typed-secret',
  })

  subscriptions.get('session.sudoPasswordClosed')!({ requestId: request.requestId })
  await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Sudo password' })).toBeNull())
})
