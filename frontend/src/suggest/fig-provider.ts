// Static Fig completion provider (ALX-5537 / nocx-1dcz0).
//
// Lazily loads the build-time generated static JSON subset of
// withfig/autocomplete (MIT, pinned commit) as a local renderer chunk — never
// over the network, and never executing any upstream spec or generator.
//
// Contract with the existing pipeline:
//   - Live shell answers are authoritative (merge.ts deduplicates by
//     replacement range + insertText and always lets live win).
//   - Fig fills in missing descriptions on live flags/subcommands and adds
//     static flags/subcommands that the live shell omitted.
//   - Never emits `emptyReason` (a command absent from the starter set is not
//     an error) and never emits `truncated` (never blocks Tab auto-completion).
//   - Static candidates never become ghost text (`eligibleForGhostText: false`).
import type { Candidate } from './candidate'
import type { SuggestionProvider, SuggestContext } from './providers'
import { commandWord, MAX_PROVIDER_CANDIDATES } from './providers'

interface FigOption {
  readonly names: readonly string[]
  readonly description?: string
}

interface FigSpecNode {
  readonly description?: string
  readonly options?: readonly FigOption[]
  readonly subcommands?: Readonly<Record<string, FigSpecNode>>
}

export interface FigSpecCorpus {
  readonly schemaVersion: 1
  readonly source: string
  readonly commit: string
  readonly license: string
  readonly commands: Readonly<Record<string, FigSpecNode>>
}

let cachedCorpusPromise: Promise<FigSpecCorpus | null> | null = null

function defaultLoadCorpus(): Promise<FigSpecCorpus | null> {
  if (!cachedCorpusPromise) {
    cachedCorpusPromise = import('./fig-specs.json')
      .then((mod) => (mod.default ?? mod) as FigSpecCorpus)
      .catch(() => {
        cachedCorpusPromise = null
        return null
      })
  }
  return cachedCorpusPromise
}

/**
 * Walk static subcommand tokens between the command word and the token being
 * completed, skipping flags. Stops at the deepest matching static node.
 */
function resolveActiveNode(
  corpus: FigSpecCorpus,
  cmd: string,
  beforeToken: string,
): FigSpecNode | null {
  const rootNode: FigSpecNode | undefined = corpus.commands[cmd]
  if (!rootNode) return null
  let node: FigSpecNode = rootNode

  const parts = beforeToken.trim().split(/\s+/).slice(1)
  for (const part of parts) {
    if (!part || part.startsWith('-')) continue
    const next: FigSpecNode | undefined = node.subcommands?.[part]
    if (!next) break
    node = next
  }
  return node
}

function collectFlagCandidates(node: FigSpecNode, ctx: SuggestContext, query: string): Candidate[] {
  const options = node.options
  if (!options) return []

  const out: Candidate[] = []
  const seen = new Set<string>()
  for (const opt of options) {
    for (const name of opt.names) {
      if (!name.startsWith(query) || seen.has(name)) continue
      seen.add(name)
      out.push({
        id: `fig:${name}`,
        targetId: 'shell',
        providerId: 'fig',
        displayText: name,
        insertText: name,
        replacement: { from: ctx.token.from, to: ctx.token.to },
        matchRanges: query.length > 0 ? [{ from: 0, to: query.length }] : [],
        source: 'spec',
        description: opt.description,
        eligibleForGhostText: false,
      })
      if (out.length >= MAX_PROVIDER_CANDIDATES) return out
    }
  }
  return out
}

function collectSubcommandCandidates(
  node: FigSpecNode,
  ctx: SuggestContext,
  query: string,
): Candidate[] {
  const subs = node.subcommands
  if (!subs) return []

  const out: Candidate[] = []
  for (const [name, sub] of Object.entries(subs)) {
    if (!name.startsWith(query)) continue
    out.push({
      id: `fig:sub:${name}`,
      targetId: 'shell',
      providerId: 'fig',
      displayText: name,
      insertText: name,
      replacement: { from: ctx.token.from, to: ctx.token.to },
      matchRanges: query.length > 0 ? [{ from: 0, to: query.length }] : [],
      source: 'spec',
      description: sub.description,
      eligibleForGhostText: false,
    })
    if (out.length >= MAX_PROVIDER_CANDIDATES) return out
  }
  return out
}

export function figProvider(opts?: {
  /** Override corpus loader for unit tests. Production lazily imports the
   *  local generated JSON chunk with no network access. */
  loadCorpus?: () => Promise<FigSpecCorpus | null>
}): SuggestionProvider {
  const load = opts?.loadCorpus ?? defaultLoadCorpus
  return {
    id: 'fig',
    targetId: 'shell',
    applicable: (ctx) => ctx.position === 'argument' && commandWord(ctx) !== '',
    async suggest(ctx, signal) {
      const cmd = commandWord(ctx)
      if (!cmd) return { candidates: [] }
      const corpus = await load()
      if (signal.aborted || !corpus) return { candidates: [] }

      const node = resolveActiveNode(corpus, cmd, ctx.doc.slice(0, ctx.token.from))
      if (!node) return { candidates: [] }

      const q = ctx.token.text
      const candidates = q.startsWith('-')
        ? collectFlagCandidates(node, ctx, q)
        : collectSubcommandCandidates(node, ctx, q)

      return { candidates }
    },
  }
}
