// LayoutStore — the renderer's CACHE of a chain it does not own
// (nocx-isoph.4, design §4.1).
//
// THE DISTINCTION THIS FILE EXISTS TO HOLD: a cache is fine, deciding is not.
// Every field here arrived from the backend and is replaced by what the
// backend answers; nothing in this module computes an order, invents a
// membership or resolves a conflict. When a call fails, the cache is left
// exactly as it was — which is why a refused reorder cannot show as a strip
// that moves and then snaps back. The renderer asks and re-renders.
//
// WHAT IS CACHED IS WHAT IS STORED. The label, the activity indicator and the
// attention indicator are not here and must never be: they are computed from
// the panes (§4.5), attention arrives at a PANE, and a copy on the tab would
// give one fact two owners that diverge the first time a pane is dragged.
import type { LayoutReadResult, Tab, Pane, Workspace } from '../generated/layout.read'
import type { LayoutClientLike, PaneFacts, Replacement } from './layout-client'
import { stripOrder } from './strip-order'
import { uuidv7 } from './uuid7'

/** An empty chain: what a fresh profile has, and what the store holds before
 *  the first read answers. Never null — the collections are mapped over on
 *  the first draw. */
const EMPTY: LayoutReadResult = {
  // The default workspace's id is the backend's to say (AD-8). Until the
  // first read, the store knows of no workspace at all rather than guessing
  // at the constant, and openTab before load() is a programming error rather
  // than a tab landing somewhere invented.
  defaultWorkspaceId: '',
  workspaces: [],
  tabs: [],
  panes: [],
}

/** Where an ssh pane was opened FROM, beside the endpoint it applies at
 *  (nocx-oalo1.9.2, carrying nocx-yrgxc).
 *
 *  IT TRAVELS WITH THE CREATE AND IS STORED, because the endpoint cannot
 *  answer the question it is asked at restore: `deploy@srv-01:22` is one
 *  string for a profile and for a hand-typed destination, `::1` and `[::1]`
 *  are one host spelled twice, and two saved connections on one host told
 *  apart by port are one string apart. A null field is a fact nobody stated —
 *  an absent port is ssh's own default, not 0. */
export interface PaneRoute {
  /** The saved connection's id, or null when the pane was not opened from one. */
  profileId: string | null
  host: string | null
  port: number | null
  user: string | null
}

/** What a pane is opened as, minus the id the store mints. */
export interface NewPane {
  kind: 'local' | 'ssh'
  /** The canonical user@host:port for an ssh pane; null for a local one. */
  endpoint: string | null
  /** Where the pane is. Empty means "wherever an unconfigured local shell
   *  starts", which is what the renderer honestly knows at the moment a tab
   *  is opened — the cwd arrives from the session a round trip later, and
   *  there is no method that revises it until restore (nocx-l21ib) needs one. */
  cwd: string
  /** Where the pane was opened from, when its opener knows. Absent for a local
   *  pane entirely, and absent for an ssh pane whose opener knew no route — in
   *  which case the four fields are stored null rather than guessed. */
  route?: PaneRoute
}

/**
 * What openTab minted, and when the backend agreed.
 *
 * The ids come back SYNCHRONOUSLY and the object does not, because those are
 * two different facts: an id is the renderer's to mint (§7 — it is durable,
 * so it cannot come from a backend instance), while the row is the backend's
 * to write. The chrome can therefore be built in the same turn the user
 * pressed the key, and `created` is where a refusal arrives — a create the
 * backend rejects is a pane that must not stay on screen.
 */
export interface OpenedTab {
  tabId: string
  paneId: string
  created: Promise<void>
}

/** What createWorkspace minted, and when the backend agreed. The three ids
 *  come back synchronously for the same §7 reason a tab's two do. */
export interface OpenedWorkspace extends OpenedTab {
  workspaceId: string
}

export class LayoutStore {
  private state: LayoutReadResult = EMPTY
  /** How many reads have been STARTED (nocx-tdiqs). The newest one's answer
   *  is the one folded in; see load(). */
  private reads = 0
  private latestRead = Promise.resolve()
  /** How many CONFIRMED facts have been folded in outside load() — a create
   *  the backend answered, a remote tab fact — since the store was made.
   *  A read whose request predates a fold cannot be known to describe it,
   *  which is the half of the ordering the `reads` sequence cannot see: it
   *  compares REQUESTS, and the defect is in the ANSWERS (nocx-1ebrs.56). */
  private mutations = 0
  private readonly listeners = new Set<() => void>()
  /** How many panel writes have been SENT per tab (see setTabPanel). */
  private readonly panelWrites = new Map<string, number>()
  /** The newest of those that has been FOLDED per tab (see setTabPanel). */
  private readonly panelFolded = new Map<string, number>()

  constructor(private readonly client: LayoutClientLike) {}

  // ── the cache, read ────────────────────────────────────────────────────

  /** Every tab, in the backend's order. */
  tabs(): readonly Tab[] {
    return this.state.tabs
  }

  workspaces(): readonly Workspace[] {
    return this.state.workspaces
  }

  /** The panes of one tab, in the backend's order. A tab is labelled by
   *  these (§4.5), so the strip cannot be drawn without them. */
  panesOf(tabId: string): readonly Pane[] {
    return this.state.panes.filter((p) => p.tabId === tabId)
  }

  tabOf(paneId: string): Tab | undefined {
    const pane = this.state.panes.find((p) => p.id === paneId)
    return pane ? this.state.tabs.find((t) => t.id === pane.tabId) : undefined
  }

  tab(tabId: string): Tab | undefined {
    return this.state.tabs.find((t) => t.id === tabId)
  }

  panes(): readonly Pane[] {
    return this.state.panes
  }

  /** Where a tab goes when nothing else says: the workspace that never
   *  renders. The id is the backend's — read, never spelled out here (§7). */
  defaultWorkspaceId(): string {
    return this.state.defaultWorkspaceId
  }

  /**
   * WHAT A WORKSPACE HOLDS, RESOLVED HERE AND NOWHERE ELSE.
   *
   * nocx-isoph.6 left `PaneManager.closeWorkspace` taking its members as a
   * parameter and named the question this answers: membership is a fact the
   * BACKEND owns (§4.4), and the renderer's cache of it is this object — so
   * the cache is where the lookup belongs, and the pane layer's job is to map
   * the rows onto the chrome it happens to have.
   *
   * That split matters for one case in particular: an ssh pane is restored
   * into the chain and NOT drawn (PaneManager.adopt). It is a member. A
   * caller that resolved membership from what is on screen would close a
   * workspace and leave part of it behind — which is exactly the defect the
   * whole-container `workspaces.close` exists to avoid.
   *
   * In strip order, so a caller naming the members in a question names them
   * in the order the person sees them.
   */
  tabsOfWorkspace(workspaceId: string): readonly Tab[] {
    return stripOrder(this.state.tabs.filter((t) => t.workspaceId === workspaceId))
  }

  panesOfWorkspace(workspaceId: string): readonly Pane[] {
    return this.tabsOfWorkspace(workspaceId).flatMap((t) => this.panesOf(t.id))
  }

  /** Notified after every change to the cache, and only after: a listener
   *  that runs on a call that FAILED would be rendering a state that does
   *  not exist. */
  onChange(listener: () => void): () => void {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  // ── the wire ───────────────────────────────────────────────────────────

  /** Read the whole chain and replace the cache with it. This is the call
   *  that makes a renderer reload cheap: the colours, the names, the order
   *  and the pinning come back because they were never here.
   *
   *  LAST READ WINS (nocx-tdiqs). Two reads can be in flight — this is called
   *  from boot, from every close, from every restore AND from the notification
   *  that a worker's tab appeared — and an answer's arrival order is the
   *  socket's business rather than this method's. So each read takes a
   *  SEQUENCE and an answer older than the newest request is dropped: the
   *  newer read already describes the backend at a later moment, and folding
   *  the older one in would put a tab that has since appeared back out of the
   *  cache. Calls with superseded answers wait for the newer read to settle.
   *
   *  AND A READ DOES NOT OUTVOTE A FACT IT PREDATES (nocx-1ebrs.56). The
   *  sequence above compares REQUESTS; it cannot see the read whose request
   *  came first and whose ANSWER came last — a snapshot taken before a tab
   *  was created, delivered after the create's own answer had already folded
   *  the tab in. Folding that snapshot replaced the cache with the past, the
   *  pane layer found a registered pane with no row, and the pane closed
   *  with no gesture anywhere. So an answer that arrives while a confirmed
   *  fact landed in between is not folded: the read is made again, and the
   *  loop below is what asks. */
  load(): Promise<void> {
    this.latestRead = this.readSnapshot(++this.reads)
    return this.latestRead
  }

  private async readSnapshot(mine: number): Promise<void> {
    for (;;) {
      const atRequest = this.mutations
      const next = await this.client.read()
      if (mine !== this.reads) return this.latestRead
      if (atRequest === this.mutations) {
        this.state = next
        this.changed()
        return
      }
      // The answer may be older than a fact already folded: a create
      // answered while this read was in flight is IN the cache and MISSING
      // from a snapshot taken before it existed, and folding that snapshot
      // would unmake a tab the person just opened — the pane layer reads the
      // rows, finds none, and closes the pane with no gesture anywhere
      // (nocx-1ebrs.56). A remote close read the other way would put a tab
      // the backend took out back in. The one honest repair is to ask again:
      // each retry is a fresh request whose snapshot cannot predate a fact
      // confirmed before it, so the loop runs once per fact that lands
      // mid-read and stops when one lands clean.
    }
  }

  /** Fold a confirmed fact and record that the cache moved: a read in
   *  flight when this happens cannot be known to describe the result, which
   *  is what `mutations` tells load() (nocx-1ebrs.56). Every write to
   *  `state` outside load() goes through here, so the count and the cache
   *  cannot drift apart. */
  private fold(state: LayoutReadResult): void {
    this.state = state
    this.mutations++
    this.changed()
  }

  /**
   * Open a tab around a new pane, minting both ids as UUIDv7 (§7).
   *
   * The ids are the renderer's because they are DURABLE — a pane's id must
   * survive a restart, so it cannot come from a backend instance — and they
   * are untrusted on the other side for exactly that reason.
   *
   * The answer, not the request, is what lands in the cache: a create reads
   * back what the store holds, including the containers it filled in.
   */
  openTab(pane: NewPane, intoWorkspace?: string, afterTabId?: string): OpenedTab {
    const tabId = uuidv7()
    const paneId = uuidv7()
    // WHERE A NEW TAB GOES IS THE CALLER'S ANSWER, not this module's. A window
    // shows one workspace at a time (§4.3), so a tab the person opens belongs
    // to the one in front of them — and only the layer holding the viewport
    // knows which that is. The default is what "nowhere else was said" means,
    // and it is still the backend's id rather than a constant spelled here.
    const workspaceId = intoWorkspace ?? this.state.defaultWorkspaceId
    if (this.state.defaultWorkspaceId === '') {
      throw new Error('layout: openTab before the first read; the workspace is the backend to name')
    }
    const created = this.client
      .createTab({
        id: tabId,
        workspaceId,
        afterTabId,
        firstPane: paneFacts(paneId, pane),
      })
      .then((made) => {
        this.fold({
          ...this.state,
          tabs: [...this.state.tabs.filter((t) => t.id !== made.tab.id), made.tab],
          panes: [...this.state.panes.filter((p) => p.id !== made.firstPane.id), made.firstPane],
        })
      })
    return { tabId, paneId, created }
  }

  /**
   * Fold a tab the BACKEND minted without being asked into the cache
   * (nocx-ui8q6.3): workers.spawn's tab, arriving on workers.tabCreated
   * rather than as this window's own createTab answer.
   *
   * Same merge openTab's own `.then()` performs — filter the id out, append
   * the fresh row, notify — because the cache does not care which call
   * learned of a row, only that it now holds one. There is no network call
   * here and nothing to await: the row already exists on the backend by the
   * time this notification arrives, so this is a pure merge, exactly like
   * replaceTab/replacePane below it are for an answer this window itself
   * asked for.
   */
  applyRemoteTab(tab: Tab, pane: Pane): void {
    this.fold({
      ...this.state,
      tabs: [...this.state.tabs.filter((t) => t.id !== tab.id), tab],
      panes: [...this.state.panes.filter((p) => p.id !== pane.id), pane],
    })
  }

  /**
   * Fold a tab the BACKEND closed out of the cache (nocx-xn63t.4.6):
   * workers.close took a participant's tab out of the window, arriving on
   * workers.tabClosed rather than as this window's own tabs.close answer.
   *
   * Same merge applyRemoteTab performs, the other way round — filter the rows
   * out, notify — because the cache does not care which call learned of a row
   * leaving, only that it no longer holds it. The tab's PANES go with it and
   * are found by their own column: a pane row names its tab, so a second list
   * of them on the wire would be a second answer to "which panes does this tab
   * hold", stale the first time a split arrived between the two.
   *
   * A tab this window never held is not an error and not a no-op: the filter
   * finds nothing and the notification is simply satisfied — the cache and the
   * backend already agree, which is the state every fold aims at.
   */
  applyRemoteTabClosed(tabId: string): void {
    this.fold({
      ...this.state,
      tabs: this.state.tabs.filter((t) => t.id !== tabId),
      panes: this.state.panes.filter((p) => p.tabId !== tabId),
    })
  }

  /**
   * Create a workspace around a new pane — three ids, one call.
   *
   * CREATION IS ALWAYS CREATION-WITH-CONTENT (§4.1). "New workspace" mints
   * the workspace together with its first tab and that tab's first pane,
   * because a workspace with no tabs has no meaning and the empty state that
   * would need a rule is simply never reachable.
   *
   * The name is REQUIRED and comes from the person: a workspace, unlike a
   * tab, is always created deliberately (the backend refuses a blank one).
   * The default workspace is the exception that proves it, and nothing here
   * can create that — it is the backend's row and this method never names it.
   *
   * The COLOUR travels with the create rather than following it (nocx-2mipw):
   * a workspace that existed uncoloured for one round trip would draw the
   * neutral pill and then repaint, and a create whose second half failed
   * would leave a workspace the person believes they coloured.
   */
  createWorkspace(name: string, colour: string | null, pane: NewPane): OpenedWorkspace {
    const workspaceId = uuidv7()
    const tabId = uuidv7()
    const paneId = uuidv7()
    const created = this.client
      .createWorkspace({
        id: workspaceId,
        name,
        colour,
        position: this.state.workspaces.length,
        firstTab: { id: tabId },
        firstPane: paneFacts(paneId, pane),
      })
      .then((made) => {
        this.fold({
          ...this.state,
          workspaces: [
            ...this.state.workspaces.filter((w) => w.id !== made.workspace.id),
            made.workspace,
          ],
          tabs: [...this.state.tabs.filter((t) => t.id !== made.firstTab.id), made.firstTab],
          panes: [...this.state.panes.filter((p) => p.id !== made.firstPane.id), made.firstPane],
        })
      })
    return { workspaceId, tabId, paneId, created }
  }

  /**
   * Close a workspace: the container, its tabs and their panes, in the
   * backend's one transaction, and then a re-read.
   *
   * The re-read is the point rather than a nicety, exactly as it is in
   * closePane: this close can also mint the replacement tab that keeps the
   * application from being left with none, and reconstructing that here would
   * be the renderer deciding what the chain now looks like. It asks.
   *
   * WHAT THIS METHOD IS NOT: the question. Whether the person wants this is
   * `PaneManager.closeWorkspace`'s (nocx-isoph.6) — it names what is live
   * before anything dies, and it must have been answered before this is
   * called. Nothing here asks anything.
   */
  async closeWorkspace(workspaceId: string): Promise<Replacement> {
    const replacement: Replacement = { tabId: uuidv7(), paneId: uuidv7(), cwd: '' }
    await this.client.closeWorkspace(workspaceId, replacement)
    await this.load()
    return replacement
  }

  /**
   * Rename a workspace, and reorder the whole set (nocx-isoph.7).
   *
   * Both write the cache from the ANSWER, never from the request — the same
   * rule the tab methods below follow and for the same reason: a backend that
   * refuses leaves the strip exactly as it was, so there is no optimistic
   * change to snap back from. That is also what makes the new name survive a
   * renderer reload without the backend restarting: nothing here is state the
   * renderer owns, only a cache of what the store answered.
   */
  async renameWorkspace(workspaceId: string, name: string): Promise<void> {
    const renamed = (await this.client.renameWorkspace(workspaceId, name)).workspace
    this.fold({
      ...this.state,
      workspaces: this.state.workspaces.map((w) => (w.id === renamed.id ? renamed : w)),
    })
  }

  /** The workspace's colour, as the backend answers it. Same shape as the
   *  tab's `recolour` below and for the same reason: the store holds what
   *  came back, never what was sent. */
  async recolourWorkspace(workspaceId: string, colour: string | null): Promise<void> {
    const recoloured = (await this.client.recolourWorkspace(workspaceId, colour)).workspace
    this.fold({
      ...this.state,
      workspaces: this.state.workspaces.map((w) => (w.id === recoloured.id ? recoloured : w)),
    })
  }

  /** The WHOLE order, which is what the wire takes: the answer replaces the
   *  set rather than being merged into it, because a permutation that came
   *  back different from the one sent is the backend's word and not a
   *  discrepancy to reconcile. */
  async reorderWorkspaces(ids: readonly string[]): Promise<void> {
    const reordered = (await this.client.reorderWorkspaces(ids)).workspaces
    this.fold({ ...this.state, workspaces: [...reordered] })
  }

  /** The name the user typed, or null to go back to the label its panes
   *  give it — a real operation and the normal state. */
  async rename(tabId: string, name: string | null): Promise<void> {
    this.replaceTab((await this.client.renameTab(tabId, name)).tab)
  }

  /**
   * Record where a pane's shell IS — the directory a restore reopens it in
   * (nocx-zkiv4).
   *
   * The cache is updated from what the BACKEND answers, like every other
   * mutation here: the renderer reports a fact and does not decide what the
   * row says. A refused call leaves the cache exactly as it was, so a pane
   * never shows a directory the store does not hold.
   */
  async setPaneCwd(paneId: string, cwd: string): Promise<void> {
    this.replacePane((await this.client.setPaneCwd(paneId, cwd)).pane)
  }

  async recolour(tabId: string, colour: string | null): Promise<void> {
    this.replaceTab((await this.client.recolourTab(tabId, colour)).tab)
  }

  async pin(tabId: string, pinned: boolean): Promise<void> {
    this.replaceTab((await this.client.pinTab(tabId, pinned)).tab)
  }

  /**
   * Record the sidebar panel a tab shows (nocx-ouru5.1.18): which view, and
   * whether its rail is collapsed. Written from the ANSWER like every other
   * mutation here, so a refusal leaves the cache exactly as it was.
   */
  async setTabPanel(tabId: string, view: string, collapsed: boolean): Promise<void> {
    // NO ANSWER MAY FOLD OVER A NEWER ONE (nocx-ouru5.1.18). A view click
    // writes twice — the view, then the expansion — and the two answers come
    // back in either order: measured on the repeat-changed run, the second
    // request's answer landed first and the first one then folded the row
    // BACKWARDS, so the tab re-opened collapsed. Same guard as `load()` has for
    // reads, for the same reason: an answer describes the row as it was when
    // the request left.
    //
    // The comparison is with the newest FOLDED answer, not with the newest
    // request. An answer that lands before the newer request has answered is
    // the backend's own truth at that moment and folds — it is the row the
    // chain holds — while a late one, behind an answer already folded, is
    // dropped. Asking "is a newer write outstanding?" instead lost that
    // legitimate answer and left the cache disagreeing with the backend until
    // some later write happened to land (ci-frontend, panes-layout: a tab's
    // row stayed empty after the write that put `ports` in it).
    const seq = (this.panelWrites.get(tabId) ?? 0) + 1
    this.panelWrites.set(tabId, seq)
    const answered = (await this.client.setTabPanel(tabId, view, collapsed)).tab
    if (seq <= (this.panelFolded.get(tabId) ?? 0)) return
    this.panelFolded.set(tabId, seq)
    this.replaceTab(answered)
  }

  /**
   * Reorder one workspace's strip.
   *
   * The cache is written from the ANSWER and never from the request, which is
   * the whole of "the renderer decides nothing" in one method: a backend that
   * refuses this leaves the strip exactly where it was, so there is no
   * optimistic move to snap back from.
   */
  async reorder(workspaceId: string, tabIds: readonly string[]): Promise<void> {
    const reordered = (await this.client.reorderTabs(workspaceId, tabIds)).tabs
    const others = this.state.tabs.filter((t) => t.workspaceId !== workspaceId)
    this.fold({ ...this.state, tabs: [...reordered, ...others] })
  }

  /**
   * Remove a pane from the durable chain, and re-read.
   *
   * The re-read is the point rather than a nicety: one close can dissolve the
   * tab it emptied, the workspace that tab was the last of, and mint a
   * replacement tab with a pane — and the answer carries only the closed id,
   * because there is no object left to describe. Reconstructing that here
   * would be the renderer deciding what the chain now looks like. It asks.
   *
   * The replacement's ids are minted here for the same §7 reason as any
   * other: they are durable. They are sent on every close and consulted only
   * when the close would otherwise leave the application with no tab at all.
   */
  async closePane(paneId: string): Promise<Replacement> {
    const replacement: Replacement = { tabId: uuidv7(), paneId: uuidv7(), cwd: '' }
    await this.client.closePane(paneId, replacement)
    await this.load()
    return replacement
  }

  private replacePane(pane: Pane): void {
    this.fold({
      ...this.state,
      panes: this.state.panes.map((p) => (p.id === pane.id ? pane : p)),
    })
  }

  private replaceTab(tab: Tab): void {
    this.fold({
      ...this.state,
      tabs: this.state.tabs.map((t) => (t.id === tab.id ? tab : t)),
    })
  }

  private changed(): void {
    for (const listener of this.listeners) listener()
  }
}

function paneFacts(id: string, pane: NewPane): PaneFacts {
  const ssh = pane.kind === 'ssh'
  return {
    id,
    cwd: pane.cwd,
    kind: pane.kind,
    // An endpoint on a local pane is refused on the way in — the empty string
    // is a real value meaning the local machine, so there is nowhere honest
    // to put it. The route and the profile follow the same rule for the same
    // reason: they are ssh facts, and a local pane has none.
    endpoint: ssh ? pane.endpoint : null,
    profileId: ssh ? (pane.route?.profileId ?? null) : null,
    sshHost: ssh ? (pane.route?.host ?? null) : null,
    sshPort: ssh ? (pane.route?.port ?? null) : null,
    sshUser: ssh ? (pane.route?.user ?? null) : null,
    // One pane fills its tab. A share below 1 arrives with the split
    // (nocx-8m2x6), which is where the second member comes from.
    sizeShare: 1,
  }
}
