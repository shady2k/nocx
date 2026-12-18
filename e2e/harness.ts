import {
  test as base,
  expect as baseExpect,
  type Locator,
  type Page,
  type TestInfo,
} from '@playwright/test'

import type { UpdateState } from '../frontend/bindings/github.com/shady2k/nocx/internal/update/models'
import { BASE_URL } from './base-url'
import {
  captureSnapshotsForTest,
  registerBackendForTest,
  reportFailureContext,
  watchPageForTest,
} from './failure-context'
import { PER_TEST_LOG_BYTES, tailOf } from './log-tail.mts'
import { reportStandingModals } from './modal-report'
import { recordPaneConnections, shownIntegratedSession } from './pane-connections'
import { readStand } from './stand'
import { traceIdForTest, traceparentForTest } from './trace-context.mts'

export { expect } from '@playwright/test'
export type { Page } from '@playwright/test'

/**
 * The one passphrase the SHARED stand's vault is ever set up with.
 *
 * A constant rather than a literal in each spec, because `resetStand` has to
 * be able to unlock what a spec set up (see the vault paragraph there): two
 * spellings of this would agree until the day one of them changed, and the
 * symptom would be a top-sheet unlock prompt over somebody else's surface.
 *
 * Specs that bring their own backend own their own passphrase and must NOT
 * use this — theirs is disposable with the backend, and several of them are
 * about what a particular passphrase does.
 */
export const SHARED_VAULT_PASSPHRASE = 'master-passphrase-7'

/**
 * Wait until the startup/reconnect overlay has left the top layer.
 *
 * The native dialog makes the rest of the document inert while it is open.
 * This is deliberately separate from `promptReady`: callers that use a
 * shortcut or fill a different control after navigation still need to wait
 * for the application's input gate without asserting a particular editor.
 */
export async function appReadyForInput(page: Page): Promise<void> {
  const overlay = page.locator('dialog.ui-connection-overlay')
  await baseExpect(overlay).toHaveCount(1, { timeout: 10_000 })
  await baseExpect(overlay).not.toHaveAttribute('open', { timeout: 10_000 })
}

/**
 * Wait until the prompt editor owns input and typing can safely begin.
 *
 * Scoped to the ACTIVE pane, not to the document. Every open tab has its own
 * `.nocx-editor-input`, so a bare locator resolves to one element with a single
 * tab and N with more — Playwright's strict mode then fails the wait rather than
 * the assertion, which reads like a product bug and is not one. That is what
 * broke every multi-tab-input case (nocx-4ff.28) when this helper met a suite
 * that opens a second tab.
 *
 * Waiting on the active pane is also the more correct statement: readiness is a
 * property of the tab under test, not of whichever editor the DOM lists first.
 */
export async function promptReady(page: Page): Promise<void> {
  await appReadyForInput(page)
  const input = page.locator('.pane.active .nocx-editor-input')
  await baseExpect(input).toBeVisible({ timeout: 10_000 })
  await baseExpect(input).toBeFocused({ timeout: 10_000 })
}

/**
 * Wait until an ssh open has SETTLED on a shell, and then until its prompt
 * owns the keyboard.
 *
 * `promptReady` alone is not that fact at an ssh open, because both halves of
 * the open order own the same composer: the pane's editor takes a keystroke
 * while the plain half is on screen, and keeps taking them after the proved
 * integrated shell has replaced it. A line typed in between belongs to the
 * bind it was typed into, and a quiet swap replaces that bind whole: the line
 * is written to NEITHER shell and comes back to the composer as the person's
 * own draft, because a new bind settles what the old one held
 * (terminal-content.ts, `_settleDeferredShellSubmissions`). So no command runs,
 * no block appears, and a spec waiting for that block burns its whole timeout
 * on a command nobody executed. That is what the WebKit shards of PR #1099 and
 * PR #1105 hit (nocx-o7knq).
 *
 * THE HEAD IS NOT THE BIND, and waiting for it alone still types at the wrong
 * shell. `data-attempt` is the order's `shown:candidate` pair (design §5.2):
 * `plain:*` while the plain half is what the person has, `integrated:none`
 * once the integrated shell is the one on screen with no candidate beside it.
 * But the renderer learns that from a `pane.connection` observation, and the
 * observation arrives BEFORE the pane is bound to the shell it announces: the
 * quiet swap then asks the backend which session holds the pane
 * (`sessions.live`) and claims it, and only the resulting bind writes the
 * pane's `data-session-id` (terminal-content.ts, `markAsFileDropTarget`). For
 * the whole round trip the head already says `integrated:none` while the
 * composer still belongs to the plain shell — the window nocx-o7knq's shard
 * typed into, which is why waiting for the head alone was not the fix.
 *
 * So the wait has two facts, and the second is the one that matters: the head
 * says the order chose the integrated shell, and the pane's `data-session-id`
 * IS the session that observation named. `e2e/pane-connections.ts` keeps the
 * observations the page received, so this reads the same notification the
 * renderer read rather than a new attribute or a timer. e2e/open-order-session-
 * bind.spec.ts holds the adoption's own answer to prove the difference.
 *
 * Specs that are ABOUT the race must not use this. They wait for `plain:*`
 * first and for the swap afterwards, because the plain half is what they are
 * testing (e2e/shell-startup-visibility.spec.ts,
 * e2e/ssh-submit-after-prompt.spec.ts).
 *
 * Both facts belong to one pane (ALX-3882). The caller can name the pane
 * explicitly or use the active pane when its connection head settles.
 */
export async function promptReadyForOpenedShell(
  page: Page,
  onBindMismatch?: (actual: string | null, expected: string) => void,
  paneId?: string,
): Promise<void> {
  const openingPane = page.locator(
    paneId === undefined ? '.pane.active' : `.pane[data-pane-wire-id="${paneId}"]`,
  )
  const head = openingPane.locator('[data-testid="connection-head"]')
  await baseExpect(head).toHaveAttribute('data-attempt', 'integrated:none', { timeout: 120_000 })
  let resolvedPaneId = paneId ?? (await openingPane.getAttribute('data-pane-wire-id'))
  if (!resolvedPaneId) {
    await baseExpect
      .poll(async () => {
        resolvedPaneId = await openingPane.getAttribute('data-pane-wire-id')
        return Boolean(resolvedPaneId)
      })
      .toBe(true)
  }
  const targetPaneId = resolvedPaneId
  if (!targetPaneId) throw new Error('The opened pane has no wire id')
  const pane = page.locator(`.pane[data-pane-wire-id="${targetPaneId}"]`)
  await baseExpect
    .poll(
      async () => {
        const adopted = shownIntegratedSession(page, targetPaneId)
        if (adopted === undefined) return false
        const bound = await pane.getAttribute('data-session-id')
        if (bound === adopted) return true
        onBindMismatch?.(bound, adopted)
        return false
      },
      { timeout: 120_000 },
    )
    .toBe(true)
  await promptReady(page)
}

/** Open a saved SSH profile through Quick Connect. */
export async function selectSavedSSHProfile(page: Page, name: string): Promise<void> {
  await page.keyboard.press('Control+Shift+P')
  const search = page.locator('.quick-connect__search input')
  await baseExpect(search).toBeVisible()
  await search.fill(name)
  const row = page.locator('.quick-connect__item:not(.quick-connect__item--system)', {
    hasText: name,
  })
  await baseExpect(row).toBeVisible()
  await baseExpect(row).toHaveAttribute('aria-selected', 'true')
  await page.keyboard.press('Enter')
}

/** Replace the cold setup tab with a new Helper tab after installation (ADR-d3ggkw9d). */
export async function openHelperPaneAfterServing(page: Page, profileName: string): Promise<void> {
  const activeTab = page.locator('.nocx-tab[aria-selected="true"]')
  const head = page.locator('.pane.active [data-testid="connection-head"]')
  await baseExpect(head).toHaveAttribute('data-helper', 'serving', { timeout: 120_000 })
  const setupPaneID = await activeTab.getAttribute('aria-controls')
  if (!setupPaneID) throw new Error('The SSH setup tab has no pane')

  await selectSavedSSHProfile(page, profileName)
  await baseExpect(activeTab).not.toHaveAttribute('aria-controls', setupPaneID)
  await promptReadyForOpenedShell(page)

  const setupTab = page.locator(`.nocx-tab[aria-controls="${setupPaneID}"]`)
  await setupTab.hover()
  await setupTab.getByRole('button', { name: 'Close tab', exact: true }).click()
  await baseExpect(setupTab).toHaveCount(0)
  await clickIntoEditor(page)
  await promptReady(page)
}

/**
 * Put the sidebar on `viewId` and leave it there.
 *
 * IDEMPOTENT ON PURPOSE, because the activity-bar button is a TOGGLE and the
 * sidebar's active view is now PERSISTED (nocx-mqie.1, ADR-0048): a spec that
 * reloads mid-test comes back with its view ALREADY showing, and a second
 * unconditional click is then the thing that closes the panel it was asked to
 * open. That is what the notes spec did across its `page.reload()`, and it is
 * the single-test version of what `resetStand` handles between tests.
 *
 * `aria-selected` is the button's own account of whether its view is the one
 * on screen (ui/icon-button.tsx), so it answers the question directly rather
 * than by guessing from the panel.
 */
export async function showSidebarView(page: Page, viewId: string): Promise<void> {
  const button = page.locator(`.activity-bar button[data-view="${viewId}"]`)
  await baseExpect(button).toBeVisible({ timeout: 15_000 })
  if ((await button.getAttribute('aria-selected')) !== 'true') {
    await button.click()
  }
  await baseExpect(button).toHaveAttribute('aria-selected', 'true', { timeout: 10_000 })
}

/**
 * Wait until the Settings page has LOADED, not until it has merely mounted.
 *
 * NEVER `.ui-page__scroll` — thirteen specs used to open Settings and wait for
 * that, and the reason it looked like a readiness signal is the reason it is
 * the wrong one. Its presence reports the SCROLL MODE, and Settings changes
 * mode as it loads: with nothing selected the body falls back to `page` mode
 * and paints a scroller around "Loading settings…", then `settings.describe`
 * answers, the landing effect selects the first registry page — Connections,
 * which is `scrollMode: 'contained'` (settings.tsx) — and the scroller is
 * REPLACED by `.ui-page__contained`. So the element exists only while Settings
 * is still loading, and a spec waiting for it was racing the load: it passed
 * when it caught the loading frame and failed when it missed it, which is
 * exactly the intermittency nocx-rv53x records. The page renders every time —
 * the error-context snapshot of every failing run shows a fully painted
 * Connections page — so there is no product defect behind those thirty
 * failures, only a spec waiting on a frame that is on its way out.
 *
 * The rail is the honest signal: `<Show when={loadState() === 'ready'}>` is
 * what puts it on screen, so it appears when the data has arrived and stays
 * for every page, in either scroll mode.
 *
 * A spec that wants the SCROLLER — the scroll-ownership and settings-scroll
 * probes do — waits on this first and then opens a `page`-mode section, which
 * is what a user does and is the only state in which that element is a stable
 * fact rather than a passing frame.
 */
export async function settingsReady(page: Page): Promise<void> {
  await baseExpect(page.locator('[aria-label="Settings sections"]')).toBeVisible({
    timeout: 15_000,
  })
}

/** Change the language through Settings and wait for the translated interface. */
export async function switchLanguage(page: Page, locale: 'en' | 'ru'): Promise<void> {
  if ((await activeLocale(page)) !== locale) {
    await page.keyboard.press('Escape')
    await page.keyboard.press('Meta+,')
    const railItem = page.locator('.ui-grouped-nav__item[data-item="Interface"]')
    await baseExpect(railItem).toBeVisible({ timeout: 15_000 })
    await railItem.click()
    const select = page.locator('[data-key="ui.language"] select')
    await baseExpect(select).toBeVisible({ timeout: 10_000 })
    // The option's label is an endonym: «English» and «Русский» are the same
    // words in both catalogues, so this locator works in either language.
    await select.selectOption({ label: locale === 'en' ? 'English' : 'Русский' })
  }
  await baseExpect(
    page.getByPlaceholder(locale === 'en' ? 'Search settings…' : 'Поиск настроек…'),
  ).toBeVisible({
    timeout: 10_000,
  })
}

/** The locale the window is speaking, as the renderer's own bootstrap cache
 *  records it on every reconcile (i18n/bootstrap.ts). Null when the page has
 *  not written one yet, which is the same answer as "English". */
async function activeLocale(page: Page): Promise<string | null> {
  try {
    return await page.evaluate(() => localStorage.getItem('nocx:bootstrap:locale:v1'))
  } catch {
    return null
  }
}

/**
 * Click into the active pane's prompt editor.
 *
 * Six specs used to spell this `page.mouse.click(box.x + box.width / 2, box.y +
 * box.height - 30)` on the pane, each with a comment saying what it meant —
 * "near the bottom of the pane, where the editor lives". The 30 is a guess at
 * how tall the editor is, and the editor's height follows the terminal font, so
 * the guess is a claim about the host rather than about the product. Its
 * sibling defect — a double-click at a fixed 120px — was landing on a space in
 * the e2e container while passing on the author's Mac (nocx-z9s9.10).
 *
 * The pane centre is deliberately still avoided, and that reason is real: it
 * lands on the xterm area whose hidden textarea takes focus, and the
 * focus-bounce handler then bails because focus is already inside the xterm
 * container. Clicking the editor itself reaches the editor's own
 * click-to-focus handler, which is the path these specs are about. It also
 * still reaches the pane's handlers — a contextmenu on the editor bubbles — so
 * the right-click paste case keeps working through the same seam.
 */
export async function clickIntoEditor(
  page: Page,
  opts: { button?: 'left' | 'right' } = {},
): Promise<void> {
  await page.locator('.pane.active .nocx-editor-input').click({ button: opts.button ?? 'left' })
}

declare global {
  interface Window {
    __nocxToastMessages?: string[]
  }
}

/**
 * Remember every toast the product draws, from before the first application
 * script runs.
 *
 * It observes the RENDERED element — the kit's own `.ui-toast__message`, the
 * thing a person sees — and not the `notify.toast` frame, so a build that
 * received the push and failed to present it is still a failure here.
 *
 * The memory is what makes a claim about a toast that AUTO-DISMISSES safe: a
 * bare `toBeVisible` is a bet on looking before the four-second timer runs out
 * (frontend/src/ui/toast.tsx), and a spec that loses that bet on a slow runner
 * reports a missing toast that was drawn.
 */
export async function recordToasts(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.__nocxToastMessages = []
    const harvest = (node: Node): void => {
      if (!(node instanceof HTMLElement)) return
      const toasts = node.matches('.ui-toast') ? [node] : [...node.querySelectorAll('.ui-toast')]
      for (const el of toasts) {
        window.__nocxToastMessages!.push(el.querySelector('.ui-toast__message')?.textContent ?? '')
      }
    }
    const observe = (): void => {
      new MutationObserver((records) => {
        for (const record of records) record.addedNodes.forEach(harvest)
      }).observe(document.documentElement, { childList: true, subtree: true })
    }
    if (document.documentElement) observe()
    else document.addEventListener('DOMContentLoaded', observe)
  })
}

/** Wait until the product has drawn a toast carrying `text`. The budget is a
 *  hang detector, not a claim about how fast a shared runner is: this
 *  predicate spans a real pty, the OSC parser, a round trip to the backend's
 *  ingress, the router, the toast sink and a push back to the renderer. */
export async function expectToast(page: Page, text: string): Promise<void> {
  await baseExpect
    .poll(async () => page.evaluate(() => window.__nocxToastMessages ?? []), {
      timeout: 30_000,
      message: `no toast ever carried ${JSON.stringify(text)}`,
    })
    .toContain(text)
}

// vite serves the page alone, so nothing installs the wails runtime — the
// frontend reads window.go at startup and would find nothing. This supplies it,
// pointed at the stand Playwright started.
//
// Read from the stand's manifest rather than from environment variables. The
// backend mints its token at startup, and a process cannot put a value back
// into its parent's environment, so a token that travelled by env had to be
// exported by whatever shell script started the backend — which is precisely
// the second entry point this arrangement removed.
//
// A spec that needs its OWN backend overrides this afterwards with
// bindEndpoint(); its accessor wins whether the page shim runs before or after it.
//
// traceparent is optional and, when given, rides along on the SAME
// ResolveBackend object the renderer already reads at startup — no second
// binding, no second round trip. Dispatcher (frontend/src/dispatcher.ts)
// reads endpoint.traceparent and appends it to the WebSocket URL; the
// backend continues it at the connection's entry (internal/transport/ws.go,
// log.ContinueTrace). See e2e/trace-context.ts for where it is minted.
async function injectWailsShim(page: Page, traceparent?: string): Promise<void> {
  const stand = readStand()
  await page.addInitScript(
    (opts: { p: number; t: string; tp: string }) => {
      // THE DECISION TRACE IS ON IN THIS STAND (nocx-atpw5.1.39). `logKeydown`
      // reports which surface saw each keydown, and the failure block prints
      // the console — that one field is what tells "the composer dropped it"
      // from "the grid was given it". It is safe to have on here only because
      // `keyShape` (frontend/src/log.ts) writes the key's CLASS, never a
      // character: a password typed into a running ssh reaches this listener
      // as an ordinary letter.
      ;(window as unknown as { nocxDebug?: unknown }).nocxDebug = true
      ;(window as unknown as { go: unknown }).go = {
        main: {
          WailsApp: {
            ResolveBackend: () =>
              Promise.resolve({
                ok: true,
                host: '127.0.0.1',
                port: opts.p,
                token: opts.t,
                kind: '',
                message: '',
                remedy: '',
                ...(opts.tp ? { traceparent: opts.tp } : {}),
              }),
            CheckForUpdate: () => Promise.resolve(null),
            ReportHealthy: () => Promise.resolve(),
            ApplyUpdate: () => Promise.resolve(),
          },
        },
      }
    },
    { p: stand.port, t: stand.token, tp: traceparent ?? '' },
  )
}

/**
 * The failure report, written once per test whichever fixtures it used
 * (failure-context.ts). AUTO, which Playwright sets up before every non-auto
 * fixture and so tears down after them — the `page` fixture has already taken
 * its snapshot by then, and every backend and client the test registered is
 * in.
 */
/**
 * THE DISPOSABLE ROOTS A TEST CREATED ARE REMOVED WHEN IT ENDS
 * (nocx-atpw5.1.40).
 *
 * Every spec that runs a backend of its own makes a root for it — a fresh
 * `mkdtempSync(join(tmpdir(), …))` — and nothing ever removed one. Measured on
 * this machine after seven test runs: 31 roots left in /tmp, 683 MiB together,
 * 21 MB for an ordinary one and 51 MB for the heaviest (the home keeps a copy of
 * the helper binary, which is 21 MB of it, and a dev build's debug logs are the
 * rest). A `nocx-helper serve` daemon was still running for each of them. CI pays
 * this on the runner's disk, inside the container's overlay, once per test that
 * starts a backend — the one thing in this suite that grows with the test count
 * and never shrinks, and the shape the ci-e2e leg died in on 2026-11-05.
 *
 * THE SCOPE THE ROOT WAS CREATED IN IS THE SCOPE THAT REMOVES IT. A root made in
 * `beforeAll` belongs to the file and goes at the end of it; one made inside a
 * test (or its beforeEach) goes at the end of that test. The scope is read off
 * the test fixture: it is set up before any `beforeEach` runs, so a root created
 * from a hook or a test body is counted against that test, and a root from
 * `beforeAll` — which runs before fixtures exist — is not.
 *
 * AFTER the failure report, never before: the report reads this backend's log and
 * its helper's out of that very directory (e2e/failure-context.ts), so removing
 * it first would turn every failure into one that names no log.
 */
const rootsCreatedByTest = new Set<string>()
const rootsCreatedByFile = new Set<string>()
let testInFlight = false

/** Record a disposable root so the teardown below can remove it — once, in the
 *  scope that first saw it. Called by VaultBackend's constructor and nowhere
 *  else: a restart re-enters start() on the same root, and a root recorded twice
 *  is a root removed in the wrong scope (see the constructor). */
function rememberDisposableRoot(root: string): void {
  const scope = testInFlight ? rootsCreatedByTest : rootsCreatedByFile
  if (!rootsCreatedByFile.has(root) && !rootsCreatedByTest.has(root)) scope.add(root)
}

/** Stop whatever serves this root, then remove it.
 *
 *  The helper daemon outlives the backend on purpose — it serves the pane's
 *  session across backend restarts — so the directory cannot just be unlinked
 *  under it. `helperDaemonPids` is the harness's existing answer to "which
 *  daemon serves this home"; it reads /proc, so on a host without one this is a
 *  no-op and the removal still happens. Best effort throughout: a tidy-up that
 *  throws while a test is failing replaces one failure with another. */
function removeDisposableRoot(root: string): void {
  for (const pid of helperDaemonPids(join(root, 'home'))) {
    try {
      process.kill(pid, 'SIGTERM')
    } catch {
      /* already gone */
    }
  }
  try {
    rmSync(root, { recursive: true, force: true })
  } catch {
    /* the run's own exit removes it */
  }
}

const failureContextFixture: [
  (args: object, use: () => Promise<void>, info: TestInfo) => Promise<void>,
  { auto: true },
] = [
  // Playwright reads a fixture's dependencies off its first parameter's
  // destructuring pattern, so "none" has to be spelled as an empty one.
  // eslint-disable-next-line no-empty-pattern
  async ({}, use, info) => {
    testInFlight = true
    try {
      await use()
    } finally {
      testInFlight = false
    }
    await reportFailureContext(info, traceIdForTest(info.testId))
    for (const root of rootsCreatedByTest) removeDisposableRoot(root)
    rootsCreatedByTest.clear()
  },
  { auto: true },
]

export const test = base.extend<{ failureContext: void }, { appReady: void }>({
  // The app answers on its port before it can serve a session, and the suite
  // used to treat those as the same moment.
  //
  // playwright.config.ts waits for the `wails dev` URL, which the webview
  // serves as soon as vite is up. The BACKEND is not up then: app.New probes
  // the OS keystore synchronously (internal/app/app.go:275), and on a macOS
  // runner with no unlocked login keychain that probe runs to its full timeout
  // — five seconds in CI run 31085068686 — before the WebSocket exists. The
  // renderer cannot open a tab without it.
  //
  // Every spec opens with expect(TAB).toHaveCount(1) on the default 5s
  // expect timeout, so all of them raced that startup and most lost: 33 of 74
  // failed on shard 1, each reporting "resolved to 0 elements" while the
  // error-context snapshot taken moments later showed the tab present. It
  // reads as a broken product and is a harness that started measuring too
  // early.
  //
  // So readiness is waited for ONCE per worker, on its own page, with a budget
  // sized for a cold start rather than for an assertion. Raising every spec's
  // expect timeout would have worked too and would have made every genuine
  // failure in the suite slower to report.
  //
  // The startup stall itself is a product defect and is filed separately: a
  // terminal should not wait on a secret store to show a prompt.
  appReady: [
    async ({ browser }, use) => {
      // newPage() inherits nothing from `use`, so baseURL is passed
      // explicitly — from the module the config reads, not a copy.
      const context = await browser.newContext({ baseURL: BASE_URL })
      const page = await context.newPage()
      try {
        await injectWailsShim(page)
        await page.goto('/')
        // AT LEAST ONE, not exactly one. This is a readiness probe — the
        // question it asks is "can the backend serve a session yet", and a tab
        // is the observable proof. It is not an assertion about how many tabs
        // there are, and it never could be from here: this fixture is
        // worker-scoped, so it runs BEFORE the first test and therefore before
        // the layout reset that establishes that precondition.
        //
        // toHaveCount(1) held only while a fresh renderer always drew exactly
        // one tab. Since nocx-isoph.4 the strip is restored from the backend
        // and the stand keeps one home for the whole run, so webkit's worker
        // opens on whatever chromium's left behind — "Received: 2", 182 polls,
        // ninety seconds, every webkit test failing at 0ms behind it.
        await baseExpect(page.locator('.nocx-tab').first()).toBeVisible({ timeout: 90_000 })
      } finally {
        await context.close()
      }
      await use()
    },
    // THE FIXTURE NEEDS ITS OWN BUDGET, and this line is why. Without an
    // explicit timeout Playwright caps a fixture's setup at the TEST timeout —
    // so the 90 seconds asked for above were silently whatever `timeout:` in
    // playwright.config.ts happened to be. That was invisible while the test
    // ceiling was 60s and the cold start usually finished sooner; lowering the
    // ceiling to 30s cut this fixture in half and every webkit test in the run
    // failed at 0ms with "Fixture appReady timeout of 30000ms exceeded during
    // setup" (2026-08-18).
    //
    // A test ceiling and a cold start are different measurements and must not
    // share a number. The ceiling is short on purpose — nothing in this suite
    // legitimately takes thirty seconds — while this runs ONCE per worker and
    // is waiting on a process to boot.
    { scope: 'worker', auto: true, timeout: 120_000 },
  ],

  failureContext: failureContextFixture,

  page: async ({ page }, use, info) => {
    // Attached before anything else touches the page, so a failure's printed
    // block (nocx-n14oo.11) misses nothing this test's page ever did — the
    // listeners are cheap and a passing test never prints what they collect.
    // The fixture owns this page, so the harness must not close it.
    const diagnostics = watchPageForTest(info.testId, page, 'page', { closeAfterReport: false })
    // BEFORE the navigation below, for the same reason: a pane's observations
    // are how `promptReadyForOpenedShell` learns which session the open order
    // adopted, and a socket that already exists cannot be given them.
    recordPaneConnections(page)
    // One trace per Playwright test, derived from its own id — stable across
    // a retry, distinct from every other test's — so its own connection's
    // backend lines are findable by trace_id alone (e2e/trace-context.ts).
    const traceparent = traceparentForTest(info.testId)
    // BEFORE the test, not after it. A teardown answers for the test that has
    // just run and is skipped when that test dies badly; a setup answers for
    // the test that is about to run, which is the one whose result depends on
    // it. Whatever the last spec left — including a page that crashed with
    // eight tabs open — this is what the next one starts from.
    await resetStand()
    await injectWailsShim(page, traceparent)
    await use(page)
    // …and one thing is READ afterwards, on the way out of a test that
    // failed: whichever modal was standing over the page, by name. See
    // modal-report.ts for why that is a report and not an assertion.
    await reportStandingModals(page, info)
    // The report itself is the auto fixture's, and it runs after this page
    // is gone — so the snapshot is taken now, while there is one to take. The
    // block DOM is read at the same moment and under the same condition,
    // because what a failing `.cmd-block` selector matched is read off the
    // page or not at all (nocx-itmo2).
    if (info.status !== info.expectedStatus) {
      await diagnostics.captureSnapshot()
      await diagnostics.captureBlockDom()
    }
  },
})

/**
 * The suite's OTHER test object: no stand reset, no wails shim — and the same
 * failure diagnostics.
 *
 * Forty-four specs bring their own backend (`VaultBackend`, the API fixture
 * servers, the coordinator specs) and so must not have the shared stand reset
 * underneath them. Every one of them said `import { test as base } from
 * '@playwright/test'; const test = base`, which is a correct statement of "not
 * the harness's test" and also an opt-out of anything the suite ever decides
 * every spec should have. This is that statement with somewhere to put the
 * second kind of thing: it is still `base`, it still resets nothing, and it
 * cannot silently miss what the rest of the suite gets — today, the report
 * that names the modal standing over a failed test.
 *
 * They import it as `standalone as base`, so `const test = base` and the files
 * that call `base.describe` directly read exactly as they did. The alias is
 * what keeps this a one-line change per spec rather than a rename sweep across
 * files that also use `base` as a local for something else.
 */
/**
 * THE FILE'S OWN DISPOSABLE ROOTS GO WHEN ITS LAST TEST DOES (nocx-atpw5.1.40):
 * the ones a `beforeAll` made, which the per-test teardown above must not touch
 * because every test in the file shares them. Registered here, at the module
 * every spec imports, so no spec needs a line of its own; a file's own hooks run
 * before this one, so a home they still want to read is still there.
 */
base.afterAll(() => {
  for (const root of rootsCreatedByFile) removeDisposableRoot(root)
  rootsCreatedByFile.clear()
})

export const standalone = base.extend<{ failureContext: void }>({
  failureContext: failureContextFixture,

  page: async ({ page }, use, info) => {
    const diagnostics = watchPageForTest(info.testId, page, 'page', { closeAfterReport: false })
    recordPaneConnections(page)
    await use(page)
    await reportStandingModals(page, info)
    // Same as the `test` object's page fixture: read on the way out of a
    // failure, while there is a page to read (nocx-itmo2).
    if (info.status !== info.expectedStatus) {
      await diagnostics.captureSnapshot()
      await diagnostics.captureBlockDom()
    }
  },
})

/**
 * Put a client a spec built itself from `browser` on the failure report, and
 * hand its context to the harness.
 *
 * The coordinator specs need a fresh browser context per coordinator, so they
 * never use the `page` fixture — and until this existed, a failure in one of
 * them printed no failure context at all (remote-coordinator-reclaim, CI
 * 2026-09-19: a hidden editor, and nothing in the log to say why). Call it
 * before navigating, so the console and frames are collected from the first
 * byte. The harness snapshots and closes the context after it reports, so the
 * spec must NOT close it in its `finally`; closing it on purpose mid-test, as
 * part of the scenario, is still the spec's to do.
 */
export function watchClient(page: Page, label: string): void {
  watchPageForTest(base.info().testId, page, label, { closeAfterReport: true })
}

/** Snapshot every watched client NOW — first thing in a `finally` that is
 *  about to stop the backend, which would otherwise paint its reconnect
 *  overlay over what the failure left on screen (captureSnapshotsForTest). */
export async function snapshotWatchedClients(): Promise<void> {
  await captureSnapshotsForTest(base.info().testId)
}

/**
 * Leave the backend holding exactly one undecorated tab, the UI state at its
 * declared defaults, and neither notes nor snippets.
 *
 * THE PRODUCT NOW REMEMBERS TABS (nocx-isoph.4): the backend owns the
 * workspace → tab → pane chain, and a renderer that goes away leaves the rows
 * where they are — which is the whole feature, and is what a renderer reload
 * brings back. The suite runs ONE stand for the entire run
 * (playwright.config.ts globalSetup), so without this every spec would inherit
 * the tabs the previous one opened, and the `toHaveCount(1)` every spec opens
 * with would fail in file order.
 *
 * IT TALKS TO THE BACKEND, NOT TO THE PAGE, and the first version did the
 * opposite: it clicked the close control on every tab, swallowed its own
 * failures, and therefore had two ways of quietly doing nothing. The gate
 * found both. A click cannot reach an SSH pane, because the renderer restores
 * that row into the chain and does not draw it (PaneManager.adopt) — so those
 * rows accumulated all run, and the specs that later reordered a strip were
 * refused with "not a permutation" while the ones asserting on a toast found
 * a leftover "connection was not reopened" warning beside their own.
 *
 * So it opens the control plane the way the renderer does — same URL, same
 * token subprotocol — reads the chain and closes every pane in it. Node's
 * WebSocket sends no Origin, which LoopbackOriginPolicy admits precisely
 * because a non-browser caller still has to present the token.
 *
 * Closing the last pane makes the backend mint a replacement, so this ends on
 * one tab nobody has named, coloured or pinned — the state a fresh profile is
 * in, and the state every spec's first assertion describes.
 *
 * IT THROWS. This is the precondition of every test in the suite, not a
 * tidy-up: a reset that failed silently is how a spec inherits state, and
 * "one spec is red for a reason it states" beats "twenty are red for a reason
 * none of them mention".
 */
async function resetStand(): Promise<void> {
  const stand = readStand()
  const wire = await openControlPlane(stand.port, stand.token)
  try {
    // Locale outlives the browser page. Reset it before the next renderer
    // opens, even if the previous test failed or closed its page in Russian.
    const settings = (await wire.call('settings.getSnapshot', {})) as {
      values: Record<string, unknown>
    }
    if (settings.values['ui.language'] !== 'en') {
      await wire.call('settings.reset', { key: 'ui.language' })
    }

    const layout = (await wire.call('layout.read', {})) as { panes: { id: string }[] }
    for (const pane of layout.panes) {
      await wire.call('panes.close', {
        id: pane.id,
        // The replacement is consulted only if this close would leave the
        // application with no tab at all — which the last one does. Its ids
        // are durable and therefore the caller's to mint (§7), exactly as
        // they are for the renderer.
        replacement: { tabId: uuidv7(), paneId: uuidv7(), cwd: '' },
      })
    }
    // AND THE UI STATE, which is a second document and a second way for one
    // spec to decide the next one's result. It carries the panel's WIDTH and
    // the tab in front; which PANEL a tab shows is the tab's own, on its
    // layout row (nocx-ouru5.1.18), and closing every pane above leaves a
    // fresh replacement tab with no panel — which the next boot seeds with
    // the declared default (the first registered view), exactly as a fresh
    // profile starts.
    //
    // Written as the whole document, because `uistate.set` takes the whole
    // renderer half (ADR-0048) — every field, whether or not this reset has an
    // opinion about it. The rail's top zone (nocx-y5jx1) is one of those
    // fields and it is REQUIRED: the decoder answers `rail is required` for a
    // document that leaves it out, and an omitted field here failed every spec
    // in the suite at its own reset rather than only the specs that arrange
    // the rail. An empty item list IS the untouched default — every catalogue
    // element visible, in catalogue order — which is the state a fresh profile
    // starts in, and it is what one spec must leave for the next.
    await wire.call('uistate.set', {
      sidebar: { width: 240 },
      activeTab: '',
      rail: { items: [] },
    })
    // AND THE NOTES LIBRARY, which is the third durable document a spec can
    // leave behind (nocx-9jcx7). A note outlives the renderer that wrote it —
    // that IS the feature — and the suite keeps ONE stand for the whole run,
    // so chromium's notes spec left its "Standup notes" where webkit's would
    // find it and match two rows: "strict mode violation … resolved to 2
    // elements", failing in the full suite and passing when the file is run
    // alone. That signature is a shared store, not a defect in what notes do.
    //
    // Deleting is right here and would be wrong anywhere else: this is a
    // disposable home (`$HOME` is moved for the whole run, e2e/preflight.ts),
    // and the state a spec's first assertion describes is an empty library.
    const notes = (await wire.call('notes.list', {})) as { notes: { id: string }[] }
    for (const row of notes.notes) {
      await wire.call('notes.delete', { id: row.id })
    }
    // AND THE SNIPPET LIBRARY, for the same reason and one more. Snippets are
    // durable the way notes are, so they cross a spec boundary the same way —
    // "e2e fill" resolved to three rows in a local run, one per suite run that
    // had gone before. Until now nothing noticed because snippets.spec.ts
    // deletes what it made, and that is exactly the fragility: a spec that
    // fails in the middle never reaches its own tidy-up, and it poisons every
    // later run against the same home rather than only its own. A precondition
    // that depends on the previous test having succeeded is not a
    // precondition.
    const snips = (await wire.call('snippets.list', {})) as { snippets: { id: string }[] }
    for (const row of snips.snippets) {
      await wire.call('snippets.delete', { id: row.id })
    }
    // AND THE VAULT'S LOCK, which is the fourth piece of shared-stand state a
    // spec inherits — and the only one no spec can be blamed for leaving,
    // because the PRODUCT sets it and is right to (nocx-76wyh).
    //
    // Design D9: the vault seals when the last client leaves
    // (internal/vault/presence.go). Every test here closes its context, and
    // every spec that brings its own backend leaves the shared stand with no
    // client attached for as long as it runs — which is longer than the
    // detach window, so the shared vault seals. It stays sealed, and the next
    // spec that touches a secret meets a sealed vault: the dispatcher's
    // global seam raises the unlock prompt for ANY rpc that lands on one
    // (quick-connect.tsx says so where it declines to offer its own row), and
    // that prompt is a top-sheet at the app root, over whatever surface the
    // spec was driving.
    //
    // That is nocx-76wyh, and presence.go's own header records the same
    // signature from nocx-58q7d: "eighteen specs reported it as
    // 'ui-prompt-overlay intercepts pointer events'". The click that fails is
    // in the spec that inherited the lock, never in the one whose departure
    // turned it — so no per-spec tidy-up can own this. It belongs here, where
    // the other three shared documents are declared.
    //
    // UNSEALED, not sealed: a spec's first assertion describes an application
    // whose secrets are available, and connections-settings.spec.ts's Connect
    // walk needs them. Uninitialized is left alone — there is nothing to
    // unlock, and the setup surface is a different flow with specs of its own.
    const vault = (await wire.call('vault.status', {})) as { state: string }
    if (vault.state === 'sealed') {
      await wire.call('vault.unseal', { means: 'passphrase', secret: SHARED_VAULT_PASSPHRASE })
    }
  } finally {
    wire.close()
  }
}

/**
 * A spec's own view of the control plane: one JSON-RPC call at a time, over a
 * socket opened for this purpose. The data plane is not touched — every frame
 * here is text — which is why it is a TYPE and not the renderer's client.
 *
 * Named rather than inferred because specs hold it across a whole test (a
 * restart changes the endpoint, not the shape), and a type spelled out of the
 * function that mints it would make every caller depend on that function's
 * identity.
 */
export interface ControlPlane {
  call: (method: string, params: unknown) => Promise<unknown>
  /** One call carrying a mutation identity on its request frame, answered with
   *  the raw envelope so a spec can assert a refusal as well as a result
   *  (ADR-8eej3e66 §4). */
  callWithMutation: (method: string, params: unknown, mutation: string) => Promise<ControlAnswer>
  /** Send a mutating call WITHOUT waiting for its answer, and return the
   *  request id `answer` and `cancel` take. A spec that hangs a mutation, asks
   *  what became of it, and withdraws it needs the id. */
  startMutation: (method: string, params: unknown, mutation: string) => number
  /** The answer to a request `startMutation` sent. */
  answer: (id: number) => Promise<ControlAnswer>
  /** Withdraw one request by id, through rpc.cancel. */
  cancel: (id: number) => Promise<void>
  close: () => void
}

/** The wire shape of one control answer: `error` is present exactly when the
 *  call was refused. */
interface ControlAnswer {
  id?: number
  result?: unknown
  error?: {
    code?: number
    message?: string
    data?: { retryAfterMs?: number; reason?: string; outcome?: string; operation?: string }
  }
}

/** THERE IS NO CAPACITY REFUSAL TO RETRY (ADR-8eej3e66 §7, stage 8).
 *
 *  This client used to retry `-32004` — the control plane's "busy" answer —
 *  because a stand shared with the renderer could refuse a probe's
 *  `session.output` while the renderer's own burst saturated a submission.
 *  The refusal class is gone: nothing refuses admission, a call waits under
 *  its declaration's turn, and the only answer a call can carry is its own.
 *  So one frame gets one answer here, and a redirect through a retry loop
 *  would only hide a stand that cannot answer at all. */

/** One frame, one answer, on the socket this closure owns. Retrying is the
 *  caller's business. */
function sendOnce(
  ws: WebSocket,
  id: number,
  method: string,
  params: unknown,
  mutation?: string,
): Promise<ControlAnswer> {
  const answer = Promise.withResolvers<ControlAnswer>()
  const onMessage = (ev: MessageEvent): void => {
    if (typeof ev.data !== 'string') return
    const msg = JSON.parse(ev.data) as ControlAnswer
    if (msg.id !== id) return
    ws.removeEventListener('message', onMessage)
    answer.resolve(msg)
  }
  ws.addEventListener('message', onMessage)
  const frame: Record<string, unknown> = { jsonrpc: '2.0', id, method, params }
  // The mutation identity rides the envelope, beside the id and the method:
  // it describes the invocation, not the params (ADR-8eej3e66 §4).
  if (mutation !== undefined) frame.mutation = mutation
  ws.send(JSON.stringify(frame))
  return answer.promise
}

/** One JSON-RPC call at a time over a socket opened for this purpose. The
 *  data plane is not touched: every frame here is text. */
export async function openControlPlane(port: number, token: string): Promise<ControlPlane> {
  const ws = new WebSocket(`ws://127.0.0.1:${port}/session`, `nocx.token.${token}`)
  await new Promise<void>((resolve, reject) => {
    const failed = (): void => reject(new Error(`e2e: control plane refused on port ${port}`))
    ws.addEventListener('open', () => resolve(), { once: true })
    ws.addEventListener('error', failed, { once: true })
    ws.addEventListener('close', failed, { once: true })
  })
  let nextId = 0
  /** One frame, one answer. An error is the answer and is reported as one. */
  const call = async (method: string, params: unknown): Promise<unknown> => {
    const answer = await sendOnce(ws, ++nextId, method, params)
    if (answer.error === undefined) return answer.result
    throw new Error(`e2e: ${method} answered an error: ${answer.error.message ?? ''}`)
  }
  const outstanding = new Map<number, Promise<ControlAnswer>>()
  const startMutation = (method: string, params: unknown, mutation: string): number => {
    const id = ++nextId
    outstanding.set(id, sendOnce(ws, id, method, params, mutation))
    return id
  }
  const answer = (id: number): Promise<ControlAnswer> => {
    const pending = outstanding.get(id)
    if (pending === undefined) throw new Error(`e2e: no request ${String(id)} is outstanding`)
    return pending
  }
  const callWithMutation = async (
    method: string,
    params: unknown,
    mutation: string,
  ): Promise<ControlAnswer> => {
    const id = startMutation(method, params, mutation)
    return answer(id)
  }
  const cancel = async (id: number): Promise<void> => {
    await call('rpc.cancel', { id })
  }
  return { call, callWithMutation, startMutation, answer, cancel, close: () => ws.close() }
}

/**
 * A UUIDv7, because the layout wire validates the version nibble and the
 * variant and refuses anything else — crypto.randomUUID is a v4.
 *
 * A second implementation of frontend/src/layout/uuid7.ts, and deliberately
 * so: importing renderer source into the harness would pull Solid and the
 * frontend's module graph into Playwright's Node process for four lines of
 * bit-twiddling. This one needs no monotonicity — the ids it mints are for a
 * replacement tab nobody sorts.
 */
function uuidv7(): string {
  const bytes = new Uint8Array(16)
  crypto.getRandomValues(bytes)
  const now = Date.now()
  bytes[0] = Math.floor(now / 2 ** 40) & 0xff
  bytes[1] = Math.floor(now / 2 ** 32) & 0xff
  bytes[2] = Math.floor(now / 2 ** 24) & 0xff
  bytes[3] = Math.floor(now / 2 ** 16) & 0xff
  bytes[4] = Math.floor(now / 2 ** 8) & 0xff
  bytes[5] = now & 0xff
  bytes[6] = 0x70 | (bytes[6] & 0x0f)
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = [...bytes].map((b) => b.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

// ── Vault e2e helper: managed nocx-server lifecycle ──────────────────
//
// VaultBackend wraps a nocx-server child process so a spec can stop and
// restart the backend with a fresh token (which changes per launch). The
// caller provides the binary path — readStand().server, or
// readStand().serverLoginSession for the one spec whose subject is the OS
// keystore — and start() returns the WS port and token.
//
// The disposable root passed to the constructor is used for every instance,
// so vault state (DB, sealed vault files) survives a restart. It is also what
// keeps two of these apart: the coordinator's discovery socket and its
// single-daemon lock live under the profile the home resolves, so one root is
// one backend and a second server on the same root refuses to start rather
// than quietly serving beside the first.
//
// Usage:
//   const backend = new VaultBackend(readStand().server, { root })
//   const { port, token } = await backend.start()
//   // … test …
//   const { port: p2, token: t2 } = await backend.restart()

import { spawn, execFileSync, type ChildProcess } from 'node:child_process'
import {
  existsSync,
  readFileSync,
  readdirSync,
  openSync,
  mkdirSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import { resolve, basename, join } from 'node:path'

import { awaitCoordinator } from './coordinator.mjs'
import { createHomeIsolation, type HomeIsolation } from './home-isolation'

/**
 * A disposable directory the caller owns and cleans up. The backend's whole
 * home is placed inside it, so its settings, profiles, vault documents, shell
 * integration and rc files all land there and nowhere else.
 *
 * This replaced an XDG_CONFIG_HOME/DATA/CACHE trio. Two reasons, and the second
 * is why it was worth the churn: the home covers ~/.nocx, the rc files and
 * ~/.ssh/config, which the trio never did — and the trio is Linux-only, because
 * internal/storage's darwin resolver goes straight to os.UserHomeDir() and
 * never looks at XDG. On a Mac the vault specs believed they were isolated and
 * were writing the developer's real Application Support directory.
 */
export interface DisposableRoot {
  root: string
}

export interface BackendEndpoint {
  port: number
  token: string
}

/** End an unattached shell without deleting its pane from the saved layout. */
export async function endUnattachedSession(
  endpoint: BackendEndpoint,
  session: { sessionId: string; replayFrom: number },
): Promise<void> {
  // `close` is scoped to sessions owned by this control-plane connection.
  // Attach the already-unattached session on this socket, then end it there.
  const wire = await openControlPlane(endpoint.port, endpoint.token)
  try {
    await wire.call('attach', { sessionId: session.sessionId, offset: session.replayFrom })
    await wire.call('close', { sessionId: session.sessionId })
  } finally {
    wire.close()
  }
}

export async function resolveBackend(page: Page): Promise<BackendEndpoint> {
  return page.evaluate(async () => {
    type Resolution = { ok: true; port: number; token: string } | { ok: false; message: string }
    type WailsBridge = {
      go?: {
        main?: {
          WailsApp?: {
            ResolveBackend?: () => Promise<Resolution>
          }
        }
      }
    }
    const bridgeWindow = window as unknown as WailsBridge
    const resolve = bridgeWindow.go?.main?.WailsApp?.ResolveBackend
    if (!resolve) throw new Error('ResolveBackend binding not available')
    const result = await resolve()
    if (!result.ok) throw new Error(result.message)
    return { port: result.port, token: result.token }
  })
}
/**
 * Read the vault lifecycle from the backend the spec is actually exercising.
 *
 * Specs that depend on a fresh or sealed vault must state that precondition
 * against the wire, not infer it from whichever offer row happens to render.
 * The shared stand deliberately keeps vault state across specs, so a UI-only
 * assertion can otherwise turn a stale home into a different activation path.
 */
export async function readVaultState(
  endpoint: BackendEndpoint,
): Promise<'uninitialized' | 'sealed' | 'unsealed'> {
  const wire = await openControlPlane(endpoint.port, endpoint.token)
  try {
    const result = await wire.call('vault.status', {})
    if (typeof result !== 'object' || result === null || !('state' in result)) {
      throw new Error('e2e: vault.status returned no lifecycle state')
    }
    const state = result.state
    if (state !== 'uninitialized' && state !== 'sealed' && state !== 'unsealed') {
      throw new Error(`e2e: vault.status returned invalid lifecycle state: ${String(state)}`)
    }
    return state
  } finally {
    wire.close()
  }
}

/** Initialize protection for tool-result screening without creating an endpoint.
 * Leaves Settings open after setup; callers choose their next surface. */
export async function ensureAssistantVault(
  page: Page,
  endpoint: BackendEndpoint,
  passphrase: string,
): Promise<void> {
  const state = await readVaultState(endpoint)
  if (state === 'unsealed') return
  if (state === 'sealed') {
    const wire = await openControlPlane(endpoint.port, endpoint.token)
    try {
      await wire.call('vault.unseal', { means: 'passphrase', secret: passphrase })
    } finally {
      wire.close()
    }
  } else {
    await page.keyboard.press('ControlOrMeta+,')
    await settingsReady(page)
    await page.locator('.ui-grouped-nav__item[data-item="vault"]').click()
    await baseExpect(page.getByText('Where it is stored')).toBeVisible()
    await page.getByRole('button', { name: 'Set up protection', exact: true }).click()
    await setUpVaultThroughTheSheet(page, passphrase)
  }
  await baseExpect.poll(() => readVaultState(endpoint)).toBe('unsealed')
}

/**
 * Where the backend keeps its documents — settings, profiles, the vault — under
 * a given isolated home.
 *
 * A spec that seeds or reads one of those files has to resolve the same
 * directory internal/storage does, and that directory is NOT the same shape on
 * every platform: internal/storage/paths.go sends darwin to
 * `~/Library/Application Support/<app>` via os.UserHomeDir(), and everything
 * else to os.UserConfigDir(), which with the XDG variables stripped (as the
 * home boundary strips them) is `~/.config/<app>`.
 *
 * connection-password.spec.ts hardcoded the `.config` form with a comment
 * asserting the XDG reasoning, which is true on Linux and false on macOS. The
 * spec passed in the bash container and failed on every Mac: it wrote a profile
 * where nothing read it, the Connections page stayed empty, and the button it
 * waited for never appeared. Exactly the split e2e/harness.ts's DisposableRoot
 * comment already records for the vault specs — the second time this repo has
 * paid for one directory being derived twice.
 *
 * The app name carries the `-dev` suffix because e2e never builds with
 * `-tags release` (internal/storage/appdir_dev.go).
 */
export function documentDir(isolatedHome: string): string {
  const app = 'nocx-dev'
  return process.platform === 'darwin'
    ? join(isolatedHome, 'Library', 'Application Support', app)
    : join(isolatedHome, '.config', app)
}

/**
 * Where an API collection's folder lives under a given isolated home.
 *
 * Two functions rather than one, because two directories: documentDir above
 * resolves the CONFIG dir and a collection lives under the DATA dir. They
 * coincide on darwin only — internal/storage/paths.go sends both to
 * `~/Library/Application Support/<app>` there, while everything else splits
 * os.UserConfigDir() (`~/.config/<app>`) from resolveDataDir, which reads
 * XDG_DATA_HOME or falls back to `~/.local/share/<app>`. The home boundary
 * strips XDG_DATA_HOME, so the fallback is the one that runs here.
 *
 * It takes the isolated home rather than a DisposableRoot for the same reason
 * documentDir does, and because there is already an owner of "what is the
 * home inside this root": home-isolation.ts, which canonicalises it (a tmpdir
 * path is an alias on macOS) and which VaultBackend hands back as
 * `backend.isolatedHome`. A caller re-deriving `<root>/home` here would be
 * the third derivation of that, and this file's own documentDir comment
 * records what the second one cost.
 *
 * api-tree.spec.ts and api-move.spec.ts both seed and assert files inside a
 * collection, and each had written this out for itself.
 */
export function collectionsDir(isolatedHome: string, name: string): string {
  const app = 'nocx-dev'
  const dataDir =
    process.platform === 'darwin'
      ? join(isolatedHome, 'Library', 'Application Support', app)
      : join(isolatedHome, '.local', 'share', app)
  return join(dataDir, 'collections', name)
}

/**
 * Point the page at a backend THIS SPEC started, by supplying ResolveBackend,
 * the binding the frontend reads at startup.
 *
 * Legal only on the headless path, and it refuses everywhere else. Under
 * `wails dev` the HTML wails serves is:
 *
 *   <script src="/wails/ipc.js">                  <- classic
 *   <script src="/wails/runtime.js">              <- classic
 *   <script type="module" src="/@vite/client">
 *   <script type="module" src="/src/main.tsx">
 *
 * Classic scripts run before any deferred module, so wails installs the REAL
 * window.go after Playwright's init script and before main.tsx reads it — and
 * wailsjs/go/main/WailsApp.js resolves window['go'] at CALL time, so by
 * main.tsx:82 the stub is simply gone. The app then connects to the wails
 * backend on 34115, the one every other spec shares.
 *
 * That is not a flake and not a race worth trying to win; it is the documented
 * arrangement (wails discussion #4205: `wails dev` serves the app on 34115
 * "with backend bindings included"). An override there is asking wails not to
 * be wails. So the refusal is the contract, and it is an exception rather than
 * a skip because a spec that quietly measures the wrong backend is the failure
 * this exists to prevent: in CI run 31115207733 seven specs asserted vault
 * setup, imports and password prompts against a backend they had never
 * touched, while the devharness each of them started logged its port and never
 * saw a single client (nocx-w4vy).
 *
 * That refusal used to live here as a thrown error, because the suite had a
 * second arrangement this call was illegal on. It has one now — vite serves
 * the page alone and nothing overwrites the stub — so the branch is gone
 * rather than kept as a condition that can never be true. What remains true is
 * the reason it existed: a spec that quietly measures the wrong backend is a
 * green run about nothing, so a spec using this should assert, after binding,
 * that the page reports the port it meant to reach.
 *
 * The specs that need this need it because they RESTART their backend
 * mid-test — vault surviving a restart is the thing under test — and `wails
 * dev` owns exactly one backend whose lifecycle Playwright cannot touch. The
 * requirement was never "override the bindings"; it was "run headless".
 *
 * traceparent defaults from the currently running test's own id
 * (traceparentForTest, e2e/trace-context.ts) when the caller does not supply
 * one — which is every one of the forty-some specs that call this today.
 * None of them has to change for its backend's lines to carry a trace: the
 * default is silent unless base.info() throws (no test running), in which
 * case the connection simply opens with none, exactly as before this
 * existed.
 */
export async function bindEndpoint(
  page: Page,
  endpoint: BackendEndpoint,
  traceparent?: string,
): Promise<void> {
  let tp = traceparent
  if (tp === undefined) {
    try {
      tp = traceparentForTest(base.info().testId)
    } catch {
      tp = ''
    }
  }
  await page.context().addInitScript(
    (opts: { p: number; t: string; tp: string }) => {
      const workbenchGo = {
        main: {
          WailsApp: {
            ResolveBackend: () =>
              Promise.resolve({
                ok: true,
                host: '127.0.0.1',
                port: opts.p,
                token: opts.t,
                kind: '',
                message: '',
                remedy: '',
                ...(opts.tp ? { traceparent: opts.tp } : {}),
              }),
            CheckForUpdate: () => Promise.resolve(null),
            ReportHealthy: () => Promise.resolve(),
            ApplyUpdate: () => Promise.resolve(),
          },
        },
      }
      // The fixture installs its default shim at page scope. The relative
      // order of page- and context-init scripts is unspecified; a no-op setter
      // prevents the default assignment from winning when it runs later.
      Object.defineProperty(window, 'go', {
        configurable: true,
        enumerable: true,
        get: () => workbenchGo,
        set: () => undefined,
      })
    },
    { p: endpoint.port, t: endpoint.token, tp },
  )
}
type ResolvableBackendResolution =
  | {
      ok: true
      host: string
      port: number
      token: string
      kind: ''
      message: ''
      remedy: ''
    }
  | { ok: false; kind: string; message: string; remedy: string }

/**
 * Point a page at a Node-owned endpoint that is resolved afresh on every
 * frontend connection attempt. Unlike bindEndpoint, this is intentionally
 * callable: restart-oriented specs must not keep returning a dead port or
 * token from the first launch.
 */
export async function bindResolvableEndpoint(
  page: Page,
  resolver: () => Promise<ResolvableBackendResolution>,
  update?: {
    getState: () => UpdateState
    reportHealthy: () => void
    finish: () => void
  },
): Promise<void> {
  await page.exposeFunction('__nocxResolveBackend', resolver)
  if (update) {
    await page.exposeFunction('__nocxGetUpdateState', update.getState)
    await page.exposeFunction('__nocxReportHealthy', update.reportHealthy)
    await page.exposeFunction('__nocxFinishPendingUpdate', update.finish)
  }
  await page.context().addInitScript((hasUpdate) => {
    type ResolverWindow = Window & {
      __nocxResolveBackend?: () => Promise<ResolvableBackendResolution>
      __nocxGetUpdateState: () => Promise<UpdateState>
      __nocxReportHealthy: () => Promise<void>
      __nocxFinishPendingUpdate: () => Promise<void>
    }
    const bridge = window as unknown as ResolverWindow
    const workbenchGo = {
      main: {
        WailsApp: {
          ResolveBackend: () => bridge.__nocxResolveBackend!(),
          CheckForUpdate: () => Promise.resolve(null),
          ReportHealthy: () => (hasUpdate ? bridge.__nocxReportHealthy() : Promise.resolve()),
          ApplyUpdate: () => Promise.resolve(),
          ...(hasUpdate && {
            GetUpdateState: () => bridge.__nocxGetUpdateState(),
            FinishPendingUpdate: () => bridge.__nocxFinishPendingUpdate(),
          }),
        },
      },
    }
    Object.defineProperty(window, 'go', {
      configurable: true,
      enumerable: true,
      get: () => workbenchGo,
      set: () => undefined,
    })
  }, update !== undefined)
}

/**
 * What an AI endpoint is created with, through the dialog a person uses.
 *
 * NOT to be confused with `bindEndpoint` above, whatever the two names
 * suggest: that one points the PAGE at a backend's WebSocket, and has
 * nothing to do with the assistant. The collision is worth a sentence
 * because the plan for nocx-rikz5 read one as the other and briefed a
 * `bindEndpoint(page, { baseURL, model, assignRole: false })` that has never
 * existed.
 */
export interface AiEndpointSpec {
  /** The endpoint's name — what the row, the Roles selects and the model
   *  chip's first half all show. */
  name: string
  /** The OpenAI-compatible base URL: FakeOpenAI.baseUrl() in this suite. */
  baseUrl: string
  /** The model ids the endpoint offers, in order. At least one: an endpoint
   *  offering none is a different rung of the ladder ('no-models'). */
  models: string[]
  /** The key typed into the form — minted into the vault, never stored in
   *  the record. */
  key: string
  /** The passphrase to answer the vault setup sheet with, IF this save is
   *  the one that has to create the vault. */
  vaultPassphrase: string
}

/**
 * Create an AI endpoint and STOP THERE — no role assigned, no default
 * chosen.
 *
 * Stopping is the point. Until nocx-rikz5 there was no way to have an
 * endpoint without also naming the model that answers, so every spec that
 * wanted one configured both in a single gesture (agent-ask.spec.ts's
 * assignAnsweringRole, inline). The state BETWEEN the two — a valid key and
 * no model chosen — is the one the readiness ladder exists for, and it is
 * unobservable while the two are one step. `setDefaultModel` below is the
 * second step, deliberately a separate call.
 *
 * Additive: nothing that existed before this behaves differently, because
 * no spec had a shared helper for this at all — endpoints-through-the-form
 * was open-coded in agent-ask.spec.ts and vault-sealed-probe.spec.ts. This
 * is where the third copy would have gone.
 *
 * THE VAULT BRANCH IS READ, NOT ASSUMED. A fresh home has no vault and the
 * key is minted INTO one (design §4.5.3), so the first save stops on the
 * setup sheet and is retried once the vault exists; a later save on the same
 * home just lands. Which of the two happened is decided by polling the two
 * observable states — a sheet on screen, or the dialog gone — never by
 * waiting out a duration.
 */
export async function createAiEndpoint(page: Page, spec: AiEndpointSpec): Promise<void> {
  const dialog = page.getByRole('dialog').filter({ hasText: 'New Endpoint' })
  // The dialog may ALREADY be open: the model chip's endpoints destination
  // opens it (main.tsx onCreateEndpoint → startNewEndpoint), and clicking
  // "+ New endpoint" on top of it would be a second one. One read of a state
  // the caller has already waited for — not a poll for a frame in flight.
  if (!(await dialog.isVisible())) {
    await page.getByRole('button', { name: '+ New endpoint' }).first().click()
  }
  await baseExpect(dialog).toBeVisible({ timeout: 10_000 })
  await dialog.locator('#endpoint-name').fill(spec.name)
  await dialog.locator('#endpoint-base-url').fill(spec.baseUrl)
  await dialog.locator('#endpoint-key').fill(spec.key)
  for (const [i, model] of spec.models.entries()) {
    await dialog.getByRole('button', { name: 'Add model' }).click()
    await dialog.locator(`#endpoint-model-${i}-name`).fill(model)
    // The model field is a SuggestionField, and the form's silent discovery
    // probe (endpoints-section discoverModels) fills it from the endpoint's
    // own /models. With the list open its options COVER the buttons below —
    // "Add model" and "Create Endpoint" both take the click on an <li>
    // instead, which in the container was 51 retries and a timeout rather
    // than a failed assertion.
    //
    // Focus moves to the row's own alias field, which is what a person does
    // next and is what closes the list (suggestion-field onBlur). NOT
    // Escape: that closes the list only while it is EXPANDED, so a model id
    // matching no suggestion would send the key to the native <dialog> and
    // shut the form the caller is still filling in.
    await dialog.locator(`#endpoint-model-${i}-alias`).click()
  }
  await dialog.getByRole('button', { name: 'Create Endpoint', exact: true }).click()

  const setupSheet = page
    .locator('.ui-prompt-overlay')
    .filter({ has: page.locator('#vault-setup-passphrase') })
  await baseExpect
    .poll(
      async () => {
        if (await setupSheet.isVisible()) return 'vault-setup'
        if (!(await dialog.isVisible())) return 'saved'
        return 'pending'
      },
      { timeout: 15_000 },
    )
    .not.toBe('pending')

  if (await setupSheet.isVisible()) {
    // The owner ends on the sheet being gone; what this helper still owes its
    // own caller is the ENDPOINT dialog closing, which the deferred save does
    // once the vault exists.
    await setUpVaultThroughTheSheet(page, spec.vaultPassphrase)
    await baseExpect(dialog).not.toBeVisible({ timeout: 10_000 })
  }

  // The record exists — which is all this helper can honestly claim, and all
  // its callers need before going on. It used to wait for a green "Key
  // saved" on the row and read that as proof the key had landed; a caption
  // is not evidence of a secret, and the owner struck the caption anyway.
  // Whether the KEY landed is proved where it can be: a probe through the
  // fake endpoint, which records the material it was sent.
  await baseExpect(page.locator('.ui-collection-row').filter({ hasText: spec.name })).toBeVisible({
    timeout: 10_000,
  })
}

/**
 * Answer the vault setup sheet — passphrase, Set Up, the recovery code, Done.
 *
 * ONE OWNER for the journey, because it had two (this file and
 * vault-sealed-probe.spec.ts) and the second copy is what failed in CI
 * (nocx-xn63t.6.20).
 *
 * THE SUBMIT IS VERIFIED, NOT ASSUMED. The sheet's own two steps are its own
 * state machine: `saving()` disables BOTH buttons and relabels the primary one
 * the moment a submit starts, and a submit that is accepted advances the
 * `<Show>` to the recovery code. A plain `click()` then `toBeVisible()` waits
 * on the consequence without ever checking that the cause happened — and a
 * click CAN be lost between its mousedown and its mouseup (the sheet is a
 * top-sheet that is still settling, so the two land on different elements and
 * the browser fires the click on their common ancestor, which has no handler).
 * Nothing in the renderer then moves: no request leaves the wire, no error is
 * painted, `saving()` stays false — the sheet simply sits on step 1 until the
 * wait runs out. That is exactly what CI run 37340666515's `ci-e2e (webkit, 2)`
 * reported: `.ui-vault-code-block-wrap .ui-code-block` "element(s) not found"
 * for ten seconds, the sheet's own snapshot still showing step 1 with both
 * fields filled, neither button disabled and no error text, while the backend
 * log ended BEFORE the click and carried no `vault.setup` at all.
 *
 * So the gesture is RETRIED until the state it is supposed to produce, which is
 * the wait a person performs: press Set Up again while the sheet is still
 * offering step 1 with the button live. The button being ENABLED is what makes
 * repeating it safe — a submit already in flight has disabled it (so this waits
 * for the code block without clicking), and a second Setup that does arrive is
 * refused by the vault itself ("vault is already initialized",
 * internal/vault/vault.go:283) rather than re-keying anything.
 *
 * THE SECOND MECHANISM IS THE ANSWER BEING LATE, and a press-then-look survives
 * it too: `saving()` is set the moment the request is sent and cleared only when
 * its answer arrives (vault.tsx handleSetup), so a submit in flight shows step 1
 * with BOTH buttons disabled — and the answer can legitimately outlive a caller's
 * blind budget. Measured in CI run 39594109583's `ci-e2e (webkit, 2)` (job
 * 119202248263): vault.setup was dispatched at 11:58:06.566Z and the vault was
 * initialized at 11:58:19.343Z — 12.78 s of real work on the same runner where
 * every other setup that day took 0.14–0.59 s — while vault.spec.ts's private
 * copy waited a fixed ten seconds on the code block and gave up 2.8 s before the
 * backend answered. The sheet's own snapshot said exactly this: "Setting up…",
 * both buttons disabled, no error. The retry loop above does not widen that
 * budget to make the wait pass; it waits on the sheet's own state inside the
 * same 15 s the press-and-look already owned, and a second press against a
 * disabled button is swallowed rather than owed.
 *
 * ONE OWNER means ONE: every spec that answers this sheet — vault.spec.ts's
 * three journeys, the Secrets-page walks, the deferred saves and imports —
 * calls this and none of them keeps its own copy of the steps. Each returns
 * the recovery code this now hands back.
 */
export async function setUpVaultThroughTheSheet(page: Page, passphrase: string): Promise<string> {
  const sheet = page
    .locator('.ui-prompt-overlay')
    .filter({ has: page.locator('#vault-setup-passphrase') })
  await baseExpect(sheet).toBeVisible({ timeout: 10_000 })

  const passphraseField = page.locator('#vault-setup-passphrase')
  const submit = page.getByRole('dialog').getByRole('button', { name: /Set Up/i })
  const recoveryCode = page.locator('.ui-vault-code-block-wrap .ui-code-block')

  await passphraseField.fill(passphrase)
  await page.locator('#vault-setup-confirm').fill(passphrase)

  await baseExpect(async () => {
    // Press, then look. Step 1 still on screen means no submit has been
    // accepted, so the press is simply made again — which is what a person
    // does with a button that appeared to do nothing. The press is bounded
    // and its refusal is swallowed: while a submit IS in flight the sheet
    // disables the button, and waiting for it there would spend the budget on
    // a press that is not owed. Nothing here is a duration; every attempt
    // ends on the sheet's own state and 15 s is the budget for the pair.
    if (await passphraseField.isVisible()) {
      await submit.click({ timeout: 2_000 }).catch(() => undefined)
    }
    baseExpect(await recoveryCode.isVisible()).toBe(true)
  }).toPass({ timeout: 15_000 })

  // The code is read BEFORE Done closes the sheet: callers need it (vault.spec.ts
  // unseals with it after a restart) and its length is the caller's assertion to
  // make. Reading it here is also what makes this the sheet's one owner — a
  // caller that re-derived the locator would be a second answer to "what did
  // setup show".
  const code = (await recoveryCode.textContent()) ?? ''

  await page.getByRole('dialog').getByRole('button', { name: 'Done', exact: true }).click()
  await baseExpect(sheet).not.toBeVisible({ timeout: 10_000 })
  return code
}

/**
 * Reissue the vault's recovery code through the Reissue sheet, and hand back
 * the new code exactly as the sheet showed it (nocx-1ebrs.47).
 *
 * THE SAME TWO MECHANISMS AS setUpVaultThroughTheSheet, one sheet later, and
 * they are why this is a helper rather than four lines in a spec.
 *
 * There is no notification and no second owner behind the code: pressing
 * "Generate new recovery code" sends `vault.regenerateRecovery`, the sheet
 * advances only when the answer arrives, and the code block IS that answer's
 * appearance. An answer can outlive a blind budget (measured in CI: a
 * vault.setup answer took 12.78 s on a webkit runner where every other setup
 * that day took 0.14–0.59 s), so the wait is on the code block, not on a
 * duration. And the press itself can be lost while the top-sheet is still
 * settling — mousedown and mouseup land on different elements and the browser
 * fires the click on their common ancestor, which has no handler. Nothing then
 * moves: no request leaves the wire, no error is painted, the button stays
 * live. That is the nocx-17ihs signature the setup sheet's helper carries; the
 * reissue sheet had the same exposure, and it is why a lost press here is
 * retried while the passphrase step is still on screen — which is what a
 * person does with a button that appeared to do nothing.
 *
 * The dialog is identified by its OWN field, not by its title: the title
 * "Reissue recovery code" is on screen before the ask (it names the request),
 * so a wait on it is satisfied by the sheet merely being open and says nothing
 * about the code having arrived.
 */
export async function reissueRecoveryCodeThroughTheSheet(
  page: Page,
  passphrase: string,
): Promise<string> {
  const field = page.locator('#vault-reissue-passphrase')
  // By the prompt's own accessible name, which is stable across BOTH steps:
  // the passphrase field is replaced by the code, so a `has: field` dialog
  // would stop matching the moment the answer arrived.
  const dialog = page.getByRole('dialog', { name: 'Reissue recovery code' })
  const open = page.getByRole('button', { name: 'Reissue recovery code' })

  // Open: press, then look for the step the press is supposed to produce. The
  // guard keeps a press that DID arrive from being repeated — the field being
  // visible means the sheet is already open.
  await baseExpect(async () => {
    if (!(await field.isVisible())) {
      await open.click({ timeout: 2_000 }).catch(() => undefined)
    }
    baseExpect(await field.isVisible()).toBe(true)
  }).toPass({ timeout: 10_000 })

  await field.fill(passphrase)

  const codeBlock = dialog.locator('.ui-code-block')
  await baseExpect(async () => {
    // The passphrase step still on screen means no answer has been accepted:
    // the press was lost, or the answer is still on its way (the button is
    // disabled then, so the press is swallowed rather than owed). Both end on
    // the code block, which is the answer's own appearance.
    if (await field.isVisible()) {
      await dialog
        .getByRole('button', { name: /Generate new recovery code/i })
        .click({ timeout: 2_000 })
        .catch(() => undefined)
    }
    baseExpect(await codeBlock.isVisible()).toBe(true)
  }).toPass({ timeout: 15_000 })

  const code = (await codeBlock.textContent()) ?? ''
  await dialog.getByRole('button', { name: 'Done', exact: true }).click()
  await baseExpect(dialog).not.toBeVisible({ timeout: 10_000 })
  return code
}

/**
 * Choose the DEFAULT model on Settings → Roles — the one choice the whole
 * ladder exists to lead a person to (nocx-rikz5).
 *
 * The caller brings the Roles page: in the readiness spec the model chip
 * itself is what opens it, and a helper that navigated would hide exactly
 * the thing under test. It waits for the control, not for a duration.
 *
 * Two selects, endpoint first, because a half pair is never written
 * (roles-section onDefaultEndpointChange).
 *
 * The confirmation is the control's OWN selects, and that is not the test
 * reading back what it typed: every write re-adopts the table the backend
 * returned (roles-section `adopt`), so a select holding the pair is the
 * store's answer, never the draft. The answering row used to carry a green
 * "As default: …" sentence and this waited on that; the owner struck it as
 * a restatement of the control above, and a spec that waits on a line the
 * product no longer has is the defect AGENTS.md names, not a regression to
 * revert.
 */
export async function setDefaultModel(
  page: Page,
  endpointName: string,
  model: string,
): Promise<void> {
  const control = page.locator('.roles-default')
  await baseExpect(control).toBeVisible({ timeout: 10_000 })
  await control.locator('select').first().selectOption({ label: endpointName })
  const modelSelect = control.locator('select').nth(1)
  await baseExpect(modelSelect).toBeEnabled()
  await modelSelect.selectOption({ label: model })
  await baseExpect(control.locator('select').first()).toHaveValue(/.+/, { timeout: 10_000 })
  await baseExpect(modelSelect).toHaveValue(/.+/, { timeout: 10_000 })
  // And the answering role, which has no pair of its own, stops refusing:
  // its warning line is gone because the default now carries it.
  const answering = page
    .locator('.roles-role')
    .filter({ has: page.locator('.roles-role__title', { hasText: /^Answering$/ }) })
  await baseExpect(answering.locator('.roles-role__state')).toHaveCount(0, { timeout: 10_000 })
}

/** The `nocx-helper serve` processes whose HOME is `home`, read off /proc. */
function helperDaemons(home: string): Array<{ pid: number; binary: string }> {
  let entries: string[]
  try {
    entries = readdirSync('/proc')
  } catch {
    return []
  }
  const daemons: Array<{ pid: number; binary: string }> = []
  for (const entry of entries) {
    if (!/^\d+$/.test(entry)) continue
    try {
      const argv = readFileSync(`/proc/${entry}/cmdline`, 'utf8').split('\0').filter(Boolean)
      if (argv.length !== 2 || argv[1] !== 'serve' || !argv[0].endsWith('nocx-helper')) continue
      const env = readFileSync(`/proc/${entry}/environ`, 'utf8').split('\0')
      if (env.includes(`HOME=${home}`)) daemons.push({ pid: Number(entry), binary: argv[0] })
    } catch {
      /* gone, or not ours to read */
    }
  }
  return daemons
}

function helperDaemonPids(home: string): number[] {
  return helperDaemons(home).map((d) => d.pid)
}

const HELPER_CRASH_HEADER = /^nocx-helper crash pid=(\d+) generation=[^\n]+\n/

export class VaultBackend {
  private proc: ChildProcess | null = null
  private logPath = ''
  /** Where preserveLog last copied the log — what logTail reads once the
   *  disposable root is gone. */
  private preservedLogPath = ''
  /** SIGQUIT's Go runtime dump, captured before the failing test tears down this process. */
  goroutineDump = ''
  /** Character offset where the Go runtime dump begins in the full backend log. */
  goroutineDumpOffset: number | undefined
  /** SIGQUIT's dump of the helper daemon serving this backend's home
   *  (nocx-uo8pf): the backend's stacks show it waiting on the helper, and
   *  only the helper's own say why the helper stopped answering. */
  helperGoroutineDump = ''
  /** Where preserveLog copied the helper daemon's log for this test. */
  private preservedHelperLogPath = ''
  private preservedHelperCrashLogPath = ''
  /** How many times start() has run — names each incarnation's preserved log. */
  private starts = 0

  /** Where this backend is writing. A spec that wants to read the log asks for
   *  it rather than rebuilding the name from a port it no longer chooses. */
  get logFile(): string {
    if (!this.logPath) throw new Error('backend has not been started yet')
    return this.logPath
  }

  /** Where preserveLog copied the complete backend log for this test. */
  get preservedLogFile(): string {
    return this.preservedLogPath
  }

  /** Where preserveLog copied the helper daemon's log, once it had one. */
  get preservedHelperLogFile(): string {
    return this.preservedHelperLogPath
  }

  get preservedHelperCrashLogFile(): string {
    return this.preservedHelperCrashLogPath
  }

  /** The helper daemon's own log under this backend's home
   *  (cmd/nocx-helper/servelog.go): the home is the disposable one, so
   *  without a copy it goes with the temp directory. */
  get helperLogFile(): string {
    return this.isolation ? join(this.isolation.isolatedHome, '.nocx', 'helper.log') : ''
  }

  get helperCrashLogFile(): string {
    return this.isolation ? join(this.isolation.isolatedHome, '.nocx', 'helper.crash.log') : ''
  }

  /** The canonical home this backend was given, once it has been started. */
  private isolation: HomeIsolation | null = null

  /**
   * THE BINARY IS THE STANCE, and there is no flag beside it.
   *
   * This used to take a `withoutSecretService` boolean that pointed
   * DBUS_SESSION_BUS_ADDRESS at nothing and set NOCX_NO_SYSTEM_KEYSTORE — set
   * by the specs that are ABOUT the passphrase path and missing everywhere
   * else, which is nocx-nhhr exactly: two launchers disagreeing about one
   * premise, and a keychain dialog per backend start on a macOS host for
   * every spec that forgot (nocx-o4hg).
   *
   * The premise is a build property now (design D10). `readStand().server`
   * declares no login session, so it has no OS keystore to reach at all;
   * `readStand().serverLoginSession` declares one, and is what the single
   * spec about the silent OS-key path passes. Nothing to set, nothing to
   * forget, and this launcher and stand.ts take the premise from the same
   * place — which is what that bead asked for.
   */
  constructor(
    private readonly binary: string,
    private readonly disposable: DisposableRoot,
  ) {
    if (!existsSync(binary)) {
      throw new Error(`nocx-server binary not found: ${binary}`)
    }
    // ONCE, HERE, AND NOT IN start() (nocx-atpw5.1.40). The root belongs to the
    // scope that made it, and a backend can be started more than once: restart()
    // is stop() then start(), and a spec that restarts is exactly a spec whose
    // on-disk state must outlive the first start. Recording in start() recorded
    // the same root again, against whichever test happened to be running, so the
    // FIRST restart moved a file-scope root into a test's scope and the next
    // test's restart found its log directory gone — CI: `ENOENT: open
    // '/tmp/nocx-x8s2-e2e-…/nocx-server.log'` in VaultBackend.start, through
    // restart, from e2e/agent-ask.spec.ts:1043. The constructor runs once per
    // backend, so the scope it sees is the scope that built the root.
    rememberDisposableRoot(this.disposable.root)
  }

  /**
   * Start the backend and learn where it answers.
   *
   * NO PORT, and nothing to collide over. nocx-server binds loopback on a
   * port the OS picks and takes no flags at all — the token must never reach
   * argv (design §6) — so the address is learnt the way the desktop launcher
   * learns it: off the discovery socket, through e2e/coordinator.mts. That
   * closes by construction what nocx-z9s9.11 closed by convention. Three
   * pairs of specs once claimed the same hand-picked port (19880, 19878,
   * 19901); in a full run whichever went second found it held and came up
   * with no backend at all, surfacing as "no tab ever appeared" somewhere
   * else entirely.
   */
  async start(overrideEnv: NodeJS.ProcessEnv = {}): Promise<BackendEndpoint> {
    if (this.proc) throw new Error('backend already running; call stop() first')
    this.starts++
    this.goroutineDump = ''
    this.goroutineDumpOffset = undefined
    this.helperGoroutineDump = ''
    this.preservedHelperCrashLogPath = ''
    this.logPath = resolve(this.disposable.root, 'nocx-server.log')
    const logFd = openSync(this.logPath, 'w')

    // The same boundary the shared stand gets from e2e/stand.ts. Built per
    // start() rather than per instance so a restart re-derives it: if the
    // root were ever swapped underneath, the refusals fire again rather than a
    // stale environment being replayed. overrideEnv goes THROUGH the boundary,
    // which refuses any key that could move the home or reach back into the
    // real one — a caller may declare (a shell to measure, a stance a spec
    // is about), never relocate.
    this.isolation = createHomeIsolation({
      inheritedEnv: process.env,
      overrideEnv,
      root: this.disposable.root,
    })
    const env = this.isolation.env as Record<string, string>

    this.proc = spawn(this.binary, [], { env, stdio: ['ignore', logFd, logFd], detached: false })

    const readLog = (): string => {
      try {
        return readFileSync(this.logPath, 'utf8')
      } catch {
        return ''
      }
    }
    const { port, token } = await awaitCoordinator({
      readLog,
      alive: () => this.proc !== null && this.proc.exitCode === null,
      what: this.binary,
      timeoutMs: 30_000,
    })

    // Attribute this backend to whichever test is running RIGHT NOW, so a
    // failure's printed context (failure-context.ts) can find it without any
    // spec having to register it by hand — the whole reason it lives here
    // rather than being left to each spec's own bookkeeping. base.info()
    // throws outside a running test (a script, a REPL); that is not this
    // suite, so the failure is simply not tracked rather than raised.
    try {
      registerBackendForTest(base.info().testId, this)
    } catch {
      /* not running inside a Playwright test; nothing to attribute this to */
    }

    return { port, token }
  }

  /**
   * Copy this backend's log where a failed CI run can actually read it.
   *
   * The log lives beside the disposable root — a mkdtemp nobody keeps and no
   * artifact step collects — so when a spec failed on the runner, the one
   * account of what the backend did was thrown away with the temp directory.
   * Every diagnosis then had to be guessed from the DOM. test-results/ is
   * already uploaded on failure (ci.yml), so that is where it goes.
   *
   * UNDER THIS TEST'S OWN outputDir, not a name shared by every spec that
   * starts a backend (nocx-ky68q). Every one of them wrote `nocx-server.log`
   * to the same `test-results/nocx-server/` directory, so each stop()
   * overwrote the last, and the CI artifact for a failing spec held whichever
   * OTHER spec's backend happened to stop most recently — confirmed in run
   * 35119868922, where the artifact's copy was 40 lines from an unrelated
   * spec while the failing test's own log was already gone. testInfo's own
   * outputDir is unique per test (and per retry), so two specs can no longer
   * share the destination file no matter what order their backends stop in.
   *
   * Falls back to the old shared path only when there is no running test to
   * ask (a script invoking VaultBackend directly) — a location is still
   * better than nothing, and this is not the path any spec runs through.
   *
   * Best-effort by construction: a harness that throws while trying to explain
   * a failure replaces the failure with its own.
   */
  private preserveLog(): void {
    if (!this.logPath) return
    try {
      let dir: string
      try {
        dir = base.info().outputDir
      } catch {
        dir = resolve(process.cwd(), 'test-results', 'nocx-server')
      }
      mkdirSync(dir, { recursive: true })
      // One file per START. The live log is truncated by every start, so a
      // single preserved name kept only the LAST incarnation: a spec that
      // restarts its coordinator and then fails lost the first one's account
      // entirely, which is the half that usually explains it.
      const name = this.starts <= 1 ? basename(this.logPath) : `nocx-server.start${this.starts}.log`
      const preserved = resolve(dir, name)
      // BOUNDED (nocx-atpw5.1.40). A dev build logs at debug from its first
      // line, so this copy is a whole debug log: measured on this machine, the
      // longest case of the heaviest spec left 9.2 MB of backend log and 7.1 MB
      // of helper log — and every test that starts a backend paid it, passing
      // or failing. What a reader uses is the end (`logTail` prints the last few
      // thousand bytes; the failure block prints the same), so the copy keeps
      // PER_TEST_LOG_BYTES of it and says how much it dropped.
      writeFileSync(preserved, tailOf(readFileSync(this.logPath, 'utf8'), PER_TEST_LOG_BYTES))
      this.preservedLogPath = preserved
      const helperLog = this.helperLogFile
      if (helperLog && existsSync(helperLog)) {
        const preservedHelper = resolve(dir, 'helper.log')
        writeFileSync(preservedHelper, tailOf(readFileSync(helperLog, 'utf8'), PER_TEST_LOG_BYTES))
        this.preservedHelperLogPath = preservedHelper
      }
      const crashLog = this.helperCrashLogFile
      let report = HELPER_CRASH_HEADER.test(this.helperGoroutineDump)
        ? this.helperGoroutineDump
        : ''
      if (!report && crashLog && existsSync(crashLog)) report = readFileSync(crashLog, 'utf8')
      if (report) {
        const preservedCrashLog = resolve(dir, 'helper.crash.log')
        writeFileSync(preservedCrashLog, report)
        this.preservedHelperCrashLogPath = preservedCrashLog
      }
    } catch {
      /* the log is a courtesy; never fail a run over it */
    }
  }

  /** The backend's log so far, for a test that wants to say WHY it failed. */
  logTail(maxBytes = 4000): string {
    if (!this.logPath) return '(backend never started)'
    try {
      // The live file first; the preserved copy once the spec has removed its
      // disposable root, which every spec does in its `finally` — BEFORE the
      // failure report is written, so without the fallback the report could
      // only ever say the log was unreadable.
      const path =
        existsSync(this.logPath) || !this.preservedLogPath ? this.logPath : this.preservedLogPath
      const fileText = readFileSync(path, 'utf8')
      const all =
        this.goroutineDumpOffset === undefined
          ? fileText
          : fileText.slice(0, this.goroutineDumpOffset)
      return all.length <= maxBytes ? all : `…${all.slice(-maxBytes)}`
    } catch (err) {
      return `(backend log unreadable: ${String(err)})`
    }
  }

  /**
   * Ask the Go runtime to print every goroutine before test teardown stops this backend.
   * SIGQUIT is handled by the runtime: it writes stacks to stderr and exits, so this
   * test-only probe needs no production debug endpoint or additional server surface.
   */
  async captureGoroutineDump(): Promise<void> {
    // The helper first: the backend's stacks can only show it waiting on the
    // helper, and the helper's say what it is waiting on in turn.
    await this.captureHelperGoroutineDump()
    const proc = this.proc
    if (!proc || proc.exitCode !== null) {
      this.goroutineDump = 'not captured: backend was already stopped'
      return
    }

    this.goroutineDumpOffset = undefined
    let exitTimer: NodeJS.Timeout | undefined
    const exited = new Promise<boolean>((resolveExit) => {
      if (proc.exitCode !== null) {
        resolveExit(true)
        return
      }
      proc.once('close', () => {
        if (exitTimer) clearTimeout(exitTimer)
        resolveExit(true)
      })
      // Do not let a failed diagnostic hang the test after its assertion failed.
      exitTimer = setTimeout(() => resolveExit(false), 5_000)
    })
    try {
      const dumpSearchFrom = readFileSync(this.logPath, 'utf8').length
      if (!proc.kill('SIGQUIT')) {
        if (exitTimer) clearTimeout(exitTimer)
        this.goroutineDump = 'not captured: SIGQUIT could not be sent to the backend'
        return
      }
      if (!(await exited)) {
        this.goroutineDump = 'not captured: backend did not exit after SIGQUIT within 5 s'
        return
      }
      const log = readFileSync(this.logPath, 'utf8')
      const marker = 'SIGQUIT: quit'
      const start = log.indexOf(marker, dumpSearchFrom)
      if (start < 0) {
        this.goroutineDump =
          'not captured: backend exited after SIGQUIT without a Go goroutine dump marker'
        return
      }
      this.goroutineDumpOffset = start
      this.goroutineDump = log.slice(start).trimEnd()
    } catch (error) {
      if (exitTimer) clearTimeout(exitTimer)
      this.goroutineDump = `not captured: ${String(error)}`
    }
  }

  /**
   * SIGQUIT the helper daemon serving this backend's home and keep its stacks.
   * Find the daemon by its HOME and `serve` argument in /proc, wait for it to
   * exit so its crash staging lock is released, then start `serve` briefly so
   * startup recovery publishes `helper.crash.log` atomically (ADR-ggf1321h).
   */
  private async captureHelperGoroutineDump(): Promise<void> {
    const home = this.isolation?.isolatedHome
    const log = this.helperCrashLogFile
    if (!home || !log) {
      this.helperGoroutineDump = 'not captured: the backend was never started'
      return
    }
    const daemons = helperDaemons(home)
    if (daemons.length === 0) {
      this.helperGoroutineDump = 'not captured: no helper daemon serves this home'
      return
    }
    const pids = daemons.map((d) => d.pid)
    let recovery: ChildProcess | null = null
    try {
      const previous = existsSync(log) ? readFileSync(log, 'utf8') : ''
      for (const pid of pids) process.kill(pid, 'SIGQUIT')
      const deadline = Date.now() + 5_000
      while (Date.now() < deadline && helperDaemonPids(home).some((p) => pids.includes(p))) {
        await new Promise((r) => setTimeout(r, 25))
      }
      if (helperDaemonPids(home).some((p) => pids.includes(p))) {
        this.helperGoroutineDump = `not captured: helper daemon (${pids.join(', ')}) did not exit after SIGQUIT within 5 s`
        return
      }
      recovery = spawn(daemons[0].binary, ['serve'], {
        env: { ...process.env, HOME: home },
        stdio: 'ignore',
      })
      while (Date.now() < deadline) {
        const report = existsSync(log) ? readFileSync(log, 'utf8') : ''
        const pid = Number(HELPER_CRASH_HEADER.exec(report)?.[1])
        if (report !== previous && pids.includes(pid) && report.includes('\nSIGQUIT: quit')) {
          this.helperGoroutineDump = report
          return
        }
        await new Promise((r) => setTimeout(r, 25))
      }
      this.helperGoroutineDump = `not captured: no new SIGQUIT report from an exited helper (expected pid ${pids.join(', ')}) in ${log} within 5 s`
    } catch (error) {
      this.helperGoroutineDump = `not captured: ${String(error)}`
    } finally {
      if (recovery && recovery.exitCode === null && recovery.signalCode === null) {
        const proc = recovery
        await new Promise<void>((resolveExit) => {
          const timer = setTimeout(resolveExit, 1_000)
          proc.once('exit', () => {
            clearTimeout(timer)
            resolveExit()
          })
          proc.kill('SIGTERM')
        })
      }
    }
  }

  /** Lose the coordinator without delivering session exits to it. Wait for
   * the child to release the profile lock before a replacement may start. */
  async crash(): Promise<void> {
    this.preserveLog()
    const proc = this.proc
    if (proc && proc.exitCode === null && proc.signalCode === null) {
      const exited = new Promise<void>((resolveExit) => proc.once('exit', () => resolveExit()))
      proc.kill('SIGKILL')
      await exited
    }
    this.proc = null
  }

  /** Stop the server. Specs exercising secret delivery keep logs in their disposable root. */
  stop({ preserveLogs = true }: { preserveLogs?: boolean } = {}): void {
    if (preserveLogs) this.preserveLog()
    if (!this.proc) return
    const p = this.proc
    this.proc = null
    try {
      p.kill('SIGTERM')
    } catch {
      /* already dead */
    }
    // Give it 2 s to shut down gracefully, then SIGKILL.
    //
    // A POSIX sh loop bounded by a counter, NOT GNU `timeout`: /bin/sh on
    // macOS has no `timeout`, so the first ci-mac run of a spec that stops
    // its own backend printed `/bin/sh: timeout: command not found` twice
    // and degraded every stop to an immediate SIGKILL (run 39686224399).
    // The counter is the bound `timeout 2` used to be — twenty sleeps of
    // 0.1 s, fractional sleep being BSD's as much as GNU's — and the loop
    // still ends the moment `kill -0` stops seeing the pid, so a graceful
    // exit costs only as long as it takes.
    try {
      execFileSync('sh', [
        '-c',
        `i=0; while kill -0 ${p.pid} 2>/dev/null; do i=$((i+1)); [ "$i" -ge 20 ] && break; sleep 0.1; done`,
      ])
    } catch {
      /* the wait was cut short — fall through to SIGKILL */
    }
    try {
      p.kill('SIGKILL')
    } catch {
      /* fine */
    }
  }
  /** Restart with a fresh token, on whatever port the OS gives the new one. */
  async restart(): Promise<BackendEndpoint> {
    this.stop()
    // Brief quiescent period so the OS releases the old listen socket AND the
    // old daemon releases its single-daemon lock: a second nocx-server on one
    // profile refuses to start (exit 3) rather than serving beside the first,
    // so a restart overlapping its predecessor would fail outright instead of
    // racing.
    const { promise, resolve: wait } = Promise.withResolvers<void>()
    setTimeout(wait, 500)
    await promise
    return this.start()
  }

  get running(): boolean {
    return this.proc !== null && this.proc.exitCode === null
  }

  /**
   * The canonical home this backend was launched with, for a spec that wants to
   * assert the backend actually resolved it rather than trust that it was
   * handed over. Throws before the first start(), because there is no honest
   * answer then and returning a guess is how an unchecked boundary starts.
   */
  get isolatedHome(): string {
    if (!this.isolation) throw new Error('backend has not been started yet')
    return this.isolation.isolatedHome
  }
}

/**
 * End the helper daemons started under one home — the debt every spec that
 * raises its own backend with a local pane owes on teardown.
 *
 * Moved here from local-session-reattach.spec.ts, unchanged, when
 * first-command-completes.spec.ts became the second spec needing it: the
 * daemon is DETACHED by design (D1) and nothing retires a generation yet
 * (D2 is unimplemented), so a spec that stopped only its own `nocx-server`
 * would leave a process holding a PTY under a home the run is finished
 * with. `stopStand` does not do this either: it signals vite and the
 * stand's backend and nothing else.
 *
 * SIGTERM FIRST AND SIGKILL ONLY FOR WHAT IGNORED IT. A helper's SIGTERM path
 * is the one it ships with, `VaultBackend.stop` takes the same two steps for
 * the coordinator, and the escalation is what makes the guarantee real rather
 * than a request: neither daemon may outlive this spec.
 *
 * AND EACH PHASE IS WAITED FOR, on the OS's own answer (is this pid still
 * there) rather than on a duration, so a daemon that will not go is REPORTED
 * — a leak nobody is told about is the thing this function exists to prevent.
 * An empty home is a legitimate argument: a spec whose backend never started
 * started no daemon either.
 */
export async function endDaemonsUnder(isolatedHome: string): Promise<void> {
  if (isolatedHome === '') return
  for (const signal of ['SIGTERM', 'SIGKILL'] as const) {
    const survivors = daemonsFor(isolatedHome)
    if (survivors.length === 0) return
    for (const pid of survivors) {
      try {
        process.kill(pid, signal)
      } catch {
        /* already gone */
      }
    }
    if (await daemonsGone(isolatedHome, 15_000)) return
  }
  throw new Error(
    `this spec's helper daemon(s) ${daemonsFor(isolatedHome).join(', ')} outlived SIGTERM and SIGKILL`,
  )
}

/** Whether every helper daemon under a home has gone, bounded by a deadline. */
async function daemonsGone(isolatedHome: string, withinMs: number): Promise<boolean> {
  const deadline = Date.now() + withinMs
  for (;;) {
    if (daemonsFor(isolatedHome).length === 0) return true
    if (Date.now() > deadline) return false
    const { promise, resolve: resume } = Promise.withResolvers<void>()
    setTimeout(resume, 50)
    await promise
  }
}

/** The pids of this machine's helper daemons started under one home. */
function daemonsFor(isolatedHome: string): number[] {
  try {
    return execFileSync('pgrep', ['-f', join(isolatedHome, '.nocx', 'helper')], {
      encoding: 'utf8',
    })
      .split('\n')
      .map((line) => Number(line.trim()))
      .filter((pid) => Number.isInteger(pid) && pid > 0)
  } catch {
    // pgrep exits non-zero when nothing matches, which is an answer.
    return []
  }
}

/**
 * Reach the import ask's DESTINATION FIELD, whatever put it on screen.
 *
 * Six specs used to click the pencil unconditionally and then fill the field,
 * which reads as one step and is two claims: that the field is closed, and
 * that the person opens it. Only the second is the spec's business. The dialog
 * itself says so — `editing()` in api/import-dialogs.tsx is
 *
 *     props.editingDest || refusal() !== undefined || (sourceLabel !== '' && !nameable())
 *
 * so a source that proposes no usable name opens the field BY ITSELF, and the
 * pencil is then correctly absent because there is nothing collapsed to
 * expand. A spec that insists on clicking it is asserting the app is in a
 * state the app never promised, and it fails by waiting out the full timeout
 * on a button that is not coming — which is what happened to
 * api-secret-in-any-field on WebKit (nocx-92gfl.4's gate, 2026-08-29).
 *
 * So this waits for the ask to SETTLE into one of its two legitimate shapes —
 * pencil visible, or field already open — and then guarantees the field. That
 * is a state change, never a duration, which is the rule a spec may not
 * break.
 *
 * AND IT HAS A THIRD SHAPE, WHICH IS A WINDOW AND NOT A SETTLEMENT
 * (nocx-8ecbq). `nameable()` is false while the destination
 * still names nothing, and `proposalFor` needs `store.defaultRoot()`, which
 * rides `api.collections.list` — a round trip. api-pane.tsx says so itself
 * under "WHEN THE ROOT LANDS AFTER THE SOURCE DOES" (nocx-s47is): the ask can
 * be opened, and an export PASTED into it, while that trip is still in
 * flight. For as long as it is, `sourceLabel !== '' && !nameable()` holds, so
 * the FIELD IS OPEN AND THE PENCIL IS CORRECTLY ABSENT — and then the
 * proposal lands and the ask collapses to the sentence and the pencil.
 *
 * Read once inside that window, this helper decides "the field is open,
 * nothing to click" and the field it just promised is taken away before the
 * caller reaches it (CI 37312755629, `ci-e2e (webkit, 2)`: the union count
 * satisfied by the open field, no pencil to click, then
 * `#api-import-postman-dest` hidden for the whole 5 s — while the
 * accessibility snapshot taken at that moment shows `Imports into: …` and
 * the pencil, i.e. the proposal had landed).
 *
 * So the pair is RETRIED until the field is really there, which is the wait a
 * person performs: open it through the pencil whenever the ask offers the
 * sentence, and take the field otherwise. A value brought by the caller is
 * typed INSIDE that retry and not after it, because the window can close in
 * the instant between the field appearing and the caller's next statement —
 * and typing is what settles the ask for good (api-pane.tsx drops the late
 * proposal once the destination has been typed into).
 */
export async function openImportDestination(
  ask: Locator,
  page: Page,
  opts: { fill?: string } = {},
): Promise<Locator> {
  const pencil = ask.getByRole('button', { name: 'Change where this goes' })
  const field = page.locator('#api-import-postman-dest')
  // `.or()` unions DOM MATCHES, and the field is always rendered — the dialog
  // hides it in a `hidden` container rather than dropping it — so the union is
  // two nodes whichever shape the ask is in. Filtering to the visible one is
  // what makes "exactly one of these is on screen" the settled state to wait
  // for, and a strict-mode violation is what asking without it costs.
  await baseExpect(pencil.or(field).filter({ visible: true })).toHaveCount(1)
  await baseExpect(async () => {
    // The pencil is the ask's own door to the field, taken whenever it is
    // offered — and taking it is what makes the field STAY open, since
    // `editingDest` is not subject to the proposal.
    if (await pencil.isVisible()) await pencil.click()
    baseExpect(await field.isVisible()).toBe(true)
    // Bounded per attempt, so an attempt that loses the field to a landing
    // proposal comes back to the retry instead of waiting out the test.
    if (opts.fill !== undefined) await field.fill(opts.fill, { timeout: 2_000 })
  }).toPass({ timeout: 15_000 })
  return field
}

/**
 * The words Settings -> Assistant permissions names one kind of work by.
 *
 * They are the product's own, from `frontend/src/effect-labels.ts`, which is
 * their ONE owner: the approval prompt asks in them and the permissions page
 * answers in them, so a spec that invented its own would be asserting a
 * wording nothing ships. Restated here rather than imported because the e2e
 * suite drives the built app and does not link the renderer's modules; if
 * they drift, `answerPermission` fails on the row whose question no longer
 * asks what these words say, and names both.
 */
const PERMISSION_WORDS = {
  observe: 'read and inspect',
  'mutate-reversible': 'make changes that can be undone',
  'mutate-destructive': 'make changes that cannot be undone',
  'privilege-change': 'gain more privilege',
  disclose: 'send information out',
  'cross-boundary': 'reach another host',
  delegate: 'hand work to another agent',
} as const

export type PermissionEffect = keyof typeof PERMISSION_WORDS
export type PermissionAnswer = 'Allowed' | 'Ask every time' | 'Never'

/**
 * The row for one kind of work, on Settings -> Assistant permissions.
 *
 * ALWAYS PRESENT, answered or not, and that is the page's shape rather than an
 * accident of this helper (nocx-v8c5j): the questions are one list in a fixed
 * order and a row does not move when it is answered. So the assertable thing
 * is the row's ANSWER — `permissionAnswerControl` below — and never its
 * presence in one of two lists, which is what a spec had to read before.
 */
export function permissionAnswer(page: Page, effect: PermissionEffect): Locator {
  return page.locator('[data-answers="questions"]').locator(`[data-answer="row:${effect}"]`)
}

/** The wire's word for one of the three answers — what the control's value
 *  actually is. The words a person reads are `PermissionAnswer`; these are
 *  what the option carries, and the mapping lives here so a spec never has to
 *  know it. */
const ANSWER_VALUE: Record<PermissionAnswer, string> = {
  Allowed: 'permit',
  'Ask every time': 'ask',
  Never: 'refuse',
}

/**
 * The control that holds one row's answer.
 *
 * It is a select, and its VALUE is where the row stands — so an assertion goes
 * through `toHaveValue` and never through the row's text. A row that draws
 * every answer as an option contains all three words whatever it is set to,
 * which makes `toContainText('Allowed')` a check that cannot fail.
 */
export function permissionAnswerControl(page: Page, effect: PermissionEffect): Locator {
  return permissionAnswer(page, effect).getByRole('combobox')
}

/** Assert where one row stands, in the words a person reads. */
export async function expectPermissionAnswer(
  page: Page,
  effect: PermissionEffect,
  answer: PermissionAnswer,
): Promise<void> {
  await baseExpect(permissionAnswerControl(page, effect)).toHaveValue(ANSWER_VALUE[answer], {
    timeout: 15_000,
  })
}

/**
 * Answer, or re-answer, one kind of work. The Assistant permissions page must
 * already be open.
 *
 * There is no Save button and no draft: the control writes at once and the
 * page adopts what a fresh read returns, so this waits on the control's value
 * coming back as the store's own word for what it took.
 *
 * Returning an answer to "Ask every time" RELEASES it, and that is the one
 * gesture with a preview in front of it — the same preview Forget always had.
 * A caller asking for it here is asking for the whole gesture, so this takes
 * it; what it does NOT do is answer the "work already running" question, for
 * `forgetPermission`'s reason below.
 */
export async function answerPermission(
  page: Page,
  effect: PermissionEffect,
  answer: PermissionAnswer,
): Promise<void> {
  // The row is addressed by its effect key, so this is where the words are
  // checked: the question a person reads must still be the one these helpers
  // and the approval prompt name (see `PERMISSION_WORDS`).
  await baseExpect(permissionAnswer(page, effect)).toContainText(PERMISSION_WORDS[effect], {
    timeout: 15_000,
  })
  const control = permissionAnswerControl(page, effect)
  await baseExpect(control).toHaveCount(1, { timeout: 15_000 })

  // Idempotent: a row already at this answer is answered, and selecting the
  // value it already holds writes nothing by design.
  if ((await control.inputValue()) === ANSWER_VALUE[answer]) return

  await control.selectOption(ANSWER_VALUE[answer])

  if (answer === 'Ask every time') {
    const panel = page
      .locator('.nocx-dialog__panel')
      .filter({ has: page.locator('[data-permissions-panel="forget"]') })
    await baseExpect(panel).toBeVisible({ timeout: 15_000 })
    await panel.getByRole('button', { name: 'Forget it', exact: true }).click()
    await baseExpect(panel).toHaveCount(0, { timeout: 15_000 })
  }

  await expectPermissionAnswer(page, effect, answer)
}

/**
 * ONE STANDING ANSWER, in the list of answers a person has given.
 *
 * The sibling of `permissionAnswer` above, for the OTHER kind of thing that
 * page lists. A row answers for a whole class of work and is addressed by its
 * effect; a standing answer is addressed by the rule's id, which nobody on
 * this side of the wire can know — the store mints it (AD-7) — so it is found
 * by the SENTENCE it covers, which is what a person reads and the only handle
 * they have.
 *
 * SCOPED TO THE ANSWERED LIST for `permissionAnswer`'s reason, and here the
 * scoping is the whole assertion rather than a precaution: a rule appears in
 * that list and NOWHERE ELSE — forgetting one removes it rather than moving it
 * to the questions, because a rule is not a question anybody was asked. So its
 * presence is "this answer stands" and its absence is "it has been taken
 * back", and a section-blind locator could say neither.
 */
export function permissionRule(page: Page, covers: string): Locator {
  return page
    .locator('[data-answers="rules"]')
    .locator('[data-answer^="rule:"]')
    .filter({ hasText: covers })
}

/** Where one standing answer stands. Its own control, for
 *  `permissionAnswerControl`'s reason: the row draws all three answers, so its
 *  text says nothing about which one is in force. */
export async function expectPermissionRule(
  page: Page,
  covers: string,
  answer: PermissionAnswer,
): Promise<void> {
  await baseExpect(permissionRule(page, covers).getByRole('combobox')).toHaveValue(
    ANSWER_VALUE[answer],
    { timeout: 15_000 },
  )
}

/**
 * Take one standing answer back, through Forget. The Assistant permissions
 * page must already be open.
 *
 * Waits on the answer LEAVING the list rather than on the panel closing, for
 * `answerPermission`'s reason: there is no draft and no Save, so the store's
 * own word — what a fresh read comes back with — is the only thing worth
 * waiting for.
 *
 * It does NOT answer the "what happens to the work already running" question
 * (nocx-r4fh8): a caller that forgets an answer while a run is still deciding
 * under it has a decision to make, and making it here silently would be this
 * helper choosing for the spec. Such a forget leaves the panel open with the
 * question in it, and this fails on the answer that never left the list —
 * which is the honest report.
 */
export async function forgetPermission(page: Page, covers: string): Promise<void> {
  const row = permissionRule(page, covers)
  await baseExpect(row).toHaveCount(1, { timeout: 15_000 })
  // Releasing an answer is choosing "Ask every time" on the answer's own
  // control (nocx-v8c5j): one gesture, and the preview it opens is the one
  // Forget always had.
  await row.getByRole('combobox').selectOption(ANSWER_VALUE['Ask every time'])
  const panel = page
    .locator('.nocx-dialog__panel')
    .filter({ has: page.locator('[data-permissions-panel="forget"]') })
  await baseExpect(panel).toBeVisible({ timeout: 15_000 })
  await panel.getByRole('button', { name: 'Forget it', exact: true }).click()
  await baseExpect(permissionRule(page, covers)).toHaveCount(0, { timeout: 15_000 })
}

/**
 * Open one of the two writing panels on Assistant permissions, type a command
 * into it, and have the BACKEND read it. Answers with the panel.
 *
 * It stops at the reading DELIBERATELY. Both panels begin the same way and
 * then diverge — a permit is offered over the command WORD the reading
 * answered with, a refusal over the exact parse or over a semantic feature the
 * classifier recorded — and which of those a spec accepts, and what the offer
 * must say before it does, is the claim the spec is making. A helper that
 * pressed the save button would be making it instead, once, for every caller.
 *
 * The command is never run: `policy.classify` parses and classifies it. That
 * is the property the whole gesture stands on and it is the backend's to keep,
 * not this helper's to assume.
 */
export async function readCommandForPermission(
  page: Page,
  mode: 'allow' | 'refuse',
  command: string,
): Promise<Locator> {
  await page
    .getByRole('button', { name: mode === 'allow' ? '+ Allow a command…' : '+ Write a refusal' })
    .click()
  const panel = page
    .locator('.nocx-dialog__panel')
    .filter({ has: page.locator(`[data-permissions-panel="${mode}"]`) })
  await baseExpect(panel).toBeVisible({ timeout: 15_000 })
  // By its label, exactly: the kit mints an id for a field given a label and
  // no id (nocx-4yjwk.9), so `The command` now names the input itself. The
  // exact form is what makes that an assertion — `+ Allow a command…`'s action
  // group is called "Read the command", and a substring match would be
  // satisfied by the group whether or not the field has a name of its own.
  await panel.getByLabel('The command', { exact: true }).fill(command)
  await panel.getByRole('button', { name: 'Read this command', exact: true }).click()
  return panel
}
