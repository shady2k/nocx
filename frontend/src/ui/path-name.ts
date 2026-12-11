/**
 * The name a path ends with — the ONE basename derivation in the renderer.
 *
 * Every surface needs it for its own reason (a key file's name beside the
 * method that uses it, a language lookup, an offer to name an export) and the
 * reason is never the rule: two separators exist and a path may end in one.
 * It lives here, in a module with no imports, because the callers that need it
 * are data modules — `profiles.ts` describes a key file and is imported by
 * completion — and importing it from the editor's language registry would pull
 * CodeMirror into every one of them.
 */

const LAST_SEGMENT = /([^/\\]+)$/

/** Basename of a provider path, whatever the platform's separator is. */
export function basenameOf(path: string): string {
  const m = LAST_SEGMENT.exec(path)
  return m ? m[1] : path
}
