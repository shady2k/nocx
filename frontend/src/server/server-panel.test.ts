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
import type { ServerpanelInstall } from '../generated/serverpanel.install'

describe('server panel identity', () => {
  it('deduplicates a module only within the same server session', () => {
    expect(serverPanelKey('session-1', 'services')).toBe(serverPanelKey('session-1', 'services'))
    expect(serverPanelKey('session-1', 'services')).not.toBe(
      serverPanelKey('session-2', 'services'),
    )
    expect(serverPanelKey('session-1', 'services')).not.toBe(serverPanelKey('session-1', 'logs'))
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
function showPanel(
  bootstrap: () => Promise<ServerpanelBootstrap>,
  install?: (signal: AbortSignal) => Promise<ServerpanelInstall>,
): HTMLElement {
  const root = document.createElement('div')
  document.body.append(root)
  const panel =
    install === undefined
      ? new ServerPanelContent(
          'session-1',
          'host.example',
          'machine',
          'services',
          () => {},
          bootstrap,
        )
      : new ServerPanelContent(
          'session-1',
          'host.example',
          'machine',
          'services',
          () => {},
          bootstrap,
          install,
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
    ['davish not installed', 'Install Server Panel component'],
    // An installed copy that no longer matches its signature is answered by a
    // download, not by a sentence about the session: the offer is the same one a
    // machine with nothing installed gets.
    ['davish failed verification', 'Install Server Panel component'],
    ['helper required', 'The nocx helper is unavailable for this connection.'],
    ['tool missing', 'Service manager unavailable on this host'],
  ])('says what is missing when the answer is %s', async (reason, sentence) => {
    const root = showPanel(() =>
      Promise.resolve({ sandbox: SANDBOX, reason: reason as ServerpanelBootstrap['reason'] }),
    )

    await vi.waitFor(() => expect(root.textContent).toContain(sentence))

    expect(frameOf(root)).toBeNull()
  })

  it('says the panel could not be opened when the bootstrap itself fails', async () => {
    const root = showPanel(() => Promise.reject(new Error('the helper went away')))

    await vi.waitFor(() => expect(root.textContent).toContain('Could not open the server panel'))

    expect(frameOf(root)).toBeNull()
  })
})

describe('server panel component install', () => {
  it('offers the download, installs, and frames what the next bootstrap hands out', async () => {
    let installed = false
    const bootstrap = (): Promise<ServerpanelBootstrap> =>
      Promise.resolve(
        installed
          ? { url: NONCE_URL, sandbox: SANDBOX }
          : { sandbox: SANDBOX, reason: 'davish not installed' },
      )
    const install = (): Promise<ServerpanelInstall> => {
      installed = true
      return Promise.resolve({ status: 'installed', version: '1.2.3' })
    }

    const root = showPanel(bootstrap, install)
    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    expect(frameOf(root)).toBeNull()

    const button = Array.from(root.querySelectorAll('button')).find((b) =>
      (b.textContent ?? '').includes('Download and open'),
    )
    expect(button).toBeDefined()
    button?.click()

    // The panel asks again after the install: the launcher resolves its
    // executable at every bootstrap, so the copy installed a moment ago is what
    // the next answer frames — no restart, and no stale "not installed".
    await vi.waitFor(() => expect(frameOf(root)).not.toBeNull())
    expect(frameOf(root)?.getAttribute('src')).toBe(NONCE_URL)
  })

  it('names the refusal and says the terminal is unaffected when the download fails', async () => {
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      () => Promise.resolve({ status: 'refused', reason: 'component refused' }),
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    const button = Array.from(root.querySelectorAll('button')).find((b) =>
      (b.textContent ?? '').includes('Download and open'),
    )
    button?.click()

    await vi.waitFor(() => expect(root.textContent).toContain('signature'))
    expect(root.textContent).toContain('Nothing was started and your terminal is unaffected.')
    expect(frameOf(root)).toBeNull()
  })
})
