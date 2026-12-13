# AGENTS.md — Working rules for AI agents on `nocx`

This is the contract for any AI agent on `nocx`, a local-first, Warp-style terminal (Go backend +
TypeScript frontend + Wails v3 desktop): each rule in binding form, its failure in a detail document.

## Read first

- [`docs/vision.md`](docs/vision.md), [`docs/architecture.md`](docs/architecture.md) — **`AD-1`…`AD-10` bind**;
  the module map follows them.
- [`frontend/src/ui/README.md`](frontend/src/ui/README.md) — before any UI element.
- [README setup](README.md#agent-tooling) — the toolchain; **`make init` installs none of it**, and a fresh
  clone needs `make connect` for this machine's tracker. Read `AGENTS.local.md` at the checkout root
  **if it exists** — this machine's own setup, never committed.

**Detail:** [tracker](docs/agents/tracker.md) · [work selection](docs/agents/work-selection.md) ·
[testing](docs/agents/testing.md) · [fixing bugs](docs/agents/fixing-bugs.md) ·
[broken is ours](docs/agents/a-broken-thing-is-ours.md) · [git](docs/agents/git-authority.md) ·
[dev environment](docs/agents/dev-environment.md) · [engineering](docs/agents/engineering.md).

## Work goes through the skills

All retained work and commits belong to tracked tasks: file through `to-backlog`, implement through
`take-task`, close through `close-out`; read [`backlog.md`](docs/agents/backlog.md) first.

**Filing is the skill, not the tracker command** — `to-backlog` picks the lane, labels and finding budget.
Skills are the shady2k-skills plugin, installed from the main checkout (`plugin marketplace add
shady2k/skills`); `setup-shady2k-skills` when one says the install is stale.

## Language

**Every document here is English** — code, comments, `docs/`, specs, commit messages, bead titles and
bodies. **Speak to the developer in their language.**

## Repository layout

`docs/` — `vision.md`, `architecture.md`, `decisions/` (ADRs), `agents/`. `contracts/` — one JSON
Schema per JSON-RPC result shape. `CLAUDE.md` points here; code directories follow its module map. **Stack:**
Go backend + TypeScript frontend (CodeMirror 6), Wails v3 shell, one WebSocket — binary data plane + JSON-RPC
2.0 control plane (AD-1).

## The tracker: `br`

**`br` never runs git — that is the design.** Its state lives on `refs/tracker/state`, one working copy per
machine at `$XDG_STATE_HOME/nocx/tracker`, reached through `.beads` in every checkout and worktree.

- **Publishing is the `tracker-sync publish` command, never a commit of a tracker file**, and only your own
  delta:

  ```bash
  node scripts/tracker/tracker-sync.mjs publish --repo "$(git rev-parse --show-toplevel)" \
    --recipe scripts/tracker/trackers/br.mjs
  ```

- **`br sync --merge` only when both copies changed the SAME records.** It tombstones every issue your database
  holds that the JSONL lacks — a database merely ahead, or a bead the JSONL never saw, is deleted;
  `--reconcile-additive` adds without deleting.
- **A claim is refused while somebody else holds the bead**; a coordinator claims for a worker with
  `--actor <worker>`.
- **TodoWrite, TaskCreate and markdown TODO lists are forbidden**; `br` tracks your checklists.

## Your machine is not the product's

- **Your dev profile is not the installed app's**: `make dev`, `make dev-web`, `make build` and Playwright all
  resolve `nocx-dev`.
- **A dev build logs everything, including what you typed** — `log.Sensitive` redacts it only in a shipped
  build. `~/.local/share/nocx-dev/nocx.log` **is not a file to paste into an issue, bead or PR.**
- **The e2e suite gets a disposable `$HOME`**, but **`$HOME` cannot move a per-user OS service** — so the
  keystore stance is DECLARED before anything is built (design D10) and `app.New` refuses an undeclared test.
- **Where heavy suites run is the developer's choice; the containerized runners are the default** because
  they mirror CI; run e2e there. **Its failure set is not CI's**: a failing spec prints its own context, and CI
  is truth.
- **The team starts perf and soak profiles one at a time.** A profile holds a runner slot for tens of
  minutes against a twenty-job account limit, so outside a release window the team runs one at a time and
  starts the next only when the previous has finished; during a release check, none starts. The peak slot
  count and the `changes`/`ci-pipeline` wait are written down on the first two natural consecutive runs —
  nothing is started for the measurement's sake. The 837 slot-minutes measured in the window of 13 December
  are the historical loss, not a confirmed saving and not a promise of zero waiting.

## How we work

1. Run `take-task` for the next admitted task.
2. Read the relevant `AD`(s) before touching a boundary.
3. **TDD**: red → green → refactor. The failing test comes first.
4. Keep it green: `pre-commit` is static and takes seconds.
5. Update the bead; record any non-obvious decision as an ADR in `docs/decisions/`.

## Session completion

Subordinate to whatever the user asked for; `br` will not run any git step.

1. **File retained discoveries through `to-backlog`**, which decides their lane and budget.
2. **Run the quality gates** if code changed (see [Git authority](#git-authority)).
3. **Accept and close through `close-out`**, never because implementation ended; handed-in work keeps
   `submitted` or `implemented` until acceptance, **an external wait gets a durable record**, and **unfinished
   work is released** the moment its holder stops, or `br ready` never shows it.
4. **Publish only your tracker delta** — the store can hold another agent's work — and **write down anything
   that was bought** here, under the three tests in [`engineering.md`](docs/agents/engineering.md).
5. **Hand off through `handoff`** — evidence, tracker status, branch and blockers.

## Testing: five rules, each bought by a green suite over a broken product

1. **A test asserts what a user can do, not what the code does** — through the seam a person reaches, from
   the state a user starts in, to the result that appears afterwards.
2. **Every epic that is not a chore proves its happy path** — one sentence naming what a user can do that
   they could not before, and one check watching them do it end to end, written when the epic is created.
   **`deadcode` and coverage are floors, never criteria; neither reports a missing feature.** Ask
   `deadcode -tags gtk3 -whylive '<symbol>' ./...`, never `-filter`: RTA hides a dead method behind an
   interface, and AD-8 puts every module behind one.
3. **Test the failure paths, and state invariants as intervals** — every external call has a failing test, an
   invariant names both ends, and every "returns an error when…" has a paired "and on a normal machine it
   succeeds".
4. **Do not let the author of the code be the only author of its tests** — criteria as assertions in the bead;
   where a defect is costly, someone else writes them from the spec.
5. **The wire is a party to the contract**: each result shape is declared once in `contracts/` with
   `additionalProperties: false` and an explicit `required`, and a method you add or change gets its schema in
   the same commit. Renderer types are generated, committed and never hand-edited; `npm run contracts:check`
   proves they match, `…_DTOConformsToContract` the marshalled Go struct, `…_OverTheWireConformsToContract`
   **the real result, off the real socket**.

**A soft degrade must be visible in the product, not only in a log.** **After an asynchronous action assert
through a waiting matcher on what it produces**, never a single read. **A test may not depend on timing.**

## There is no "not ours"

**"Not mine, it was already broken" is not a finding and never an answer.** Whoever looks at the broken thing
owns it: name the failing assertion, say where it lives, then fix it. "A bead already tracks it" is no licence
to walk past the red, and the rule binds a coordinator as hard as a worker. Fix the adjacent broken thing, not
the adjacent feature; **when you cannot fix it**, say what is left and what it takes. **A rerun is legitimate
exactly once**; **a flake is a defect, not weather** — never a wider timeout or a retry, but a **known flake
quarantined by its open bead** (`{test, bead}` in `docs/testing/quarantine.json`).

## Before you fix anything

A bug report is a symptom, not a mandate to edit. Five checks, in order:

1. **Already filed?** `br list --label <area> --status all`, then `br search <phrase> --all` — the bare form
   **hides closed matches**; search the behaviour, not your name for it, then **confirm against the tree**.
2. **Deliberate?** `docs/vision.md` and the owning epic say what is explicitly out.
3. **Which `AD`?** Check before, not after.
4. **Decided in an ADR?** **An accepted ADR is never edited — a change is a NEW record superseding it**,
   with a freshly drawn eight-character Crockford base32 identifier.
5. **Is the code reachable?** A file on `main` is not a feature: `deadcode`, who constructs it, and
   `internal/app/app.go`. **A `TODO` is not a task — file the bead.**

**The five checks gate the brief, not the diff:** a brief names the `AD`s and ADRs it touches first. **Before
you investigate:** read what was already tried, diff a branch against `main` first (`git diff
origin/main...HEAD -- <path> | grep '^-'`), and **detach long runs with `setsid`, never `nohup`**.

## What to work on next

Asked to "keep going", use `take-task`; its commands and claim protocol live in
[`backlog.md`](docs/agents/backlog.md).

- The feature must have an owner; never `--claim` a container as a worker task.
- **Only real prerequisites or file conflicts block work**, on the consuming leaf; priority is not a
  dependency and **`blocked` is computed, never stored.** Do not bypass a real blocker: with no admitted leaf,
  preserve handed-in results or `handoff`, and do not widen the slice.
- **Where a bug goes is decided by `to-backlog`**; a scope change needs the owner.
- **One area label per bead, from the closed list in
  [`work-selection.md`](docs/agents/work-selection.md)** — the area that owns the behaviour, never a second
  one; triage labels are a third axis ([`triage-labels.md`](docs/agents/triage-labels.md)).
- **`in_progress` means a worker is holding it now**; handed-in work is `submitted` or `implemented`, which
  `br` refuses to set without the record. **An epic's timestamp is not its liveness** —
  `br show <epic> --json | jq '.[0].rollup'`.
- **Close with evidence a stranger can check** — a file, symbol, test or commit; re-read the tree before
  believing a bead's notes.
- **A feature is one root epic whose DONE WHEN is what the owner can do**; stages are its epic children and
  work hangs under the stage it serves (`scripts/feature-status.sh <root-or-words>`). **Never put a `blocks`
  edge on a root or stage** — a blocked parent hides every child from `br ready`.

## Git authority

- **Get the Development Coordinator's explicit agreement, recorded on the tracked work, before opening a
  PR** that changes an invariant in `docs/milestones/`, raises any gate limit (including the finding budget),
  or contradicts a charter without editing its file. **The owner decides architecture, goals, scope and
  priorities.**
- Agents have **standing authority to commit and push** tracked work, `close-out`, tracker export and quality
  gates; commit only what this agent wrote, and branch first on `main`.
- **A PR whose required checks are all green is merged by the coordinator, without separate owner approval.**
  A check red or pending is never merged; `--no-verify` and force-push to `main` are the owner's alone.
- **Run the gate CI runs, not a subset:** `make ci-full`, `make ci` (host gates), `./scripts/ci-linux.sh`,
  `./scripts/ci-frontend.sh`, `./e2e/run-in-container.sh`; `make ci` alone is **not** the gate.
- **The gate belongs to whoever integrates, and to nobody else.** A worker runs the unit tests for the files
  it changed; the coordinator runs all of it **once, on the merged tree, before `git push` to `main`** —
  unless nothing can touch product code (documents, `.beads/`, `.githooks/`, tooling), which owes review and
  its own tests. **A red merged gate goes back to the worker** — or to whoever resolved the conflict, when
  the defect exists only in the merge — so worktrees stay.
- **`backend` is the one job with no container**: `internal/pty` hangs on a developer Mac while green in CI,
  so read a local red against that. CI is the source of truth.

## Every commit names its bead

```
<type>(<scope>): <imperative subject, lower case, no full stop> (<bead-id>)

<body: what was wrong, what changed, and why this way rather than the obvious
alternative. Wrap at 80. Prose, not bullets — a bullet list loses the reasoning.>

Co-Authored-By: ...
```

- `<type>` — `feat`, `fix`, `refactor`, `test`, `docs`, `build`, `chore`, `perf`; `<scope>` — the module.
- `(<bead-id>)` ends the subject, several when one commit closes several; ids referenced but **not** closed
  go in the body. **No bead?** Then there is no task — file one first.
- **Every release updates the README**: status line names the version and links its notes.

The commit convention is how delivery is traced from code to the tracker; review checks that a commit
names its leaf task.

**The agent platform baseline is not yours to link.** A Multica run starts with `chore(agent): baseline — the
task worktree started here`, whose tree equals its parent's; that branch is a delivery scratch, never the pull
request. Publish with `node scripts/agent-pr-branch.mjs <branch-name>`: it drops that baseline only, cuts
commits in a linked worktree and pushes
with `--force-with-lease`.

## Engineering rules (non-negotiable)

- **Interface-first + DI**: every module behind an interface, wired at one composition root.
- **Quality gates from every commit** — format, lint, test; Go and TypeScript alike.
- **Observability**: `log/slog` behind the logging interface, never `fmt.Println`; the logger comes from
  `log.From(ctx)` (`internal/log`), never a stored field — module, request, trace and span arrive from the
  context, not from the call site — and a ratchet refuses a call that does not. In a test use
  `internal/log/logtest.New(t)`.
- **Clean-only**: no compatibility shims, no dead code, no quick-win hacks. YAGNI.
- **Respect the spine**: never wrap PTY bytes in JSON-RPC (AD-1), session-id is server-authoritative (AD-7),
  and the session runtime's emulator owns the VT stream — read AD-6 in `docs/architecture.md`, where ADR-0066
  superseded "the backend never sniffs the byte stream". An `AD` is changed there, not routed around.

**Look for the existing answer before you write a second one** — grep the concept, not your name for it;
can it be extended? **Two surfaces may never own the same input.**

**Before you build a UI component, read [`frontend/src/ui/README.md`](frontend/src/ui/README.md) and list
`frontend/src/ui/`.** Import the kit if it has it, extend it there if close; a truly new one goes into `ui/`
with its CSS in `styles/components/`, an identity class, a test and a README row. A surface **places** a kit
component and never **repaints** it — repainting means a missing variant.

## Agent skills, and this file's authority

`docs/agents/` is the skills' view of this file: [`issue-tracker.md`](docs/agents/issue-tracker.md),
[`triage-labels.md`](docs/agents/triage-labels.md), [`domain.md`](docs/agents/domain.md),
[`backlog.md`](docs/agents/backlog.md). They restate; this file wins. Translate a skill's tracker command to
`br` and believe the binary; `beads-superpowers` **must be disabled**, or its hook calls the retired `bd`.
