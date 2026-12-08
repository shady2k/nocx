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
function showPanel(
  bootstrap: () => Promise<ServerpanelBootstrap>,
  install?: (signal: AbortSignal) => Promise<ServerpanelInstall>,
): HTMLElement {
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
    install,
  )
  mounted.push(panel.renderContent(root))
  return root
}

function frameOf(root: HTMLElement): HTMLIFrameElement | null {
  return root.querySelector('iframe')
}

/** The one control whose visible label a person would read, found the way they
 *  would: by its words rather than by a class this surface happens to use. */
function clickButton(root: HTMLElement, label: string): void {
  const button = Array.from(root.querySelectorAll('button')).find((candidate) =>
    (candidate.textContent ?? '').includes(label),
  )
  expect(button, `no button labelled "${label}"`).toBeDefined()
  button?.click()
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
    // The two answers whose reply is a download: nothing installed, and an
    // installed copy that no longer matches its signature. Both open the same
    // offer — an install is the fresh download either one asks for.
    ['davish not installed', 'Install Server Panel component'],
    ['davish failed verification', 'Install Server Panel component'],
    // The other refusals are about the session or the host, so the sentence
    // names what is missing instead of offering a download that cannot help.
    ['helper required', 'The nocx helper is unavailable for this connection.'],
    ['tool missing', 'Services cannot read this host'],
  ])('says what is missing when the answer is %s', async (reason, sentence) => {
    const root = showPanel(() =>
      Promise.resolve({ sandbox: SANDBOX, reason: reason as ServerpanelBootstrap['reason'] }),
    )

    await vi.waitFor(() => expect(root.textContent).toContain(sentence))

    expect(frameOf(root)).toBeNull()
  })

  it('says the panel could not be opened when the bootstrap itself fails', async () => {
    const root = showPanel(() => Promise.reject(new Error('the helper went away')))

    await vi.waitFor(() => expect(root.textContent).toContain('Could not open the panel'))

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

    clickButton(root, 'Download and open')

    // The panel asks again after the install: the launcher resolves its
    // executable at every bootstrap, so the copy installed a moment ago is what
    // the next answer frames — no restart, and no stale "not installed".
    await vi.waitFor(() => expect(frameOf(root)).not.toBeNull())
    expect(frameOf(root)?.getAttribute('src')).toBe(NONCE_URL)
  })

  it('says what it is doing while the download runs, and invents no percentage', async () => {
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      // Never settles: the test reads the surface the request is in flight in.
      () => new Promise<ServerpanelInstall>(() => {}),
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')

    await vi.waitFor(() =>
      expect(root.textContent).toContain('Installing the Server Panel component…'),
    )
    // `serverpanel.install` answers once and carries no byte counts, so a
    // progressbar here would be a fraction nobody measured. The kit has a
    // Spinner for exactly this, and this surface uses it until a notification
    // surface reports real bytes.
    expect(root.querySelector('[role="progressbar"]')).toBeNull()
    expect(frameOf(root)).toBeNull()
  })

  it('cancels the request in flight and returns to the offer', async () => {
    let signal: AbortSignal | undefined
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      (requestSignal) => {
        signal = requestSignal
        return new Promise<ServerpanelInstall>((_, reject) => {
          // The install stops when the tab's context is cancelled: nothing is
          // started, and the offer is what a person is left with.
          requestSignal.addEventListener('abort', () => reject(new Error('aborted')))
        })
      },
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() =>
      expect(root.textContent).toContain('Installing the Server Panel component…'),
    )

    clickButton(root, 'Cancel')

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    // The controller that is aborted is the one the request is actually riding,
    // not a later one: that is what makes the download stop.
    expect(signal?.aborted).toBe(true)
    expect(frameOf(root)).toBeNull()
  })

  it('names the refusal and says the terminal is unaffected when the download fails', async () => {
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      () => Promise.resolve({ status: 'refused', reason: 'component refused' }),
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')

    await vi.waitFor(() => expect(root.textContent).toContain('signature'))
    expect(root.textContent).toContain('Nothing was started and your terminal is unaffected.')
    expect(frameOf(root)).toBeNull()
  })
})
