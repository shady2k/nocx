// Merge rules (design §8.9.2), as invariants:
//
//  1. First results render as they arrive — the dropdown opens with the
//     first non-empty batch; a slow provider is never waited for.
//  2. A late arrival may not move the selection — the selection tracks the
//     candidate id, never the index.
//  3. The same candidate from two providers dedups by id — the later arrival
//     replaces the earlier (it carries fresher metadata).
//  4. One provider's error does not kill the others — the controller catches
//     per provider; merge itself has no error channel.
//  5. A provider may not deliver after abort — the controller aborts and
//     drops deliveries by generation, not by trusting the provider.
import type { Candidate } from './candidate'

function replacementKey(c: Candidate): string {
  return `${c.replacement.from}:${c.replacement.to}\u0000${c.insertText}`
}

function isStaticSpec(c: Candidate): boolean {
  return c.providerId === 'fig' || c.source === 'spec'
}

/**
 * Merge a static spec candidate with a live candidate covering the same
 * replacement range and insertion text: the live candidate is authoritative
 * and keeps its identity/metadata; the static spec only fills a missing
 * description.
 */
function mergeLiveWithStatic(live: Candidate, spec: Candidate): Candidate {
  if (live.description || !spec.description) return live
  return { ...live, description: spec.description }
}

/**
 * Merge an incoming provider batch into the accumulated list. Candidates are
 * keyed by id; a later arrival replaces an earlier one with the same id.
 * Static spec candidates (`fig`) also deduplicate against any candidate with
 * the same replacement range and insertion text: the live answer wins
 * regardless of arrival order, and the static entry only fills a missing
 * description.
 */
export function mergeCandidates(existing: Candidate[], incoming: Candidate[]): Candidate[] {
  const byId = new Map<string, Candidate>()
  const idByReplacement = new Map<string, string>()

  const put = (c: Candidate): void => {
    const rkey = replacementKey(c)
    const prevSameId = byId.get(c.id)
    if (prevSameId !== undefined) {
      if (isStaticSpec(prevSameId) && !isStaticSpec(c)) {
        byId.set(c.id, mergeLiveWithStatic(c, prevSameId))
      } else if (!isStaticSpec(prevSameId) && isStaticSpec(c)) {
        byId.set(c.id, mergeLiveWithStatic(prevSameId, c))
      } else {
        byId.set(c.id, c)
      }
      idByReplacement.set(rkey, c.id)
      return
    }

    const otherId = idByReplacement.get(rkey)
    if (otherId !== undefined) {
      const other = byId.get(otherId)!
      if (isStaticSpec(other) && !isStaticSpec(c)) {
        byId.delete(otherId)
        byId.set(c.id, mergeLiveWithStatic(c, other))
        idByReplacement.set(rkey, c.id)
        return
      }
      if (!isStaticSpec(other) && isStaticSpec(c)) {
        byId.set(otherId, mergeLiveWithStatic(other, c))
        return
      }
      if (isStaticSpec(other) && isStaticSpec(c)) {
        byId.set(otherId, other.description ? other : c)
        return
      }
    }

    byId.set(c.id, c)
    if (!idByReplacement.has(rkey) || !isStaticSpec(c)) {
      idByReplacement.set(rkey, c.id)
    }
  }

  for (const c of existing) put(c)
  for (const c of incoming) put(c)
  return [...byId.values()]
}

/**
 * The selected index after a merge: the previously selected candidate, found
 * by id. If it survived, its (possibly new) position is selected; if it
 * vanished, the previous index clamps into the new list. A merge never resets
 * the selection to the top — a list that shifts under the fingers is worse
 * than a slow one.
 */
export function preserveSelection(
  prev: { selectedIndex: number; candidates: Candidate[] },
  next: Candidate[],
): number {
  const id = prev.candidates[prev.selectedIndex]?.id
  if (id !== undefined) {
    const at = next.findIndex((c) => c.id === id)
    if (at >= 0) return at
  }
  if (next.length === 0) return 0
  return Math.min(prev.selectedIndex, next.length - 1)
}
