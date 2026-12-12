# Backlog integration

`br` is the task tracker. The shared store is `refs/tracker/state`. Each connected
machine uses a SQLite working copy under `${XDG_STATE_HOME:-~/.local/state}/nocx/tracker`
and each checkout reaches it through its `.beads` symlink. Run `make connect` to
connect the tracker and link the checkout's executable hooks.

Use `to-backlog` to file work, `take-task` to run it, and `close-out` to record
acceptance. [AGENTS.md](../../AGENTS.md) defines task ownership and commit conventions.
Use [the roadmap](../vision.md) and [milestone charters](../milestones/) for scope.
Nightly reads the active milestone and label registry from
[`scripts/tracker/milestones.json`](../../scripts/tracker/milestones.json).

## Submitted and implemented

Both are **`br` statuses**, declared in the tracked [`tracker-policy.yaml`](../../scripts/tracker/tracker-policy.yaml)
(nocx-q8yjf.20, 2026-09-29). Until then they were comments on an issue left `in_progress`,
because the integration was written believing beads has neither; `br` 0.7.0 takes any status
the policy declares. The cost of the old shape was measured the day it was replaced: 11
issues read `in_progress` while nobody held them, against AGENTS.md's "in_progress means a
worker is holding it now", and a session read them as abandoned work.

The policy does two things. `strict` makes `br` refuse a status it does not list, naming the
allowed set. `required_fields` makes `br` refuse a transition into either status without a
comment, and writes that comment in the same transaction. The comment is the record:

```text
submitted: <revision> -- <local-check evidence>      # worker result, awaiting merge
implemented: <revision> -- <related-check evidence>  # merged into the stage, awaiting acceptance
```

Writing one: `br update <id> --status submitted --transition-comment "submitted: 1a2b3c4 --
go build ./... and go vet ./internal/x"`. The latest comment of that status records the evidence. Neither status is in `br ready`; `--claim` on either moves it back to
`in_progress`, and a reopen is `br update <id> --status in_progress`, not a comment.
When a worker submits, the coordinator takes the assignee (`br update <id> --actor <coordinator>
--assignee <coordinator>`), so the result is held for merging and no worker holds it.
Stage acceptance, while the stage is still open, is stored as a comment:
`accepted: <revision> -- <criterion and acceptance evidence>`. It is not a close,
and the revision must be present in the consuming checkout. Check this record before claiming a task with an integrated prerequisite.

`br` reads the policy from the MAIN checkout's `.beads`, whichever worktree runs it, so a
change to it acts only once the main checkout has it.

## Tracker synchronization

`make connect` installs the tracker synchronization mechanism and `br` recipe
from [`scripts/tracker/`](../../scripts/tracker/), along with the `br` workflow
policy. The watcher publishes changes outside the code branches. When the watcher
is unavailable, verify the store contains only your intended unpublished delta
before publishing:

```sh
node scripts/tracker/tracker-sync.mjs publish \
  --repo "$(git rev-parse --show-toplevel)" \
  --recipe scripts/tracker/trackers/br.mjs
```

For a SQLite store that is ahead of its export, use `br sync --reconcile-additive`.
Use `br sync --merge` only when the database and export changed the same records.

**A branch cut before the store move carries `.beads/issues.jsonl`.** When one
merges, delete the conflicted file from the merge result and import its
branch-only rows before publishing:
`node scripts/import-branch-beads.mjs --branch <head-ref> --out <plan.jsonl>`
writes exactly the records to import and prints the dry-run plan. The store
is authoritative: a branch's edits to, or deletion of, an existing issue, and
an edit to an existing comment, are reported and never imported; a
branch-only issue is imported whole; a
branch-only comment on an existing issue is appended to the store's own row
with its text, author, timestamp, issue and order preserved, and only
colliding comment ids are remapped (existing ids never change).
`br sync --reconcile-additive` is not this path: on a shared issue with a new
comment it plans a `shared_relation_drift` conflict and applies no relation
rows. Import with:

```sh
BEADS_JSONL=<plan.jsonl> br sync --import-only --allow-external-jsonl --no-auto-flush
br sync --flush-only
```

then check the result against the branch export and the store before
publishing. Never `br sync --merge` (a row absent from the JSONL reads as a
deletion and becomes a tombstone) and never `--rebuild`. The script's test:
`node --test scripts/import-branch-beads.test.mjs`.

## Execution

Use GitHub Flow with a short-lived branch per independently accepted change.
The worker runs relevant unit checks and the coordinator integrates once checks
and review are green. See AGENTS.md for the merged-tree checks and the review
required for workflow changes.

Assign disjoint work in separate worktrees. The coordinator serializes changes
to readiness and assignments. Worker claims use the tracker’s exclusive claim,
and the coordinator verifies stage acceptance and consuming checkout ancestry
when a prerequisite is implemented.

## Tracker operations

| Operation                     | Command                                                                                                        |
| ----------------------------- | -------------------------------------------------------------------------------------------------------------- |
| Find work                     | `br ready`, `br search "<phrase>" --all`                                                                       |
| Inspect work and dependencies | `br show <id>`, `br dep list <id>`, `scripts/feature-status.sh <feature>`                                      |
| Claim a ready leaf            | `br update <id> --claim --actor <agent>`                                                                       |
| Release an unfinished claim   | `br update <id> --status open --assignee ""`                                                                   |
| Submit or integrate           | `br update <id> --status <submitted or implemented> --transition-comment "<status>: <revision> -- <evidence>"` |
| Record acceptance             | `br comments add <id> -f <file> --actor <agent>`                                                               |
| Close accepted work           | `br close <id> -r "<revision and acceptance evidence>"`                                                        |

Before claiming a leaf, inspect its dependencies and holds. For a prerequisite
awaiting stage acceptance, check the stage acceptance record and verify the
integrated revision is present in the consuming checkout. Keep the task link in
the commit subject as described in AGENTS.md. CI tests the code and executable
checks. Tracker publication uses the synchronization procedure above.
