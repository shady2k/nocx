// @vitest-environment jsdom
/**
 * ServerPanelContent — what a person sees when the Services tab opens.
 *
 * The tab is the only thing the renderer does with the panel: it asks for a
 * bootstrap for one session and module and draws what the answer carries. So the
 * tests drive that surface and nothing under it — a monkeypatched bootstrap for
 * each answer the wire can give, and the DOM a person reads afterwards.
 *
 * Both halves matter and are checked in both directions: a URL mounts a frame
 * carrying the sandbox the ANSWER spelled (the renderer is not a second owner of
 * that list), and every reason mounts the sentence instead of a frame — an empty
 * frame would read as "there are no services", which is a different and wrong
 * answer (AGENTS.md: a soft degrade must be visible in the product).
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ServerPanelContent, serverPanelKey } from './server-panel'
import type { ServerpanelBootstrap } from '../generated/serverpanel.bootstrap'

describe('server panel identity', () => {
  it('deduplicates an SSH module only within the same server session', () => {
    expect(serverPanelKey('ssh', 'session-1', 'services')).toBe(
      serverPanelKey('ssh', 'session-1', 'services'),
    )
    expect(serverPanelKey('ssh', 'session-1', 'services')).not.toBe(
      serverPanelKey('ssh', 'session-2', 'services'),
    )
    expect(serverPanelKey('ssh', 'session-1', 'services')).not.toBe(
      serverPanelKey('ssh', 'session-1', 'logs'),
    )
  })

  it('one local panel per machine, however many local terminals are open', () => {
    // The local session id is what bootstrap and the way back use; it must
    // not split the tab, or a second local terminal would open a second
    // Services tab for the same machine.
    expect(serverPanelKey('local', 'session-1', 'services')).toBe(
      serverPanelKey('local', 'session-7', 'services'),
    )
    expect(serverPanelKey('local', 'session-1', 'services')).not.toBe(
      serverPanelKey('local', 'session-1', 'logs'),
    )
    expect(serverPanelKey('local', 'session-1', 'services')).not.toBe(
      serverPanelKey('ssh', 'session-1', 'services'),
    )
  })
})

const SANDBOX = 'allow-scripts allow-same-origin allow-forms'
const NONCE_URL = 'http://127.0.0.1:52341/' + 'a'.repeat(64) + '/'

const mounted: Array<() => void> = []

afterEach(() => {
  while (mounted.length > 0) mounted.pop()?.()
  document.body.textContent = ''
})

/** Mount one panel the way the pane does: a host element, then renderContent. */
function showPanel(bootstrap: () => Promise<ServerpanelBootstrap>): HTMLElement {
  const root = document.createElement('div')
  document.body.append(root)
  const panel = new ServerPanelContent(
    'session-1',
    'host.example',
    'machine',
    'ssh',
    'services',
    () => {},
    bootstrap,
  )
  mounted.push(panel.renderContent(root))
  return root
}

function frameOf(root: HTMLElement): HTMLIFrameElement | null {
  return root.querySelector('iframe')
}

describe('server panel frame', () => {
  it('frames the URL the bootstrap hands out, with the sandbox that answer carries', async () => {
    const root = showPanel(() => Promise.resolve({ url: NONCE_URL, sandbox: SANDBOX }))

    await vi.waitFor(() => expect(frameOf(root)).not.toBeNull())

    const frame = frameOf(root) as HTMLIFrameElement
    expect(frame.getAttribute('src')).toBe(NONCE_URL)
    // The token list rides the answer: the renderer never spells it, so a
    // change of the measured policy is a change of one place.
    expect(frame.getAttribute('sandbox')).toBe(SANDBOX)
    expect(frame.getAttribute('referrerpolicy')).toBe('no-referrer')
  })

  it.each([
    // The sentence names the MODULE from the catalogue, never one of them
    // (ALX-3238 §3): the same surface serves Docker and Logs by adding a row.
    ['davish not installed', 'Services needs its panel runtime on this host'],
    ['helper required', 'The nocx helper is unavailable for this connection.'],
    ['tool missing', 'Services cannot read this host'],
  ])('says what is missing when the answer is %s', async (reason, sentence) => {
    const root = showPanel(() =>
      Promise.resolve({ sandbox: SANDBOX, reason: reason as ServerpanelBootstrap['reason'] }),
    )

    await vi.waitFor(() => expect(root.textContent).toContain(sentence))

    expect(frameOf(root)).toBeNull()
  })

  it('explains that an installed davish needs a compatible version', async () => {
    const root = showPanel(() =>
      Promise.resolve({ sandbox: SANDBOX, reason: 'davish incompatible' }),
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Incompatible davish version'))

    expect(root.textContent).not.toContain('The install is offered')
    expect(frameOf(root)).toBeNull()
  })

  it('says the panel could not be opened when the bootstrap itself fails', async () => {
    const root = showPanel(() => Promise.reject(new Error('the helper went away')))

    await vi.waitFor(() => expect(root.textContent).toContain('Could not open the panel'))

    expect(frameOf(root)).toBeNull()
  })
})
