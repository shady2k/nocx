// THE AGENT PLATFORM'S BASELINE COMMIT — what it is, and the one rule that
// recognises it.
//
// A Multica task run starts in a private worktree whose branch is created with
// one commit before any work exists:
//
//   chore(agent): baseline — the task worktree started here
//
// No person wrote it and no task can be named for it, so
// `.githooks/backlog-gate/commit-links.mjs` refuses a push that introduces it —
// rightly, because the pushed branch is what a pull request becomes. Measured
// 2026-12-09 (ALX-3370): two runs half an hour apart (ALX-3353, ALX-3356) reached
// green code and could not push, every finished pull request waited on a
// hand-carried cherry-pick, and 482 of these commits sat on agent branches.
//
// The answer is not to widen the link rule: an unlinked commit reaching `main`
// is the thing that rule exists to prevent. It is to recognise this commit by
// what it IS — a subject the platform writes, on a commit that carries nothing,
// because its tree equals its single parent's — so that
// `scripts/agent-pr-branch.mjs` can drop exactly it, and the gate can refuse it
// by name and hand over that remedy instead of "name a leaf task", which nobody
// can do for a commit nobody wrote. Both halves read THIS file, so the gate and
// the publisher cannot drift into two definitions of one commit.
//
// THE EMPTY TREE IS HALF THE RULE, not a convenience. The subject alone is a
// string a worker could type by accident, and a commit carrying that subject
// while changing files IS work — mis-linking it or dropping it silently would
// be the defect this file exists to avoid. Subject and emptiness both, or the
// commit is not this commit.

/** The subject line the agent platform writes, with or without its em dash. */
export const BASELINE_SUBJECT = /^chore\(agent\): baseline(?:\s|$)/u

/**
 * Whether a commit is the agent platform's baseline.
 *
 * `parents` is the commit's parent ids (strings), `tree` its tree id and
 * `parentTree` its single parent's tree id. Callers read those from git; the
 * decision itself is pure so both the hook and the publisher are tested against
 * one function.
 */
export function isPlatformBaseline({ subject, parents, tree, parentTree }) {
  return (
    typeof subject === 'string' &&
    BASELINE_SUBJECT.test(subject) &&
    Array.isArray(parents) &&
    parents.length === 1 &&
    typeof tree === 'string' &&
    tree !== '' &&
    tree === parentTree
  )
}
