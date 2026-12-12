# Git authority

Who may commit, push, merge and run the gate, and how a commit names its bead.

**Before opening a pull request that changes an invariant in `docs/milestones/` or raises
any gate limit (including the finding budget), obtain the Development Coordinator's
explicit agreement.** This also applies to a change that contradicts a charter without
editing the charter file. Record the agreement on the tracked work before opening the PR.

Agents have **standing authority to commit and push** for tracked work. Those operations,
`close-out`, explicit tracker export and quality gates require no extra approval. Use the
integration's workflow and commit only what this agent wrote. Branch first on `main`.

**A pull request whose required checks are all green is merged by the coordinator, without
separate owner approval** — the owner's decision of 2026-11-16, «Зеленые PR можно вливать
без меня. Со мной обсуждать архитектурные вопросы и целеполагание.». A pull request with a
required check red or still pending is never merged. `--no-verify` and a force-push to
`main` remain the owner's alone, and the owner is brought in for architecture questions and
for goal, scope and priorities.

**The index of a checkout is shared, so stage and commit in one breath.** Several
sessions work in this checkout at once, and `git add` writes one index that all of
them commit from. Measured 2026-09-18: files staged here at 00:20 were carried into
`64c00eb6` at 00:25 by another session, under a message about an unrelated bead —
six files of a gate, pushed to `main` describing an ssh fix. Nothing was lost and
nothing is recoverable either, because rewriting a pushed commit costs more than the
wrong message does. So stage the paths you are about to commit and commit them
immediately; never leave work staged while you write a commit message, run a gate or
think. A worktree is the way to hold a change open — that is what they are for.

**Run the gate CI runs, not a subset of it.** `make ci-full` is every CI job, each in the
environment its job runs in — and these are the whole of `ci.yml`:

```bash
make ci-full             # all of them, cheapest first
make ci                  # host-side only: the macOS `backend` job + host frontend gates
./scripts/ci-linux.sh    # `backend-linux`, both keyring variants
./scripts/ci-frontend.sh # `frontend` — frontend/ AND the repo root
./e2e/run-in-container.sh # `e2e`, the same image and the same command CI runs
```

`make ci` alone is **not** the gate, whatever it used to say about itself: it covers one job
of several, and a release attempt once came back red from a job it had just reported green.
The containerized runners are byte-for-byte their CI counterparts in **software** — the same
image, packages, Go toolchain and command.

**The gate belongs to whoever integrates, and to nobody else.** A worker on a branch runs
the unit tests for the files it changed and stops there. It does not run `make ci-full`, the
containerized jobs or the e2e suite — not as diligence, not "just to be sure". The
coordinator runs all of them, **once, on the merged tree, before `git push` to `main`**,
every time, including when every branch that went into it was green alone. The one
exception is a change that cannot touch product code — documents, `.beads/`, `.githooks/`,
process tooling: it owes review and the tests of the tooling it changes, not the product
suites. The owner's decision of 2026-09-19; a full run there buys nothing a diff with no
product code in it could break.

That is not a weakening: the failure that bought the rule was a push to `main`, and there it
binds exactly as hard as before. What comes off is a cost it never bought. Branches that
were each green alone have merged red, on defects that existed on no branch — a test struct
literal predating a new required dependency, a test asserting a mechanism the merge had
deleted — and the per-branch full runs found nothing the merge run did not.

Three costs, all invisible to the worker paying them. The containerized jobs serialize on
one Docker daemon, so parallel workers each running the full set finish later than the same
work run in sequence. They mount `node_modules` as named volumes with no worktree in the
name, so concurrent runs break each other's dependency tree. And a host-side Go run used to
write to the developer's login keychain on every backend start, which on macOS is a modal
dialog apiece.

**When the merged gate goes red, send it back to the worker, do not fix it in the
coordinator.** A worker is resumable and still holds why it wrote what it wrote; the
coordinator would be re-deriving that from a diff. **Which means the worktrees stay until
that gate is green** — removing one un-resumes its worker, and the rule then has nobody to
send anything to. The exception is a defect that exists only in the merge; that belongs to
whoever resolved it.

**The runners are not their CI counterparts in timing, and no setting will make them so.**
The machine underneath differs per image — read the file, not this paragraph:
`.githooks/images/ci-linux` pins the runner's platform, so on a Mac it runs emulated;
`e2e/Dockerfile` pins none deliberately, so it builds native for whatever host it is on.
Throttling to the runner's core count does not produce the runner, it produces a third
machine unlike either.

So the caps are off by default, and the rule that replaces them is the stronger one: **a
test may not depend on timing.** Wait on an observable state change — a frame, a record, a
DOM state — never on a duration. A spec that needs a slow machine to pass is broken on a
fast one too; it has only not been caught yet. `NOCX_CI_CPUS` and `NOCX_E2E_CPUS` still cap
on demand, for bisecting a suspected concurrency defect. That is a debugging tool, not the
gate.

**`backend` is the one job with no container, and the one place local and CI still
disagree.** macOS is the target, so it cannot be containerized, and a developer Mac is not
that runner: `internal/pty` hangs here while green there, and a handful of tests in
`internal/app` and `internal/git/local` fail here and pass there. Until those are closed,
read a local `backend` red against that list before believing it — and never the other way
round: CI is still the source of truth.

### Every commit names its bead

```
<type>(<scope>): <imperative subject, lower case, no full stop> (<bead-id>)

<body: what was wrong, what changed, and why this way rather than the obvious
alternative. Wrap at 80. Prose, not bullets — a bullet list records what you did
and loses the reasoning, which is the only part worth keeping.>

Co-Authored-By: ...
```

- **`<type>`** — `feat`, `fix`, `refactor`, `test`, `docs`, `build`, `chore`, `perf`.
- **`<scope>`** — the module (`frontend`, `pty`, `ssh`, `session`, `transport`, `spec`,
  `beads`). Omit only when the change is genuinely repo-wide.
- **`(<bead-id>)`** at the end of the subject; several when one commit closes several. Ids
  referenced but **not** closed go in the body.
- **No bead for it?** Then there is no task — file one through `/shady2k-skills:to-backlog`
  before the commit, not after it. **Trivial?** It
  still had a reason, and it is the one nobody can explain in six months.
- **A commit that only moves other tasks names the bookkeeping, not them.** Deferring,
  relabelling, reparenting or publishing a task is not its work, so the header names the
  charter, grooming or setup task doing it, and the moved ids go in the body. Since setup
  0.56.0 the gate's `merged-but-open` reads any main-line commit naming a leaf as its
  delivery. Measured 2026-10-26: `627a7dd20` named `nocx-1ebrs.35.2` while deferring it;
  undeferred for v0-8, the task read as landed, the charter was refused, and the work had
  to move to a fresh id (`nocx-1ebrs.66.1.3`) because a pushed commit cannot be rewritten.
- **Every release updates the README** (owner, 2026-10-26): its status line names the
  released version and links that version's notes in `docs/release-notes/`, and any install
  or feature text the release changed is changed with it. The README still said `v0.6.1`
  after 0.7.0, 0.7.1 and 0.7.2 had shipped. The promotion refuses a version the README's
  status line does not name (`nocx-1ebrs.35.3`).

**Enforced since 2026-09-19** by `.githooks/commit-msg` and CI's `ci-backlog`, and
also before publishing by `.githooks/pre-push`, through
`.githooks/backlog-gate/commit-links.mjs`: every id in parentheses in the header paragraph
must be an existing **leaf** — a stage or an epic is refused, so a commit that decomposes a
stage names a task for that work. A merge naming nothing is linked by what it brings in. In
the week before, 76 of 593 commits named a container; details in
[`docs/agents/backlog.md`](backlog.md).

### The agent platform baseline is not yours to link

A Multica task run begins in a private worktree on a branch whose first commit the platform
writes before any work exists:

```
chore(agent): baseline — the task worktree started here
```

It names no task because it is not one, and it changes nothing: its tree equals its parent's.
`pre-push` refuses a push that introduces it, and that refusal is right — the pushed branch is
what a pull request becomes.

**So the run's branch is a delivery scratch, and never the pull request.** Publish from it
without switching branch, without `--no-verify`, and without rewriting what the platform
tracks:

```bash
node scripts/agent-pr-branch.mjs <branch-name>
```

It replays this run's commits onto the commit the run started from, drops the platform
baseline and nothing else (recognised by its subject **and** an empty tree, so a commit that
carries work under that subject is never touched), refuses a merge in the work or a branch
that did not start from `main`, proves the published tree is the tree `HEAD` holds, and
pushes with `--force-with-lease`. `HEAD`, the index and the working tree are never read or
written, so the platform's contract is untouched. `pre-push` names this command when a push
carries the baseline, which is what keeps the refusal from teaching `--no-verify`.

Measured 2026-12-09 (ALX-3370): `ALX-3353` and `ALX-3356` reached green code half an hour
apart and could not push at all; every finished pull request waited on a hand-carried
cherry-pick from the coordinator, and 482 baseline commits sat on agent branches. The rule is
the subject and the emptiness together — a commit carrying the subject that _does_ change
files is work, and dropping or mis-linking it would be the defect this exists to prevent.

**The publisher cuts its commits in a temporary linked worktree, not with
`git commit-tree`.** The tracker store records a revision only when a connected checkout
watched it being cut, and `pre-push` reads the link check against that recording — a commit
built straight into the object store has none, and every push of it is refused with
`no recording for <sha>` (measured on this very branch, 2026-12-09). A temporary worktree
shares the repository's hooks, so its cherry-picks are recorded like any other commit. Do not
"simplify" that step away.

**A new check reaches CI through an existing discovery point, not a new workflow step.** The
GitHub App's token cannot update `.github/workflows/**`: a push that changes one is rejected
by the remote with `refusing to allow a GitHub App to create or update workflow` (measured on
this change). So a tool's test goes where a job already globs it —
`.githooks/backlog-gate/*.test.mjs` is run on every pull request — and `ci.yml` itself is left
to the owner, as its `CODEOWNERS` entry says.
