/**
 * ServerPanelContent — a server module opened in its own tab (nocx-y5jx1).
 *
 * THE SURFACE IS THE KIT'S. The panel is built on the base `Page`
 * (frontend/src/ui/page.tsx) — `scrollMode="contained"` so the iframe and
 * every centered state live inside one bounded body — with the host context
 * in the header's `meta` slot and the way back to the terminal in `actions`.
 * There is no surface-owned header: the pane's tab already carries the
 * module and host names, so the page's title is visually hidden and its
 * accessible name does the work (the same shape Settings is built on).
 *
 * THE STATES, all drawn from the kit and all centered in the body:
 * - not installed / failed verification → the install offer, because a
 *   download is what those two answers are asking for;
 * - helper unavailable / no service manager → a centered StatusCard naming
 *   the reason, with the way back;
 * - installing → a centered EmptyState carrying the kit's determinate
 *   ProgressBar and the phase's own words, plus the one thing a person can
 *   still do, cancel;
 * - install refused → a centered StatusCard with the reason's own sentence,
 *   the "nothing was started" note and Retry;
 * - opening → a centered EmptyState carrying the kit's Spinner;
 * - running → the module's iframe, inside the same sandbox and
 *   `referrerpolicy` the bootstrap contract declares. Nothing else about the
 *   frame is this file's business.
 *
 * THE PROGRESS BAR IS THE INSTALL'S OWN NUMBERS. `serverpanel.install` still
 * answers once, when the component is activated or refused, but
 * `serverpanel.installProgress` reports the phase and the bytes while it runs
 * (ALX-3494), and the kit's determinate `ProgressBar` is what those numbers
 * are for. Each attempt carries an id the frames come back with, so a second
 * tab on the same socket — and the retry that follows a cancel — draw only
 * their own download (ALX-3512). Until the first report arrives the card shows
 * the Spinner, because a bar with no fraction would be a percentage nobody
 * measured; from the first measured frame the bar is the whole account of the
 * work and the Spinner that stays is Band 1's, where §3.4 puts it. The words
 * are the phase's, never the wire's token.
 *
 * The identity rule is unchanged: the panel IS the (session, module) pair
 * its key names, so the DOM carries both halves.
 */

import { createEffect, createResource, createSignal, onCleanup, Show, untrack } from 'solid-js'
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { ActionGroup } from '../ui/action-group'
import { Button } from '../ui/button'
import { EmptyState } from '../ui/empty-state'
import { MonitorIcon, ServerIcon } from '../ui/icons'
import { Page } from '../ui/page'
import { ProgressBar } from '../ui/progress-bar'
import { formatBytes } from '../ui/format-bytes'
import { Spinner } from '../ui/spinner'
import { StatusCard } from '../ui/status-card'
import { StatusDot, type StatusDotTone } from '../ui/status-dot'
import { t } from '../i18n/locale-model'
import { thisMachineName } from '../machine-name'
import {
  currentColorScheme,
  subscribeColorScheme,
  type ColorScheme,
} from '../renderers/theme-bootstrap'
import type { ActiveOrigin, PaneHost, SingletonKey, SurfaceType } from '../pane-content'
import type { ServerpanelBootstrap } from '../generated/serverpanel.bootstrap'
import type { ServerpanelInstall } from '../generated/serverpanel.install'
import type { ServerpanelInstallProgress } from '../generated/serverpanel.installProgress'
import { serverModuleById } from './modules'
import { newInstallId } from './install-progress'
import type { SnippetsClient } from '../snippets/snippets-client'
import { panelDownloadTicket, type PanelDownloadOutcome } from './panel-download'
import { answerPanelSnippets } from './panel-snippets'

export const SURFACE_SERVER_PANEL = 'nocx.server-panel' as SurfaceType

/**
 * The tab's identity. Two SSH panels are the same panel only for the SAME
 * session and module; a LOCAL panel is the same panel for the machine, so
 * every local terminal shares one `(local, module)` tab — the session id it
 * was first opened with answers `serverpanel.bootstrap` and the way back to
 * a terminal, and it is not part of what makes a second tab.
 */
export function serverPanelKey(
  kind: 'ssh' | 'local',
  sessionId: string,
  moduleId: string,
): SingletonKey {
  const host = kind === 'local' ? 'local' : sessionId
  return JSON.stringify([SURFACE_SERVER_PANEL, host, moduleId]) as SingletonKey
}

/**
 * What the panel is doing about a component it does not have.
 *
 * `offer` is the state a person can act on; `installing` is work in flight;
 * `failed` names why nothing was started. They are separate states rather than
 * one flag plus a message because the surface draws a different thing for each
 * — an offer, a progress, and a card with the one thing to do next.
 */
type InstallState =
  | { kind: 'offer' }
  | { kind: 'installing'; progress?: ServerpanelInstallProgress }
  | { kind: 'failed'; reason?: ServerpanelInstall['reason'] }

/** The two refusals whose answer is a download: nothing installed, and an
 *  installed copy that no longer matches its signature. Any other reason is
 *  about the session or the host, and a download would not help.
 *
 *  Narrowed to the wire's own union rather than `string`: a typo in this set
 *  would silently turn the offer into a sentence about the helper, and `tsc`
 *  is the cheapest place to be told. */
const INSTALL_OFFERED_FOR: ReadonlySet<NonNullable<ServerpanelBootstrap['reason']>> = new Set([
  'davish not installed',
  'davish failed verification',
  // A copy that verified and is too old (ALX-3470). Its bytes are signed and
  // whole — they are just yesterday's behaviour — so the answer is the same
  // download, and refusing it silently would be the bug this reason exists for.
  'davish outdated',
])

/**
 * The message the frame's document listens for when the scheme changes
 * (ALX-3496).
 *
 * ONE OWNER, TWO MOMENTS. The scheme is a LAUNCH parameter — `serverpanel.bootstrap`
 * carries it and the launcher hands it to the child, so the document paints in
 * nocx's scheme on its first frame instead of flashing its own default. This
 * message is the same value, from the same owner, for the moment a person
 * switches theme while the frame is open: a reload would spend the one-use
 * bootstrap URL and restart the child, which is a tab that loses its place to
 * change a colour.
 *
 * The name is the panel's, not nocx's: the fork's build carries no nocx name
 * (ALX-3499), and a document that answers it is answering whoever embedded it.
 * A component that predates it has no listener, so the message is one event
 * nobody reads — the frame keeps working exactly as before.
 */
export const PANEL_THEME_MESSAGE = 'davish.panel.theme'

/**
 * The origin a frame's messages are addressed to, or undefined when the URL is
 * not one the frame element could be loading.
 *
 * It is derived from the URL the element itself carries rather than from the
 * bootstrap answer held in memory: a frame whose `src` moved (an install's
 * refetch hands out a new one-use URL) must be addressed where it actually is.
 */
function frameOrigin(src: string): string | undefined {
  try {
    return new URL(src).origin
  } catch {
    return undefined
  }
}

export class ServerPanelContent extends SolidPaneContent {
  constructor(
    private readonly sessionId: string,
    private readonly host: string,
    private readonly machine: string,
    /** How the session was opened: the header names the host with the right
     *  glyph, and a refusal never becomes the other kind of host. */
    private readonly kind: 'ssh' | 'local',
    private readonly moduleId: string,
    /** 1-based position of the terminal that owns this panel's session among
     *  the terminals on the same host, or 0 when it is the only one. Part of
     *  the tab's name, so two sessions on one host are told apart by the
     *  terminal they belong to rather than by the panel's own position there. */
    private readonly ordinal: number,
    private readonly returnToTerminal: () => void,
    private readonly bootstrap: () => Promise<ServerpanelBootstrap>,
    /** Fetch, verify and activate the component. The panel never sees the
     *  mechanism: one request, one answer, and a bootstrap a moment later that
     *  finds the copy it just installed.
     *
     *  `installId` is this ATTEMPT's own id, minted by the surface a moment
     *  before the call: progress frames carry it, and the id is how the tab
     *  tells its own download from another tab's on the same socket, and the
     *  retry's from the cancelled attempt's (ALX-3512). */
    private readonly install: (
      signal: AbortSignal,
      installId: string,
      progress: (report: ServerpanelInstallProgress) => void,
    ) => Promise<ServerpanelInstall> = () =>
      // A build with no delivery channel: the offer is still the honest thing to
      // draw — the component really is missing — and the answer says why the
      // download cannot happen (ALX-3202/ALX-3227).
      Promise.resolve({ status: 'refused', reason: 'no delivery channel' }),
    private readonly closeFrame?: (url: string) => void,
    private readonly saveDownload?: (
      url: string,
      ticket: string,
      signal: AbortSignal,
    ) => Promise<PanelDownloadOutcome>,
    private readonly snippets?: Pick<SnippetsClient, 'list' | 'update'>,
    private readonly lifetime?: AbortSignal,
  ) {
    super()
  }

  /** The module this tab IS, for the rail's selected state. */
  activeModuleId(): string | null {
    return this.moduleId
  }

  /** The machine this panel speaks for (design §5.4, `server-panel-ux.md`
   *  §2.3): the session the tab was opened for, so a module asked for while a
   *  panel tab is in front retargets THAT host instead of falling through to
   *  the window's local machine (ALX-3495 — a click on `Services` from
   *  `Services · prod` used to open `Services · This machine`).
   *
   *  `cwd` is absent and `cwdFollow` is false: a panel has no directory
   *  opinion, and origin-following surfaces must not move on its account. The
   *  live connection is deliberately NOT copied here — `PaneManager` reads it
   *  from the terminal of the same session (see `withLiveConnection`), which is
   *  the one owner of that axis. */
  activeOrigin(): Omit<ActiveOrigin, 'paneId'> | null {
    return {
      sessionId: this.sessionId,
      kind: this.kind,
      cwd: null,
      cwdVerified: false,
      cwdFollow: false,
      host: this.kind === 'local' ? null : this.host,
      machine: this.machineLabel(),
    }
  }

  /** The tab's own host, captured at mount and used for exactly one thing:
   *  «Close tab» on a failed install, which is a person asking for THIS tab to
   *  go away. The content never holds the pane's id — `requestClose()` is the
   *  host's own way of closing, and the same path the terminal's exit uses. */
  private paneHost: PaneHost | null = null

  mount(target: HTMLElement, host: PaneHost, signal: AbortSignal): Promise<void> {
    this.paneHost = host
    return super.mount(target, host, signal)
  }

  /** The machine this panel is about, as a person reads it.
   *
   *  A LOCAL panel names THIS computer, and that name is read from the
   *  catalogue at render time rather than captured when the tab opened: the
   *  string `panes.ts` hands in was the English words under every locale
   *  (ALX-3291). An SSH panel's name is the host the session reported — not a
   *  translated thing. */
  private machineLabel(): string {
    return this.kind === 'local' ? thisMachineName() : this.machine
  }

  /** The tab's name: the module, then the machine it is about.
   *
   *  A function rather than a string because the tab strip keeps a plain
   *  record: republishing through `PaneHost.setTitle` on a locale switch is
   *  what makes an open tab change language, the same way the Settings tab
   *  does it (settings-content.ts).
   *
   *  AND IT NAMES THE MACHINE THE WAY THE TAB ALWAYS HAS — the HOST, not
   *  `user@host`. The two are not interchangeable: the header's line is the
   *  full reading a person needs to tell two sessions apart, while the tab is
   *  a narrow label whose second half is the host the `defaultTitle` in
   *  `main.tsx` spells, so `machineLabel()` inside it renamed every SSH tab to
   *  `<login>@host` the moment the panel mounted (ALX-3384 finding 1 — the
   *  reviewer caught it from `e2e/server-panel.spec.ts`, where the login is a
   *  32-character UUID). */
  private tabTitle(): string {
    const moduleTitle = serverModuleById(this.moduleId)?.title() ?? this.moduleId
    const ordinal = this.ordinal > 0 ? ` (${this.ordinal})` : ''
    return `${moduleTitle} · ${this.tabHost()}${ordinal}`
  }

  /** What the TAB calls the machine: THIS computer for a local panel — read at
   *  render, so a language switch reaches it — and the bare host for an SSH
   *  one. `machineLabel()` stays the header's reading; see `tabTitle()`. */
  private tabHost(): string {
    return this.kind === 'local' ? thisMachineName() : this.host
  }

  renderContent(root: HTMLElement): () => void {
    const title = () => serverModuleById(this.moduleId)?.title() ?? this.moduleId
    const LivePanel = () => {
      let disposed = false
      let frameURL: string | undefined

      // THE FRAME'S SCHEME. The scheme is a signal so the tell is a REACTION to
      // both facts that matter — the frame the DOM holds and the scheme the
      // document applied — rather than a callback fired at one of them. `told`
      // is what this tab last put on the wire, so a switch between two dark
      // themes sends nothing and a re-render does not repeat itself.
      const [frameEl, setFrameEl] = createSignal<HTMLIFrameElement>()
      let panelDownload: AbortController | undefined
      const receiveDownload = (event: MessageEvent) => {
        if (disposed || this.moduleId !== 'files' || !this.saveDownload || panelDownload) return
        const { frame, url } = untrack(() => ({ frame: frameEl(), url: result()?.url }))
        const origin = url && frameOrigin(url)
        if (!frame || !url || !origin) return
        const ticket = panelDownloadTicket(event, frame, origin)
        if (!ticket) return

        const controller = new AbortController()
        panelDownload = controller
        void this.saveDownload(url, ticket, controller.signal)
          .then((outcome) => {
            if (!disposed && untrack(() => frameEl() === frame && result()?.url === url)) {
              frame.contentWindow?.postMessage(
                { type: 'davish.panel.download-result', outcome },
                origin,
              )
            }
          })
          .finally(() => {
            panelDownload = undefined
          })
      }
      const receiveSnippets = (event: MessageEvent) => {
        if (disposed || this.moduleId !== 'snippets' || !this.snippets) return
        const { frame, url } = untrack(() => ({ frame: frameEl(), url: result()?.url }))
        const origin = url && frameOrigin(url)
        if (!frame || !url || !origin) return
        void answerPanelSnippets(
          event,
          frame,
          origin,
          this.snippets,
          () => !disposed && untrack(() => frameEl() === frame && result()?.url === url),
        )
      }
      window.addEventListener('message', receiveSnippets)
      window.addEventListener('message', receiveDownload)
      const [scheme, setScheme] = createSignal<ColorScheme>(currentColorScheme())
      const stopScheme = subscribeColorScheme(setScheme)
      let told: { url: string; scheme: ColorScheme } | undefined
      const tellFrame = (el: HTMLIFrameElement, url: string, next: ColorScheme) => {
        if (told?.url === url && told.scheme === next) return
        const origin = frameOrigin(url)
        if (!origin) return
        // The target origin is the frame's own loopback origin and never '*':
        // a message with no addressee is one any document that ever gets that
        // window could read.
        el.contentWindow?.postMessage({ type: PANEL_THEME_MESSAGE, theme: next }, origin)
        told = { url, scheme: next }
      }
      createEffect(() => {
        const el = frameEl()
        const url = result()?.url
        if (disposed || !el || !url) return
        tellFrame(el, url, scheme())
      })

      const [result, { refetch }] = createResource(async () => {
        const frame = await this.bootstrap().catch(() => null)
        if (frame?.url) {
          if (disposed) this.closeFrame?.(frame.url)
          else frameURL = frame.url
        }
        return frame
      })
      const [installState, setInstallState] = createSignal<InstallState>({ kind: 'offer' })

      // One controller per attempt, so "Cancel" aborts the request that is
      // actually in flight rather than a later one: the install's own context
      // is the tab's, and cancelling it is what makes the download stop.
      let attempt: AbortController | undefined

      const startInstall = () => {
        attempt?.abort()
        attempt = new AbortController()
        const controller = attempt
        // THIS ATTEMPT'S NAME, minted before the request goes out because the
        // first progress frame can arrive before any answer does. A retry mints
        // another, so a frame the cancelled attempt left in flight cannot
        // repaint the download that replaced it.
        const installId = newInstallId()
        setInstallState({ kind: 'installing' })
        // WHO ASKED IS PART OF THE ANSWER. A cancelled attempt settles late —
        // an abort races a resolution that is already in the socket — and an
        // unguarded handler would let it rewrite the state of the attempt that
        // replaced it: the spinner would fall back to the offer while a live
        // download runs, taking the only Cancel with it. So every handler
        // first asks whether it is still the attempt the panel is waiting on.
        const current = () => controller === attempt
        this.install(controller.signal, installId, (report) => {
          // The bar belongs to the attempt that asked: a frame from a
          // cancelled download must not repaint the one that replaced it.
          if (!current()) return
          setInstallState({ kind: 'installing', progress: report })
        })
          .then((answer) => {
            if (!current()) return
            if (answer.status === 'installed') {
              setInstallState({ kind: 'offer' })
              // ASK AGAIN: the launcher resolves the executable at every
              // bootstrap, so the copy installed a moment ago is what it finds
              // now — no restart, and no cached "not installed".
              void refetch()
              return
            }
            setInstallState({ kind: 'failed', reason: answer.reason })
          })
          .catch(() => {
            if (!current()) return
            if (controller.signal.aborted) {
              setInstallState({ kind: 'offer' })
              return
            }
            setInstallState({ kind: 'failed' })
          })
      }

      const cancelInstall = () => {
        attempt?.abort()
        attempt = undefined
        setInstallState({ kind: 'offer' })
      }

      /** The tab is going away — closed, or the session it was bound to
       *  ended. The install's context IS this tab's, so it stops here: a
       *  download nobody is waiting for would hold the one-install barrier and
       *  hand the next person `install already running` for a panel they never
       *  asked to keep. `renderContent` returns the disposer of the Solid
       *  root, so `onCleanup` is where the tab's own teardown is heard. */
      onCleanup(() => {
        disposed = true
        stopScheme()
        window.removeEventListener('message', receiveDownload)
        window.removeEventListener('message', receiveSnippets)
        panelDownload?.abort()
        if (frameURL) this.closeFrame?.(frameURL)
        attempt?.abort()
        attempt = undefined
      })

      // The discriminant is a closed union from the contract, never a sentence:
      // the panel asks the backend which of four states it reached and never
      // decides anything by reading text (ADR-ba6xet1b).
      const installSentence = (code?: ServerpanelInstall['reason']) => {
        switch (code) {
          case 'no delivery channel':
            return t(
              'serverPanel.install.reason.noChannel',
              'This build has no delivery channel for the panel component.',
            )
          case 'install already running':
            return t(
              'serverPanel.install.reason.running',
              'A download is already running. Wait for it to finish.',
            )
          case 'component refused':
            return t(
              'serverPanel.install.reason.refused',
              'The downloaded component or its cached copy did not pass verification, so nothing was started.',
            )
          case 'component incompatible':
            return t(
              'serverPanel.install.reason.incompatible',
              'The component version in the channel is incompatible with this version of nocx, so nothing was started.',
            )
          case 'cached component conflict':
            return t(
              'serverPanel.install.reason.cacheConflict',
              'The cached component conflicts with the download. Remove the cached component version before trying again.',
            )
          case 'component marker write failed':
            return t(
              'serverPanel.install.reason.markerWrite',
              'The installed version could not be saved. Check disk space and permissions, then try again.',
            )
          case 'local installation failed':
            return t(
              'serverPanel.install.reason.local',
              'The component could not be activated on this machine. Check the local installation and try again.',
            )
          default:
            return t(
              'serverPanel.install.reason.unavailable',
              'The component could not be downloaded. Check your connection and try again.',
            )
        }
      }

      // Each refusal and the failure shape, each with its own
      // sentence: the wire's reason when it gave one, the generic sentence
      // when the bootstrap itself failed, and a frame when it did not.
      //
      // EVERY SENTENCE NAMES THE MODULE FROM THE CATALOGUE, never one of them
      // (ALX-3238 §3). This surface serves whatever the catalogue lists, so a
      // hard-coded «services» here is a lie the first time Docker or Logs
      // appears — and the card's whole point is that they appear by adding a
      // row. The reason codes stay the wire's; only the words are ours.
      const failed = () => result() === null
      const reason = () => result()?.reason
      const installOffered = () => {
        const code = reason()
        return code !== undefined && INSTALL_OFFERED_FOR.has(code)
      }
      /** The state the DOM names. While the offer stands it stays the wire's
       *  reason — that is what this panel was answered — and the install's own
       *  states take over once a person asks for the download. */
      const stateName = () => {
        if (failed()) return 'error'
        const install = installState().kind
        if (install !== 'offer' && installOffered()) {
          return install === 'installing' ? 'installing' : 'install failed'
        }
        return reason() ?? 'error'
      }
      const opening = () => t('serverPanel.opening', 'Opening {module}…', { module: title() })
      /** Band 1's state readout: the words beside the dot, and the tone the
       *  dot carries. One derivation from the facts the body already answers
       *  by — the same `stateName()` the DOM names — so the header can never
       *  say «Connected» over a body that is showing a download offer. */
      const status = (): { tone: StatusDotTone; label: string } => {
        if (result.loading) {
          return { tone: 'neutral', label: t('serverPanel.status.connecting', 'Connecting…') }
        }
        if (result()?.url) {
          return {
            tone: 'ok',
            label: t('serverPanel.status.connected', 'Connected · via nocx'),
          }
        }
        switch (stateName()) {
          case 'installing':
            return { tone: 'neutral', label: t('serverPanel.status.installing', 'Installing…') }
          case 'install failed':
            return { tone: 'error', label: t('serverPanel.status.installFailed', 'Install failed') }
          case 'davish not installed':
            return {
              tone: 'neutral',
              label: t('serverPanel.status.notInstalled', 'Not installed'),
            }
          case 'davish outdated':
            // The copy is installed, verified, and older than this build needs:
            // neither "not installed" nor "broken", and the body offers the
            // download that replaces it.
            return {
              tone: 'warning',
              label: t('serverPanel.status.outdated', 'Update required'),
            }
          case 'davish failed verification':
            // The copy is on the machine and no longer matches its signature,
            // so the body offers the download that replaces it — and the
            // header says what that offer is for, rather than claiming nothing
            // is installed.
            return {
              tone: 'warning',
              label: t('serverPanel.status.needsReinstall', 'Needs reinstall'),
            }
          case 'helper required':
            return {
              tone: 'warning',
              label: t('serverPanel.status.helperRequired', 'Helper required'),
            }
          case 'davish incompatible':
            return { tone: 'warning', label: t('serverPanel.status.incompatible', 'Incompatible') }
          case 'tool missing':
            return { tone: 'warning', label: t('serverPanel.status.toolMissing', 'Unavailable') }
          default:
            return { tone: 'error', label: t('serverPanel.status.unavailable', 'Unavailable') }
        }
      }
      const refusalText = () => {
        switch (reason()) {
          case 'davish incompatible':
            return {
              title: t('serverPanel.incompatible', 'Incompatible davish version'),
              description: t(
                'serverPanel.incompatibleHint',
                '{module} needs a davish build compatible with this version of nocx.',
                { module: title() },
              ),
            }
          case 'davish outdated':
            return {
              title: t('serverPanel.outdated', 'Server Panel component needs an update'),
              description: t(
                'serverPanel.outdatedHint',
                'The installed copy is older than this version of nocx needs. Downloading it again replaces the copy in place; your terminal and your sessions are untouched.',
              ),
            }
          case 'tool missing':
            return {
              title: t('serverPanel.toolMissing', '{module} cannot read this host', {
                module: title(),
              }),
              // The reason is the WIRE's (`tool missing`) and it carries no
              // program name, so this sentence names none either: the surface
              // serves whatever the catalogue lists, and «no service manager»
              // was true only while Services was the whole catalogue.
              description: t(
                'serverPanel.toolMissingHint',
                'This host is missing a program {module} reads, so there is nothing to show.',
                { module: title() },
              ),
            }
          default:
            if (failed()) {
              // THE BOOTSTRAP ITSELF FAILED — no answer arrived, or the answer
              // was a transport error. It is not a fact about the helper, and
              // the old sentence claimed one: a module this build cannot serve
              // answered «the helper is unavailable» about a host whose helper
              // was running. The card names what happened and promises nothing
              // it does not know.
              return {
                title: t('serverPanel.openFailed', 'Could not open {module} on this host', {
                  module: title(),
                }),
                description: t(
                  'serverPanel.openFailedHint',
                  'The panel asked this host for the module and got no answer it could show. Nothing in your terminal changed, and no empty panel was drawn.',
                ),
              }
            }
            return {
              title: t('helper.connection', 'The nocx helper is unavailable for this connection.'),
              description: t(
                'serverPanel.unavailableHint',
                'Nothing is broken in this tab — the panel needs its helper on the host before it can open.',
              ),
            }
        }
      }
      // ONE NODE, ONE OWNER. Solid's JSX builds a real DOM node, so a `<Button>`
      // created here and handed to two slots is a button that MOVES: whatever
      // slot inserts it last takes it out of the other, silently. The Page's
      // `actions` is therefore the only place it is used — a refusal names its
      // reason in the body, and the way back is the header's, as it is in every
      // other state of this surface.
      const backAction = (
        <Button variant="default" size="sm" onClick={this.returnToTerminal}>
          {t('serverPanel.terminal', 'To terminal')}
        </Button>
      )
      const hostGlyph = () => (this.kind === 'local' ? <MonitorIcon /> : <ServerIcon />)

      /** The first-run offer: what the component is, what it costs, and the two
       *  things a person can do about it. */
      // THREE STATES, THREE SENTENCES (nocx-e6kmg.47). Which state the page is
      // in is the boot answer's own word, from the closed list
      // INSTALL_OFFERED_FOR names; the body is derived from that word here and
      // from nowhere else, so the header (`Needs reinstall`) and the body can
      // no longer describe two different things about one copy on one machine.
      //
      // `davish failed verification` is the state this fixes: its copy IS
      // installed and failed its signature or checksum, so an install card that
      // said nothing was there contradicted the header beside it.
      //
      // It reads `stateName()` and not `reason()` (nocx-e6kmg.47 review): the
      // header's readout and the body's copy answer ONE question, and a second
      // reading of the same facts — even one that agreed today — is a second
      // owner of it. A state `stateName()` reports beyond these three
      // (`installing`, `install failed`) has no offer to describe: the body is
      // a progress or failure card there, never `offer()`.
      const offerState = () => {
        switch (stateName()) {
          case 'davish outdated':
            return 'outdated'
          case 'davish failed verification':
            return 'failed'
          default:
            return 'first'
        }
      }
      const offerCopy = () => {
        switch (offerState()) {
          case 'outdated':
            return {
              title: t('serverPanel.outdated', 'Server Panel component needs an update'),
              description: t(
                'serverPanel.outdatedHint',
                'The installed copy is older than this version of nocx needs. Downloading it again replaces the copy in place; your terminal and your sessions are untouched.',
              ),
            }
          case 'failed':
            return {
              title: t('serverPanel.reinstall.title', 'Server Panel component needs reinstalling'),
              description: t(
                'serverPanel.reinstall.desc',
                'The copy installed on this machine did not pass its signature and checksum check, so nocx will not run it. Downloading it again replaces that copy in place; your terminal and your sessions are untouched.',
              ),
            }
          default:
            return {
              title: t('serverPanel.install.title', 'Install Server Panel component'),
              description: t(
                'serverPanel.install.desc',
                'Server Panel is distributed as a separate signed GPL-3.0 component. It downloads once, verifies its signature and SHA-256, and then works offline from the cache. Your SSH secrets stay in nocx.',
              ),
            }
        }
      }
      const offer = () => (
        <EmptyState
          icon={<ServerIcon />}
          title={offerCopy().title}
          description={offerCopy().description}
          action={
            <ActionGroup ariaLabel={t('serverPanel.install.actions', 'Install actions')}>
              <Button variant="default" size="sm" onClick={this.returnToTerminal}>
                {t('serverPanel.install.cancel', 'Cancel')}
              </Button>
              <Button variant="primary" size="sm" onClick={startInstall}>
                {t('serverPanel.install.action', 'Download and open')}
              </Button>
            </ActionGroup>
          }
        />
      )

      /** What the install is doing, in words a person reads, beside the
       *  report the wire actually carried. The phase's token is the wire's;
       *  the sentence is this surface's. */
      const installPhaseLabel = (report?: ServerpanelInstallProgress) => {
        if (!report) {
          return t('serverPanel.install.installing', 'Installing the Server Panel component…')
        }
        if (report.phase === 'verifying') {
          return t('serverPanel.install.verifying', 'Verifying signature and SHA-256…')
        }
        return t('serverPanel.install.downloading', 'Downloading… {done} / {total}', {
          done: formatBytes(report.done),
          total: formatBytes(report.total),
        })
      }

      const installing = () => {
        const report = () => {
          const state = installState()
          return state.kind === 'installing' ? state.progress : undefined
        }
        /** Whether the install has named a size yet. Before the first report
         *  there is nothing to measure and the card says so with the kit's
         *  Spinner; after it, the bar IS the account of the work and a second
         *  spinner beside it would be motion that reports nothing (ALX-3512,
         *  §3.4 keeps the spinner in Band 1). */
        const measured = () => (report()?.total ?? 0) > 0
        return (
          <EmptyState
            icon={measured() ? undefined : <Spinner label={installPhaseLabel(report())} />}
            title={installPhaseLabel(report())}
            description={t(
              'serverPanel.install.installingNote',
              'The download is verified against the component signature and its SHA-256 before anything runs.',
            )}
            actionsLayout="stacked"
            action={
              <>
                <Show when={measured()}>
                  <div class="server-panel__install-progress">
                    <ProgressBar
                      value={
                        report()?.phase === 'verifying'
                          ? 1
                          : (report()?.done ?? 0) / (report()?.total ?? 1)
                      }
                      ariaLabel={installPhaseLabel(report())}
                      size="md"
                    />
                  </div>
                </Show>
                <Button variant="default" size="sm" onClick={cancelInstall}>
                  {t('serverPanel.install.cancel', 'Cancel')}
                </Button>
              </>
            }
          />
        )
      }

      const installFailed = (code?: ServerpanelInstall['reason']) => (
        <StatusCard
          tone="danger"
          /* Two actions under a 32rem measure: stacked, so the sentence keeps
             its width and the buttons sit below it rather than squeezing the
             description into a column beside them (ALX-3291). */
          actionsLayout="stacked"
          title={installSentence(code)}
          description={t(
            'serverPanel.install.failedNote',
            'Nothing was started and your terminal is unaffected.',
          )}
          action={
            <ActionGroup ariaLabel={t('serverPanel.install.actions', 'Install actions')}>
              <Button variant="default" size="sm" onClick={() => this.paneHost?.requestClose()}>
                {t('serverPanel.action.closeTab', 'Close tab')}
              </Button>
              <Button variant="primary" size="sm" onClick={startInstall}>
                {t('serverPanel.install.retry', 'Retry')}
              </Button>
            </ActionGroup>
          }
        />
      )

      const unavailable = () => (
        <StatusCard tone={failed() ? 'danger' : 'warning'} {...refusalText()} />
      )

      return (
        <Page
          title={title()}
          titleHidden
          scrollMode="contained"
          actions={backAction}
          meta={
            <>
              <span
                class="server-panel__host"
                title={this.machineLabel()}
                data-server-host={this.host}
              >
                {hostGlyph()}
                <span>{this.machineLabel()}</span>
              </span>
              <span aria-hidden="true">·</span>
              {/* Band 1's readout. A download is the one state that is MOVING,
                  and §3.4 gives it the kit's Spinner here rather than a redraw
                  of the same dot every percent: the words stay the same and the
                  ring says the panel is working. Every other state keeps the
                  dot, which says what its colour means and carries the dot-less
                  reading for a person who cannot see it. */}
              <Show
                when={stateName() === 'installing'}
                fallback={
                  <StatusDot
                    tone={status().tone}
                    accessibleName={t('serverPanel.status.marker', 'Panel state')}
                  >
                    {status().label}
                  </StatusDot>
                }
              >
                <Spinner size="sm" label={status().label} />
                <span>{status().label}</span>
              </Show>
            </>
          }
        >
          {/* The panel's identity IS the pair the key names, so the DOM
              carries both halves: a reader that reconstructs the session
              from a pane id would be reading a second answer to the same
              question. */}
          <div class="server-panel__body" data-server-panel data-session-id={this.sessionId}>
            <Show when={!result.loading}>
              <Show
                when={result()?.url}
                fallback={
                  <div class="server-panel__state" data-server-state={stateName()}>
                    <Show when={installOffered()} fallback={unavailable()}>
                      <Show
                        when={installState().kind === 'installing'}
                        fallback={
                          <Show when={installState().kind === 'failed'} fallback={offer()}>
                            {installFailed(
                              (installState() as { reason?: ServerpanelInstall['reason'] }).reason,
                            )}
                          </Show>
                        }
                      >
                        {installing()}
                      </Show>
                    </Show>
                  </div>
                }
              >
                {(url) => (
                  <iframe
                    class="server-panel__frame"
                    title={title()}
                    src={url()}
                    sandbox={result()?.sandbox ?? ''}
                    referrerpolicy="no-referrer"
                    ref={setFrameEl}
                    // The launch parameter is what the document paints its
                    // FIRST frame in; this is the same scheme arriving at a
                    // document that is now listening. A message posted while
                    // the page is still loading can reach it before its own
                    // listener exists, so the loaded document is told once
                    // more rather than assumed.
                    onLoad={() => {
                      told = undefined
                      const el = frameEl()
                      if (el) tellFrame(el, url(), scheme())
                    }}
                  />
                )}
              </Show>
            </Show>
            <Show when={result.loading}>
              <div class="server-panel__state" data-server-state="opening">
                <EmptyState icon={<Spinner label={opening()} />} title={opening()} />
              </div>
            </Show>
          </div>
        </Page>
      )
    }

    return render(() => {
      // The tab still follows the locale after its frame retires (ALX-3291).
      createEffect(() => this.paneHost?.setTitle(this.tabTitle()))
      const [retired, setRetired] = createSignal(this.lifetime?.aborted ?? false)
      const retire = () => setRetired(true)
      this.lifetime?.addEventListener('abort', retire)
      onCleanup(() => this.lifetime?.removeEventListener('abort', retire))
      // Unmount the entire live subtree, including its message handlers and
      // pending bootstrap. Returning releases the singleton even if SSH took
      // back the same shell and kept its session id.
      return (
        <Show when={retired()} fallback={<LivePanel />}>
          <Page title={title()} titleHidden scrollMode="contained">
            <div class="server-panel__body" data-server-panel data-session-id={this.sessionId}>
              <div class="server-panel__state" data-server-state="retired">
                <StatusCard
                  tone="warning"
                  title={t('serverPanel.status.unavailable', 'Unavailable')}
                  description={t(
                    'serverPanel.retired',
                    'The SSH connection ended. Return to the terminal and reopen {module} from Server.',
                    { module: title() },
                  )}
                  action={
                    <Button
                      variant="primary"
                      size="sm"
                      onClick={() => {
                        this.returnToTerminal()
                        this.paneHost?.requestClose()
                      }}
                    >
                      {t('serverPanel.terminal', 'To terminal')}
                    </Button>
                  }
                />
              </div>
            </div>
          </Page>
        </Show>
      )
    }, root)
  }
}
