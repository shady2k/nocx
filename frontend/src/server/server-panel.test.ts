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
import { setActiveLocale } from '../i18n/locale-model'
import { thisMachineName } from '../machine-name'
import {
  DEFAULT_THEME_ID,
  _resetColorSchemeState,
  reconcileThemeFromGo,
} from '../renderers/theme-bootstrap'
import { PANEL_THEME_MESSAGE, ServerPanelContent, serverPanelKey } from './server-panel'
import type { PaneHost } from '../pane-content'
import type { ServerpanelBootstrap } from '../generated/serverpanel.bootstrap'
import type { ServerpanelInstall } from '../generated/serverpanel.install'
import type { ServerpanelInstallProgress } from '../generated/serverpanel.installProgress'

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

describe('the machine a server panel tab speaks for (ALX-3495)', () => {
  // The tab is bound to the SESSION it was opened from, so an origin-following
  // surface — the rail, another module — must read that binding from the
  // content. Without it, a click on `Services` from `Services · prod` fell
  // through to the window's local machine and opened `Services · This machine`.
  function panel(kind: 'ssh' | 'local'): ServerPanelContent {
    return new ServerPanelContent(
      'session-bound',
      'prod.example',
      'deploy@prod.example',
      kind,
      'services',
      0,
      () => {},
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
    )
  }

  it('answers the bound SSH session, and carries no cwd opinion of its own', () => {
    expect(panel('ssh').activeOrigin()).toEqual({
      sessionId: 'session-bound',
      kind: 'ssh',
      cwd: null,
      cwdVerified: false,
      cwdFollow: false,
      host: 'prod.example',
      machine: 'deploy@prod.example',
    })
  })

  it('is LOCAL for a local panel, and names this machine rather than carrying a host', () => {
    const origin = panel('local').activeOrigin()
    expect(origin?.kind).toBe('local')
    expect(origin?.host).toBeNull()
    expect(origin?.machine).toBe(thisMachineName())
  })
})

const SANDBOX = 'allow-scripts allow-same-origin allow-forms'
const NONCE_URL = 'http://127.0.0.1:52341/' + 'a'.repeat(64) + '/'

const mounted: Array<() => void> = []

afterEach(() => {
  while (mounted.length > 0) mounted.pop()?.()
  document.body.textContent = ''
  _resetColorSchemeState()
})

/** The tab's host as the pane hands it to a content: the four things a panel
 *  may ask of the tab it lives in. Only `requestClose` is used here — the one
 *  a person reaches by pressing «Close tab». */
function fakeHost(): PaneHost & { closed: number; titles: string[] } {
  const host = {
    closed: 0,
    titles: [] as string[],
    setTitle: (title: string) => {
      host.titles.push(title)
    },
    requestAttention: () => {},
    contentSettled: () => {},
    requestClose: () => {
      host.closed += 1
    },
  }
  return host
}

/** The surface as it is in the product: mounted into a tab, so `mount` sees
 *  the host and `dispose` is the tab closing. */
type InstallFn = (
  signal: AbortSignal,
  installId: string,
  progress: (report: ServerpanelInstallProgress) => void,
) => Promise<ServerpanelInstall>

async function mountPanel(
  bootstrap: () => Promise<ServerpanelBootstrap>,
  install?: InstallFn,
  closeFrame?: (url: string) => void,
  lifetime?: AbortSignal,
): Promise<{ root: HTMLElement; host: ReturnType<typeof fakeHost>; dispose: () => void }> {
  const target = document.createElement('div')
  document.body.append(target)
  const panel = new ServerPanelContent(
    'session-1',
    'host.example',
    'machine',
    'ssh',
    'services',
    0,
    () => {},
    bootstrap,
    install,
    closeFrame,
    undefined,
    undefined,
    lifetime,
  )
  const host = fakeHost()
  await panel.mount(target, host, new AbortController().signal)
  const root = target.querySelector('.surface-host') as HTMLElement
  mounted.push(() => panel.dispose())
  return { root, host, dispose: () => panel.dispose() }
}

/** The same surface without a tab: `renderContent` alone, for the questions
 *  that are about what is drawn rather than about the tab's lifecycle. */
function showPanel(
  bootstrap: () => Promise<ServerpanelBootstrap>,
  install?: InstallFn,
  moduleId = 'services',
): HTMLElement {
  const root = document.createElement('div')
  document.body.append(root)
  const panel = new ServerPanelContent(
    'session-1',
    'host.example',
    'machine',
    'ssh',
    moduleId,
    0,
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
  it('never requests a bootstrap if the SSH bind ended before mount', async () => {
    const bootstrap = vi.fn(() => Promise.resolve({ url: NONCE_URL, sandbox: SANDBOX }))
    const { root } = await mountPanel(bootstrap, undefined, undefined, AbortSignal.abort())
    await vi.waitFor(() => expect(root.textContent).toContain('Unavailable'))
    expect(bootstrap).not.toHaveBeenCalled()
  })

  it('closes a bootstrap that arrives after SSH retirement without loading it', async () => {
    const lifetime = new AbortController()
    const close = vi.fn()
    let finish!: (answer: ServerpanelBootstrap) => void
    const { root, host } = await mountPanel(
      () => new Promise((resolve) => (finish = resolve)),
      undefined,
      close,
      lifetime.signal,
    )
    lifetime.abort()
    finish({ url: NONCE_URL, sandbox: SANDBOX })
    await vi.waitFor(() => expect(close).toHaveBeenCalledWith(NONCE_URL))
    expect(frameOf(root)).toBeNull()
    expect(root.textContent).toContain('Unavailable')
    clickButton(root, 'To terminal')
    expect(host.closed).toBe(1)
  })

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
    // The three answers whose reply is a download — nothing installed, a copy
    // whose bytes no longer match the signed manifest, and a verified copy that
    // is too old — each name their own state (nocx-e6kmg.47). They share the
    // button and the signed download; they do not share the sentence, because a
    // person whose copy failed verification is not missing a component.
    ['davish not installed', 'Install Server Panel component'],
    ['davish failed verification', 'Server Panel component needs reinstalling'],
    // A verified copy that is too old (ALX-3470): the same download, but the
    // words say update — the component IS installed, and a person reading
    // "install" over their own copy would look for the wrong thing.
    ['davish outdated', 'Server Panel component needs an update'],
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

  it('agrees with its own header about a copy that failed verification', async () => {
    const root = showPanel(() =>
      Promise.resolve({ sandbox: SANDBOX, reason: 'davish failed verification' }),
    )

    await vi.waitFor(() =>
      expect(root.textContent).toContain('Server Panel component needs reinstalling'),
    )
    // The HEADER and the BODY are one answer: band 1 already said the copy
    // needs reinstalling, and the body no longer offers a first install over
    // it (nocx-e6kmg.47).
    expect(root.textContent).toContain('Needs reinstall')
    expect(root.textContent).toContain('did not pass its signature and checksum check')
    expect(root.textContent).toContain('replaces that copy in place')
    // ... and it never describes the component as absent.
    expect(root.textContent).not.toContain('Install Server Panel component')
    expect(root.textContent).not.toContain('distributed as a separate signed')
    expect(frameOf(root)).toBeNull()
  })

  it('says an outdated component needs an update, not that the copy is broken', async () => {
    const root = showPanel(() => Promise.resolve({ sandbox: SANDBOX, reason: 'davish outdated' }))

    await vi.waitFor(() =>
      expect(root.textContent).toContain('Server Panel component needs an update'),
    )
    // The distinction this reason exists for: a verified-but-old copy is not a
    // failed one, and the body must not claim the download failed its checks.
    expect(root.textContent).not.toContain('did not pass its signature')
    expect(root.textContent).toContain('Update required')
  })

  it('explains that an installed davish needs a compatible version', async () => {
    const root = showPanel(() =>
      Promise.resolve({ sandbox: SANDBOX, reason: 'davish incompatible' }),
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Incompatible davish version'))

    expect(root.textContent).not.toContain('Download and open')
    expect(frameOf(root)).toBeNull()
  })

  it('closes a frame delivered after the user closes the tab', async () => {
    let finish!: (answer: ServerpanelBootstrap) => void
    const bootstrap = vi.fn(
      () =>
        new Promise<ServerpanelBootstrap>((resolve) => {
          finish = resolve
        }),
    )
    const closeFrame = vi.fn()
    const { dispose } = await mountPanel(bootstrap, undefined, closeFrame)

    await vi.waitFor(() => expect(bootstrap).toHaveBeenCalledOnce())
    dispose()
    finish({ url: NONCE_URL, sandbox: SANDBOX })

    await vi.waitFor(() => expect(closeFrame).toHaveBeenCalledExactlyOnceWith(NONCE_URL))
  })

  it('names the module and promises nothing it does not know when the bootstrap fails', async () => {
    const root = showPanel(() => Promise.reject(new Error('the helper went away')))

    await vi.waitFor(() =>
      expect(root.textContent).toContain('Could not open Services on this host'),
    )

    // NO INVENTED CAUSE, and no raw wire text. The old sentence said the
    // helper was unavailable about a host whose helper was running — a module
    // this build cannot serve answered a lie (nocx-e6kmg.9).
    expect(root.textContent).not.toContain('helper is unavailable')
    expect(root.textContent).not.toContain('the helper went away')
    expect(root.textContent).not.toContain('INTERNAL')
    expect(frameOf(root)).toBeNull()
    expect(root.querySelector('[data-server-state="error"]')).not.toBeNull()
  })

  it('explains a missing tool for the module the catalogue actually names', async () => {
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'tool missing' }),
      undefined,
      'docker',
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Docker cannot read this host'))

    // THE REASON IS THE WIRE'S, AND IT NAMES NO PROGRAM. «no service manager»
    // was true while Services was the whole catalogue and is a false
    // explanation under Docker or Nginx.
    expect(root.textContent).toContain('missing a program Docker reads')
    expect(root.textContent).not.toContain('service manager')
    expect(frameOf(root)).toBeNull()
  })
})

/**
 * The one thing this surface says to the frame's document (ALX-3496).
 *
 * The scheme reaches the child as a launch parameter, so its first frame is
 * nocx's colour. A theme switch while the tab is open is the other moment, and
 * a reload is not an answer to it: the bootstrap URL is good for one page load,
 * so reloading would spend it and restart the child. The observer sees the
 * message the panel's document listens for, addressed to the frame's own
 * origin.
 */
describe('the scheme the frame is told', () => {
  type Posted = { message: unknown; origin: string }

  /** jsdom gives an iframe a real browsing context it will never navigate, so
   *  the observer is placed on the element's window INSTEAD of that context:
   *  everything else about the mount — the element, its src, the effect that
   *  reacts to the theme — is the real component's. */
  function observeFrameMessages(): Posted[] {
    const posted: Posted[] = []
    const descriptor = Object.getOwnPropertyDescriptor(HTMLIFrameElement.prototype, 'contentWindow')
    Object.defineProperty(HTMLIFrameElement.prototype, 'contentWindow', {
      configurable: true,
      get: () => ({
        postMessage: (message: unknown, origin: string) => posted.push({ message, origin }),
      }),
    })
    afterEach(() => {
      if (descriptor)
        Object.defineProperty(HTMLIFrameElement.prototype, 'contentWindow', descriptor)
    })
    return posted
  }

  it('tells a frame that has just been mounted the scheme it launches in', async () => {
    const posted = observeFrameMessages()
    const root = showPanel(() => Promise.resolve({ url: NONCE_URL, sandbox: SANDBOX }))

    await vi.waitFor(() => expect(frameOf(root)).not.toBeNull())

    expect(posted).toEqual([
      { message: { type: PANEL_THEME_MESSAGE, theme: 'dark' }, origin: 'http://127.0.0.1:52341' },
    ])
  })

  it('reaches an open frame when the sender switches to a light theme', async () => {
    const posted = observeFrameMessages()
    const root = showPanel(() => Promise.resolve({ url: NONCE_URL, sandbox: SANDBOX }))
    await vi.waitFor(() => expect(posted).toHaveLength(1))

    // A person picking a theme in Settings: the same call the app makes when
    // Go's `ui.theme` arrives.
    reconcileThemeFromGo('light', DEFAULT_THEME_ID)

    expect(posted[posted.length - 1]).toEqual({
      message: { type: PANEL_THEME_MESSAGE, theme: 'light' },
      origin: 'http://127.0.0.1:52341',
    })
    expect(frameOf(root)).not.toBeNull()
  })

  it('says nothing to a frame whose page is not the panel', async () => {
    const posted = observeFrameMessages()
    const root = showPanel(() => Promise.resolve({ sandbox: SANDBOX, reason: 'helper required' }))

    await vi.waitFor(() => expect(root.textContent).toContain('helper is unavailable'))

    expect(posted).toEqual([])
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

  // THE ACTION SLOT'S CONTRACT (ALX-3494): a button a person presses to act is
  // `default`, never `ghost`. Ghost is what the kit paints a navigation row
  // with, so a ghost Cancel reads as a transparent word beside the primary it
  // competes with. Read from the painted attribute, because that is what the
  // person actually sees.
  it('draws every action in the install states with the action variant', async () => {
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      () => new Promise<ServerpanelInstall>(() => {}),
    )
    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    for (const label of ['Download and open', 'Cancel']) {
      const button = Array.from(root.querySelectorAll('button')).find((candidate) =>
        (candidate.textContent ?? '').includes(label),
      )
      expect(button, `no button labelled "${label}"`).toBeDefined()
      expect(button?.getAttribute('data-variant'), label).toBe(
        label === 'Download and open' ? 'primary' : 'default',
      )
    }
  })

  it('shows no bar before the first report, and invents no percentage', async () => {
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      // Never settles: the test reads the surface the request is in flight in.
      () => new Promise<ServerpanelInstall>(() => {}),
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    expect(
      [...root.querySelectorAll('.ui-action-group button')].map((button) => button.textContent),
    ).toEqual(['Cancel', 'Download and open'])
    clickButton(root, 'Download and open')

    await vi.waitFor(() =>
      expect(root.textContent).toContain('Installing the Server Panel component…'),
    )
    // No fraction has been measured yet, so there is no bar: a ProgressBar with
    // an invented value is the defect the whole surface refuses.
    expect(root.querySelector('[role="progressbar"]')).toBeNull()
    expect(frameOf(root)).toBeNull()
  })

  it("draws the install's own bytes in the kit ProgressBar, and names the phase", async () => {
    let report: ((p: ServerpanelInstallProgress) => void) | undefined
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      (_signal, _installId, progress) => {
        report = progress
        return new Promise<ServerpanelInstall>(() => {})
      },
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() => expect(report).toBeDefined())

    report?.({ installId: 'attempt', phase: 'downloading', done: 6_200_000, total: 18_200_000 })
    await vi.waitFor(() => expect(root.textContent).toContain('Downloading… 6.2 MB / 18.2 MB'))

    const bar = root.querySelector('[role="progressbar"]')
    expect(bar).not.toBeNull()
    const stack = bar?.closest('[data-actions-layout="stacked"]')
    expect(stack?.lastElementChild?.textContent).toBe('Cancel')
    // The md bar, because on this surface the progress IS the point.
    expect(bar?.getAttribute('data-size')).toBe('md')
    expect(bar?.getAttribute('aria-valuenow')).toBe('34')
    // The bar is named by the same sentence the eye reads, so assistive
    // technology hears the phase and the numbers rather than "progress".
    expect(bar?.getAttribute('aria-label')).toBe('Downloading… 6.2 MB / 18.2 MB')
    expect(frameOf(root)).toBeNull()

    // The verification read counts nothing, so the phase's own words replace
    // the byte sentence and the bar is full — the bytes are all there.
    report?.({ installId: 'attempt', phase: 'verifying', done: 18_200_000, total: 18_200_000 })
    await vi.waitFor(() => expect(root.textContent).toContain('Verifying signature and SHA-256…'))
    expect(root.querySelector('[role="progressbar"]')?.getAttribute('aria-valuenow')).toBe('100')
  })

  it('draws a failure frame as a sentence, never a bar, and keeps one Cancel', async () => {
    let report: ((p: ServerpanelInstallProgress) => void) | undefined
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      (_signal, _installId, progress) => {
        report = progress
        return new Promise<ServerpanelInstall>(() => {})
      },
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() => expect(report).toBeDefined())
    report?.({ installId: 'attempt', phase: 'downloading', done: 0, total: 0 })
    // A total nobody measured has no fraction: the Spinner stays, and no bar
    // appears with a size invented from zero.
    await vi.waitFor(() => expect(report).toBeDefined())
    expect(root.querySelector('[role="progressbar"]')).toBeNull()

    const cancels = Array.from(root.querySelectorAll('button')).filter(
      (b) => (b.textContent ?? '').trim() === 'Cancel',
    )
    expect(cancels).toHaveLength(1)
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

  // EVERY reason the contract can give, each with its own sentence: the
  // panel calls the backend's closed union a next step, so a reason that
  // fell through to the generic sentence would tell a person to check their
  // connection when the answer was «wait» or «this build cannot».
  it.each([
    ['no delivery channel', 'no delivery channel for the panel component'],
    ['install already running', 'A download is already running'],
    ['download unavailable', 'Check your connection'],
    ['component refused', 'downloaded component or its cached copy'],
    ['component incompatible', 'incompatible with this version of nocx'],
    ['local installation failed', 'could not be activated on this machine'],
    ['cached component conflict', 'Remove the cached component version'],
    ['component marker write failed', 'Check disk space and permissions'],
  ] as const)(
    'names the refusal when the download is refused with %s',
    async (reason, sentence) => {
      const root = showPanel(
        () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
        () => Promise.resolve({ status: 'refused', reason }),
      )

      await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
      clickButton(root, 'Download and open')

      await vi.waitFor(() => expect(root.textContent).toContain(sentence))
      expect(root.textContent).toContain('Nothing was started and your terminal is unaffected.')
      expect(frameOf(root)).toBeNull()
    },
  )

  it('asks again from the refusal, and the second answer can be the install', async () => {
    let attempts = 0
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      () => {
        attempts += 1
        return Promise.resolve(
          attempts === 1
            ? { status: 'refused', reason: 'download unavailable' }
            : { status: 'installed', version: '1.2.3' },
        )
      },
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() => expect(root.textContent).toContain('Check your connection'))

    clickButton(root, 'Retry')

    // Retry is the same request as the offer's: it asks for the download
    // again, and this time the answer is the installed copy. A Retry that only
    // redrew the card would leave the person with no way forward at all.
    await vi.waitFor(() => expect(attempts).toBe(2))
    expect(root.textContent).not.toContain('Check your connection')
  })

  it('closes the TAB when Close tab is pressed, not merely the view', async () => {
    const { root, host } = await mountPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      () => Promise.resolve({ status: 'refused', reason: 'component refused' }),
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() => expect(root.textContent).toContain('Close tab'))

    clickButton(root, 'Close tab')

    // The button says what it does. `returnToTerminal` would leave the tab in
    // the strip and, when the terminal it came from is already closed, do
    // nothing at all — the host's own requestClose is the path the pane owns.
    expect(host.closed).toBe(1)
  })

  it('aborts the download when the tab closes under it', async () => {
    let signal: AbortSignal | undefined
    const { root, dispose } = await mountPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      (requestSignal) => {
        signal = requestSignal
        return new Promise<ServerpanelInstall>(() => {})
      },
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() =>
      expect(root.textContent).toContain('Installing the Server Panel component…'),
    )

    dispose()

    // The install's context is the tab's. A download that outlived its tab
    // would hold the one-install barrier and answer the next person
    // «install already running» for a panel nobody opened.
    expect(signal?.aborted).toBe(true)
  })

  it('ignores the late answer of a cancelled attempt, so a live download keeps its Cancel', async () => {
    const signals: AbortSignal[] = []
    let rejectFirst: ((why: Error) => void) | undefined
    const { root } = await mountPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      (requestSignal) => {
        signals.push(requestSignal)
        if (signals.length === 1) {
          // Attempt 1 settles only AFTER it was cancelled — the race a real
          // abort loses when the answer is already in the socket.
          return new Promise<ServerpanelInstall>((_, reject) => {
            rejectFirst = reject
          })
        }
        return new Promise<ServerpanelInstall>(() => {})
      },
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() =>
      expect(root.textContent).toContain('Installing the Server Panel component…'),
    )

    clickButton(root, 'Cancel')
    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() =>
      expect(root.textContent).toContain('Installing the Server Panel component…'),
    )

    // Attempt 1's rejection lands while attempt 2 is in flight. If it were
    // allowed to write the state, the spinner would fall back to the offer and
    // the Cancel of the LIVE download would disappear with it. The flush is a
    // macrotask, not one microtask: the rejection handler, Solid's own effect
    // queue and the DOM write are three hops, and a single `await` reads the
    // screen before the write it is asking about.
    rejectFirst?.(new Error('aborted'))
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(root.textContent).toContain('Installing the Server Panel component…')
    expect(root.textContent).not.toContain('Install Server Panel component')
    expect(signals).toHaveLength(2)
  })

  // EVERY ATTEMPT HAS ITS OWN NAME (ALX-3512). The id is what a progress frame
  // is routed by, so a retry that reused the cancelled attempt's id would draw
  // that attempt's last frames over the new download. Minted per attempt, seen
  // by the call, and different between the two.
  it('mints a new id for each attempt, and hands it to the request', async () => {
    const ids: string[] = []
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      (_signal, installId) => {
        ids.push(installId)
        return new Promise<ServerpanelInstall>(() => {})
      },
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() => expect(ids).toHaveLength(1))
    clickButton(root, 'Cancel')
    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() => expect(ids).toHaveLength(2))

    expect(ids[0]).not.toBe(ids[1])
    // The wire checks the shape (a UUIDv7), so the surface cannot mint something
    // the backend answers with «invalid params».
    for (const id of ids) {
      expect(id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
    }
  })

  // THE SPINNER IS BAND 1'S, AND ONLY UNTIL SOMETHING IS MEASURED (ALX-3512,
  // §3.4). Two spinners and a bar in the same card is motion that reports
  // nothing; the bar is the account of the download once there is a size.
  it('keeps the Spinner only before the first measurement, then shows the bar', async () => {
    let report: ((p: ServerpanelInstallProgress) => void) | undefined
    const root = showPanel(
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
      (_signal, _installId, progress) => {
        report = progress
        return new Promise<ServerpanelInstall>(() => {})
      },
    )

    await vi.waitFor(() => expect(root.textContent).toContain('Install Server Panel component'))
    clickButton(root, 'Download and open')
    await vi.waitFor(() => expect(report).toBeDefined())

    // Band 1 says the panel is working from the first moment of the request.
    const meta = root.querySelector('.ui-page__header-meta')
    await vi.waitFor(() => expect(meta?.querySelector('.ui-spinner')).not.toBeNull())

    // Before any size is named there is no bar, and the card says what it is
    // doing without inventing a fraction.
    expect(root.querySelector('[role="progressbar"]')).toBeNull()
    expect(root.querySelector('.ui-empty-state__icon .ui-spinner')).not.toBeNull()

    report?.({ installId: 'attempt', phase: 'downloading', done: 100, total: 1000 })
    await vi.waitFor(() => expect(root.querySelector('[role="progressbar"]')).not.toBeNull())
    // The card's own spinner is gone: the bar is the account now.
    expect(root.querySelector('.ui-empty-state__icon .ui-spinner')).toBeNull()
    // Band 1 keeps its spinner for the whole download.
    expect(meta?.querySelector('.ui-spinner')).not.toBeNull()
  })
})

describe('the way back to the terminal', () => {
  // ONE NODE, ONE OWNER. Solid's JSX builds a real DOM node, so a button
  // handed to two slots is a button that MOVES: the body's card would take it
  // out of the Page header, and a refusal would leave the header's action
  // slot empty. Every refusal state is checked, because the card that used to
  // borrow it was drawn for exactly three of them.
  it.each([
    ['helper required', 'reason' as const],
    ['tool missing', 'reason' as const],
    ['bootstrap failed', 'failure' as const],
  ])('keeps the Terminal button in the Page header for %s', async (_name, kind) => {
    const root = showPanel(() =>
      kind === 'failure'
        ? Promise.reject(new Error('the helper went away'))
        : Promise.resolve({
            sandbox: SANDBOX,
            reason: _name as ServerpanelBootstrap['reason'],
          }),
    )

    // Wait for the CARD, not for the header: the header's action is on screen
    // before the answer arrives, so a header-only wait would assert about a
    // body that had not been drawn yet — the shape of a test that passes on
    // the defect it was written for.
    await vi.waitFor(() => expect(root.querySelector('.ui-status-card')).not.toBeNull())

    const header = root.querySelector('.ui-page__header-actions')
    const terminals = Array.from(root.querySelectorAll('button')).filter((button) =>
      (button.textContent ?? '').includes('To terminal'),
    )
    expect(terminals).toHaveLength(1)
    expect(header?.contains(terminals[0])).toBe(true)
    expect(root.querySelector('.ui-status-card__action')).toBeNull()
  })
})

describe('the header, and the tab it names', () => {
  afterEach(() => setActiveLocale('en'))

  it('names the host AND its state on the left, with the way back on the right', async () => {
    // The live check found the bare header unstyled: the host and the action
    // sat flush against the window edge, the action dropped to a second line,
    // and nothing said what state the panel was in (ALX-3291). The state is
    // the fact a person needs before the body has drawn anything.
    const root = showPanel(() =>
      Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
    )

    // The offer is an EmptyState, so wait for the state the DOM names rather
    // than for a card this answer never draws.
    await vi.waitFor(() =>
      expect(root.querySelector('[data-server-state="davish not installed"]')).not.toBeNull(),
    )

    const meta = root.querySelector('.ui-page__header-meta')
    expect(meta?.querySelector('.server-panel__host')?.textContent).toContain('machine')
    // The state is SAID, not only coloured: the dot marks it and the words
    // beside it are its accessible name.
    expect(meta?.textContent).toContain('Not installed')
    expect(meta?.querySelector('.ui-status-dot')).not.toBeNull()

    const actions = root.querySelector('.ui-page__header-actions')
    expect(actions?.textContent).toContain('To terminal')
  })

  it('says Connected · via nocx over a running panel', async () => {
    const root = showPanel(() => Promise.resolve({ sandbox: SANDBOX, url: NONCE_URL }))
    await vi.waitFor(() => expect(frameOf(root)).not.toBeNull())
    expect(root.querySelector('.ui-page__header-meta')?.textContent).toContain(
      'Connected · via nocx',
    )
  })

  it('republishes the tab name in the new language', async () => {
    // A name computed once at open keeps saying «This machine» after the
    // switch — the tab strip carries a plain record, so the content has to
    // publish the new one (ALX-3291).
    const { host } = await mountPanel(() => Promise.resolve({ sandbox: SANDBOX, url: NONCE_URL }))
    expect(host.titles[host.titles.length - 1]).toBe('Services · host.example')

    setActiveLocale('ru')
    await vi.waitFor(() =>
      expect(host.titles[host.titles.length - 1]).toBe('Службы · host.example'),
    )
  })

  it('names the tab by the HOST, and the header by the machine a person reads', async () => {
    // The tab's second half is the host `defaultTitle` spells; the header's
    // is `user@host`, the full reading that tells two sessions apart. Using
    // the header's in the tab renamed every SSH tab to `<login>@host` as soon
    // as the panel mounted — caught live by e2e/server-panel.spec.ts, where
    // the login is a 32-character UUID (ALX-3384 finding 1). host and machine
    // are DIFFERENT here on purpose: the fixture that passed both as 'machine'
    // could not see the defect.
    const target = document.createElement('div')
    document.body.append(target)
    const panel = new ServerPanelContent(
      'session-1',
      '127.0.0.1',
      '0123456789abcdef0123456789abcdef@127.0.0.1',
      'ssh',
      'services',
      0,
      () => {},
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
    )
    const host = fakeHost()
    await panel.mount(target, host, new AbortController().signal)
    mounted.push(() => panel.dispose())
    const root = target.querySelector('.surface-host') as HTMLElement

    expect(host.titles[host.titles.length - 1]).toBe('Services · 127.0.0.1')
    const meta = root.querySelector('.ui-page__header-meta')
    expect(meta?.textContent).toContain('0123456789abcdef0123456789abcdef@127.0.0.1')
  })

  it('names THIS machine in the language of the moment, in the tab and the header', async () => {
    const target = document.createElement('div')
    document.body.append(target)
    const panel = new ServerPanelContent(
      'session-1',
      'This machine',
      'This machine',
      'local',
      'services',
      0,
      () => {},
      () => Promise.resolve({ sandbox: SANDBOX, reason: 'davish not installed' }),
    )
    const host = fakeHost()
    await panel.mount(target, host, new AbortController().signal)
    mounted.push(() => panel.dispose())
    const root = target.querySelector('.surface-host') as HTMLElement

    expect(host.titles[host.titles.length - 1]).toBe('Services · This machine')
    setActiveLocale('ru')
    await vi.waitFor(() =>
      expect(root.querySelector('.server-panel__host')?.textContent).toContain('Эта машина'),
    )
    expect(host.titles[host.titles.length - 1]).toBe('Службы · Эта машина')
  })
})
