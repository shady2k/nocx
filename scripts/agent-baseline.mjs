// THE AGENT PLATFORM'S BASELINE COMMIT — what it is, and the one rule that
// recognises it.
//
// A Multica task run starts in a private worktree whose branch is created with
// one commit before any work exists:
//
//   chore(agent): baseline — the task worktree started here
//
// The publisher drops the platform commit from pull request history.
// Its subject and single parent identify it, and its tree must equal that parent.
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
 * decision itself is pure so the publisher can test it with Git fixtures.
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
