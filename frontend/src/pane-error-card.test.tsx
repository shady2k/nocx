// @vitest-environment jsdom
import { cleanup } from '@solidjs/testing-library'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { mountPaneErrorCard } from './pane-error-card'

afterEach(() => cleanup())

function mount() {
  const target = document.createElement('div')
  document.body.append(target)
  const handle = mountPaneErrorCard(target)
  return { target, handle }
}

const card = (root: ParentNode) => root.querySelector('.ui-status-card')

describe('mountPaneErrorCard — one kit surface for a failed start', () => {
  it('draws nothing until a failure is stated', () => {
    const { target } = mount()
    expect(card(target)).toBeNull()
  })

  it('is the kit StatusCard, as the danger band, above whatever the pane holds', () => {
    const target = document.createElement('div')
    const past = document.createElement('div')
    past.textContent = 'restored output'
    target.append(past)
    document.body.append(target)
    const handle = mountPaneErrorCard(target)
    handle.show('host is down', { retry: () => {} })

    const el = card(target)
    expect(el?.getAttribute('data-band')).toBe('')
    expect(el?.getAttribute('data-tone')).toBe('danger')
    expect(el?.textContent).toContain('This terminal did not start')
    // THE BACKEND'S SENTENCE, VERBATIM: the card does not paraphrase a refusal
    // it did not establish.
    expect(el?.textContent).toContain('host is down')
    // ABOVE the past, never instead of it (nocx-mb3x2's rule, kept): a pane
    // whose session cannot start still shows what it restored.
    expect(target.firstElementChild?.className).toBe('nocx-pane-error')
    expect(past.textContent).toBe('restored output')
    handle.dispose()
  })

  it('always offers Retry, and the editor only when a connection can be edited', () => {
    const { target, handle } = mount()
    handle.show('host is down', { retry: () => {} })
    expect([...target.querySelectorAll('button')].map((b) => b.textContent)).toEqual(['Retry'])

    const edit = vi.fn()
    const retry = vi.fn()
    handle.show('bad credential', { retry, editConnection: edit })
    const [editor, again] = [...target.querySelectorAll<HTMLButtonElement>('button')]
    expect(editor?.textContent).toBe('Edit connection')
    expect(again?.textContent).toBe('Retry')
    editor.click()
    again.click()
    expect(edit).toHaveBeenCalledTimes(1)
    expect(retry).toHaveBeenCalledTimes(1)
  })

  it('hide takes the surface away and show restates it, never a second card', () => {
    const { target, handle } = mount()
    handle.show('first refusal', { retry: () => {} })
    handle.show('second refusal', { retry: () => {} })
    expect(target.querySelectorAll('.ui-status-card')).toHaveLength(1)
    expect(card(target)?.textContent).toContain('second refusal')

    handle.hide()
    expect(card(target)).toBeNull()
  })
})
