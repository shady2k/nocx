// @vitest-environment jsdom
/**
 * BlockNotice (nocx-2019q) — what a block says about itself after the fact.
 *
 * What a user can do here: read one sentence about something that just became
 * true, and act on it. The assertions are therefore about what is ON the line
 * and what activating an action reaches — never about the shape of the DOM
 * for its own sake.
 */
import { describe, it, expect, vi } from 'vitest'
import { BlockNotice } from './block-notice'

const actions = (root: HTMLElement) =>
  Array.from(root.querySelectorAll<HTMLButtonElement>('.ui-block-notice__actions .ui-button'))

describe('BlockNotice', () => {
  it('states the fact and offers its actions, in the kit’s own button identity', () => {
    const undo = vi.fn()
    const notice = new BlockNotice({
      text: 'Saved: df -h — in every session, from now on',
      actions: [
        { label: 'Undo', onActivate: undo },
        { label: 'Manage permissions', onActivate: vi.fn() },
      ],
    })

    expect(notice.root.textContent).toContain('Saved: df -h — in every session, from now on')
    expect(actions(notice.root).map((b) => b.textContent)).toEqual(['Undo', 'Manage permissions'])
    // The kit's identity, not a hand-rolled control: a surface that painted
    // its own button here would be a second vocabulary for one concept.
    expect(actions(notice.root)[0].classList.contains('ui-button')).toBe(true)

    actions(notice.root)[0].click()
    expect(undo).toHaveBeenCalledTimes(1)
  })

  it('is announced as a status rather than interrupting what is being read', () => {
    const notice = new BlockNotice({ text: 'Saved.' })
    expect(notice.root.getAttribute('role')).toBe('status')
    expect(notice.root.getAttribute('aria-live')).toBe('polite')
  })

  it('RESTATES in place, so the line never carries two truths at once', () => {
    const notice = new BlockNotice({
      text: 'Saved: df -h — in every session, from now on',
      actions: [{ label: 'Undo', onActivate: vi.fn() }],
    })

    notice.say({ text: 'Undone: that answer is no longer saved.' })

    expect(notice.root.textContent).toContain('Undone: that answer is no longer saved.')
    expect(notice.root.textContent).not.toContain('in every session')
    // The Undo went with the fact it undid — an action that can no longer do
    // anything must not stay on screen offering to.
    expect(actions(notice.root)).toHaveLength(0)
  })

  it('wears the tone of what it is reporting, so a degrade is visible as one', () => {
    const notice = new BlockNotice({ text: 'Saved.' })
    expect(notice.root.dataset.tone).toBe('saved')

    notice.say({ text: 'It could not be saved.', tone: 'warning' })
    expect(notice.root.dataset.tone).toBe('warning')
  })
})

// DANGER — THE TURN FAILED (nocx-gqsk9). The failure was a bare paragraph
// glued to the usage footer: prose's shape, prose's emphasis, and no line
// between the reason and the token counts. As a notice it is a box with a
// heading and its own leading edge, and it is announced as an alert because
// it says why nothing more is coming.
describe('BlockNotice — a failed turn', () => {
  it('announces a failure instead of waiting to be read in turn', () => {
    const notice = new BlockNotice({ text: 'The provider refused the request.', tone: 'danger' })
    expect(notice.root.getAttribute('role')).toBe('alert')
    // The role already implies assertive; a polite region beside it would
    // contradict it.
    expect(notice.root.hasAttribute('aria-live')).toBe(false)
    expect(notice.root.dataset.tone).toBe('danger')
  })

  it('heads the failure and shows its glyph, so the reason is not prose', () => {
    const glyph = document.createElement('svg')
    const notice = new BlockNotice({
      text: 'The provider refused the request.',
      tone: 'danger',
      title: 'The turn failed',
      icon: glyph,
    })
    expect(notice.root.querySelector('.ui-block-notice__title')?.textContent).toBe(
      'The turn failed',
    )
    expect(notice.root.querySelector('.ui-block-notice__icon svg')).toBe(glyph)
  })

  it('omits the heading and the glyph slot when it has neither', () => {
    const notice = new BlockNotice({ text: 'Saved.' })
    expect(notice.root.querySelector<HTMLElement>('.ui-block-notice__title')!.hidden).toBe(true)
    expect(notice.root.querySelector<HTMLElement>('.ui-block-notice__icon')!.hidden).toBe(true)
    expect(notice.root.hasAttribute('aria-live')).toBe(true)
  })

  it('restating a saved notice as a failure changes the announcement with it', () => {
    const notice = new BlockNotice({ text: 'Saved.' })
    notice.say({ text: 'It failed.', tone: 'danger', title: 'The turn failed' })
    expect(notice.root.getAttribute('role')).toBe('alert')
    expect(notice.root.querySelector('.ui-block-notice__title')!.textContent).toBe(
      'The turn failed',
    )
    notice.say({ text: 'Saved again.' })
    expect(notice.root.getAttribute('role')).toBe('status')
  })
})
