# What to work on next

Choosing work, the backlog invariants, labels, epics and the feature tree.

Asked to "keep going", use `take-task`. It reads the installation and current slice
before choosing work. Commands and the exclusive claim protocol live in
[`docs/agents/backlog.md`](backlog.md), not a competing workflow here.

- The feature must have an owner. Owning its outcome is separate from claiming a leaf;
  never `--claim` a container as though it were a worker task.
- Do not bypass a real blocker or hold. Contextual readiness includes the stage and the
  consuming checkout: `br ready` alone cannot release integrated, accepted prerequisites
  that remain open in the tracker.
- When no admitted leaf is available, preserve results already handed in, resolve their
  acceptance or use `handoff`; do not widen the slice.
- A standalone bug may legitimately have no epic. `to-backlog` chooses its lane and
  `take-task` runs it without inventing a parent.

### Backlog invariants

- **Only real prerequisites or file conflicts block work.** Record them on the consuming
  leaf, not a feature root or stage. Priority is not a dependency, and independent changes
  may run together within the agreed capacity.
- **`blocked` is computed, never stored.** You cannot set it; you can only add the edge. A
  blocked epic still prints as `○` — read its `DEPENDS ON` list.
- **A feature is a DAG, not a bag or an artificial chain.** Keep real leaf dependencies.
  A stage's accepted result can release the next dependent stage before its tasks close;
  use the contextual readiness and claim operations in the integration.
- **Where a bug goes is decided by `to-backlog`.** Unplanned findings stay beside the
  setup or feature that found them, not underneath its planned leaf. A structural change
  to a feature's outcome needs the owner's scope decision, not the nearest plausible parent.

### One area label, and a status that is true

When `in_progress` lies, nobody trusts status; when nobody trusts status, filing is cheaper
than searching; and every new bead makes the next search worse. Both rules below exist to
stop that loop.

- **Every bead carries exactly one area label, from this list and no other.** It is the
  module map in [`docs/architecture.md`](../architecture.md), then the areas that map
  predates:

  `transport` `session` `pty` `ssh` `shellintegration` `settings` `terminal` `ui`
  `ui-kit` — the module map itself, with `config` under its code name `settings`, and the
  frontend's `ipc` folded into `transport` because one protocol has one owner.

  `remote-host` `assistant` `api` `connmgr` `vault` `sandbox` `lifecycle` `content`
  `workspace` `files` `git` `editor` `update` `coordinator` `notify` `pets` `e2e`
  `infra` `docs` — the rest of the tree. `remote-host` keeps that name, not `helper`,
  because `AGENTS.md` and `architecture.md` both cite `br list --label remote-host`.

  Label by the area that **owns the behaviour**, not every area the bead touches: a tab
  strip that fails to show a badge is `ui`, not `content`. Needing two labels usually means
  it is two beads — file them.

- **A label never restates a field.** Labels duplicating `issue_type`, and labels that were
  really a date, have been deleted. `mvp` and `phase-1/2/3` stay: they are roadmap, they are
  orthogonal to area, and the rules above already govern them.

- **Triage labels are the third axis**, added 2026-09-16 for the `/triage` skill:
  `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. Like `mvp`
  and `phase-1/2/3` they are orthogonal to area, so the one-area-label rule is unchanged —
  a triaged bead carries its area label _and_ a triage label. These five, the area list and
  the roadmap list are the whole permitted vocabulary; anything else is still refused.
  `wontfix` includes an explicit cancellation through `close-out`, because a label alone
  leaves the bead open. `ready-for-agent` / `ready-for-human` are for work arriving from
  outside the queue; inside a stage the integration's contextual readiness determines
  whether a leaf can be claimed. A hand-applied label proves neither blockers nor holds.
  [`docs/agents/triage-labels.md`](triage-labels.md).

- **`in_progress` means a worker is holding it now** — not "started once", not "nearly
  done". Stopping means setting it back to `open` in the same minute, because an unheld bead
  sitting in `in_progress` is invisible to `br ready` and to every colleague looking for
  work. A bead once sat held with its work already shipped and named in the tree, and a
  worker re-derived that entire surface before noticing it existed. Work handed in and
  waiting is not held either: it has its own status, `submitted` (awaiting merge) or
  `implemented` (merged, awaiting stage acceptance), which `br` refuses to set without the
  record — see `docs/agents/backlog.md`, "Submitted and implemented".

- **An epic's own timestamp is not its liveness**, because an epic does not move when its
  children do. Ask the children before believing it:

  ```bash
  br show <epic> --json | jq '.[0].rollup'
  ```

  `rollup` is derived, so it cannot drift from the children the way a copied timestamp can.

- **Close with evidence a stranger can check.** Name the file, symbol, test or commit —
  "duplicate" and "done" are not reasons. For a duplicate, name the survivor and say what
  makes them one behaviour; two beads touching one file are not duplicates, by the same test
  the epic-blocking rule uses. And re-read the tree before believing a bead's own notes:
  beads have recorded work as blocked while their commits were already on `main`.

### Creating an epic

1. **Scope it to a deliverable, not a code area.** Can one person be handed this whole and
   finish it? "Persistence" and "Quality gates" were areas — every new bug landed in them,
   so they could never finish.
2. **Unless it is a chore, name what a user can do that they could not before, and the one
   end-to-end check that watches them do it**. No such sentence means it is a chore — label
   it — or an area of code wearing an epic's clothes
   ([rule 2 of testing](testing.md#2-every-epic-that-is-not-a-chore-proves-its-happy-path)).
3. **A criterion that stops being false exactly once**, plus what is deliberately out.
   Enforced by review, not by the tool.
4. **Set the status deliberately** — `open` means free to assign.
5. **`blocks` edges only against epics whose files it collides with.**
6. **Label it** `mvp`, `phase-2`, `phase-3` or `infra`; no `mvp` epic behind a deferred one.

Prefer more, smaller epics — "handed over whole" and "large area" cannot both hold.

### A feature is a root epic, and its stages are its children

The owner thinks in features — "replace herdr" — and a feature is larger than an epic. By
2026-09-15 that one was about twenty epics with no common parent (2 of 229 epics in the
tracker had one), joined by `discovered-from`, which sums nothing. Nobody could say how
far away it was, because the question had no object.

- **A feature is one root epic whose DONE WHEN is what the owner can do**, and its direct
  children are stages, each an epic. The epics, bugs and chores that do the work hang under
  the stage they serve, with `parent-child`. Epics nest; `rollup` counts every descendant.
- **Where it stands is a command, not a paragraph:** `scripts/feature-status.sh <root>`, or
  words from its title (`scripts/feature-status.sh herdr`) — the owner names a feature, not an id.
  It is computed from the edges, so it is exactly as true as they are.
- **Work found on a feature's path gets its parent in the same minute it is filed** — under
  the stage it blocks or serves. A bug on the path is a child of that stage, per "where a
  bug goes" above. An existing bead the status lists as "blocked by, outside this stage" is
  on the path too: give it the parent, or remove an edge that no longer holds.
- **One parent.** An epic two features need stays under one and is `related` to the other.
- **"Not decomposed" means the size is unknown, not small.** The status lists open epics
  with no children separately for that reason. On a feature's path, break those down before
  building further; until then nobody can say how much is left.
- **Never put a `blocks` edge on a root or a stage.** A blocked parent hides every child
  from `br ready` — measured 2026-09-15: `nocx-afgkj.1` has no edge of its own, and it is
  absent from `br ready` because `nocx-afgkj` is blocked. Put the edge on the leaf.
- **A change of scope says what it does to the root's DONE WHEN.** A spec or brainstorm that
  adds epics to a feature either changes that criterion, with the owner, or files them under
  an existing stage or deferred (`br defer`) — never beside the feature.
