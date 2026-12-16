// Reading a pane's past back (nocx-m3fqk, design §5 and §6).
//
// Two reads, and the split is ADR-0019 §6's: the page carries what a block is
// (command, directory, outcome) and never its bytes, and the body of each
// block is fetched one at a time by the thing that is about to draw it. A
// restore that hauled every body in the page would read a megabyte to paint
// fifty headers.
//
// WHAT THIS DOES NOT DO: decide anything. The order is the ledger's — seq
// DESC, the one total order — and this reverses the page for drawing because
// a person reads their past downwards. Nothing here filters, ranks or
// merges.
import type { WSClient } from './ipc'
import { RpcError } from './dispatcher'
import { RowReadQueue, RowReadShortError, rowReadRetryAfter } from './scrollback/row-read-queue'
import type { LedgerQuery } from './generated/ledger.query'
import type { UnreconciledCause } from './unreconciled-notice'
import type { LedgerArtifact } from './generated/ledger.artifact'
import type { Caused, LedgerGet } from './generated/ledger.get'
import {
  describeStoredBlockRows,
  parseStoredBlockRows,
  storedRowRanges,
  type StoredBlockRows,
  type StoredBlocksRange,
} from './scrollback/block-rows'

/** How many blocks a pane comes back with.
 *
 *  Fifty rather than everything: eight panes at fifty is four hundred blocks
 *  of DOM, and the scrollback a person actually scrolls through is the recent
 *  end of it. Older commands are not lost — they are in recall, which is
 *  where a question about last week belongs. */
const RESTORE_BLOCK_LIMIT = 50

/** The page a lazy reader asks for: enough rows to fill a tall pane and the
 *  screen or two above it, and far below the per-command cap. */
export const BLOCK_ROWS_PAGE = 200

/** Above this many stored rows a block is fetched a page at a time. A block
 *  at or below it is one small response — cheaper to read whole than to ask
 *  again on the first scroll — and the e2e transcript's hundred-row commands
 *  stay exactly as they were. */
export const LAZY_BLOCK_ROWS = 400

/** The coordinates a rows artifact's payload carries with ledger.get, which
 *  are what a block reserves its height from before any page arrives. The
 *  closed form has rowCount and firstRow written at close; an open one has
 *  its cursor and reservation, from which the span is derived. */
function storedRowsCoordinates(payload: unknown): StoredBlocksRange | null {
  if (typeof payload !== 'object' || payload === null) return null
  const raw = payload as Record<string, unknown>
  const nonNegative = (value: unknown): number | null =>
    typeof value === 'number' && Number.isInteger(value) && value >= 0 ? value : null
  const first = nonNegative(raw.firstRow) ?? 0
  const carried = storedRowRanges(raw.retainedRanges)
  const rowCount = nonNegative(raw.rowCount)
  if (carried !== undefined && carried.length > 0) {
    return {
      firstRow: carried[0].from,
      lastRow: carried[carried.length - 1].to - 1,
      endRow: Math.max(nonNegative(raw.endRow) ?? 0, carried[carried.length - 1].to),
      rowCount: carried.reduce((total, rr) => total + (rr.to - rr.from), 0),
      retainedRanges: carried,
      rangeStart: null,
      rangeCount: 0,
      hasMoreBefore: false,
      hasMoreAfter: false,
    }
  }
  if (rowCount !== null) {
    const ranges = rowCount > 0 ? [{ from: first, to: first + rowCount }] : []
    return {
      firstRow: first,
      lastRow: first + Math.max(0, rowCount - 1),
      endRow: first + rowCount,
      rowCount,
      retainedRanges: ranges,
      rangeStart: null,
      rangeCount: 0,
      hasMoreBefore: false,
      hasMoreAfter: false,
    }
  }
  const next = nonNegative(raw.nextRow)
  if (next === null) return null
  const lost = nonNegative(raw.lostRows) ?? 0
  const count = Math.max(0, next - first - lost)
  if (count === 0) return null
  return {
    firstRow: first,
    lastRow: first + count - 1,
    endRow: next,
    rowCount: count,
    retainedRanges: [{ from: first, to: first + count }],
    rangeStart: null,
    rangeCount: 0,
    hasMoreBefore: false,
    hasMoreAfter: false,
  }
}

/** The current durable geometry of one entry's rows artifact, without a
 *  body. A reconnect compares this with what is loaded; small blocks included
 *  (ADR-y45sp41c). Null means the entry keeps no rows artifact at all. */
export interface BlockRowsMetadata {
  readonly artifactId: string
  readonly version: string
  readonly geometry: StoredBlocksRange | null
  /** The artifact's own ledger.get metadata, so a refresh that already read
   *  the geometry can fetch its page without a second lookup. */
  readonly artifact: LedgerGet['artifacts'][number]
}

export async function blockRowsMetadataForEntry(
  client: WSClient,
  entryId: string,
): Promise<BlockRowsMetadata | null> {
  let entry: LedgerGet
  try {
    entry = await client.call<LedgerGet>('ledger.get', { id: entryId })
  } catch (err) {
    if (storeKeepsNothing(err)) return null
    throw err
  }
  const metadata = entry.artifacts.find((a) => a.mediaType === 'application/x-nocx-rows')
  if (!metadata) return null
  return {
    artifactId: metadata.id,
    version: metadata.id,
    geometry: storedRowsCoordinates(metadata.payload),
    artifact: metadata,
  }
}

/** The page coordinates a ledger.artifact result carries. A body that is not
 *  stored rows answers none, and is parsed without them. */
function rangeOfArtifact(artifact: LedgerArtifact): StoredBlocksRange | undefined {
  if (artifact.firstRow === null || artifact.lastRow === null || artifact.rowCount === 0) {
    return undefined
  }
  return {
    firstRow: artifact.firstRow,
    lastRow: artifact.lastRow,
    endRow: artifact.endRow ?? artifact.lastRow + 1,
    rowCount: artifact.rowCount,
    retainedRanges: (artifact.retainedRanges ?? []).map((rr) => ({ from: rr.from, to: rr.to })),
    rangeStart: artifact.rangeStart,
    rangeCount: artifact.rangeCount,
    hasMoreBefore: artifact.hasMoreBefore,
    hasMoreAfter: artifact.hasMoreAfter,
  }
}

/** One block to draw, as the store knows it. The body is fetched separately;
 *  `null` means there is none to show, which is a hole and not silence. */
export interface RestorableBlock {
  entryId: string
  command: string
  cwd: string
  /** The host the command ran on, '' for the local machine. A block keeps
   *  saying where it ran even when the pane is local again — which is what
   *  makes an inline ssh honest without any code of its own (design §7). */
  host: string
  status: 'success' | 'failure' | 'cancelled' | 'entered' | 'unknown' | 'unreconciled'
  /** WHY nobody could say whether this block's session still exists, or null
   *  when the question was settled (nocx-k6p18.5). Carried in the wire's own
   *  closed vocabulary — the sentence is chosen in unreconciled-notice.ts,
   *  once, so a backend rewording never changes what a person reads. */
  unreconciled: UnreconciledCause | null
  startedAt: number | null
  /** How long it took, or NULL for a time the store never recorded — which
   *  is not the same fact as zero and must not draw the same chip. A turn
   *  whose run predates the close that measures it carries null forever,
   *  and the header answers that with no duration chip at all (nocx-hoeq3).
   *  Coercing it to 0 here is what made a restored turn claim '0ms'. */
  durationMs: number | null
  exitCode: number | null
  /** WHO submitted it, in the block's display vocabulary — mapped from the
   *  entry's OWN source column (entries.source: 'user'|'assistant'), never
   *  guessed from the kind. A command the assistant ran is kind='shell'
   *  with source='assistant', and the badge must say the second half;
   *  deriving it from kind again would repaint the defect this split
   *  exists to remove (nocx-dc2fr). It is what paints the agent badge on a
   *  restored block, and dropping it is why a restored tab used to forget
   *  that the assistant had run the command (nocx-4em1z). */
  author: 'shell' | 'agent'
}

/** The block's display author, from the ledger's source vocabulary. The
 *  badge's language is the InputTarget's ('shell' is the human, 'agent' is
 *  the assistant's lane); the LEDGER's is entries.source. One mapping, at
 *  the restore boundary — the two are never conflated anywhere else. */
function authorFromSource(source: 'user' | 'assistant'): 'shell' | 'agent' {
  return source === 'assistant' ? 'agent' : 'shell'
}

/** The ledger's status vocabulary, narrowed to what a frozen block draws.
 *  A restored entry that never closed is `unknown`, which is exactly what an
 *  abandoned attempt renders as — the block says "this did not finish", and
 *  it did not.
 *
 *  UNLESS NOBODY COULD BE ASKED. Since nocx-k6p18.5 a session can outlive the
 *  coordinator that opened it, so a row still open at restore is no longer
 *  proof that it was abandoned: its host may not have been reachable since the
 *  app restarted. `unreconciled` outranks the status column for exactly that
 *  row, because the column says what was last WRITTEN and the mark says
 *  whether anybody has been able to check it since. Rendering it as `unknown`
 *  would tell a person a running build had finished, which is the lie this
 *  whole change exists to remove — and rendering it as running would be the
 *  same lie from the other end. */
function frozenStatus(
  status: string,
  unreconciled: UnreconciledCause | null,
  terminationReason: string | null,
): RestorableBlock['status'] {
  if (unreconciled !== null) return 'unreconciled'
  switch (status) {
    case 'success':
      return 'success'
    case 'failure':
      // A failure the PERSON caused is a stop, and a live block draws it as
      // `cancelled` — status alone cannot say so, since a stopped command and
      // a program that failed on its own are both `failure`. The latest
      // execution's own reason is the store's word for it (nocx-zas0d).
      return terminationReason === 'user-killed' ? 'cancelled' : 'failure'
    case 'interrupted':
      return 'unknown'
    default:
      return 'unknown'
  }
}

/**
 * The blocks this pane had, oldest first — the order they are drawn in.
 *
 * THROWS when the store could not be asked, and that is the whole point of
 * not catching here. "This pane had no blocks" and "nobody could tell me"
 * are different answers, and the caller has to act differently on them: the
 * first is final, the second must be tried again when the socket is back
 * (AD-9 — a reconnect is ordinary, and a pane that restored during one would
 * otherwise show an empty past for the rest of the session).
 */
// An ACTION is not a block and never becomes one: the ledger's own words are
// "a third kind and can never be an author: an action has no block and no
// command line" (command-ledger.ts). A tool call is drawn as a line inside
// the turn's flow (nocx-shxv0), so restoring one as a top-level block would
// be a second owner of the same fact.
export async function blocksForPane(client: WSClient, paneId: string): Promise<RestorableBlock[]> {
  const page = await client.call<LedgerQuery>('ledger.query', {
    scope: 'everywhere',
    paneId,
    limit: RESTORE_BLOCK_LIMIT,
  })
  return page.entries
    .filter((e) => e.kind !== 'action')
    .map((e) => ({
      entryId: e.id,
      command: e.intent,
      cwd: e.cwd,
      host: e.host ?? '',
      status: frozenStatus(e.status, e.unreconciled ?? null, e.terminationReason ?? null),
      unreconciled: e.unreconciled ?? null,
      startedAt: e.startedAt ?? null,
      durationMs: e.durationMs,
      exitCode: e.exitCode,
      author: authorFromSource(e.source),
    }))
    .reverse()
}

type ArtifactMetadata = LedgerGet['artifacts'][number]

/** The shared metadata/body read. The caller chooses the relevant artifact
 * and how its surface presents a failed read. */
async function readArtifact(
  client: WSClient,
  entryId: string,
  select: (artifacts: ArtifactMetadata[]) => ArtifactMetadata | undefined,
): Promise<{ metadata: ArtifactMetadata; artifact: LedgerArtifact | null } | null> {
  const entry = await client.call<LedgerGet>('ledger.get', { id: entryId })
  const metadata = select(entry.artifacts)
  if (!metadata) return null
  const payload = metadata.payload
  if (
    payload &&
    'evicted' in payload &&
    typeof payload.evicted === 'object' &&
    payload.evicted !== null
  )
    return { metadata, artifact: null }
  const artifact = await client.call<LedgerArtifact>('ledger.artifact', { id: metadata.id })
  return { metadata, artifact }
}

async function artifactBody(
  client: WSClient,
  entryId: string,
  mediaType: string,
): Promise<string | null> {
  try {
    const result = await readArtifact(client, entryId, (artifacts) =>
      artifacts.find((artifact) => artifact.mediaType === mediaType),
    )
    return result?.artifact?.body ?? null
  } catch {
    return null
  }
}

/**
 * What one read of a block's stored rows found (nocx-2v80t.3.27).
 *
 * THREE ANSWERS, NOT TWO, and this is the one read that may not collapse
 * them the way `readArtifact` does. `absent` is the store saying it keeps
 * no rows for this block — the keep decision refused it, or the entry has
 * none — which is a block with nothing to paint. `unreadable` is rows that
 * exist, or may, and did not reach the renderer: the store could not be
 * asked, the artifact read failed, or what came back does not parse. A
 * block that could not be read says so, and an agent run whose output could
 * not be read reports an error; drawing either as an empty body is what
 * made a command that printed output indistinguishable from one that
 * printed nothing, with the cause lost. `reason` is for the log and the
 * run's error, never parsed.
 */
export type BlockRowsRead =
  | { readonly kind: 'rows'; readonly rows: StoredBlockRows }
  | { readonly kind: 'absent' }
  | { readonly kind: 'unreadable'; readonly reason: string }

function reasonOf(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/** The two refusals of `ledger.get` that are the store ANSWERING, not
 *  failing to: -32602 is "no ledger entry carries id" — the backend reports
 *  an id no row carries as invalid params, by its own comment never as an
 *  empty success — which is what History off, or a dropped record, leaves
 *  behind; -32601 is a backend with no content store wired at all. Both mean
 *  nothing is kept for this block. Every other failure (a socket that
 *  closed, a server fault) is a read that did not happen. */
function storeKeepsNothing(err: unknown): boolean {
  return err instanceof RpcError && (err.code === -32602 || err.code === -32601)
}

/** Verify a durable entry by the backend's attempt ID. */
export async function ledgerEntryExists(client: WSClient, entryId: string): Promise<boolean> {
  try {
    await client.call<LedgerGet>('ledger.get', { id: entryId })
    return true
  } catch (err) {
    if (storeKeepsNothing(err)) return false
    throw err
  }
}

// A block's rows can be requested by several simultaneous restoration and
// notification paths, and a reconnect asks every mounted block at once. They
// are the same read of the same stored artifact, so one priority queue per
// client owns them: it shares a read between callers of one key, keeps at
// most two in flight, and on the server's internal retry answer waits the
// stated time and then sends the most urgent request it holds (ADR-y45sp41c).
const blockRowQueues = new WeakMap<WSClient, RowReadQueue<BlockRowsRead>>()

function blockRowQueueFor(client: WSClient): RowReadQueue<BlockRowsRead> {
  let queue = blockRowQueues.get(client)
  if (!queue) {
    queue = new RowReadQueue<BlockRowsRead>()
    blockRowQueues.set(client, queue)
  }
  return queue
}

export interface BlockRowsWindow {
  readonly fromRow?: number
  readonly rowLimit?: number
}

function blockRowsKey(entryId: string, window?: BlockRowsWindow): string {
  return window?.fromRow === undefined && window?.rowLimit === undefined
    ? entryId
    : `${entryId}@${window?.fromRow ?? ''}:${window?.rowLimit ?? ''}`
}

export function blockRowsForEntry(
  client: WSClient,
  entryId: string,
  window?: BlockRowsWindow,
  priority: () => number = () => 0,
): Promise<BlockRowsRead> {
  // A page and a whole body are different reads, so they must not coalesce:
  // sharing one promise would hand a page to a caller that asked for the
  // block. The key carries the page when there is one.
  return blockRowQueueFor(client).submit(blockRowsKey(entryId, window), priority, () =>
    readBlockRowsForEntry(client, entryId, window),
  )
}

/** A refresh whose geometry is already in hand. It goes through the SAME
 *  priority queue as a page, so a `-32014` refusal waits and retries instead
 *  of rejecting a refresh and leaving the new rows absent (ADR-8rt54tx2). */
export function blockRowsForEntryWithMetadata(
  client: WSClient,
  entryId: string,
  metadata: BlockRowsMetadata,
  window?: BlockRowsWindow,
  priority: () => number = () => 0,
): Promise<BlockRowsRead> {
  return blockRowQueueFor(client).submit(blockRowsKey(entryId, window), priority, () =>
    readBlockRowsWithMetadata(client, metadata, window),
  )
}

async function readBlockRowsForEntry(
  client: WSClient,
  entryId: string,
  window?: BlockRowsWindow,
): Promise<BlockRowsRead> {
  try {
    let entry: LedgerGet
    try {
      entry = await client.call<LedgerGet>('ledger.get', { id: entryId })
    } catch (err) {
      if (storeKeepsNothing(err)) return { kind: 'absent' }
      throw err
    }
    const metadata = entry.artifacts.find((a) => a.mediaType === 'application/x-nocx-rows')
    if (!metadata) return { kind: 'absent' }
    return await readRowsFromMetadata(client, metadata, window)
  } catch (err) {
    if (rowReadRetryAfter(err) !== null) throw err
    return { kind: 'unreadable', reason: `the stored rows could not be read: ${reasonOf(err)}` }
  }
}

/** The page half of a stored-rows read, from an artifact metadata object a
 *  caller already holds. A reconnect's geometry read uses this so a fresh
 *  window costs one ledger.get, not two (ADR-8rt54tx2). */
async function readBlockRowsWithMetadata(
  client: WSClient,
  metadata: BlockRowsMetadata,
  window?: BlockRowsWindow,
): Promise<BlockRowsRead> {
  try {
    return await readRowsFromMetadata(client, metadata.artifact, window)
  } catch (err) {
    if (rowReadRetryAfter(err) !== null) throw err
    return { kind: 'unreadable', reason: `the stored rows could not be read: ${reasonOf(err)}` }
  }
}

async function readRowsFromMetadata(
  client: WSClient,
  metadata: LedgerGet['artifacts'][number],
  window?: BlockRowsWindow,
): Promise<BlockRowsRead> {
  const params: Record<string, unknown> = { id: metadata.id }
  if (window?.fromRow !== undefined) params.fromRow = window.fromRow
  if (window?.rowLimit !== undefined) params.rowLimit = window.rowLimit
  const read = await client.call<LedgerArtifact>('ledger.artifact', params)
  const range = rangeOfArtifact(read)
  const parsed = parseStoredBlockRows(read.body, metadata, metadata.id, range)
  // A SHORT PAGE IS NOT DONE. The server selects whole lines and can come
  // back short when the artifact is open or a page is still being written;
  // the queue waits and asks again rather than painting the hole as a loss
  // (ADR-y45sp41c). A page that reached the retained end is complete.
  if (window?.rowLimit !== undefined && window.fromRow !== undefined && range !== undefined) {
    const available = range.retainedRanges.reduce(
      (total, rr) => total + Math.max(0, rr.to - Math.max(rr.from, window.fromRow!)),
      0,
    )
    const expected = Math.min(window.rowLimit, available)
    if (read.rangeCount < expected && read.hasMoreAfter) {
      throw new RowReadShortError(
        `stored rows page ${window.fromRow}+${window.rowLimit} returned ${read.rangeCount}`,
      )
    }
  }
  return { kind: 'rows', rows: parsed }
}

/**
 * The body one block printed, or null when there is none to show.
 *
 * The SGR body is what a block DRAWS. The derived text/plain artifact beside
 * it is for search and copy, and drawing that one would silently throw the
 * colour away.
 *
 * Null is rendered as "the output is not here", never as an empty block that
 * reads as a command which printed nothing.
 */
export type ToolResult =
  | { kind: 'unavailable'; truncated: ArtifactMetadata['truncated'] }
  | { kind: 'unreadable' }
  | { kind: 'text'; body: string; truncated: ArtifactMetadata['truncated'] }

const toolReads = new WeakMap<WSClient, Map<string, Promise<ToolResult>>>()

/** A TOOL body is a retained capture. Share simultaneous reads and let a
 * later open ask the ledger again, since settlement and retention can change
 * what is available. */
export function toolResultForEntry(client: WSClient, actionEntryId: string): Promise<ToolResult> {
  let reads = toolReads.get(client)
  if (!reads) {
    reads = new Map()
    toolReads.set(client, reads)
  }
  const current = reads.get(actionEntryId)
  if (current) return current
  const read = readArtifact(client, actionEntryId, (artifacts) =>
    artifacts
      .slice()
      .reverse()
      .find(
        (artifact) =>
          artifact.mediaType === 'text/plain' && artifact.captureMethod === 'raw-output',
      ),
  ).then(
    (result): ToolResult => {
      if (!result?.artifact) {
        return { kind: 'unavailable', truncated: result?.metadata.truncated ?? null }
      }
      const { metadata, artifact } = result
      if (
        artifact.id !== metadata.id ||
        artifact.mediaType !== metadata.mediaType ||
        (metadata.byteLen > 0 && artifact.body === '' && !artifact.truncated)
      ) {
        return { kind: 'unreadable' }
      }
      return {
        kind: 'text',
        body: artifact.body,
        truncated: artifact.truncated ?? metadata.truncated,
      }
    },
    (): ToolResult => ({ kind: 'unreadable' }),
  )
  const inflight = read.finally(() => reads.delete(actionEntryId))
  reads.set(actionEntryId, inflight)
  return inflight
}

export async function bodyForBlock(client: WSClient, entryId: string): Promise<string | null> {
  return artifactBody(client, entryId, 'application/vt')
}

/**
 * The prose ONE `text` child recorded, or null when it is no longer stored.
 *
 * This is the artifact OpenProse wrote for one run of prose, so it is what the
 * model actually said — not a rendering of it. Reading the record rather than
 * the DOM is nocx-v13pd: the flow consumes the markdown markers it paints, so
 * the DOM is no longer the answer, and text scraped from it would quietly
 * differ from what was stored.
 *
 * A `text` CHILD is the whole domain of this: since ADR-0040 a turn owns no
 * prose artifact, so calling it with a turn's id asks the wrong entry — see
 * answerTextForTurn, which is what a whole answer is assembled by.
 *
 * Null is a refusal the caller must SAY. Falling back to the painted text
 * would be the defect this exists to close, silently.
 */
export async function answerTextForEntry(
  client: WSClient,
  entryId: string,
): Promise<string | null> {
  return artifactBody(client, entryId, 'text/plain')
}

/**
 * A whole turn's answer, assembled from the `text` children its prose lives
 * in — or null when there is none to hand back.
 *
 * ADR-0040 moved the stored unit: a turn is an entry with no body of its own,
 * and each run of prose between two calls is a `text` child with a seat. So
 * the answer a person copies is the concatenation of those children in the
 * causal order the ledger assigned, and there is no single artifact to read.
 *
 * ASKING THE TURN FOR ONE ARTIFACT IS WHAT THIS REPLACES (nocx-3dteo). The
 * only `text/plain` artifacts an ask entry has are the provider wiretap
 * captures — the raw chat-completions request and response, hung on the turn
 * by the wire recorder — so a lookup by media type put the system prompt and
 * every tool schema on the clipboard, and drew them as the answer on restore.
 *
 * Null is the same refusal answerTextForEntry makes, for the same reason: a
 * turn whose prose retention took, and a store that cannot be asked, are one
 * fact to a person — it is not here.
 */
export async function answerTextForTurn(client: WSClient, entryId: string): Promise<string | null> {
  try {
    const entry = await client.call<LedgerGet>('ledger.get', { id: entryId })
    const prose = (entry.caused ?? []).filter((c) => c.kind === 'text')
    if (prose.length === 0) return null
    // The children are independent reads, and the order that matters is the
    // ledger's, not the network's — so they are joined by their position in
    // `caused`, whatever order the answers arrive in.
    const runs = await Promise.all(prose.map((c) => answerTextForEntry(client, c.entryId)))
    const kept = runs.filter((r): r is string => r !== null)
    return kept.length === 0 ? null : kept.join('')
  } catch {
    // Quiet for the reason artifactBody is quiet: the surface that reports a
    // degraded history says it once, in the product.
    return null
  }
}

/** One entry a turn caused, at its position inside the turn — the ledger's
 *  `caused-by` relation, resolved and ordered by the backend (nocx-h1l4o).
 *
 *  This is the generated wire type, re-exported under the name the renderer
 *  uses. Nothing here is derived: the position, the order, the effect and the
 *  resource are all the store's, because a reader that re-derived any of them
 *  would be a second owner of a relation the ledger already owns (AD-8). */
export type RestoredCause = Caused

/** What a restored entry turns out to be, and the body to draw it with.
 *
 *  `kind` is the block's GRAMMAR (blocks.ts BlockKind): a terminal grid must
 *  keep the line breaks the serializer gave it, prose must wrap at the
 *  block's width, and the header of a command is a command line while the
 *  header of a turn is a question. */
export interface RestoredBody {
  runFacts?: LedgerGet['runFacts']
  kind: 'command' | 'ask'
  body: string | null
  /** Stored terminal rows, when the backend captured the block-row artifact. */
  rows?: StoredBlockRows
  /**
   * Whether the prose of THIS RUN is no longer kept (ADR-0040's retention
   * rule, ADR-0019 §7): retention took the bodies of the turn's `text`
   * children as a unit. It is the ONE place a reader asks that question —
   * the same receipt the store's own LedgerEntry.ProseEvicted reads — and
   * it rides ledger.get because a restored turn has to be able to say the
   * text is gone exactly once, whatever the run was cut into.
   *
   * Meaningful only when `kind` is 'ask'. A command whose own body was
   * evicted says its own sentence on its own block and never sets this.
   */
  proseEvicted: boolean
  /**
   * What this entry CAUSED, in the causal order the turn assigned.
   *
   * EMPTY IS THE DEGRADE AND IT IS THE ONLY ONE: an entry that caused
   * nothing, a store that could not be asked, and a backend that sent no
   * flow at all all answer `[]`, and every one of them draws plain ledger
   * order with the command as an independent agent block. None of them
   * guesses a parent — there is nothing in the page that could be used to
   * guess one that would not be wrong exactly when two things happened at
   * once (ADR-0019 §2).
   */
  caused: RestoredCause[]
}

/**
 * One entry's body, and what that body says the block IS (nocx-4em1z).
 *
 * THE KIND IS READ, NOT INFERRED. Since ADR-0040 the entry's OWN kind is
 * the durable fact: an `agent` entry is a TURN (ask grammar — prose, wrapped
 * by the answer body), a `shell` entry is a COMMAND (a terminal grid, which
 * must not re-wrap). The artifact list decides only what BODY to draw with
 * it: a command's drawn body is the `application/vt` SGR grid (the
 * `text/plain` beside it is openly derived from that one), and a turn's
 * prose lives in its `text` children, so a whole turn answers with NO
 * artifact of its own — an empty list is the ordinary shape, not a guess
 * that it was a command.
 *
 * An entry whose artifact is GONE — retention took it (ADR-0019 §7), or the
 * store could not be asked — keeps its kind and answers `body: null`: the
 * sentence "this output is no longer kept" is the block's, and a turn says
 * it for its prose once, never per hole.
 *
 * ONE round trip pair, shared with bodyForBlock above: the entry, then its
 * artifact. The kind and the causal flow fall out of the first call — which
 * is why the relation cost this path no round trip at all.
 */
export async function restoredBody(client: WSClient, entryId: string): Promise<RestoredBody> {
  try {
    const entry = await client.call<LedgerGet>('ledger.get', { id: entryId })
    const caused = entry.caused ?? []
    const rows = entry.artifacts.find((a) => a.mediaType === 'application/x-nocx-rows')
    if (entry.entry.kind !== 'ask' && rows) {
      // A RESTORED BLOCK IS DRAWN AT ITS RESERVED HEIGHT AND FILLED IN LATER
      // (ADR-y45sp41c). Its row count is already in the metadata, so the restore
      // does not need one byte of the body to place it: every block reserves
      // its height, what is on screen is asked for at the next frame, and
      // older blocks are read newest-to-oldest as the person scrolls to them.
      // A block whose payload carries no coordinates (a store written before
      // this field existed) keeps the old whole-body read.
      const coords = storedRowsCoordinates(rows.payload)
      // A block small enough to be one response is read whole at restore: a
      // 300-row command must be complete in the next window without a scroll,
      // and a capped block's RETAINED rows may be only that. Lazy paging is for
      // a body whose cost is the reason it exists (ADR-y45sp41c).
      // A capped block is read whole: its retained body is bounded by the cap
      // the user configured, and the cut line's identity is the row on either
      // side of it — a page at the tail alone would put the notice beside a
      // spacer, not between the rows it cuts (e2e/output-cut-marker).
      if (
        coords !== null &&
        coords.rowCount > LAZY_BLOCK_ROWS &&
        rows.truncated !== 'cap' &&
        rows.truncated !== 'gap'
      ) {
        return {
          kind: 'command',
          body: null,
          rows: describeStoredBlockRows(rows, rows.id, coords),
          caused,
          proseEvicted: !!entry.proseEvicted,
        }
      }
      // Restoration shares the in-flight row read used by notifications.
      // Reading the large artifact through the coalescing reader avoids a
      // second response when restoration races a block notification.
      const stored = await blockRowsForEntry(client, entryId)
      return {
        kind: 'command',
        body: null,
        ...(stored.kind === 'rows' ? { rows: stored.rows } : {}),
        caused,
        proseEvicted: !!entry.proseEvicted,
      }
    }
    const vt = entry.artifacts.find((a) => a.mediaType === 'application/vt')
    const text = entry.artifacts.find((a) => a.mediaType === 'text/plain')
    const chosen = entry.entry.kind === 'ask' ? undefined : (vt ?? text)
    if (!chosen) {
      return {
        kind: entry.entry.kind === 'ask' ? 'ask' : 'command',
        body: null,
        ...(entry.runFacts ? { runFacts: entry.runFacts } : {}),
        caused,
        proseEvicted: !!entry.proseEvicted,
      }
    }
    const body = await client.call<LedgerArtifact>('ledger.artifact', { id: chosen.id })
    return {
      kind: entry.entry.kind === 'ask' ? 'ask' : 'command',
      body: body.body,
      caused,
      proseEvicted: !!entry.proseEvicted,
    }
  } catch {
    return { kind: 'command', body: null, caused: [], proseEvicted: false }
  }
}

/**
 * The page's blocks in the order the RELATION puts them: each turn followed
 * by the blocks it caused, in the causal order it assigned (nocx-h1l4o).
 *
 * WHAT IT DOES NOT DECIDE, and where that decision lives. This puts a turn's
 * caused blocks next to it, in causal order. WHERE inside the turn each one
 * goes is the drawer's, and since ADR-0040 there is nothing left to work out:
 * a turn CARRIES its children in the seats the store gave them, so the
 * drawer places what it is handed. The drawer consumes the blocks a turn
 * placed rather than drawing them again at their own row.
 *
 * THIS DECIDES NOTHING, which is the same promise the module header makes.
 * The causal order is the store's — `caused` arrives sorted by the position
 * the turn assigned — and everything else keeps the ledger order the page
 * came in. What this does is PLACE: it moves a caused block out of its
 * `ingest_seq` position and next to the turn that caused it, because commit
 * order is explicitly not causality (ADR-0019 §2) and the two disagree
 * precisely when two things happen at once.
 *
 * THE THREE WAYS THE RELATION IS NOT THERE all land here, and all of them
 * produce plain ledger order with the block left where the page put it:
 *
 *  - no relation — `causesOf` answers `[]` for every entry;
 *  - an unreadable one — the read failed, so it answers `[]` too;
 *  - a dangling one — a cause names an entry this page does not hold (older
 *    than the page limit, or evicted by retention), and it is skipped while
 *    the turn keeps every cause that IS here.
 *
 * None of them attaches a block to the turn that happens to sit above it. A
 * guessed parent is wrong exactly when a person is confused and looking.
 */
export function arrangedByCause<T extends { entryId: string }>(
  blocks: T[],
  causesOf: (entryId: string) => RestoredCause[],
): T[] {
  const byID = new Map(blocks.map((b) => [b.entryId, b]))
  // Which blocks are somebody's cause: they are drawn after their turn, so
  // they do not also come out at their own ledger position.
  const claimed = new Set<string>()
  for (const b of blocks) {
    for (const c of causesOf(b.entryId)) {
      if (byID.has(c.entryId) && c.entryId !== b.entryId) claimed.add(c.entryId)
    }
  }
  const out: T[] = []
  const drawn = new Set<string>()
  // `drawn` is what stops a malformed relation from looping. The store
  // cannot produce a cycle — AddCause records one direction and refuses an
  // entry that is not there — but a reader that could hang the tab on one is
  // a worse answer than an odd order.
  const emit = (b: T): void => {
    if (drawn.has(b.entryId)) return
    drawn.add(b.entryId)
    out.push(b)
    for (const c of causesOf(b.entryId)) {
      const caused = byID.get(c.entryId)
      if (caused) emit(caused)
    }
  }
  for (const b of blocks) {
    if (!claimed.has(b.entryId)) emit(b)
  }
  // A block claimed by a turn that is itself NOT in this page would
  // otherwise be dropped from the tab entirely — the relation may cost a
  // block its placement, never its existence.
  for (const b of blocks) emit(b)
  return out
}
