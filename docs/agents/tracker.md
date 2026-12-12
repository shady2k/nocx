# The tracker: `br`

How `br` stores and publishes state, and the operations that destroy it.

`br` is a single binary over SQLite, and **`br` never runs git — that is the design, not
an oversight.** The tracker's state lives outside every code branch on
`refs/tracker/state`. Each machine keeps one working copy at
`$XDG_STATE_HOME/nocx/tracker`, reached through a `.beads` symlink in every checkout and
worktree of that machine. No branch carries `.beads/issues.jsonl`.

The sync watcher publishes a write within seconds and syncs every 10 seconds. When it is not
running, publish by hand:

```bash
node .githooks/backlog-gate/tracker-sync.mjs publish \
  --repo "$(git rev-parse --show-toplevel)" \
  --recipe .githooks/backlog-gate/trackers/br.mjs
```

`scripts/connect-tracker-store.sh` connects a clone and installs the workflow policy; `make
connect` runs it. `.githooks/pre-push` checks the commits a push actually introduces: each
names a tracked leaf task. The backlog's own rules do not run on a code push — a push
carries no tracker state; they run on the published store in `tracker-gate`
(`.github/workflows/tracker-gate.yml`). A tag or branch on commits the remote already holds
passes without rechecking them. Pushing `refs/tracker/state` starts no code CI.

`br` resolves the machine's store even when run from a linked worktree. Two branches cannot
conflict on tracker state because neither carries it. Between machines they still can —
`br sync --reconcile-additive` resolves that without deleting anything. If your database and
a pulled store both changed, `br sync --merge` does the three-way; `--force-db`,
`--force-jsonl` and `--force` are the explicit policies.

**`br sync --merge` DELETES every issue your database holds that the JSONL does not**, and
the ordinary shape of a session here is exactly that. It reads their absence as a deletion
upstream and writes a tombstone over each one, `delete_reason: "merge deletion"` — but you
created those beads minutes ago, and the JSONL has never seen them. Measured 2026-09-11: a
fast-forward of 139 commits followed by `br sync --merge` tombstoned 70 records — 51 closed
that day, 18 open, 1 in progress — and the flush after it published them dead, so anybody
pulling would have retired a day's backlog including beads named by commits already on
`main`. **Merge is for a database and a JSONL that both changed the SAME records. For a
database that is merely AHEAD, `--reconcile-additive` is the one that adds without
deleting.**

**A tombstone is not undone by the tracker's ordinary commands**, so know the repair before
you need it. `br update <id> --status open` answers `cannot update tombstone issue`;
`br sync --import-only` over a corrected JSONL answers `Tombstone protected: N issues` and
skips them. What survives is the record — only `status` is overwritten, and the title, body,
labels and edges are all still on the line — so: rebuild the JSONL with each tombstoned line
replaced by its last live version out of `git show`, `br delete --hard` those ids to prune
the tombstone rows and free the ids, then `br sync --import-only`, which recreates each
issue with its own id, labels and dependency edges. Verify with `br ready` rather than with
the exporter: an id that reads `open` in `br show` is not yet proof its edges came back.

**Publish only the task's tracker changes**, through its skill and the integration's
publish procedure. A claim stays local until published; coordinate across machines.
Batch only your own field changes, know which checks the push starts, and do not
include another agent's pending work in that batch.

**A claim is refused while somebody else holds the bead** — `claim_exclusive` in the
tracked `.beads/config.yaml`, under `br`'s write lock, measured 2026-09-19: a second
actor's `--claim` answers `already assigned to <actor>`. It is only as good as the actor
name, so a coordinator claims for a worker with `--actor <worker>`, and releasing a leaf
clears its assignee (`--status open --assignee ""`) or nobody else can take it. Between
two machines it is still last write wins: the lock is one database's.

**There is no merge slot**, deliberately. What it was for still exists: two agents
integrating at once resolve conflicts against a `main` moving underneath both, and each
resolution invalidates the other's. A lock never protected against that either. So
integrate one at a time by arrangement, and if that costs something, file the bead saying
what it cost rather than reviving the slot.

**TodoWrite, TaskCreate and markdown TODO lists are forbidden.** `br` is the tracker for
all work, including your own checklists.

**A transcript is evidence of what somebody did, not of what is true now.** It carries the
wrong turn as faithfully as the fix, and the fix may be three sessions later. Read the date,
and confirm against the tree before acting on it.

**Durable rules go in this file, not in a recall index.** If a lesson is worth carrying, it
is worth reviewing, and this file is what gets read. Three tests, all of which must hold:

- **Not derivable from the repository.** Code structure, git history and what this file
  already says are not rules.
- **Evidence a stranger can check** — a number, a command with its output, a date, a file.
  "Indexing is heavy" is not a rule.
- **It would change what somebody does.** Otherwise it is trivia.

And **never write down what the code should carry instead** — if the lesson is "this must be
called before that", the fix is an assertion or a test.
