// What a tool call is CALLED on screen (ADR-0040) — one owner, because the
// header of a tool block and anything else that ever has to name a call must
// not each invent their own phrasing.
//
// WHY IT EXISTS. The call announcement used to carry no arguments at all: a
// person read the tool name and the DERIVED RESOURCE, on the argument that
// the resource is the readable half. It is — when it differs between calls.
// For every session-scoped tool it does not: `readScreen`, `blocks.list` and
// `blocks.read` all name the pane, so one turn drew four calls as the same
// three words, two of them `blocks.read` of different finished commands. The
// arguments are what tell two calls apart, so the arguments are what the
// title is built from.
//
// A CALL READS AS AN ACTION AND ITS TARGET (nocx-gqsk9). The first version
// printed every argument as `key=value`, which is the wire's spelling and not
// a person's sentence: `session.read session=mtsvpn id=att-04ebe92467c7e19e`
// is a log line, and the id is an internal handle nobody can act on. A
// built-in tool now gets a verb in the person's language — `Read session ·
// mtsvpn`, `Read file · /repo/src/main.ts`, `Search files · "StepInspector"`,
// with `lines 0–24` for a ranged read — and the opaque arguments are left to
// the inspector's Raw tab, which is the one place nothing is filtered.
//
// A SESSION IS NAMED, NEVER NUMBERED (nocx-vnzek, kept from the line this
// replaces). The session's id is an internal handle and printing it back
// reads as `blocks.read sessionId=9bb9a7602c27e8ba…`. The pane's own display
// title is what a person calls that session, and it is INJECTED rather than
// derived here: this module owns the paint rule, the pane layer owns the
// name. Which argument holds the session is not guessed from its key either
// — the backend's derived resource says so, and that is the ONE derivation
// (internal/assistant/policy.go namedResource) the policy's scope check and
// the approval ask already share.
//
// NOTHING A PERSON COULD NEED IS TRUNCATED. The title is the block's header
// text and the header is what the ⋮ menu copies, so a shortened value would
// put an ellipsis in somebody's clipboard. A long header is a CSS problem and
// is solved where the command kind already solves it.
//
// UNKNOWN AND MCP TOOLS FALL BACK TO THE TOOL'S OWN NAME. There is no verb to
// guess for a tool this build does not declare, and inventing one would be a
// second vocabulary for a name the model wrote. Their arguments still appear,
// since they are what tells two calls apart, and an opaque one is dropped the
// same way it is for a built-in.

import { t } from '../i18n/locale-model'

/** What the title needs from outside itself. */
export interface ToolCallTitleDeps {
  /** What a SESSION is called to a person — the pane's own display title,
   *  the same words the tab strip shows. Null when no pane in this window
   *  holds that session, and null is a real answer: the id is then left out
   *  of the title rather than printed, because printing it is the defect. */
  sessionName?: (sessionId: string) => string | null
}

/** The facts a title is built from — the wire's, narrowed. */
export interface ToolCallTitleSpec {
  tool: string
  args?: Record<string, unknown>
  resource?: { kind: string; id: string }
}

/** The verb a built-in tool reads as. A tool absent from this table is not
 *  declared by this build (or arrives from an MCP server), and its own name
 *  is the only true thing to say about it. Keys are the catalogue's; the
 *  fallback is the sanctioned English. */
const actions: Record<string, () => string> = {
  'files.list': () => t('scrollback.tool.action.files.list', 'List files'),
  'files.search': () => t('scrollback.tool.action.files.search', 'Search files'),
  'files.read': () => t('scrollback.tool.action.files.read', 'Read file'),
  'files.edit': () => t('scrollback.tool.action.files.edit', 'Edit file'),
  'files.create': () => t('scrollback.tool.action.files.create', 'Create file'),
  'fetch.url': () => t('scrollback.tool.action.fetch.url', 'Fetch URL'),
  'session.list': () => t('scrollback.tool.action.session.list', 'List sessions'),
  'session.read': () => t('scrollback.tool.action.session.read', 'Read session'),
  'session.keys': () => t('scrollback.tool.action.session.keys', 'Send keys'),
  'session.message': () => t('scrollback.tool.action.session.message', 'Message session'),
  'session.run': () => t('scrollback.tool.action.session.run', 'Run in session'),
  'session.wait': () => t('scrollback.tool.action.session.wait', 'Wait for run'),
  'git.status': () => t('scrollback.tool.action.git.status', 'Git status'),
}

/** Arguments that are PROSE rather than a handle: always quoted, so a value
 *  with a space in it is visibly one value. */
const quoted = new Set(['pattern', 'query', 'text', 'command', 'task'])

/** One argument's value, as a person reads it. A string is itself; anything
 *  else is its compact JSON, which is what the model actually sent. */
function valueText(value: unknown): string {
  if (typeof value === 'string') return value
  if (value === null || value === undefined) return ''
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  try {
    return JSON.stringify(value)
  } catch {
    // A value that will not serialise is not worth failing a title over:
    // the call still happened and the tool name still says what it was.
    return ''
  }
}

/**
 * An opaque handle rather than something a person can act on: the model's
 * attachment ids (`att-…`), any `xx-<hex>` identifier and any bare 16+ hex
 * run. These are the values the wire uses to join a call to its entry, and
 * they exist for the machine, not the reader.
 */
function isOpaque(value: string): boolean {
  return (
    /^att-[0-9a-z]+$/i.test(value) ||
    /^[a-z]{2,5}-[0-9a-f]{8,}$/i.test(value) ||
    /^[0-9a-f]{16,}$/i.test(value)
  )
}

/** An argument whose key says it is a handle AND whose value looks like one.
 *  Both halves are needed: a block NUMBER arrives under `blockId` and is
 *  meaningful, while a 40-character revision hash can arrive under any key. */
function isHandle(key: string, value: string): boolean {
  return /(^|_)id$/i.test(key) && isOpaque(value)
}

/** A `key=value` pair as a person reads it. A value carrying a space is
 *  QUOTED, because the pairs are joined by spaces and an unquoted one stops
 *  being one value: a pane called "* Claude Code" turned
 *  `session.read session=* Claude Code id=att-cf87…` into a line where
 *  nothing says which words belong to `session` (nocx-hp8p2.12). Session
 *  names are the common case — they are tab titles, written by people. */
function pairText(key: string, value: string): string {
  return /\s/.test(value) ? `${key}="${value}"` : `${key}=${value}`
}

/** One value in a KNOWN tool's title, where the verb already says what it is:
 *  bare for a path or URL, quoted for prose, `key=value` for the rest. */
function partText(key: string, value: string): string {
  if (quoted.has(key) || /\s/.test(value)) return `"${value}"`
  return value
}

/** A ranged read, as the spec names it: `lines 0–24`. */
function lineRange(args: Record<string, unknown>): string | null {
  const start = args.start
  const count = args.count
  if (typeof start !== 'number' || typeof count !== 'number') return null
  return t('scrollback.tool.lines', 'lines {range}', { range: `${start}–${start + count}` })
}

export function toolCallTitle(call: ToolCallTitleSpec, deps: ToolCallTitleDeps = {}): string {
  const args = call.args ?? {}
  const sessionId = call.resource?.kind === 'session' ? call.resource.id : null
  const action = actions[call.tool]
  const parts: string[] = []
  let rangeCarried = false

  for (const [key, raw] of Object.entries(args)) {
    if (sessionId !== null && raw === sessionId) {
      // Where a call acted is stated once, as the leading target. The key is
      // the wire's and never reaches the title.
      continue
    }
    const text = valueText(raw)
    if (text === '') continue
    if (isHandle(key, text) || isOpaque(text)) continue
    if (action !== undefined && (key === 'start' || key === 'count')) {
      if (!rangeCarried) {
        const range = lineRange(args)
        if (range !== null) {
          parts.push(range)
          rangeCarried = true
        }
      }
      continue
    }
    parts.push(action !== undefined ? partText(key, text) : pairText(key, text))
  }

  // THE RESOURCE NAMES THE PANE, NOT THE ARGUMENT (nocx-i4gg7). The session
  // used to arrive as a parameter the model spelled out, and the title read
  // it from there; the backend supplies it from the transport now, so for a
  // session-scoped tool the arguments carry no session at all. The derived
  // resource was always the authority — the comment above says so — and the
  // argument was only its carrier, so WHERE a call acted is still printed
  // when nothing carried it. Without this a person reads `Read session` and
  // cannot tell which pane was read, which is the defect nocx-vnzek fixed.
  const named = sessionId === null ? null : (deps.sessionName?.(sessionId) ?? null)
  // A pane's name is written by a person and may carry a space. The title's
  // parts are joined, so a name that carries one is quoted; an unquoted one
  // would read as two values.
  const subject = named === null ? null : /\s/.test(named) ? `"${named}"` : named

  const head = action !== undefined ? action() : call.tool
  const title = [head, ...(subject === null ? [] : [subject]), ...parts].join(' · ')
  return title
}
