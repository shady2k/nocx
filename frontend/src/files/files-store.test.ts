// FilesTreeStore — unit tests for the four rules that make the tree correct:
// root immobility (rule 1), origin-scoped staleness with per-node generation
// ordering (rule 2), canonical cycle detection before rendering (rule 3) and
// the state discriminator (rule 4). The store is exercised directly with a
// fake services seam — no DOM, no WebSocket.
//
// Rule 1 in its current form (the product rule, nocx-r3bz): the root is the
// constant FILESYSTEM ROOT — the verified cwd is never handed to files.open —
// and a verified cwd change on the same session REVEALS instead: the chain
// from the root down to the new cwd is expanded and the target selected.
// Nothing ever collapses; an unverified cwd reveals nothing; an origin with
// no opinion (a viewer tab) reveals nothing.
import { describe, expect, it, vi } from 'vitest'
import type { FilesListEntry, FilesListResult } from '../generated/files.list'
import type { FilesChanged } from '../generated/files.changed'
import type { FilesRefreshStateChanged } from '../generated/files.refreshStateChanged'
import type { FilesPanelServices } from './files-client'
import { NOT_STARTED } from './test-fixtures'
import { createFilesTreeStore, FILES_PAGE_SIZE, type FilesTreeStore } from './files-store'
import type { ActiveOrigin } from '../pane-content'
import type { PaneConnection } from '../generated/pane.connection'

type Helper = PaneConnection['helper']

// ── Fixtures ──────────────────────────────────────────────────────────────

/** The local terminal: rooted at the filesystem root, cwd VERIFIED but the
 *  root itself — so the mount reveal selects the root (a no-op: the root
 *  has no row) and no walk is issued. The reveal-specific tests use cwds
 *  below the root. */
const LOCAL_A: ActiveOrigin = {
  paneId: 1,
  sessionId: 'session-a',
  kind: 'local',
  cwd: '/',
  cwdVerified: true,
  cwdFollow: true,
  host: null,
}

/** The axis a panel may ask through: the helper serves this connection. */
const SERVING_AXIS = {
  paneId: 'pane-2',
  helper: { state: 'serving', action: 'none' },
} as const

const SSH_B: ActiveOrigin = {
  paneId: 2,
  sessionId: 'session-b',
  kind: 'ssh',
  cwd: '/home/bob',
  cwdVerified: false,
  cwdFollow: true,
  host: 'srv-b',
  // A serving helper is the only axis an SSH tab may ask its host from
  // (design §5.10): the store's own gate tests hand it other states.
  connection: SERVING_AXIS,
}

const OPEN_RESULT = {
  bindingId: 'b1',
  revealAvailable: true,
  endpointId: null,
  root: { path: '/', display: '/', inferred: false, inferredReason: '' },
}

const entry = (over: Partial<FilesListEntry>): FilesListEntry => ({
  name: 'file',
  path: '/file',
  kind: 'regular',
  size: 0,
  modTime: '2026-08-06T00:00:00Z',
  mode: 0o644,
  ...over,
})

const listOk = (
  canonical: string,
  entries: FilesListEntry[],
  over: Partial<FilesListResult & { state: 'ok' }> = {},
): FilesListResult => ({
  state: 'ok',
  path: '/',
  canonical,
  entries,
  offset: 0,
  total: entries.length,
  hasMore: false,
  rev: 'r1',
  ...over,
})

/** A listing served from a backing array the way a provider serves one: the
 *  whole directory is enumerated, `Total` counts all of it, and the page is a
 *  slice. The refresh tests need this rather than a fixed fixture — the defect
 *  they cover is about WHICH slice the re-list asks for, so a mock that
 *  ignores offset/limit cannot see it. */
const pageOf = (
  canonical: string,
  path: string,
  all: FilesListEntry[],
  offset: number,
  limit: number,
): FilesListResult => {
  const slice = all.slice(offset, offset + limit)
  return {
    state: 'ok',
    path,
    canonical,
    entries: slice,
    offset,
    total: all.length,
    hasMore: offset + slice.length < all.length,
    rev: `r${all.length}`,
  }
}

type Deferred<T> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void }

function deferred<T>(): Deferred<T> {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function makeServices(over: Partial<FilesPanelServices> = {}): FilesPanelServices {
  return {
    open: vi.fn().mockResolvedValue(OPEN_RESULT),
    stat: vi.fn().mockResolvedValue({ kind: 'regular' }),
    list: vi.fn().mockResolvedValue(listOk('C:/', [])),
    read: vi.fn().mockResolvedValue({}),
    watch: vi.fn().mockResolvedValue({ mode: 'watching' }),
    visible: vi.fn().mockResolvedValue({}),
    reveal: vi.fn().mockResolvedValue({}),
    subscribeFilesChanged: vi.fn().mockReturnValue(() => {}),
    subscribeFilesRefreshStateChanged: vi.fn().mockReturnValue(() => {}),
    onConnect: vi.fn().mockReturnValue(() => {}),
    close: vi.fn().mockResolvedValue({}),
    ...over,
  }
}

/** Drain the microtask queue until the store's longest open/list/watch/reveal
 *  chain settles. Each reveal level deliberately waits for its watch update
 *  before issuing the next filesystem operation. */
async function settle(): Promise<void> {
  for (let i = 0; i < 20; i++) await Promise.resolve()
}

/**
 * A store whose panel IS ON SCREEN — the state every test below but the
 * visibility ones is about. Since ADR-8eej3e66 stage 1 the store does no
 * work at all until the sidebar first shows its panel, so a test that wants
 * a tree has to say the panel is being looked at. The tests that are about
 * that rule call createFilesTreeStore directly.
 */
function shownStore(services: FilesPanelServices): FilesTreeStore {
  const store = createFilesTreeStore(services)
  store.setVisible(true)
  return store
}

function nodeRows(store: FilesTreeStore, name: string) {
  const row = store.rows().find((r) => r.kind === 'entry' && r.node.name === name)
  if (!row || row.kind !== 'entry') throw new Error(`no row named ${name}`)
  return row.node
}

/** The canonical tree the reveal tests walk: / → home → alice → notes.md.
 *  The directory named after the path IS the target's parent, so listing
 *  it answers the walk's "find the child" question. */
function revealTreeList(): (bindingId: string, path: string) => Promise<FilesListResult> {
  return (bindingId: string, path: string) => {
    if (path === '/')
      return Promise.resolve(listOk('C:/', [entry({ name: 'home', path: '/home', kind: 'dir' })]))
    if (path === '/home')
      return Promise.resolve(
        listOk('C:/home', [entry({ name: 'alice', path: '/home/alice', kind: 'dir' })]),
      )
    return Promise.resolve(
      listOk('C:/home/alice', [entry({ name: 'notes.md', path: '/home/alice/notes.md' })]),
    )
  }
}

// ── Tests ─────────────────────────────────────────────────────────────────

describe('files tree store', () => {
  it('opens a binding for the origin, pinned to the filesystem root, and lists the root', async () => {
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const list = vi
      .fn()
      .mockResolvedValue(
        listOk('C:/', [entry({ name: 'a.txt' }), entry({ name: 'docs', kind: 'dir' })]),
      )
    const services = makeServices({ open, list })
    const store = shownStore(services)
    store.rescope(LOCAL_A)
    await settle()

    expect(store.phase()).toBe('ready')
    expect(open).toHaveBeenCalledWith('session-a', '/', 'background')
    expect(list).toHaveBeenCalledWith('b1', '/', 0, FILES_PAGE_SIZE, 'background')
    const names = store
      .rows()
      .filter((r) => r.kind === 'entry')
      .map((r) => (r.kind === 'entry' ? r.node.name : ''))
    expect(names).toEqual(['a.txt', 'docs'])
  })

  it('pins the root to the filesystem root even when the cwd is not verified (D2)', async () => {
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const store = shownStore(makeServices({ open }))
    store.rescope({ ...LOCAL_A, cwdVerified: false })
    await settle()
    expect(open).toHaveBeenCalledWith('session-a', '/', 'background')
  })

  it('a different tab re-scopes: old binding closed, new one opened', async () => {
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const close = vi.fn().mockResolvedValue({})
    const store = shownStore(makeServices({ open, close }))
    store.rescope(LOCAL_A)
    await settle()
    store.rescope(SSH_B)
    await settle()

    expect(open).toHaveBeenCalledTimes(2)
    expect(open).toHaveBeenLastCalledWith('session-b', '/', 'background')
    expect(close).toHaveBeenCalledWith('b1', 'background')
  })

  it('a viewer tab answering its source session keeps the binding (design §5.4)', async () => {
    // PaneManager composes the ACTIVE tab's id into the origin, so a viewer
    // tab opened from tab A answers tab A's session with a NEW paneId. Same
    // machine: the binding must stay open — closing it would kill the
    // viewer's in-flight read and render "source unavailable" for a file
    // that was read successfully (the fm-w12 defect).
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const close = vi.fn().mockResolvedValue({})
    const store = shownStore(makeServices({ open, close }))
    store.rescope(LOCAL_A)
    await settle()

    store.rescope({ ...LOCAL_A, paneId: 99 })
    await settle()

    expect(open).toHaveBeenCalledTimes(1)
    expect(close).not.toHaveBeenCalled()
    expect(store.phase()).toBe('ready')
  })

  it('a listing answered after another paneId arrived still applies, and clears the row it made busy', async () => {
    // A PANE IS A VIEW OF ONE TREE (ALX-1031). The directory asked for its
    // listing, the panel took an observation of the SAME session under a new
    // paneId (a viewer tab, design §5.4 — the binding and the tree STAY), and
    // the answer arrived afterwards. It is the same context's answer: it
    // applies, and the row it made busy settles with it (nocx-4y82c.1.6).
    const listing = deferred<FilesListResult>()
    const list = vi
      .fn()
      .mockResolvedValueOnce(listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })]))
      .mockReturnValueOnce(listing.promise)
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    const docs = nodeRows(store, 'docs')
    store.toggle(docs)
    await settle()
    expect(nodeRows(store, 'docs').busy, 'the directory is enumerating').toBe(true)

    store.rescope({ ...LOCAL_A, paneId: 99 })
    await settle()

    listing.resolve(listOk('C:/docs', [entry({ name: 'a.txt', path: '/docs/a.txt' })]))
    await settle()

    expect(nodeRows(store, 'docs').busy, 'the settled listing left the row busy').toBe(false)
    expect(nodeRows(store, 'docs').children.map((c) => c.name)).toEqual(['a.txt'])
    expect(nodeRows(store, 'docs').state).toBe('ok')
  })

  it('a listing that FAILS after another paneId arrived still clears the row it made busy', async () => {
    // The rejection half of the same rule: the failure belongs to the same
    // context, so it reaches the row — and either way the flag the request
    // took is cleared.
    const listing = deferred<FilesListResult>()
    const list = vi
      .fn()
      .mockResolvedValueOnce(listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })]))
      .mockReturnValueOnce(listing.promise)
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    store.toggle(nodeRows(store, 'docs'))
    await settle()
    expect(nodeRows(store, 'docs').busy).toBe(true)

    store.rescope({ ...LOCAL_A, paneId: 99 })
    await settle()

    listing.reject(new Error('the far side went away'))
    await settle()

    expect(nodeRows(store, 'docs').busy, 'the failed listing left the row busy').toBe(false)
    expect(nodeRows(store, 'docs').state).toBe('error')
    expect(nodeRows(store, 'docs').error).toContain('the far side went away')
  })

  it('expanding a directory reaches files.list and commits its entries', async () => {
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string) =>
        Promise.resolve(
          path === '/'
            ? listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })])
            : listOk('C:/docs', [entry({ name: 'notes.md', path: '/docs/notes.md' })]),
        ),
      )
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    const docs = nodeRows(store, 'docs')
    store.toggle(docs)
    await settle()

    expect(list).toHaveBeenCalledWith('b1', '/docs', 0, FILES_PAGE_SIZE, 'person')
    const names = store
      .rows()
      .filter((r) => r.kind === 'entry')
      .map((r) => (r.kind === 'entry' ? r.node.name : ''))
    expect(names).toEqual(['docs', 'notes.md'])
  })

  it('"show next" fetches the next page and reveals the rest (D10)', async () => {
    const first = entry({ name: 'f1' })
    const list = vi.fn().mockImplementation((bindingId: string, path: string, offset: number) =>
      Promise.resolve(
        offset === 0
          ? listOk('C:/', [first], {
              total: 3,
              hasMore: true,
              rev: 'r1',
              path: '/',
            })
          : listOk('C:/', [entry({ name: 'f2' }), entry({ name: 'f3' })], {
              offset: 1,
              total: 3,
              hasMore: false,
              rev: 'r1',
              path: '/',
            }),
      ),
    )
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    expect(store.rows().filter((r) => r.kind === 'entry')).toHaveLength(1)
    expect(store.rows().some((r) => r.kind === 'more')).toBe(true)

    const more = store.rows().find((r) => r.kind === 'more')
    if (!more || more.kind !== 'more') throw new Error('no more row')
    store.showMore(more.dir)
    await settle()

    expect(list).toHaveBeenCalledWith('b1', '/', 1, FILES_PAGE_SIZE)
    const names = store
      .rows()
      .filter((r) => r.kind === 'entry')
      .map((r) => (r.kind === 'entry' ? r.node.name : ''))
    expect(names).toEqual(['f1', 'f2', 'f3'])
    expect(store.rows().some((r) => r.kind === 'more')).toBe(false)
  })

  // ── Rule 1: the root does not move; a verified cwd REVEALS ──────────
  it('a verified cwd change on the same session reveals and selects the target, without re-opening', async () => {
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const list = vi.fn().mockImplementation(revealTreeList())
    const store = shownStore(makeServices({ open, list }))
    store.rescope(LOCAL_A)
    await settle()
    const listsBefore = list.mock.calls.length

    // The cd: same session, new verified cwd. The tree must NOT re-open
    // (rule 1 — the root never moves), and must reveal the new cwd.
    store.rescope({ ...LOCAL_A, cwd: '/home/alice' })
    await settle()

    expect(open).toHaveBeenCalledTimes(1)
    expect(store.root()?.path).toBe('/')
    expect(store.revealTarget()).toBe('/home/alice')
    // The chain / → home → alice is expanded, INCLUDING the target: a cd
    // says what the user is now looking at, so answering with a closed
    // folder they must click makes them do the work twice.
    // The superseded walk's own answer is kept: the row is not left spinning.
    expect(nodeRows(store, 'home').expanded).toBe(true)
    expect(nodeRows(store, 'home').busy).toBe(false)
    expect(nodeRows(store, 'home').state).toBe('ok')
    expect(nodeRows(store, 'alice').expanded).toBe(true)
    // The walk listed the levels it had to descend through: / (to find
    // home — once more than the openScope listing, because the root's
    // first list was still in flight when the walk started) and /home.
    expect(list).toHaveBeenCalledWith('b1', '/home', 0, FILES_PAGE_SIZE, 'background')
    expect(list.mock.calls.length).toBeGreaterThan(listsBefore)
  })

  it('reveals once when the binding opens, landing where the terminal is', async () => {
    const list = vi.fn().mockImplementation(revealTreeList())
    const store = shownStore(makeServices({ list }))
    // A tab activated with its verified cwd already in place: the open
    // itself must reveal — no second rescope needed.
    store.rescope({ ...LOCAL_A, cwd: '/home/alice' })
    await settle()

    expect(store.phase()).toBe('ready')
    expect(store.revealTarget()).toBe('/home/alice')
    // The superseded walk's own answer is kept: the row is not left spinning.
    expect(nodeRows(store, 'home').expanded).toBe(true)
    expect(nodeRows(store, 'home').busy).toBe(false)
    expect(nodeRows(store, 'home').state).toBe('ok')
  })

  it('reveal never collapses a directory the user expanded', async () => {
    const list = vi.fn().mockImplementation((bindingId: string, path: string) => {
      if (path === '/')
        return Promise.resolve(
          listOk('C:/', [
            entry({ name: 'home', path: '/home', kind: 'dir' }),
            entry({ name: 'docs', path: '/docs', kind: 'dir' }),
          ]),
        )
      if (path === '/docs')
        return Promise.resolve(
          listOk('C:/docs', [entry({ name: 'keep.md', path: '/docs/keep.md' })]),
        )
      if (path === '/home')
        return Promise.resolve(
          listOk('C:/home', [entry({ name: 'alice', path: '/home/alice', kind: 'dir' })]),
        )
      return Promise.resolve(
        listOk('C:/home/alice', [entry({ name: 'notes.md', path: '/home/alice/notes.md' })]),
      )
    })
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    // The user opened docs by hand.
    const docs = nodeRows(store, 'docs')
    store.toggle(docs)
    await settle()
    expect(docs.expanded).toBe(true)

    // A cd elsewhere reveals — and leaves docs open.
    store.rescope({ ...LOCAL_A, cwd: '/home/alice' })
    await settle()

    expect(docs.expanded).toBe(true)
    expect(nodeRows(store, 'keep.md')).toBeDefined()
    expect(store.revealTarget()).toBe('/home/alice')
  })

  it('reveal is idempotent: the same path again does no work and re-selects nothing new', async () => {
    const list = vi.fn().mockImplementation(revealTreeList())
    const store = shownStore(makeServices({ list }))
    store.rescope({ ...LOCAL_A, cwd: '/home/alice' })
    await settle()
    const listsAfterFirst = list.mock.calls.length
    expect(store.revealTarget()).toBe('/home/alice')

    // The same cwd again (an OSC 7 re-report, or a duplicate origin
    // notification): no work, no new lists.
    store.rescope({ ...LOCAL_A, cwd: '/home/alice' })
    await settle()
    expect(list.mock.calls.length).toBe(listsAfterFirst)
    expect(store.revealTarget()).toBe('/home/alice')

    // The public operation is idempotent the same way.
    await expect(store.revealPath('/home/alice')).resolves.toBe(true)
    await settle()
    expect(list.mock.calls.length).toBe(listsAfterFirst)
    expect(store.revealTarget()).toBe('/home/alice')
  })
  it('reports a regular target as not a directory without selecting it', async () => {
    const list = vi
      .fn()
      .mockResolvedValue(listOk('C:/', [entry({ name: 'notes.md', path: '/notes.md' })]))
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    await expect(store.revealPath('/notes.md')).resolves.toBe(false)
    expect(store.revealTarget()).toBe('/')
  })
  it('walks each directory level during directory reveal', async () => {
    const list = vi.fn().mockImplementation((_bindingId: string, path: string) => {
      if (path === '/')
        return Promise.resolve(listOk('C:/', [entry({ name: 'home', path: '/home', kind: 'dir' })]))
      if (path === '/home') {
        return Promise.resolve(
          listOk('C:/home', [entry({ name: 'alice', path: '/home/alice', kind: 'dir' })]),
        )
      }
      return Promise.resolve(listOk(`C:${path}`, []))
    })
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    await expect(store.revealPath('/home/alice')).resolves.toBe(true)
    expect(list).toHaveBeenCalledTimes(3)
    expect(list).toHaveBeenNthCalledWith(1, 'b1', '/', 0, FILES_PAGE_SIZE, 'background')
    expect(list).toHaveBeenNthCalledWith(2, 'b1', '/home', 0, FILES_PAGE_SIZE, 'background')
    expect(list).toHaveBeenNthCalledWith(3, 'b1', '/home/alice', 0, FILES_PAGE_SIZE, 'background')
  })
  it('queues a reveal until a newly opened binding has listed its root', async () => {
    const opening = deferred<typeof OPEN_RESULT>()
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string) =>
        Promise.resolve(
          path === '/'
            ? listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })])
            : listOk('C:/docs', []),
        ),
      )
    const store = shownStore(makeServices({ open: vi.fn(() => opening.promise), list }))
    store.rescope(LOCAL_A)
    const reveal = store.revealPath('/docs')

    opening.resolve(OPEN_RESULT)
    await expect(reveal).resolves.toBe(true)
    expect(store.revealTarget()).toBe('/docs')
    expect(list).toHaveBeenCalledWith('b1', '/', 0, FILES_PAGE_SIZE, 'background')
  })

  it('resolves a queued reveal when opening the binding fails and retries', async () => {
    const opening = deferred<typeof OPEN_RESULT>()
    const retryOpening = deferred<typeof OPEN_RESULT>()
    const open = vi
      .fn()
      .mockReturnValueOnce(opening.promise)
      .mockReturnValueOnce(retryOpening.promise)
    const list = vi
      .fn()
      .mockResolvedValue(listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })]))
    const store = shownStore(makeServices({ open, list }))
    store.rescope(LOCAL_A)
    const reveal = store.revealPath('/docs')

    opening.reject(new Error('session gone'))
    await expect(reveal).resolves.toBe(false)
    expect(store.phase()).toBe('failed')

    // The Retry is the header refresh, not another origin: a repeated origin
    // with the same context must not re-open behind the person's back
    // (ALX-1019).
    store.refresh()
    const retry = store.revealPath('/docs')
    retryOpening.resolve(OPEN_RESULT)
    await expect(retry).resolves.toBe(true)
    expect(open).toHaveBeenCalledTimes(2)
  })

  it('reports a directory symlink as a directory and opens it in the tree', async () => {
    const list = vi
      .fn()
      .mockImplementation((_bindingId: string, path: string) =>
        Promise.resolve(
          path === '/'
            ? listOk('C:/', [
                entry({ name: 'link', path: '/link', kind: 'symlink', linkKind: 'dir' }),
              ])
            : listOk('C:/link', []),
        ),
      )
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    await expect(store.revealPath('/link')).resolves.toBe(true)
    expect(nodeRows(store, 'link').expanded).toBe(true)
    expect(store.revealTarget()).toBe('/link')
  })

  it('the walk pages a level to find the target beyond the first page', async () => {
    const first = entry({ name: 'f0001', path: '/f0001' })
    const list = vi.fn().mockImplementation((bindingId: string, path: string, offset: number) => {
      // The FIRST page of / holds the root's depth-0 rows; the walk pages
      // the SAME path with a higher offset to find the target.
      if (path === '/' && offset === 0)
        return Promise.resolve(listOk('C:/', [first], { total: 60, hasMore: true, path: '/' }))
      // Any later page holds the target directory.
      return Promise.resolve(
        listOk('C:/', [entry({ name: 'target', path: '/target', kind: 'dir' })], {
          offset: 1,
          total: 60,
          hasMore: false,
          path: '/',
        }),
      )
    })
    const store = shownStore(makeServices({ list }))
    store.rescope({ ...LOCAL_A, cwd: '/target' })
    await settle()

    expect(store.revealTarget()).toBe('/target')
    // The target is expanded, not merely selected.
    expect(nodeRows(store, 'target').expanded).toBe(true)
  })

  it('a level that comes back tooLarge stops the reveal and is visible', async () => {
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string) =>
        Promise.resolve(
          path === '/'
            ? listOk('C:/', [entry({ name: 'big', path: '/big', kind: 'dir' })])
            : { state: 'tooLarge' as const, observedCount: 12_345, limit: 1_000 },
        ),
      )
    const store = shownStore(makeServices({ list }))
    store.rescope({ ...LOCAL_A, cwd: '/big/deeper' })
    await settle()

    // The walk expanded /big (the last reachable level) and stopped there
    // honestly: the target was never selected, and the tooLarge state row
    // is rendered where the reveal stopped.
    expect(store.revealTarget()).toBeNull()
    expect(nodeRows(store, 'big').expanded).toBe(true)
    const stateRows = store.rows().filter((r) => r.kind === 'state')
    expect(stateRows).toHaveLength(1)
    if (stateRows[0]?.kind !== 'state') throw new Error('no state row')
    expect(stateRows[0].dir.state).toBe('tooLarge')
  })

  it('a path that does not exist under the root stops the reveal honestly', async () => {
    const list = vi.fn().mockImplementation(revealTreeList())
    const store = shownStore(makeServices({ list }))
    store.rescope({ ...LOCAL_A, cwd: '/home/nobody' })
    await settle()

    expect(store.revealTarget()).toBeNull()
    // /home is expanded (the walk descended it), nothing deeper.
    // The superseded walk's own answer is kept: the row is not left spinning.
    expect(nodeRows(store, 'home').expanded).toBe(true)
    expect(nodeRows(store, 'home').busy).toBe(false)
    expect(nodeRows(store, 'home').state).toBe('ok')
    expect(store.rows().some((r) => r.kind === 'entry' && r.node.name === 'nobody')).toBe(false)
  })

  it('switching to a viewer tab moves nothing', async () => {
    const list = vi.fn().mockImplementation(revealTreeList())
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()
    const listsBefore = list.mock.calls.length
    expect(store.revealTarget()).toBe('/')

    // A viewer tab answers the same session with NO opinion (cwdFollow
    // false): the panel keeps its tree and binding, and nothing reveals.
    store.rescope({ ...LOCAL_A, paneId: 99, cwdFollow: false, cwd: '/home/alice' })
    await settle()

    expect(list.mock.calls.length).toBe(listsBefore)
    expect(store.revealTarget()).toBe('/')
  })

  it('an unverified cwd reveals nothing', async () => {
    const list = vi.fn().mockImplementation(revealTreeList())
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()
    const listsBefore = list.mock.calls.length

    store.rescope({ ...LOCAL_A, cwd: '/home/alice', cwdVerified: false })
    await settle()

    expect(list.mock.calls.length).toBe(listsBefore)
    expect(store.revealTarget()).toBe('/')
    // The root listing's row is there — but nothing was EXPANDED: the
    // reveal walked nothing (an unverified cwd reveals nothing, AD-5).
    expect(store.rows().some((r) => r.kind === 'entry' && r.node.name === 'home')).toBe(true)
    expect(nodeRows(store, 'home').expanded).toBe(false)
  })

  it('a reveal in flight when the cwd changes drops, not paints', async () => {
    // The walk to /home/old hangs on the /home listing; the cwd changes
    // to /home/new before it resolves. The old walk's continuation must
    // not select a stale target — a reveal in flight when the origin
    // changes must drop, not paint.
    const rootList = deferred<FilesListResult>()
    const homeList = deferred<FilesListResult>()
    const list = vi.fn().mockImplementation((bindingId: string, path: string) => {
      if (path === '/') return rootList.promise
      if (path === '/home') return homeList.promise
      return Promise.resolve(
        listOk('C:/home/new', [entry({ name: 'new.md', path: '/home/new/new.md' })]),
      )
    })
    const store = shownStore(makeServices({ list }))
    store.rescope({ ...LOCAL_A, cwd: '/home/old' })
    await settle()
    rootList.resolve(listOk('C:/', [entry({ name: 'home', path: '/home', kind: 'dir' })]))
    await settle()

    // The cwd moved while the walk to /home/old was still listing /home.
    store.rescope({ ...LOCAL_A, cwd: '/home/new' })
    await settle()
    // The /home listing that resolves now serves the NEW walk: it holds
    // the new target (and the old cwd as an ordinary row).
    homeList.resolve(
      listOk('C:/home', [
        entry({ name: 'new', path: '/home/new', kind: 'dir' }),
        entry({ name: 'old', path: '/home/old', kind: 'dir' }),
      ]),
    )
    await settle()

    // The selection is the NEW cwd, and the OLD walk never painted: its
    // continuation would have EXPANDED the old cwd's row on the way to
    // selecting it — the row exists (the new walk applied the listing)
    // but stayed collapsed. The NEW target is expanded, so its own child
    // is a row: that is the reveal landing, not the dropped walk painting.
    expect(store.revealTarget()).toBe('/home/new')
    expect(nodeRows(store, 'old').expanded).toBe(false)
    expect(nodeRows(store, 'new').expanded).toBe(true)
    expect(store.rows().some((r) => r.kind === 'entry' && r.node.name === 'new.md')).toBe(true)
  })

  // ── Rule 2: the §0 test, at the store's level ──────────────────────────
  it('drops a listing for tab A that resolves after the user activated tab B', async () => {
    const aRootList = deferred<FilesListResult>()
    const list = vi
      .fn()
      .mockResolvedValueOnce(aRootList.promise) // A's root listing, still in flight
      .mockResolvedValueOnce(listOk('C:/', [entry({ name: 'b-only.txt', path: '/b-only.txt' })]))
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle() // A's binding opens; A's root list hangs

    store.rescope(SSH_B)
    await settle() // B's binding opens; B's root list applies

    // A's listing finally lands — it must not paint A's machine into B's tree.
    aRootList.resolve(listOk('C:/', [entry({ name: 'a-only.txt', path: '/a-only.txt' })]))
    await settle()

    const names = store
      .rows()
      .filter((r) => r.kind === 'entry')
      .map((r) => (r.kind === 'entry' ? r.node.name : ''))
    expect(names).toEqual(['b-only.txt'])
    expect(names).not.toContain('a-only.txt')
  })

  it('drops a response older than what has already been applied to the same node', async () => {
    const oldExpand = deferred<FilesListResult>()
    const refreshList = deferred<FilesListResult>()
    const docsEntry = entry({ name: 'docs', path: '/docs', kind: 'dir' })
    let docsLists = 0
    const list = vi.fn().mockImplementation((bindingId: string, path: string) => {
      if (path === '/') return Promise.resolve(listOk('C:/', [docsEntry]))
      docsLists += 1
      // First docs list = the expand (gen 1, hangs); second = the refresh
      // re-list (gen 2, hangs) — refresh() also re-lists the root, so the
      // mock must key on the path, not on call order.
      return docsLists === 1 ? oldExpand.promise : refreshList.promise
    })
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    const docs = nodeRows(store, 'docs')
    store.toggle(docs)
    await settle() // the expand is in flight

    store.refresh() // supersedes the expand: generation bumps, docs re-listed
    await settle()

    // The NEWER response lands first and is applied...
    refreshList.resolve(
      listOk('C:/docs', [entry({ name: 'new.md', path: '/docs/new.md' })], {
        path: '/docs',
      }),
    )
    await settle()

    // ...then the OLD expand lands: the generation is older than what was
    // applied, so its page must not overwrite the fresh listing.
    oldExpand.resolve(
      listOk('C:/docs', [entry({ name: 'old.md', path: '/docs/old.md' })], {
        path: '/docs',
      }),
    )
    await settle()

    const names = store
      .rows()
      .filter((r) => r.kind === 'entry')
      .map((r) => (r.kind === 'entry' ? r.node.name : ''))
    expect(names).toEqual(['docs', 'new.md'])
    expect(names).not.toContain('old.md')
  })

  // ── Rule 3: cycle detection ────────────────────────────────────────────
  it('marks a symlink whose canonical matches an expanded ancestor cyclic and lists nothing', async () => {
    const list = vi.fn().mockImplementation((bindingId: string, path: string) =>
      Promise.resolve(
        path === '/'
          ? listOk('C:/', [
              entry({
                name: 'loop',
                path: '/loop',
                kind: 'symlink',
                linkKind: 'dir',
                linkTarget: '/',
              }),
            ])
          : listOk('C:/', [entry({ name: 'leak.md', path: '/leak.md' })]),
      ),
    )
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    const loop = nodeRows(store, 'loop')
    store.toggle(loop)
    await settle()

    expect(loop.cyclic).toBe(true)
    expect(loop.expanded).toBe(false)
    // No children were committed — the listing never flashed.
    const names = store
      .rows()
      .filter((r) => r.kind === 'entry')
      .map((r) => (r.kind === 'entry' ? r.node.name : ''))
    expect(names).toEqual(['loop'])

    // It is never requested again.
    const loopLists = list.mock.calls.filter(([, path]) => path === '/loop')
    expect(loopLists).toHaveLength(1)
    store.toggle(loop)
    await settle()
    expect(list.mock.calls.filter(([, path]) => path === '/loop')).toHaveLength(1)
  })

  it('detects a cycle against a non-parent ancestor (root) too', async () => {
    const list = vi.fn().mockImplementation((bindingId: string, path: string) => {
      if (path === '/')
        return Promise.resolve(
          listOk('C:root', [entry({ name: 'sub', path: '/sub', kind: 'dir' })]),
        )
      if (path === '/sub')
        return Promise.resolve(
          listOk('C:sub', [
            entry({
              name: 'up',
              path: '/sub/up',
              kind: 'symlink',
              linkKind: 'dir',
              linkTarget: '/',
            }),
          ]),
        )
      // up resolves to the ROOT's canonical — an expanded ancestor that is
      // not its parent.
      return Promise.resolve(listOk('C:root', [entry({ name: 'root-child' })]))
    })
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    const sub = nodeRows(store, 'sub')
    store.toggle(sub)
    await settle()

    const up = nodeRows(store, 'up')
    store.toggle(up)
    await settle()

    expect(up.cyclic).toBe(true)
    expect(
      store
        .rows()
        .filter((r) => r.kind === 'entry')
        .map((r) => (r.kind === 'entry' ? r.node.name : '')),
    ).toEqual(['sub', 'up'])
  })

  // ── Rule 4: the state discriminator ────────────────────────────────────
  it('renders tooLarge as a real state with no pagination offered (D14)', async () => {
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string) =>
        Promise.resolve(
          path === '/'
            ? listOk('C:/', [entry({ name: 'big', path: '/big', kind: 'dir' })])
            : { state: 'tooLarge' as const, observedCount: 12_345, limit: 1_000 },
        ),
      )
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    const big = nodeRows(store, 'big')
    store.toggle(big)
    await settle()

    expect(big.state).toBe('tooLarge')
    expect(big.tooLargeLimit).toBe(1_000)
    expect(big.observedCount).toBe(12_345)
    expect(big.children).toHaveLength(0)
    expect(big.hasMore).toBe(false)
    expect(store.rows().some((r) => r.kind === 'state')).toBe(true)
    expect(store.rows().some((r) => r.kind === 'more')).toBe(false)
  })

  it('renders timedOut as its own state and retries the same enumeration', async () => {
    let calls = 0
    const list = vi.fn().mockImplementation((bindingId: string, path: string) => {
      calls += 1
      if (path === '/')
        return Promise.resolve(listOk('C:/', [entry({ name: 'slow', path: '/slow', kind: 'dir' })]))
      return calls === 2
        ? Promise.resolve({ state: 'timedOut' as const, timeout: 5_000 })
        : Promise.resolve(listOk('C:/slow', [entry({ name: 'x.md' })]))
    })
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    const slow = nodeRows(store, 'slow')
    store.toggle(slow)
    await settle()

    expect(slow.state).toBe('timedOut')
    expect(slow.timeout).toBe(5_000)
    expect(slow.children).toHaveLength(0)

    store.retry(slow)
    await settle()
    expect(slow.state).toBe('ok')
    expect(
      store
        .rows()
        .filter((r) => r.kind === 'entry')
        .map((r) => (r.kind === 'entry' ? r.node.name : '')),
    ).toEqual(['slow', 'x.md'])
  })

  it('a timed-out retry re-reads from the directory start, not the stale page offset', async () => {
    // The failure that paints the state row cleared the window it replaced
    // (children, hasMore), so nextOffset still names the last page a
    // SUCCESSFUL listing left behind. Retrying from there would paint rows
    // 400-450 as the whole of a directory whose first 400 rows are on disk —
    // a listing that looks right and is not (nocx-veajv).
    const big = Array.from({ length: 120 }, (_, i) =>
      entry({
        name: `f${String(i).padStart(3, '0')}`,
        path: `/big/f${String(i).padStart(3, '0')}`,
      }),
    )
    const rootEntry = entry({ name: 'big', path: '/big', kind: 'dir' })
    let timedOut = false
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string, offset: number, limit: number) =>
        path === '/'
          ? Promise.resolve(pageOf('C:/', '/', [rootEntry], offset, limit))
          : Promise.resolve(
              timedOut
                ? { state: 'timedOut', timeout: 5_000 }
                : pageOf('C:/big', '/big', big, offset, limit),
            ),
      )
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    // The person pages into the directory, so nextOffset is well past zero.
    const dir = nodeRows(store, 'big')
    store.toggle(dir)
    await settle()
    store.showMore(dir)
    await settle()
    expect(dir.children).toHaveLength(2 * FILES_PAGE_SIZE)
    expect(dir.nextOffset).toBe(2 * FILES_PAGE_SIZE)

    // The background refresh cycle re-reads the whole tree at offset 0, and
    // this directory times out. The row is the retry the person is offered.
    timedOut = true
    store.refresh()
    await settle()
    expect(dir.state).toBe('timedOut')
    expect(dir.children).toHaveLength(0)

    // The retry is the same question the failed refresh asked — "what is in
    // this directory" — so it starts the directory again; the removed paging
    // position is not a start.
    timedOut = false
    list.mockClear()
    store.retry(dir)
    await settle()

    expect(list).toHaveBeenCalledWith('b1', '/big', 0, FILES_PAGE_SIZE, 'person')
    expect(dir.state).toBe('ok')
    expect(dir.children[0]?.name).toBe('f000')
    expect(dir.hasMore).toBe(true)
  })

  it('a rejected list is a rendered error state, never a silent empty directory', async () => {
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string) =>
        Promise.resolve(
          path === '/'
            ? listOk('C:/', [entry({ name: 'secret', path: '/secret', kind: 'dir' })])
            : Promise.reject(new Error('permission denied')),
        ),
      )
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    const secret = nodeRows(store, 'secret')
    store.toggle(secret)
    await settle()

    expect(secret.state).toBe('error')
    expect(secret.error).toContain('permission denied')
    expect(secret.children).toHaveLength(0)
  })

  it('a tooLarge ROOT is a state too', async () => {
    const list = vi.fn().mockResolvedValue({ state: 'tooLarge' as const, limit: 1_000 })
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    expect(store.phase()).toBe('ready')
    const stateRows = store.rows().filter((r) => r.kind === 'state')
    expect(stateRows).toHaveLength(1)
    if (stateRows[0]?.kind !== 'state') throw new Error('no state row')
    expect(stateRows[0].dir.state).toBe('tooLarge')
  })

  it('dispose closes the binding and resets; a later rescope re-opens once shown', async () => {
    const close = vi.fn().mockResolvedValue({})
    const store = shownStore(makeServices({ close }))
    store.rescope(LOCAL_A)
    await settle()
    expect(store.phase()).toBe('ready')

    store.dispose()
    expect(close).toHaveBeenCalledWith('b1', 'background')
    expect(store.phase()).toBe('no-origin')
    expect(store.rows()).toHaveLength(0)
    expect(store.revealTarget()).toBeNull()

    // A disposed store is also a store nobody is looking at: it records the
    // origin and opens nothing (ADR-8eej3e66 §9). Being shown again is what
    // starts the work, and that is the same rule as at first mount.
    store.rescope(SSH_B)
    await settle()
    expect(store.phase()).toBe('no-origin')

    store.setVisible(true)
    await settle()
    expect(store.phase()).toBe('ready')
    expect(close).toHaveBeenCalledTimes(1)
  })

  // ── Watching (fm-w13 part 2) ─────────────────────────────────────────

  it('sends files.watch with the root when the binding opens', async () => {
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const store = shownStore(makeServices({ watch }))
    store.rescope(LOCAL_A)
    await settle()

    // The root's rows are on screen from the first list, so the initial
    // watch set is the root alone (the e2e clause).
    expect(watch).toHaveBeenLastCalledWith('b1', ['/'], 'background')
  })

  it('waits for the initial root listing before installing its watch', async () => {
    const rootList = deferred<FilesListResult>()
    const list = vi.fn().mockReturnValue(rootList.promise)
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const store = shownStore(makeServices({ list, watch }))

    store.rescope(LOCAL_A)
    await settle()

    expect(list).toHaveBeenCalledWith('b1', '/', 0, FILES_PAGE_SIZE, 'background')
    expect(watch).not.toHaveBeenCalled()

    rootList.resolve(listOk('C:/', []))
    await settle()

    expect(watch).toHaveBeenCalledOnce()
    expect(watch).toHaveBeenCalledWith('b1', ['/'], 'background')
  })

  it('does not watch a newly expanded directory before its first listing succeeds', async () => {
    const docsList = deferred<FilesListResult>()
    const list = vi
      .fn()
      .mockResolvedValueOnce(listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })]))
      .mockReturnValueOnce(docsList.promise)
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const store = shownStore(makeServices({ list, watch }))
    store.rescope(LOCAL_A)
    await settle()
    expect(watch).toHaveBeenCalledOnce()

    store.toggle(nodeRows(store, 'docs'))
    await settle()

    expect(list).toHaveBeenLastCalledWith('b1', '/docs', 0, FILES_PAGE_SIZE, 'person')
    expect(watch).toHaveBeenCalledOnce()

    docsList.resolve({
      state: 'tooLarge',
      limit: 5000,
      observedCount: 5001,
    })
    await settle()

    expect(watch).toHaveBeenCalledOnce()
    expect(watch).toHaveBeenLastCalledWith('b1', ['/'], 'background')
  })

  it('expanding a directory adds it to the watch set and collapsing removes it', async () => {
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string) =>
        Promise.resolve(
          path === '/'
            ? listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })])
            : listOk('C:/docs', [entry({ name: 'a.md', path: '/docs/a.md' })]),
        ),
      )
    const store = shownStore(makeServices({ watch, list }))
    store.rescope(LOCAL_A)
    await settle()
    expect(watch).toHaveBeenLastCalledWith('b1', ['/'], 'background')

    const docs = nodeRows(store, 'docs')
    store.toggle(docs)
    await settle()
    expect(watch).toHaveBeenLastCalledWith('b1', ['/', '/docs'], 'background')

    store.toggle(docs)
    await settle()
    expect(watch).toHaveBeenLastCalledWith('b1', ['/'], 'background')
  })

  it('a reveal walk adds the expanded levels to the watch set', async () => {
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const list = vi.fn().mockImplementation(revealTreeList())
    const store = shownStore(makeServices({ watch, list }))
    store.rescope({ ...LOCAL_A, cwd: '/home/alice' })
    await settle()

    // One baseline after the initial root and one after the whole reveal —
    // never one per level, which would make a deep remote cwd quadratic.
    expect(watch).toHaveBeenCalledTimes(2)
    expect(watch).toHaveBeenLastCalledWith('b1', ['/', '/home', '/home/alice'], 'background')
  })

  // The set changes when a listing SUCCEEDS, not when a walk decides to
  // expand — and those are different moments with an await between them. A
  // walk superseded in that gap never reaches its own end, so nothing at the
  // walk level can publish what it opened: reveal /home/alice expands /home
  // and starts listing it, `cd /` supersedes the walk and lands instantly
  // with nothing of its own to add, and /home is left rendered and outside
  // the backend's watch set — a directory the user is looking at that never
  // reports a change again.
  it('a superseded reveal still watches the level it opened, once its listing lands', async () => {
    const homeList = deferred<FilesListResult>()
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const list = vi.fn().mockImplementation((bindingId: string, path: string) => {
      if (path === '/')
        return Promise.resolve(
          listOk('C:/', [
            entry({ name: 'home', path: '/home', kind: 'dir' }),
            entry({ name: 'a.txt', path: '/a.txt' }),
          ]),
        )
      if (path === '/home') return homeList.promise
      return Promise.resolve(listOk('C:/home/alice', []))
    })
    const store = shownStore(makeServices({ watch, list }))
    store.rescope(LOCAL_A)
    await settle()
    expect(watch).toHaveBeenLastCalledWith('b1', ['/'], 'background')

    // Walk 1 expands /home and blocks on its listing.
    void store.revealPath('/home/alice')
    await settle()
    // Walk 2 lands immediately: a file opens nothing and ends the walk.
    void store.revealPath('/a.txt')
    await settle()

    homeList.resolve(
      listOk('C:/home', [entry({ name: 'alice', path: '/home/alice', kind: 'dir' })]),
    )
    await settle()

    // The superseded walk's own answer is kept: the row is not left spinning.
    expect(nodeRows(store, 'home').expanded).toBe(true)
    expect(nodeRows(store, 'home').busy).toBe(false)
    expect(nodeRows(store, 'home').state).toBe('ok')
    expect(watch).toHaveBeenLastCalledWith('b1', ['/', '/home'], 'background')
  })

  it('a files.changed for a loaded path triggers exactly one re-list and expansion survives', async () => {
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string) =>
        Promise.resolve(
          path === '/'
            ? listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })])
            : listOk('C:/docs', [entry({ name: 'old.md', path: '/docs/old.md' })]),
        ),
      )
    let handler: ((p: FilesChanged) => void) | null = null
    const subscribeFilesChanged = vi.fn((h: (p: FilesChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ list, subscribeFilesChanged }))
    store.rescope(LOCAL_A)
    await settle()
    const docs = nodeRows(store, 'docs')
    store.toggle(docs)
    await settle()
    expect(list.mock.calls.filter(([, p]) => p === '/docs')).toHaveLength(1)

    handler!({ bindingId: 'b1', path: '/docs' })
    await settle()

    // Exactly ONE re-list, from the top of the displayed window.
    const docsLists = list.mock.calls.filter(([, p]) => p === '/docs')
    expect(docsLists).toHaveLength(2)
    expect(docsLists[1]?.[2]).toBe(0)
    // Expansion state survives the re-list (mergeChildren keeps identity).
    expect(docs.expanded).toBe(true)
    expect(store.rows().some((r) => r.kind === 'entry' && r.node.name === 'old.md')).toBe(true)
  })

  // ── The §5.5 re-list window (nocx-o97xj) ───────────────────────────────

  it('a file arriving in a fully displayed directory is rendered with no further user action (nocx-o97xj)', async () => {
    // The promise D5 makes: the tree updates by itself. A re-list that asks
    // for exactly the row count already on screen cannot see a newcomer that
    // sorts past the last of them — the row lands in a page nobody asked for
    // and the panel offers a "Show next 1" button instead of the file.
    const docs = [entry({ name: 'old.md', path: '/docs/old.md' })]
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string, offset: number, limit: number) =>
        Promise.resolve(
          path === '/'
            ? pageOf(
                'C:/',
                '/',
                [entry({ name: 'docs', path: '/docs', kind: 'dir' })],
                offset,
                limit,
              )
            : pageOf('C:/docs', '/docs', docs, offset, limit),
        ),
      )
    let handler: ((p: FilesChanged) => void) | null = null
    const subscribeFilesChanged = vi.fn((h: (p: FilesChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ list, subscribeFilesChanged }))
    store.rescope(LOCAL_A)
    await settle()
    store.toggle(nodeRows(store, 'docs'))
    await settle()
    expect(store.rows().some((r) => r.kind === 'more')).toBe(false)

    // Somebody else writes a file — an upload, a checkout, an agent, cron.
    // It sorts AFTER every row on screen, which is the case the displayed
    // count cannot reach.
    docs.push(entry({ name: 'zz-new.md', path: '/docs/zz-new.md' }))
    handler!({ bindingId: 'b1', path: '/docs', rev: 'r2' })
    await settle()

    const names = store
      .rows()
      .filter((r) => r.kind === 'entry')
      .map((r) => (r.kind === 'entry' ? r.node.name : ''))
    expect(names).toEqual(['docs', 'old.md', 'zz-new.md'])
    // And no button is offered: the directory is fully displayed.
    expect(store.rows().some((r) => r.kind === 'more')).toBe(false)
  })

  it('a directory somebody has paged into keeps its position across a change (nocx-o97xj)', async () => {
    // The other half of the rule. A window the user chose by pressing
    // "Show next" is theirs: a change must not shrink it back to one page,
    // and must not silently page them further into a directory they did not
    // ask to see more of. The unseen tail stays behind the button.
    const big = Array.from({ length: 120 }, (_, i) =>
      entry({
        name: `f${String(i).padStart(3, '0')}`,
        path: `/big/f${String(i).padStart(3, '0')}`,
      }),
    )
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string, offset: number, limit: number) =>
        Promise.resolve(
          path === '/'
            ? pageOf('C:/', '/', [entry({ name: 'big', path: '/big', kind: 'dir' })], offset, limit)
            : pageOf('C:/big', '/big', big, offset, limit),
        ),
      )
    let handler: ((p: FilesChanged) => void) | null = null
    const subscribeFilesChanged = vi.fn((h: (p: FilesChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ list, subscribeFilesChanged }))
    store.rescope(LOCAL_A)
    await settle()
    const dir = nodeRows(store, 'big')
    store.toggle(dir)
    await settle()
    store.showMore(dir)
    await settle()
    expect(dir.children).toHaveLength(2 * FILES_PAGE_SIZE)

    handler!({ bindingId: 'b1', path: '/big', rev: 'r-changed' })
    await settle()

    // Same window: the 100 rows the user paged to are still on screen, the
    // hundredth included, and the button still owns the remaining 20.
    expect(dir.children).toHaveLength(2 * FILES_PAGE_SIZE)
    expect(dir.children[2 * FILES_PAGE_SIZE - 1]?.name).toBe('f099')
    expect(dir.hasMore).toBe(true)
    expect(dir.total - dir.children.length).toBe(20)
    // The re-list asked for exactly what was displayed — a paged directory
    // is not re-enumerated more widely than the user asked for.
    const bigLists = list.mock.calls.filter(([, p]) => p === '/big')
    expect(bigLists[bigLists.length - 1]?.slice(2, 4)).toEqual([0, 2 * FILES_PAGE_SIZE])
  })

  it('a "Show next" click that lands during a change-driven re-list still reveals the next page (nocx-atpw5.1.16)', async () => {
    // The e2e failure this covers: the person pressed "Show next 20", a
    // files.changed re-list was already on the wire, and the click was
    // answered by nothing at all — no files.list left the renderer. The
    // click is an INPUT; the re-list owns the enumeration, never the
    // intent, so the page it asked for is fetched the moment that listing
    // settles. The re-list's answer is HELD across the click, so the
    // interleaving is driven rather than waited for.
    const big = Array.from({ length: 120 }, (_, i) =>
      entry({
        name: `f${String(i).padStart(3, '0')}`,
        path: `/big/f${String(i).padStart(3, '0')}`,
      }),
    )
    let heldRelist: Deferred<FilesListResult> | null = null
    let holdNextBigList = false
    const list = vi.fn((bindingId: string, path: string, offset: number, limit: number) => {
      if (path === '/') {
        return Promise.resolve(
          pageOf('C:/', '/', [entry({ name: 'big', path: '/big', kind: 'dir' })], offset, limit),
        )
      }
      if (holdNextBigList) {
        holdNextBigList = false
        heldRelist = deferred<FilesListResult>()
        return heldRelist.promise
      }
      return Promise.resolve(pageOf('C:/big', '/big', big, offset, limit))
    })
    let handler: ((p: FilesChanged) => void) | null = null
    const subscribeFilesChanged = vi.fn((h: (p: FilesChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ list, subscribeFilesChanged }))
    store.rescope(LOCAL_A)
    await settle()
    const dir = nodeRows(store, 'big')
    store.toggle(dir)
    await settle()
    store.showMore(dir)
    await settle()
    expect(dir.children).toHaveLength(2 * FILES_PAGE_SIZE)

    // A change arrives and its re-list is on the wire; its answer is held.
    holdNextBigList = true
    handler!({ bindingId: 'b1', path: '/big', rev: 'r-changed' })
    await settle()
    expect(dir.busy).toBe(true)
    expect(list.mock.calls.filter(([, p]) => p === '/big')).toHaveLength(3)

    // The person presses "Show next 20" now.
    store.showMore(dir)
    await settle()

    // The re-list answers the window the person had already paged to; the
    // owed page follows it, from the offset that listing just established.
    heldRelist!.resolve(pageOf('C:/big', '/big', big, 0, 2 * FILES_PAGE_SIZE))
    await settle()

    expect(list.mock.calls.filter(([, p]) => p === '/big').map((c) => [c[2], c[3]])).toEqual([
      [0, FILES_PAGE_SIZE],
      [FILES_PAGE_SIZE, FILES_PAGE_SIZE],
      [0, 2 * FILES_PAGE_SIZE],
      [2 * FILES_PAGE_SIZE, FILES_PAGE_SIZE],
    ])
    expect(dir.children).toHaveLength(big.length)
    expect(dir.hasMore).toBe(false)
    expect(store.rows().some((r) => r.kind === 'more')).toBe(false)
  })

  it('a click the re-list answers by completing the directory fetches no page (nocx-atpw5.1.16)', async () => {
    // The bound on the interleaving above: the owed click follows the
    // listing that superseded it. When that listing shows the whole
    // directory (the tail was deleted while the person was looking at it),
    // the click is satisfied — the page it asked for no longer exists — and
    // nothing is fetched behind a tree that has no "Show next" button. This
    // test passes on the old code too, deliberately: it is the bound the
    // fix must not buy with an over-fire, not a second copy of the defect.
    const big = Array.from({ length: 120 }, (_, i) =>
      entry({
        name: `f${String(i).padStart(3, '0')}`,
        path: `/big/f${String(i).padStart(3, '0')}`,
      }),
    )
    let heldRelist: Deferred<FilesListResult> | null = null
    let holdNextBigList = false
    const list = vi.fn((bindingId: string, path: string, offset: number, limit: number) => {
      if (path === '/') {
        return Promise.resolve(
          pageOf('C:/', '/', [entry({ name: 'big', path: '/big', kind: 'dir' })], offset, limit),
        )
      }
      if (holdNextBigList) {
        holdNextBigList = false
        heldRelist = deferred<FilesListResult>()
        return heldRelist.promise
      }
      return Promise.resolve(pageOf('C:/big', '/big', big, offset, limit))
    })
    let handler: ((p: FilesChanged) => void) | null = null
    const subscribeFilesChanged = vi.fn((h: (p: FilesChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ list, subscribeFilesChanged }))
    store.rescope(LOCAL_A)
    await settle()
    const dir = nodeRows(store, 'big')
    store.toggle(dir)
    await settle()
    store.showMore(dir)
    await settle()
    expect(dir.children).toHaveLength(2 * FILES_PAGE_SIZE)

    holdNextBigList = true
    handler!({ bindingId: 'b1', path: '/big', rev: 'r-changed' })
    await settle()
    store.showMore(dir)
    await settle()

    // The re-list finds the directory shrunk to one short window.
    const shrunk = big.slice(0, 40)
    heldRelist!.resolve({
      state: 'ok',
      path: '/big',
      canonical: 'C:/big',
      entries: shrunk,
      offset: 0,
      total: shrunk.length,
      hasMore: false,
      rev: 'r-shrunk',
    })
    await settle()

    const bigLists = list.mock.calls.filter(([, p]) => p === '/big')
    expect(bigLists).toHaveLength(3)
    expect(dir.children).toHaveLength(shrunk.length)
    expect(dir.hasMore).toBe(false)
    expect(store.rows().some((r) => r.kind === 'more')).toBe(false)
  })

  it('a capped directory is still not re-listed when it changes (nocx-o97xj)', async () => {
    // D14: a tooLarge directory renders a state row and is deliberately not
    // polled. Widening the refresh window must not turn it back into an
    // enumeration the backend already refused.
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string, offset: number, limit: number) =>
        path === '/'
          ? Promise.resolve(
              pageOf(
                'C:/',
                '/',
                [entry({ name: 'huge', path: '/huge', kind: 'dir' })],
                offset,
                limit,
              ),
            )
          : Promise.resolve({
              state: 'tooLarge',
              limit: 5000,
              observedCount: 5001,
            } as FilesListResult),
      )
    let handler: ((p: FilesChanged) => void) | null = null
    const subscribeFilesChanged = vi.fn((h: (p: FilesChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ list, subscribeFilesChanged }))
    store.rescope(LOCAL_A)
    await settle()
    store.toggle(nodeRows(store, 'huge'))
    await settle()
    expect(nodeRows(store, 'huge').state).toBe('tooLarge')
    expect(list.mock.calls.filter(([, p]) => p === '/huge')).toHaveLength(1)

    handler!({ bindingId: 'b1', path: '/huge', rev: 'r-changed' })
    await settle()

    expect(list.mock.calls.filter(([, p]) => p === '/huge')).toHaveLength(1)
  })

  it('a files.changed whose rev matches the applied rev triggers no re-list', async () => {
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string) =>
        Promise.resolve(
          path === '/'
            ? listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })])
            : listOk('C:/docs', [entry({ name: 'a.md' })], { rev: 'r9' }),
        ),
      )
    let handler: ((p: FilesChanged) => void) | null = null
    const subscribeFilesChanged = vi.fn((h: (p: FilesChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ list, subscribeFilesChanged }))
    store.rescope(LOCAL_A)
    await settle()
    const docs = nodeRows(store, 'docs')
    store.toggle(docs)
    await settle()

    handler!({ bindingId: 'b1', path: '/docs', rev: 'r9' })
    await settle()

    // The notification's rev is what the applied listing already carries:
    // the change is on screen, nothing is re-listed.
    expect(list.mock.calls.filter(([, p]) => p === '/docs')).toHaveLength(1)
  })

  it('a files.changed for another binding is ignored', async () => {
    const list = vi.fn().mockResolvedValue(listOk('C:/', [entry({ name: 'a.txt' })]))
    let handler: ((p: FilesChanged) => void) | null = null
    const subscribeFilesChanged = vi.fn((h: (p: FilesChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ list, subscribeFilesChanged }))
    store.rescope(LOCAL_A)
    await settle()

    handler!({ bindingId: 'some-other-binding', path: '/' })
    await settle()

    // Just the open listing — the foreign notification repainted nothing.
    expect(list).toHaveBeenCalledTimes(1)
  })

  it('a files.changed for a path that is not loaded is ignored', async () => {
    const list = vi.fn().mockResolvedValue(listOk('C:/', [entry({ name: 'a.txt' })]))
    let handler: ((p: FilesChanged) => void) | null = null
    const subscribeFilesChanged = vi.fn((h: (p: FilesChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ list, subscribeFilesChanged }))
    store.rescope(LOCAL_A)
    await settle()

    handler!({ bindingId: 'b1', path: '/not-loaded' })
    await settle()
    expect(list).toHaveBeenCalledTimes(1)
  })

  it('a files.changed during a reveal walk does not truncate the walk (nocx-r3bz)', async () => {
    // The walk is paging a directory whose first page does not hold the
    // target. A files.changed for that directory arrives mid-walk: a
    // refresh issued now would re-list `offset=0, limit=<first-page
    // count>` and, landing after the walk's later pages, replace them —
    // the accumulated rows shrink back to page 1 and the revealed target
    // vanishes. The change must wait for the walk (whose pages are the
    // freshest data for the dir it is walking).
    const rootList = deferred<FilesListResult>()
    const page1 = deferred<FilesListResult>()
    const page2 = deferred<FilesListResult>()
    let bigLists = 0
    const list = vi.fn().mockImplementation((bindingId: string, path: string) => {
      if (path === '/') return rootList.promise
      if (path === '/big') {
        bigLists += 1
        return bigLists === 1 ? page1.promise : page2.promise
      }
      // The revealed target is EXPANDED, so it is listed too — its own
      // listing, which is why bigLists counts only its parent's pages.
      return Promise.resolve(
        listOk('C:/big/target', [
          entry({ name: 'in-target.md', path: '/big/target/in-target.md' }),
        ]),
      )
    })
    let handler: ((p: FilesChanged) => void) | null = null
    const subscribeFilesChanged = vi.fn((h: (p: FilesChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ list, subscribeFilesChanged }))
    store.rescope({ ...LOCAL_A, cwd: '/big/target' })
    await settle()
    rootList.resolve(listOk('C:/', [entry({ name: 'big', path: '/big', kind: 'dir' })]))
    await settle()
    // The walk is now hanging on /big's first page (bigLists === 1).
    expect(bigLists).toBe(1)

    // A change for /big lands while the walk is mid-pagination. The
    // refresh must NOT be issued: it would truncate the walk.
    handler!({ bindingId: 'b1', path: '/big' })
    await settle()
    expect(bigLists).toBe(1)

    // The walk's pages continue and complete; the target is selected and
    // both pages' rows are present (nothing was replaced by a stale
    // refresh response).
    page1.resolve(
      listOk('C:/big', [entry({ name: 'f0001', path: '/big/f0001' })], {
        total: 60,
        hasMore: true,
        path: '/big',
      }),
    )
    await settle()
    expect(bigLists).toBe(2)
    page2.resolve(
      listOk('C:/big', [entry({ name: 'target', path: '/big/target', kind: 'dir' })], {
        offset: 1,
        total: 60,
        hasMore: false,
        path: '/big',
      }),
    )
    await settle()

    expect(store.revealTarget()).toBe('/big/target')
    expect(nodeRows(store, 'f0001')).toBeDefined()
    expect(nodeRows(store, 'target').expanded).toBe(true)
    expect(bigLists).toBe(2)
  })

  it('reports the refresh mode and a degraded reason for a local fallback', async () => {
    const watch = vi.fn().mockResolvedValue({ mode: 'polling', degradedReason: 'no fsnotify' })
    const store = shownStore(makeServices({ watch }))
    store.rescope(LOCAL_A)
    await settle()

    expect(store.watchMode()).toBe('polling')
    expect(store.watchDegradedReason()).toBe('no fsnotify')
    expect(store.watchFailed()).toBeNull()
  })

  it('a rejected files.watch is a sticky failure cleared by the refresh cycle', async () => {
    const watch = vi
      .fn()
      .mockRejectedValueOnce(new Error('not connected'))
      .mockResolvedValue({ mode: 'watching' })
    const store = shownStore(makeServices({ watch }))
    store.rescope(LOCAL_A)
    await settle()
    expect(store.watchFailed()).toContain('not connected')

    store.refresh()
    await settle()
    expect(store.watchFailed()).toBeNull()
    expect(store.watchMode()).toBe('watching')
  })

  it('re-sends the watch set when the connection re-establishes', async () => {
    let connHandler: (() => void) | null = null
    const onConnect = vi.fn((h: () => void) => {
      connHandler = h
      return () => {}
    })
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const store = shownStore(makeServices({ onConnect, watch }))
    store.rescope(LOCAL_A)
    await settle()
    const callsBefore = watch.mock.calls.length

    connHandler!()
    await settle()
    expect(watch.mock.calls.length).toBe(callsBefore + 1)
    expect(watch).toHaveBeenLastCalledWith('b1', ['/'], 'background')
  })

  it('shows only matching refresh-state notifications and clears on recovery', async () => {
    let handler: ((p: FilesRefreshStateChanged) => void) | null = null
    const subscribeFilesRefreshStateChanged = vi.fn((h: (p: FilesRefreshStateChanged) => void) => {
      handler = h
      return () => {}
    })
    const store = shownStore(makeServices({ subscribeFilesRefreshStateChanged }))
    store.rescope(LOCAL_A)
    await settle()

    handler!({ bindingId: 'b1', state: 'delayed' })
    expect(store.refreshState()).toBe('delayed')
    handler!({ bindingId: 'other', state: 'ok' })
    expect(store.refreshState()).toBe('delayed')
    handler!({ bindingId: 'b1', state: 'ok' })
    expect(store.refreshState()).toBe('ok')
  })

  it('dispose unsubscribes from the change stream and the reconnect hook', async () => {
    const unsubChanged = vi.fn()
    const unsubConnect = vi.fn()
    const subscribeFilesChanged = vi.fn(() => unsubChanged)
    const onConnect = vi.fn(() => unsubConnect)
    const store = shownStore(makeServices({ subscribeFilesChanged, onConnect }))
    store.rescope(LOCAL_A)
    await settle()

    store.dispose()
    expect(unsubChanged).toHaveBeenCalledTimes(1)
    expect(unsubConnect).toHaveBeenCalledTimes(1)
  })
  it('searches beyond the first page through a disposable projection', async () => {
    vi.useFakeTimers()
    try {
      const firstPage = Array.from({ length: 50 }, (_, i) =>
        entry({ name: `file-${i}`, path: `/file-${i}` }),
      )
      const hidden = entry({ name: 'needle.txt', path: '/needle.txt' })
      const wide = deferred<FilesListResult>()
      const list = vi
        .fn()
        .mockImplementation((_bindingId: string, _path: string, _offset: number, limit: number) =>
          limit > FILES_PAGE_SIZE
            ? wide.promise
            : Promise.resolve(
                listOk('C:/', firstPage, {
                  total: 51,
                  hasMore: true,
                  rev: 'r51',
                }),
              ),
        )
      const store = shownStore(makeServices({ list }))
      store.rescope(LOCAL_A)
      await settle()

      const beforeRoot = store.root()!
      const before = {
        children: [...beforeRoot.children],
        busy: beforeRoot.busy,
        state: beforeRoot.state,
        tooLargeLimit: beforeRoot.tooLargeLimit,
        observedCount: beforeRoot.observedCount,
        timeout: beforeRoot.timeout,
        error: beforeRoot.error,
        canonical: beforeRoot.canonical,
        rev: beforeRoot.rev,
        total: beforeRoot.total,
        hasMore: beforeRoot.hasMore,
        nextOffset: beforeRoot.nextOffset,
        appliedGeneration: beforeRoot.appliedGeneration,
      }
      store.setFilter('needle')
      await vi.advanceTimersByTimeAsync(200)
      expect(list).toHaveBeenLastCalledWith('b1', '/', 0, 51)
      expect(store.root()?.children).toEqual(before.children)
      expect(store.filterRows().some((row) => row.kind === 'filter-searching')).toBe(true)

      wide.resolve(
        listOk('C:/', [...firstPage, hidden], {
          total: 51,
          hasMore: false,
          rev: 'r51',
        }),
      )
      vi.runAllTicks()
      await Promise.resolve()

      const projected = store
        .filterRows()
        .find((row) => row.kind === 'entry' && row.node.path === '/needle.txt')
      expect(projected?.kind).toBe('entry')
      expect(store.filterSettled()).toBe(true)
      const afterRoot = store.root()!
      expect({
        children: [...afterRoot.children],
        busy: afterRoot.busy,
        state: afterRoot.state,
        tooLargeLimit: afterRoot.tooLargeLimit,
        observedCount: afterRoot.observedCount,
        timeout: afterRoot.timeout,
        error: afterRoot.error,
        canonical: afterRoot.canonical,
        rev: afterRoot.rev,
        total: afterRoot.total,
        hasMore: afterRoot.hasMore,
        nextOffset: afterRoot.nextOffset,
        appliedGeneration: afterRoot.appliedGeneration,
      }).toEqual(before)
      const callsAfterProjection = list.mock.calls.length
      store.setFilter('needle.txt')
      store.setFilter('needle.txtx')
      expect(list.mock.calls.length).toBe(callsAfterProjection)
      expect(store.root()?.children).toHaveLength(50)
    } finally {
      vi.useRealTimers()
    }
  })

  it('drops a projection when the committed directory changes before its response lands', async () => {
    vi.useFakeTimers()
    try {
      const firstPage = Array.from({ length: 50 }, (_, i) =>
        entry({ name: `file-${i}`, path: `/file-${i}` }),
      )
      const wide = deferred<FilesListResult>()
      const refresh = deferred<FilesListResult>()
      let changed!: (params: FilesChanged) => void
      const subscribeFilesChanged = vi.fn((handler: (params: FilesChanged) => void) => {
        changed = handler
        return () => {}
      })
      const list = vi
        .fn()
        .mockImplementation((_bindingId: string, _path: string, _offset: number, limit: number) => {
          if (limit > FILES_PAGE_SIZE) return wide.promise
          if (list.mock.calls.length === 1) {
            return Promise.resolve(
              listOk('C:/', firstPage, {
                total: 51,
                hasMore: true,
                rev: 'r1',
              }),
            )
          }
          return refresh.promise
        })
      const store = shownStore(makeServices({ list, subscribeFilesChanged }))
      store.rescope(LOCAL_A)
      await settle()

      store.setFilter('needle')
      await vi.advanceTimersByTimeAsync(200)
      expect(list).toHaveBeenLastCalledWith('b1', '/', 0, 51)

      changed({ bindingId: 'b1', path: '/', rev: 'r2' })
      vi.runAllTicks()
      await Promise.resolve()
      expect(list).toHaveBeenLastCalledWith('b1', '/', 0, 50, 'background')
      expect(
        store.filterRows().some((row) => row.kind === 'entry' && row.node.name === 'needle.txt'),
      ).toBe(false)

      wide.resolve(
        listOk('C:/', [...firstPage, entry({ name: 'needle.txt', path: '/needle.txt' })], {
          total: 51,
          hasMore: false,
          rev: 'r1',
        }),
      )
      vi.runAllTicks()
      await Promise.resolve()
      expect(
        store.filterRows().some((row) => row.kind === 'entry' && row.node.name === 'needle.txt'),
      ).toBe(false)

      refresh.resolve(
        listOk('C:/', firstPage, {
          total: 50,
          hasMore: false,
          rev: 'r2',
        }),
      )
      await settle()
      expect(store.filterSettled()).toBe(true)
    } finally {
      vi.useRealTimers()
    }
  })

  it('invalidates projections on clear, rescope, and replacement binding', async () => {
    vi.useFakeTimers()
    try {
      const firstPage = Array.from({ length: 50 }, (_, i) =>
        entry({ name: `file-${i}`, path: `/file-${i}` }),
      )
      const projectedEntry = entry({ name: 'needle.txt', path: '/needle.txt' })
      const open = vi
        .fn()
        .mockResolvedValueOnce(OPEN_RESULT)
        .mockResolvedValueOnce({ ...OPEN_RESULT, bindingId: 'b2' })
      const list = vi
        .fn()
        .mockImplementation((bindingId: string, _path: string, _offset: number, limit: number) =>
          limit > FILES_PAGE_SIZE
            ? Promise.resolve(
                listOk('C:/', [...firstPage, projectedEntry], { total: 51, rev: 'r1' }),
              )
            : Promise.resolve(
                listOk(bindingId === 'b2' ? 'D:/' : 'C:/', firstPage, {
                  total: 51,
                  hasMore: true,
                  rev: 'r1',
                }),
              ),
        )
      const store = shownStore(makeServices({ open, list }))
      store.rescope(LOCAL_A)
      await settle()

      store.setFilter('needle')
      await vi.advanceTimersByTimeAsync(200)
      vi.runAllTicks()
      await Promise.resolve()
      expect(
        store.filterRows().some((row) => row.kind === 'entry' && row.node.path === '/needle.txt'),
      ).toBe(true)

      store.setFilter('')
      expect(
        store.filterRows().some((row) => row.kind === 'entry' && row.node.path === '/needle.txt'),
      ).toBe(false)

      store.setFilter('needle')
      await vi.advanceTimersByTimeAsync(200)
      vi.runAllTicks()
      await Promise.resolve()
      store.rescope(null)
      expect(
        store.filterRows().some((row) => row.kind === 'entry' && row.node.path === '/needle.txt'),
      ).toBe(false)

      store.rescope(SSH_B)
      expect(
        store.filterRows().some((row) => row.kind === 'entry' && row.node.path === '/needle.txt'),
      ).toBe(false)
      await settle()
      expect(open).toHaveBeenLastCalledWith('session-b', '/', 'background')
      expect(list).toHaveBeenCalledWith('b2', '/', 0, FILES_PAGE_SIZE, 'background')
    } finally {
      vi.useRealTimers()
    }
  })

  it('settles a filter immediately when no directory needs searching', async () => {
    const store = shownStore(makeServices())
    store.rescope(LOCAL_A)
    await settle()

    store.setFilter('zzz')

    expect(store.filterSettled()).toBe(true)
    expect(store.filterRows()).toEqual([])
  })

  it('serializes filter projections and defers them behind a reveal', async () => {
    vi.useFakeTimers()
    try {
      const firstPage = Array.from({ length: 50 }, (_, i) =>
        entry({ name: `file-${i}`, path: `/file-${i}` }),
      )
      const wideRoot = deferred<FilesListResult>()
      const wideDocs = deferred<FilesListResult>()
      const calls: string[] = []
      const list = vi
        .fn()
        .mockImplementation((_bindingId: string, path: string, _offset: number, limit: number) => {
          if (limit > FILES_PAGE_SIZE) {
            calls.push(path)
            return path === '/' ? wideRoot.promise : wideDocs.promise
          }
          return Promise.resolve(
            path === '/'
              ? listOk('C:/', [...firstPage, entry({ name: 'docs', path: '/docs', kind: 'dir' })], {
                  total: 51,
                  hasMore: true,
                  rev: 'r51',
                })
              : listOk('C:/docs', [], { path: '/docs' }),
          )
        })
      const store = shownStore(makeServices({ list }))
      store.rescope(LOCAL_A)
      vi.runAllTicks()
      await Promise.resolve()
      const rootBeforeFilter = list.mock.calls.length
      store.setFilter('needle')
      await vi.advanceTimersByTimeAsync(200)
      expect(calls).toEqual(['/'])
      expect(list.mock.calls.length).toBe(rootBeforeFilter + 1)
      expect(store.filterSettled()).toBe(false)

      wideRoot.resolve(
        listOk('C:/', [...firstPage, entry({ name: 'docs', path: '/docs', kind: 'dir' })], {
          total: 51,
          hasMore: false,
          rev: 'r51',
        }),
      )
      vi.runAllTicks()
      await Promise.resolve()
      expect(calls).toEqual(['/'])
    } finally {
      vi.useRealTimers()
    }
  })
})

// ── Doing nothing while nobody is looking (ADR-8eej3e66 §9) ────────────────
//
// Stage 1 of the record that removes the refusal surface: with its panel
// collapsed (or never opened) the store must open no binding, list nothing,
// watch nothing and walk no reveal — a tab switch and a `cd` are things the
// panel would follow if somebody were looking, and nothing more.
describe('a Files panel nobody is looking at does no work', () => {
  /** The services as the mocks they are. `unbound-method` refuses reading a
   *  method off the interface to hand to `expect` — the same reason the view
   *  test keeps the opener's mock as a bare reference — so the table is read
   *  through a property-typed view of the same object. */
  const mocks = (services: FilesPanelServices): Record<string, ReturnType<typeof vi.fn>> =>
    services as unknown as Record<string, ReturnType<typeof vi.fn>>

  const noCalls = (services: FilesPanelServices): void => {
    for (const name of [
      'open',
      'stat',
      'list',
      'read',
      'watch',
      'visible',
      'reveal',
      'close',
    ] as const) {
      expect(mocks(services)[name]).not.toHaveBeenCalled()
    }
  }

  it('sends no files.* call for a tab switch or a cwd change', async () => {
    const services = makeServices()
    const store = createFilesTreeStore(services)

    // The sidebar starts collapsed, and the panel is not even the view in
    // front. Three things the panel would follow if it were on screen.
    store.rescope(LOCAL_A)
    await settle()
    store.rescope({ ...LOCAL_A, cwd: '/home/alice' })
    await settle()
    store.rescope(SSH_B)
    await settle()

    noCalls(services)
    expect(store.phase()).toBe('no-origin')
    expect(store.binding()).toBeNull()
    expect(store.revealTarget()).toBeNull()
  })

  it('starts the scope it recorded while hidden, the moment it is shown', async () => {
    const services = makeServices()
    const store = createFilesTreeStore(services)
    store.rescope(SSH_B)
    await settle()
    noCalls(services)

    store.setVisible(true)
    await settle()

    const m = mocks(services)
    expect(m.open).toHaveBeenCalledWith('session-b', '/', 'background')
    expect(m.list).toHaveBeenCalledWith('b1', '/', 0, FILES_PAGE_SIZE, 'background')
    expect(m.watch).toHaveBeenCalledWith('b1', ['/'], 'background')
    // No visibility signal: a binding is only ever minted for a panel that
    // is on screen, and the backend starts a fresh watcher visible. The
    // signal exists to CORRECT a live binding when the panel goes away.
    expect(m.visible).not.toHaveBeenCalled()
    expect(store.phase()).toBe('ready')
  })

  it('names a call that did not start where it happened, and the header refresh asks again', async () => {
    const refusal = NOT_STARTED
    const open = vi.fn().mockRejectedValueOnce(refusal).mockResolvedValue(OPEN_RESULT)
    const list = vi
      .fn()
      .mockResolvedValue(listOk('C:/', [entry({ name: 'a.txt', path: '/a.txt' })]))
    const store = shownStore(makeServices({ open, list }))
    store.rescope(LOCAL_A)
    await settle()

    // Its own state, with the Retry the header carries for a failed open.
    expect(store.phase()).toBe('failed')
    const sentence = store.openError() ?? ''
    // The wire's own words for a call that never started — nothing changed,
    // and the Retry is the same action once more (ADR-8eej3e66 §8).
    expect(sentence).toContain('did not start')
    expect(sentence.toLowerCase()).not.toContain('busy')
    expect(sentence.toLowerCase()).not.toContain('try again in a moment')

    store.refresh()
    await settle()
    expect(open).toHaveBeenCalledTimes(2)
    expect(store.phase()).toBe('ready')
    expect(store.openError()).toBeNull()
  })

  it('S9: a wake with the same open context after a failed files.open starts nothing', async () => {
    // ALX-1019: a quality sample republishes the origin without changing the
    // context files.open is about (session, kind, verified cwd, follow). The
    // failed open's Retry card stays; nothing re-opens it on the person's
    // behalf.
    const open = vi.fn().mockRejectedValueOnce(NOT_STARTED).mockResolvedValue(OPEN_RESULT)
    const store = shownStore(makeServices({ open }))
    store.rescope(LOCAL_A)
    await settle()
    expect(store.phase()).toBe('failed')
    expect(open).toHaveBeenCalledTimes(1)

    store.rescope({ ...LOCAL_A, paneId: 99 })
    await settle()
    store.rescope({ ...LOCAL_A, paneId: 100 })
    await settle()

    expect(open).toHaveBeenCalledTimes(1)
    expect(store.phase()).toBe('failed')
    expect(store.openError()).toContain('did not start')
  })

  it('S9: a live binding is not re-listed or re-revealed by a same-context origin', async () => {
    // The live-binding half of the same rule: the tree stays, the binding
    // stays, and a cwd that has not moved issues no second reveal.
    const list = vi.fn().mockImplementation(revealTreeList())
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const store = shownStore(makeServices({ list, open }))
    store.rescope({ ...LOCAL_A, cwd: '/home/alice' })
    await settle()
    expect(store.revealTarget()).toBe('/home/alice')
    const listsBefore = list.mock.calls.length

    store.rescope({ ...LOCAL_A, cwd: '/home/alice', paneId: 99 })
    await settle()

    expect(open).toHaveBeenCalledTimes(1)
    expect(list.mock.calls.length).toBe(listsBefore)
    expect(store.revealTarget()).toBe('/home/alice')
    expect(store.phase()).toBe('ready')
  })

  it('re-asks a background call that did not start when the panel is shown again', async () => {
    // The watch refused while the panel was on screen; hiding and showing it
    // is the natural trigger that recovers it, without the person having to
    // find the header's Refresh for a failure they caused nothing of.
    const watch = vi.fn().mockRejectedValueOnce(NOT_STARTED).mockResolvedValue({ mode: 'watching' })
    const store = shownStore(makeServices({ watch }))
    store.rescope(LOCAL_A)
    await settle()
    expect(store.watchFailed()).toContain('did not start')

    store.setVisible(false)
    store.setVisible(true)
    await settle()

    expect(watch).toHaveBeenCalledTimes(2)
    expect(store.watchFailed()).toBeNull()
    expect(store.watchMode()).toBe('watching')
  })

  it('a listing that did not start is that directory’s own error and retry, not a panel-wide failure', async () => {
    const refusal = NOT_STARTED
    const list = vi
      .fn()
      .mockImplementation((bindingId: string, path: string) =>
        path === '/'
          ? Promise.resolve(listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })]))
          : Promise.reject(refusal),
      )
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    const docs = nodeRows(store, 'docs')
    store.toggle(docs)
    await settle()
    expect(docs.state).toBe('error')
    expect(docs.error).toContain('did not start')
    expect(store.phase()).toBe('ready')

    list.mockResolvedValue(
      listOk('C:/docs', [entry({ name: 'n.md', path: '/docs/n.md' })], { path: '/docs' }),
    )
    store.retry(docs)
    await settle()
    expect(docs.state).toBe('ok')
    expect(store.rows().some((r) => r.kind === 'entry' && r.node.name === 'n.md')).toBe(true)
  })
})

// ── The opening context: one key, one generation, one answer (ALX-1031) ──
//
// The Files key is (session, kind) — the tree is rooted at `/` and a cwd only
// reveals, so neither the cwd nor the paneId is a transition. The membership
// of a read is its binding; the generation orders answers per node, and
// `refresh()` raises it to do so. A superseded SUCCESSFUL open closes its own
// binding, because the backend registered it.

const closeCallsWith = (close: ReturnType<typeof vi.fn>, bindingId: string): number =>
  close.mock.calls.filter((c) => c[0] === bindingId).length

const FROZEN_A: ActiveOrigin = { ...LOCAL_A, paneId: 7, cwdFollow: false }

describe('the opening context key and the answer it accepts (ALX-1031)', () => {
  it('F1: files.open in flight, then a diff tab of the SAME session — the answer binds, lists and watches, and reveals nothing', async () => {
    const opening = deferred<typeof OPEN_RESULT>()
    const open = vi.fn().mockReturnValueOnce(opening.promise)
    const list = vi
      .fn()
      .mockResolvedValue(listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })]))
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const store = shownStore(makeServices({ open, list, watch }))
    store.rescope(LOCAL_A)
    await settle()
    expect(store.phase()).toBe('opening')

    // A diff tab of the same session answers its source origin: cwdFollow is
    // false and the paneId is another one — the same tree, not a transition.
    store.rescope(FROZEN_A)
    await settle()
    expect(open).toHaveBeenCalledTimes(1)

    opening.resolve(OPEN_RESULT)
    await settle()

    expect(store.phase()).toBe('ready')
    expect(store.binding()?.bindingId).toBe('b1')
    expect(list).toHaveBeenCalledWith('b1', '/', 0, FILES_PAGE_SIZE, 'background')
    expect(store.root()?.children.map((c) => c.name)).toEqual(['docs'])
    expect(watch).toHaveBeenCalled()
    // The frozen origin is "stay exactly as you are": nothing is revealed.
    expect(list).toHaveBeenCalledTimes(1)
    expect(store.revealTarget()).toBeNull()
  })

  it('F2: the same, but files.open fails — the failed phase with its Retry, and no request behind the person’s back', async () => {
    const opening = deferred<typeof OPEN_RESULT>()
    const open = vi.fn().mockReturnValueOnce(opening.promise)
    const store = shownStore(makeServices({ open }))
    store.rescope(LOCAL_A)
    await settle()

    store.rescope(FROZEN_A)
    await settle()

    opening.reject(new Error('files.open: the session went away'))
    await settle()

    expect(store.phase()).toBe('failed')
    expect(store.openError()).toContain('went away')

    // The same context republished — the shell tab again, then the diff tab —
    // is not a retry: the panel's Retry is the retry.
    store.rescope(LOCAL_A)
    await settle()
    store.rescope(FROZEN_A)
    await settle()
    expect(open).toHaveBeenCalledTimes(1)
    expect(store.phase()).toBe('failed')
  })

  it('F3: a nested listing in flight when a diff tab of the same session arrives applies, and settles', async () => {
    const listing = deferred<FilesListResult>()
    const list = vi
      .fn()
      .mockResolvedValueOnce(listOk('C:/', [entry({ name: 'docs', path: '/docs', kind: 'dir' })]))
      .mockReturnValueOnce(listing.promise)
    const store = shownStore(makeServices({ list }))
    store.rescope(LOCAL_A)
    await settle()

    store.toggle(nodeRows(store, 'docs'))
    await settle()
    expect(nodeRows(store, 'docs').busy).toBe(true)

    store.rescope(FROZEN_A)
    await settle()

    listing.resolve(listOk('C:/docs', [entry({ name: 'a.txt', path: '/docs/a.txt' })]))
    await settle()

    expect(nodeRows(store, 'docs').busy).toBe(false)
    expect(nodeRows(store, 'docs').children.map((c) => c.name)).toEqual(['a.txt'])
  })

  it('F4: a superseded successful open closes its binding exactly once and leaves the live session alone', async () => {
    const openingA = deferred<typeof OPEN_RESULT>()
    const open = vi
      .fn()
      .mockReturnValueOnce(openingA.promise)
      .mockResolvedValueOnce({ ...OPEN_RESULT, bindingId: 'bB' })
    const close = vi.fn().mockResolvedValue({})
    const store = shownStore(makeServices({ open, close }))
    store.rescope(LOCAL_A)
    await settle()

    // Another machine while A's open is still in flight.
    store.rescope(SSH_B)
    await settle()
    expect(store.binding()?.bindingId).toBe('bB')
    expect(store.phase()).toBe('ready')

    openingA.resolve({ ...OPEN_RESULT, bindingId: 'bA' })
    await settle()

    expect(closeCallsWith(close, 'bA')).toBe(1)
    expect(store.binding()?.bindingId).toBe('bB')
    expect(store.phase()).toBe('ready')
    expect(store.origin()?.sessionId).toBe('session-b')
  })
})

// ── ALX-1043: a hidden panel still decides a transition ───────────────────
//
// `rescope` decided the transition only in its visible branch; the hidden one
// recorded the new origin and considered nothing. So a `files.open` for the
// old session passed `openCurrent` under the new origin and bound, listed and
// watched a machine that was no longer in front. The one predicate now decides
// both branches, and a different scope while hidden releases the instance
// through `releaseScope` — nothing is opened until the panel is shown again.

describe('ALX-1043: a hidden panel decides the transition too', () => {
  it('F5: an open in flight when the hidden scope changes is released, never listed or watched', async () => {
    const openingA = deferred<typeof OPEN_RESULT>()
    const open = vi
      .fn()
      .mockReturnValueOnce(openingA.promise)
      .mockResolvedValueOnce({ ...OPEN_RESULT, bindingId: 'bB' })
    const close = vi.fn().mockResolvedValue({})
    const list = vi.fn().mockResolvedValue(listOk('C:/', []))
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const store = createFilesTreeStore(makeServices({ open, close, list, watch }))

    store.setVisible(true)
    store.rescope(LOCAL_A)
    await settle()
    expect(store.phase()).toBe('opening')

    // The sidebar goes away while A's open is still in flight, and the tab
    // moves to another machine.
    store.setVisible(false)
    store.rescope(SSH_B)
    await settle()

    openingA.resolve({ ...OPEN_RESULT, bindingId: 'bA' })
    await settle()

    // The superseded answer closes the binding it minted...
    expect(closeCallsWith(close, 'bA')).toBe(1)
    // ...and nothing is listed or watched for the machine we left.
    expect(list).not.toHaveBeenCalled()
    expect(watch).not.toHaveBeenCalled()
    expect(store.phase()).toBe('no-origin')

    store.setVisible(true)
    await settle()
    expect(open.mock.calls.filter((c) => c[0] === 'session-b')).toHaveLength(1)
    expect(list.mock.calls.every((c) => c[0] === 'bB')).toBe(true)
  })

  it('F6: a hidden Ready binding is released when the scope changes, and B starts on show', async () => {
    const open = vi.fn().mockResolvedValue({ ...OPEN_RESULT, bindingId: 'bA' })
    const close = vi.fn().mockResolvedValue({})
    const store = createFilesTreeStore(makeServices({ open, close }))

    store.setVisible(true)
    store.rescope(LOCAL_A)
    await settle()
    expect(store.binding()?.bindingId).toBe('bA')

    store.setVisible(false)
    store.rescope(SSH_B)
    await settle()

    expect(closeCallsWith(close, 'bA')).toBe(1)
    expect(open).toHaveBeenCalledTimes(1)
    expect(store.phase()).toBe('no-origin')

    store.setVisible(true)
    await settle()
    expect(open).toHaveBeenCalledTimes(2)
    expect(open).toHaveBeenLastCalledWith('session-b', '/', 'background')
  })

  it('F7: a hidden panel keeps the binding for a diff tab of the same session', async () => {
    const open = vi.fn().mockResolvedValue({ ...OPEN_RESULT, bindingId: 'bA' })
    const close = vi.fn().mockResolvedValue({})
    const store = createFilesTreeStore(makeServices({ open, close }))

    store.setVisible(true)
    store.rescope(LOCAL_A)
    await settle()
    expect(store.binding()?.bindingId).toBe('bA')

    store.setVisible(false)
    open.mockClear()
    close.mockClear()

    store.rescope(FROZEN_A)
    await settle()

    expect(open).not.toHaveBeenCalled()
    expect(close).not.toHaveBeenCalled()
    expect(store.binding()?.bindingId).toBe('bA')
    expect(store.origin()?.paneId).toBe(7)
    expect(store.phase()).toBe('ready')
  })
})

// ── The far helper's axis gates the whole panel (design §5.10, C25/C26) ────

describe('the far helper axis gates the Files panel', () => {
  /** An SSH tab carrying one helper observation. */
  function tab(helper: Helper, sessionId = 'session-b'): ActiveOrigin {
    return { ...SSH_B, sessionId, connection: { paneId: 'pane-2', helper } }
  }

  /** The store's four call sites, held as bare references: asserting through
   *  the services object is the detachment unbound-method exists to catch. */
  function spyServices() {
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const list = vi.fn().mockResolvedValue(listOk('C:/', []))
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const close = vi.fn().mockResolvedValue({})
    return { services: makeServices({ open, list, watch, close }), open, list, watch, close }
  }

  const SERVING: Helper = { state: 'serving', action: 'none' }
  const RAW: Helper = { state: 'unavailable', reason: 'mode-raw', action: 'host-settings' }
  const PAUSED: Helper = { state: 'paused', reason: 'connection', action: 'none' }
  const LOST: Helper = { state: 'unavailable', reason: 'helper-lost', action: 'refresh' }

  it('holds an SSH tab whose observation has not arrived: no files.* call at all', async () => {
    const { services, open, list, watch } = spyServices()
    const store = shownStore(services)
    store.rescope({ ...SSH_B, connection: null })
    await settle()

    expect(store.axisGate()).toBe('starting')
    expect(open).not.toHaveBeenCalled()
    expect(list).not.toHaveBeenCalled()
    expect(watch).not.toHaveBeenCalled()
    expect(store.binding()).toBeNull()
  })

  it('asks nothing on a raw host, and still says which gate it is in', async () => {
    const { services, open, list } = spyServices()
    const store = shownStore(services)
    store.rescope(tab(RAW))
    await settle()

    expect(store.axisGate()).toBe('blocked')
    expect(open).not.toHaveBeenCalled()
    expect(list).not.toHaveBeenCalled()
    // A retry the person did not press must not reach the host either: the
    // header's refresh is the same call site.
    store.refresh()
    await settle()
    expect(open).not.toHaveBeenCalled()
    expect(list).not.toHaveBeenCalled()
  })

  it('a newer observation of a state that still does not serve asks nothing again', async () => {
    const { services, open, close } = spyServices()
    const store = shownStore(services)
    store.rescope(tab(RAW))
    await settle()
    store.rescope(tab(RAW))
    store.rescope(tab(PAUSED))
    await settle()
    expect(open).not.toHaveBeenCalled()
    expect(close).not.toHaveBeenCalled()
    expect(store.axisGate()).toBe('blocked')
  })

  it('leaves a local tab ungated, whatever the connection says', async () => {
    const { services, open } = spyServices()
    const store = shownStore(services)
    store.rescope(LOCAL_A)
    await settle()
    expect(store.axisGate()).toBeNull()
    expect(open).toHaveBeenCalledTimes(1)
  })

  it('holds the binding but ends the live instance when the axis stops serving, and keeps the tree', async () => {
    const list = vi.fn((_bindingId: string, path: string) =>
      Promise.resolve(
        path === '/'
          ? listOk('/', [entry({ name: 'home', path: '/home', kind: 'dir' })])
          : listOk(path, []),
      ),
    )
    const close = vi.fn().mockResolvedValue({})
    const services = makeServices({ list, close })
    const store = shownStore(services)
    store.rescope(tab(SERVING))
    await settle()
    expect(store.phase()).toBe('ready')
    nodeRows(store, 'home')
    // Open a folder by hand: it is what must survive the pause.
    store.toggle(nodeRows(store, 'home'))
    await settle()
    expect(nodeRows(store, 'home').expanded).toBe(true)

    store.rescope(tab(PAUSED))
    await settle()
    expect(store.axisGate()).toBe('blocked')
    // THE BINDING IS NOT CLOSED (M2). A helperfs binding is pinned to the
    // connection, and the connection outlives a pause, a cut and a helper
    // redial — so closing it here killed every viewer tab of this host for
    // good. What the hold ends is the live instance: in-flight answers are
    // superseded, and nothing is asked while the axis is down.
    expect(store.binding()?.bindingId).toBe('b1')
    expect(close).not.toHaveBeenCalled()
    expect(nodeRows(store, 'home').expanded).toBe(true)
    const asks = list.mock.calls.length
    store.refresh()
    await settle()
    expect(list.mock.calls.length).toBe(asks)
  })

  it('comes back by itself when the axis serves again, re-reads the tree through the held binding, and keeps the open folders', async () => {
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const list = vi.fn((bindingId: string, path: string) =>
      Promise.resolve(
        path === '/'
          ? listOk('/', [
              entry({ name: 'home', path: '/home', kind: 'dir' }),
              entry({ name: 'etc', path: '/etc', kind: 'dir' }),
            ])
          : listOk(path, [entry({ name: 'inside', path: `${path}/inside` })]),
      ),
    )
    const watch = vi.fn().mockResolvedValue({ mode: 'watching' })
    const close = vi.fn().mockResolvedValue({})
    const services = makeServices({ open, list, watch, close })
    const store = shownStore(services)
    store.rescope(tab(SERVING))
    await settle()
    store.toggle(nodeRows(store, 'home'))
    await settle()
    expect(nodeRows(store, 'home').expanded).toBe(true)
    const listsBefore = list.mock.calls.length

    store.rescope(tab(LOST))
    await settle()
    expect(store.axisGate()).toBe('blocked')

    // NOBODY PRESSES ANYTHING: the next serving observation is the event.
    store.rescope(tab(SERVING))
    await settle()

    expect(store.axisGate()).toBeNull()
    // ONE binding, not two: the pause never released it, so re-opening would
    // orphan a handle the host still answers through (M2).
    expect(open).toHaveBeenCalledTimes(1)
    expect(close).not.toHaveBeenCalled()
    expect(store.binding()?.bindingId).toBe('b1')
    // The tree was re-read over that binding…
    expect(list.mock.calls.length).toBeGreaterThan(listsBefore)
    expect(list.mock.calls[list.mock.calls.length - 1]?.[0]).toBe('b1')
    // …and the folder the person opened is still open, with its rows.
    const home = nodeRows(store, 'home')
    expect(home.expanded).toBe(true)
    expect(home.children.map((c) => c.name)).toEqual(['inside'])
    expect(watch).toHaveBeenCalled()
  })

  it('replaces a held binding that cannot answer the resumed root read, carrying the tree over', async () => {
    let opened = 0
    let held = false
    const open = vi.fn(() => Promise.resolve({ ...OPEN_RESULT, bindingId: `b${++opened}` }))
    const list = vi.fn((bindingId: string, path: string) =>
      bindingId === 'b1' && held
        ? Promise.reject(new Error('filesystem: unknown binding "b1"'))
        : Promise.resolve(
            path === '/'
              ? listOk('/', [entry({ name: 'home', path: '/home', kind: 'dir' })])
              : listOk(path, [entry({ name: 'inside', path: `${path}/inside` })]),
          ),
    )
    const services = makeServices({ open, list })
    const store = shownStore(services)
    store.rescope(tab(SERVING))
    await settle()
    store.toggle(nodeRows(store, 'home'))
    await settle()

    store.rescope(tab(PAUSED))
    await settle()
    expect(store.binding()?.bindingId).toBe('b1')

    // The return re-reads through b1, which a newer helper session no longer
    // knows: the store replaces it rather than painting a local failure. The
    // discriminator is a STATE — the resumed tree's root failing its first
    // read — because files.* carries no typed reason for a dead binding and
    // matching the sentence is what the error-text ratchet forbids.
    held = true
    store.rescope(tab(SERVING))
    await settle()

    expect(open).toHaveBeenCalledTimes(2)
    expect(store.binding()?.bindingId).toBe('b2')
    expect(store.root()?.children.some((n) => n.name === 'home')).toBe(true)
    expect(nodeRows(store, 'home').expanded).toBe(true)
  })

  it.each([
    { label: 'reports serving immediately', startsBlocked: false },
    { label: 'starts without a helper observation', startsBlocked: true },
  ])('keeps open folders when a replacement shell $label', async ({ startsBlocked }) => {
    const open = vi.fn((sessionId: string) =>
      Promise.resolve({ ...OPEN_RESULT, bindingId: sessionId }),
    )
    const list = vi.fn((bindingId: string, path: string) =>
      Promise.resolve(
        path === '/'
          ? listOk('/', [entry({ name: 'home', path: '/home', kind: 'dir' })])
          : listOk(path, [entry({ name: bindingId, path: path + '/' + bindingId })]),
      ),
    )
    const close = vi.fn().mockResolvedValue({})
    const store = shownStore(makeServices({ open, list, close }))
    const observed = (helper: Helper, sessionId: string): ActiveOrigin => ({
      ...tab(helper, sessionId),
      connection: { paneId: 'pane-2', connectionId: 'connection-b', helper },
    })

    store.rescope(observed(SERVING, 'original'))
    await settle()
    store.toggle(nodeRows(store, 'home'))
    await settle()
    expect(nodeRows(store, 'home').children.map((child) => child.name)).toEqual(['original'])

    store.rescope(observed(PAUSED, 'original'))
    store.rescope(null)
    if (startsBlocked) {
      store.rescope({ ...observed(PAUSED, 'replacement'), connection: null })
      expect(store.axisGate()).toBe('starting')
      store.rescope(observed(PAUSED, 'replacement'))
      await settle()
      expect(store.axisGate()).toBe('blocked')
    }
    expect(open).toHaveBeenCalledTimes(1)

    store.rescope(observed(SERVING, 'replacement'))
    store.rescope(observed(SERVING, 'replacement'))
    await settle()
    expect(close).toHaveBeenCalledTimes(1)
    expect(open).toHaveBeenCalledTimes(2)
    expect(open).toHaveBeenLastCalledWith('replacement', '/', 'background')
    expect(nodeRows(store, 'home').expanded).toBe(true)
    expect(nodeRows(store, 'home').children.map((child) => child.name)).toEqual(['replacement'])
  })

  describe('a replacement shell while Files is hidden', () => {
    const original: ActiveOrigin = {
      ...tab(SERVING, 'original'),
      connection: { paneId: 'pane-2', connectionId: 'connection-b', helper: SERVING },
    }
    const replacement = { ...original, sessionId: 'replacement' }
    const anotherPane: ActiveOrigin = {
      ...replacement,
      paneId: 3,
      sessionId: 'another-pane',
      connection: { paneId: 'pane-3', connectionId: 'connection-b', helper: SERVING },
    }
    const anotherTab: ActiveOrigin = {
      ...anotherPane,
      sessionId: 'another-tab',
      connection: { paneId: 'pane-3', connectionId: 'connection-c', helper: SERVING },
    }

    it.each([
      {
        label: 'keeps the folders when the same shell re-attaches after an interrupt',
        origins: [original, original],
        expanded: true,
      },
      {
        label: 'keeps the folders after a duplicate observation',
        origins: [replacement, replacement],
        expanded: true,
      },
      {
        label: 'keeps the folders after the first verified cwd',
        origins: [replacement, { ...replacement, cwd: '/', cwdVerified: true }],
        expanded: true,
      },
      {
        label: 'starts fresh in another pane on the same connection',
        origins: [anotherPane, anotherPane],
        expanded: false,
      },
      {
        label: 'starts fresh when a different tab is selected after the replacement',
        origins: [replacement, anotherTab],
        expanded: false,
      },
    ])('$label', async ({ origins: [first, latest], expanded }) => {
      const open = vi.fn((sessionId: string) =>
        Promise.resolve({ ...OPEN_RESULT, bindingId: sessionId }),
      )
      const list = vi.fn((bindingId: string, path: string) =>
        Promise.resolve(
          path === '/'
            ? listOk('/', [entry({ name: 'home', path: '/home', kind: 'dir' })])
            : listOk(path, [entry({ name: bindingId, path: path + '/' + bindingId })]),
        ),
      )
      const store = shownStore(makeServices({ open, list }))
      store.rescope(original)
      await settle()
      store.toggle(nodeRows(store, 'home'))
      await settle()
      expect(nodeRows(store, 'home').children.map((child) => child.name)).toEqual(['original'])
      open.mockClear()
      list.mockClear()

      store.setVisible(false)
      store.rescope(null)
      store.rescope(first)
      store.rescope(latest)
      await settle()
      expect(open).not.toHaveBeenCalled()
      expect(list).not.toHaveBeenCalled()

      store.setVisible(true)
      store.setVisible(true)
      await settle()
      expect(open).toHaveBeenCalledExactlyOnceWith(latest.sessionId, '/', 'background')
      expect(store.origin()).toEqual(latest)
      expect(nodeRows(store, 'home').expanded).toBe(expanded)
      expect(nodeRows(store, 'home').children.map((child) => child.name)).toEqual(
        expanded ? [latest.sessionId] : [],
      )
    })
  })

  it('does not replace the binding when the resumed ROOT answers and a child refuses', async () => {
    // The reopened-binding rule is about the binding, not about every failure:
    // a directory that cannot be read is a fact about that directory, and
    // spending a `files.open` on it would be churn on a healthy connection.
    let refuse = false
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const list = vi.fn((_bindingId: string, path: string) => {
      if (refuse && path === '/home') {
        return Promise.reject(new Error('filesystem: /home: permission denied'))
      }
      return Promise.resolve(
        path === '/'
          ? listOk('/', [entry({ name: 'home', path: '/home', kind: 'dir' })])
          : listOk(path, []),
      )
    })
    const services = makeServices({ open, list })
    const store = shownStore(services)
    store.rescope(tab(SERVING))
    await settle()
    store.toggle(nodeRows(store, 'home'))
    await settle()
    expect(nodeRows(store, 'home').state).toBe('ok')

    refuse = true
    store.rescope(tab(PAUSED))
    await settle()
    store.rescope(tab(SERVING))
    await settle()

    expect(open).toHaveBeenCalledTimes(1)
    expect(store.binding()?.bindingId).toBe('b1')
    // The refusal is the row's own state, where a person reads it.
    expect(nodeRows(store, 'home').state).toBe('error')
  })

  it('asks nothing while hidden across a break, and re-reads the kept folders when it is shown again', async () => {
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const list = vi.fn((_bindingId: string, path: string) =>
      Promise.resolve(
        path === '/'
          ? listOk('/', [entry({ name: 'home', path: '/home', kind: 'dir' })])
          : listOk(path, [entry({ name: 'inside', path: `${path}/inside` })]),
      ),
    )
    const close = vi.fn().mockResolvedValue({})
    const services = makeServices({ open, list, close })
    const store = createFilesTreeStore(services)
    store.setVisible(true)
    store.rescope(tab(SERVING))
    await settle()
    store.toggle(nodeRows(store, 'home'))
    await settle()
    const listsWhileVisible = list.mock.calls.length

    store.setVisible(false)
    store.rescope(tab(PAUSED))
    await settle()
    store.rescope(tab(SERVING))
    await settle()

    // NOTHING ON SCREEN DOES NO WORK: the return is recorded, never paid for.
    expect(list.mock.calls.length).toBe(listsWhileVisible)
    expect(open).toHaveBeenCalledTimes(1)
    expect(close).not.toHaveBeenCalled()

    store.setVisible(true)
    await settle()
    expect(list.mock.calls.length).toBeGreaterThan(listsWhileVisible)
    expect(store.axisGate()).toBeNull()
    expect(nodeRows(store, 'home').expanded).toBe(true)
  })

  // THE RESUME MOVES NO WATCH (ALX-1793 round 2, M-r2). The hold drops the
  // visibility statement it made, because it was made across a break — and
  // `files.watch` over a watcher that already exists moves no visibility, so
  // a resume that only re-read the tree left the host's observer at
  // `visible: false`: its hour-long timer, no poll, and a file arriving on the
  // host invisible until somebody pressed Refresh. The published visible edge
  // is the statement that restarts the poll, and it has to reach the backend
  // on every path that resumes a kept binding.
  /** The last visibility statement the panel published for its one binding. */
  function lastVisible(published: FilesPanelServices['visible']): unknown[] | undefined {
    const calls = vi.mocked(published).mock.calls
    return calls[calls.length - 1]
  }

  /** The served tree every resume test reads back: / → home → inside. */
  function resumeTreeServices() {
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const list = vi.fn((_bindingId: string, path: string) =>
      Promise.resolve(
        path === '/'
          ? listOk('/', [entry({ name: 'home', path: '/home', kind: 'dir' })])
          : listOk(path, [entry({ name: 'inside', path: `${path}/inside` })]),
      ),
    )
    const visible = vi.fn<FilesPanelServices['visible']>().mockResolvedValue({})
    const close = vi.fn().mockResolvedValue({})
    return { services: makeServices({ open, list, visible, close }), open, list, visible, close }
  }

  it('publishes the visible edge when the axis returns behind a hidden panel and the panel is shown again', async () => {
    // P1: the break AND the return both happen while nobody is looking, so
    // the debt is recorded and paid on show.
    const { services, open, list, visible, close } = resumeTreeServices()
    const store = createFilesTreeStore(services)
    store.setVisible(true)
    store.rescope(tab(SERVING))
    await settle()
    store.toggle(nodeRows(store, 'home'))
    await settle()
    expect(store.binding()?.bindingId).toBe('b1')

    store.setVisible(false)
    await settle()
    expect(lastVisible(visible)).toEqual(['b1', false, 'background'])

    // NOTHING ON SCREEN DOES NO WORK: no files.* call and no statement either.
    const asks = list.mock.calls.length
    store.rescope(tab(PAUSED))
    await settle()
    store.rescope(tab(SERVING))
    await settle()
    expect(open).toHaveBeenCalledTimes(1)
    expect(close).not.toHaveBeenCalled()
    expect(list.mock.calls.length).toBe(asks)
    expect(lastVisible(visible)).toEqual(['b1', false, 'background'])

    // Looked at again: the kept tree is re-read over the kept binding…
    store.setVisible(true)
    await settle()
    expect(list.mock.calls.length).toBeGreaterThan(asks)
    expect(nodeRows(store, 'home').expanded).toBe(true)
    // …and the host is told to run its poll again, or the tree on screen is a
    // photograph of the moment the connection broke.
    expect(lastVisible(visible)).toEqual(['b1', true, 'background'])
  })

  it('publishes the visible edge when the panel was hidden during the pause and returns to serving behind it', async () => {
    // P2: the hide happens WHILE the axis is down, so the backend holds the
    // hide; the serving observation then arrives behind the hidden panel.
    const { services, open, list, visible, close } = resumeTreeServices()
    const store = createFilesTreeStore(services)
    store.setVisible(true)
    store.rescope(tab(SERVING))
    await settle()
    store.toggle(nodeRows(store, 'home'))
    await settle()

    store.rescope(tab(PAUSED))
    await settle()
    store.setVisible(false)
    await settle()
    expect(lastVisible(visible)).toEqual(['b1', false, 'background'])

    const asks = list.mock.calls.length
    store.rescope(tab(SERVING))
    await settle()
    expect(list.mock.calls.length).toBe(asks)
    expect(open).toHaveBeenCalledTimes(1)
    expect(close).not.toHaveBeenCalled()

    store.setVisible(true)
    await settle()
    expect(list.mock.calls.length).toBeGreaterThan(asks)
    expect(nodeRows(store, 'home').expanded).toBe(true)
    expect(lastVisible(visible)).toEqual(['b1', true, 'background'])
  })

  it('publishes the visible edge when the return arrives with the card on screen', async () => {
    // P3: the panel is shown while the axis is still down — the card is the
    // whole answer there and nothing is asked — so the return takes the
    // VISIBLE branch of rescope, not the hidden one.
    const { services, list, visible } = resumeTreeServices()
    const store = createFilesTreeStore(services)
    store.setVisible(true)
    store.rescope(tab(SERVING))
    await settle()
    store.toggle(nodeRows(store, 'home'))
    await settle()

    store.setVisible(false)
    await settle()
    expect(lastVisible(visible)).toEqual(['b1', false, 'background'])

    store.rescope(tab(PAUSED))
    await settle()
    expect(store.axisGate()).toBe('blocked')

    // Shown while the axis is down: the card, and no statement — the backend
    // is told the panel is on screen only when there is something to poll.
    const asks = list.mock.calls.length
    store.setVisible(true)
    await settle()
    expect(list.mock.calls.length).toBe(asks)
    expect(lastVisible(visible)).toEqual(['b1', false, 'background'])

    store.rescope(tab(SERVING))
    await settle()
    expect(list.mock.calls.length).toBeGreaterThan(asks)
    expect(nodeRows(store, 'home').expanded).toBe(true)
    expect(lastVisible(visible)).toEqual(['b1', true, 'background'])
  })

  it('a frozen origin of the same session keeps the serving axis, the binding and the tree', async () => {
    // B1: activating the viewer of an SSH file answers with the tab's frozen
    // origin (`cwdFollow: false`, no connection). Read at face value that is
    // `starting`, and the hold it triggered closed the binding the viewer was
    // reading through — a file that died on a host that was answering.
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const list = vi.fn((_bindingId: string, path: string) =>
      Promise.resolve(
        path === '/'
          ? listOk('/', [entry({ name: 'home', path: '/home', kind: 'dir' })])
          : listOk(path, []),
      ),
    )
    const close = vi.fn().mockResolvedValue({})
    const services = makeServices({ open, list, close })
    const store = shownStore(services)
    store.rescope(tab(SERVING))
    await settle()
    store.toggle(nodeRows(store, 'home'))
    await settle()
    expect(store.binding()?.bindingId).toBe('b1')

    const frozen = { ...tab(SERVING), paneId: 42, cwdFollow: false }
    delete (frozen as { connection?: unknown }).connection
    store.rescope(frozen)
    await settle()

    expect(store.axisGate()).toBeNull()
    expect(store.binding()?.bindingId).toBe('b1')
    expect(close).not.toHaveBeenCalled()
    expect(nodeRows(store, 'home').expanded).toBe(true)

    // …and going back to the terminal tab it was opened from keeps it too.
    store.rescope(tab(SERVING))
    await settle()
    expect(store.binding()?.bindingId).toBe('b1')
    expect(close).not.toHaveBeenCalled()
  })

  it('a pause seen while a frozen origin is in front still blocks the panel', async () => {
    // The frozen origin carries the LIVE connection, so a break during the
    // read reaches the panel — the viewer must not pin the axis at `serving`.
    const open = vi.fn().mockResolvedValue(OPEN_RESULT)
    const list = vi.fn().mockResolvedValue(listOk('/', []))
    const close = vi.fn().mockResolvedValue({})
    const services = makeServices({ open, list, close })
    const store = shownStore(services)
    store.rescope(tab(SERVING))
    await settle()

    store.rescope({ ...tab(PAUSED), paneId: 42, cwdFollow: false })
    await settle()
    expect(store.axisGate()).toBe('blocked')
    expect(store.binding()?.bindingId).toBe('b1')
  })

  it('a tab that stops serving while the panel is hidden asks nothing at all', async () => {
    // The gate is true of a hidden panel too, but the hold costs no RPC: the
    // binding is kept and the tree waits, because nothing on screen does no
    // work (ADR-8eej3e66 §9).
    const { services, open, close, list } = spyServices()
    const store = createFilesTreeStore(services)
    store.setVisible(true)
    store.rescope(tab(SERVING))
    await settle()
    expect(open).toHaveBeenCalledTimes(1)
    const asks = list.mock.calls.length

    store.setVisible(false)
    store.rescope(tab(PAUSED))
    await settle()
    expect(store.axisGate()).toBe('blocked')
    expect(store.binding()?.bindingId).toBe('b1')
    expect(close).not.toHaveBeenCalled()
    expect(list.mock.calls.length).toBe(asks)

    // Looking at it again asks nothing while the axis is down.
    store.setVisible(true)
    await settle()
    expect(open).toHaveBeenCalledTimes(1)
    expect(list.mock.calls.length).toBe(asks)
  })

  it('a files.open still in flight when the axis stops serving cannot revive the binding', async () => {
    const pending = deferred<typeof OPEN_RESULT>()
    const open = vi.fn().mockReturnValue(pending.promise)
    const list = vi.fn().mockResolvedValue(listOk('C:/', []))
    const close = vi.fn().mockResolvedValue({})
    const services = makeServices({ open, list, close })
    const store = shownStore(services)
    store.rescope(tab(SERVING))
    await settle()
    expect(store.phase()).toBe('opening')

    store.rescope(tab(LOST))
    await settle()
    expect(store.axisGate()).toBe('blocked')

    // The answer lands only now, after the axis stopped serving.
    pending.resolve({ ...OPEN_RESULT, bindingId: 'late' })
    await settle()

    expect(store.binding()).toBeNull()
    expect(list).not.toHaveBeenCalled()
    // The binding the backend minted is released, never leaked (ALX-1031).
    expect(close).toHaveBeenCalledWith('late', 'background')
  })

  it('a different blocked tab resets the tree instead of showing another machine’s rows', async () => {
    const services = makeServices({
      list: vi
        .fn()
        .mockResolvedValue(listOk('/', [entry({ name: 'home', path: '/home', kind: 'dir' })])),
    })
    const store = shownStore(services)
    store.rescope(tab(SERVING))
    await settle()
    nodeRows(store, 'home')

    store.rescope(tab(RAW, 'session-other'))
    await settle()
    expect(store.axisGate()).toBe('blocked')
    expect(store.root()).toBeNull()
    expect(store.rows()).toEqual([])
  })
})
