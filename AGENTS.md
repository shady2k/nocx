# AGENTS.md — Working rules for AI agents on `nocx`

`nocx` is a local-first, Warp-style terminal (Go backend + TypeScript frontend + Wails v3
desktop). This file is the operating contract for **any** AI agent contributing to the
repo. Read it before writing code.

Every rule here was bought by a failure. The failures themselves are not repeated here —
they are in `git log` for this file, where they cost nothing to carry. What is here is the
rule and the reason it is not a preference.

## Read first

- [`docs/vision.md`](docs/vision.md) — what we're building, MVP scope, roadmap.
- [`docs/architecture.md`](docs/architecture.md) — the spine: invariants `AD-1`…`AD-10`,
  module boundaries, the WebSocket protocol. **The ADs are binding.**
- [`frontend/src/ui/README.md`](frontend/src/ui/README.md) — before any UI element.
- [README setup](README.md#agent-tooling) — the toolchain and the agent tooling.
  `make init` installs none of it.

The backlog lives in **beads** (`br`), not in prose.

**Fresh clone:** install the tooling, then `make init`. The backlog comes from
`refs/tracker/state`, and `make connect` builds this machine's SQLite copy from it.

## Work goes through the skills

All retained work and commits belong to tracked tasks. File discoveries through
`to-backlog`; implement through `take-task`; close only after stage acceptance
through `close-out`. Read Backlog integration in
[`docs/agents/backlog.md`](docs/agents/backlog.md) before writes. When a skill reports
the installation is out of date, run `setup-shady2k-skills`.

**Filing is the skill, not the tracker command.** `to-backlog` picks the lane, sets the
finding and milestone labels and counts the finding budget; a bare `br create` does none
of that. Every `br` command later in this file is how the tracker works, not a licence to
go around the skill that decides where the work belongs.

This repository works through the shady2k-skills plugin. Install it once, from the main
checkout, then run setup in a new session of that agent:

- **Claude Code:** `claude plugin marketplace add shady2k/skills`, then
  `claude plugin install shady2k-skills@shady2k --scope project`. Invoke skills with its
  namespace, such as `/shady2k-skills:take-task`.
- **omp:** `omp plugin marketplace add shady2k/skills`, then
  `omp plugin install shady2k-skills@shady2k` (user scope, omp's default, covers every
  checkout and worktree). Invoke skills by their unqualified name, such as `/take-task`.
- **Codex:** `codex plugin marketplace add shady2k/skills`, then
  `codex plugin add shady2k-skills@shady2k`.
- **Pi:** `pi install git:github.com/shady2k/skills`.
- **Prime Agent:** `prime-agent package install git:github.com/shady2k/skills`.

## Language

**Every document in this repository is written in English.** Code and its comments, this
file, `README.md`, `docs/`, `.internal/` specs, plans and briefs, commit messages, bead
titles and bodies, and anything else a second person reads. The repository has one working
language, and a file that switches is a file half the team skims instead of reads.

**Speak to the developer in the language they used to address you.** A conversation has
exactly one reader and it is theirs. Answering a Russian question in English to satisfy the
rule above is a misreading of it.

The distinction is audience, not formality. If it is committed, it is English. If it is
said to the person in front of you, it is their language.

## Repository layout

- `docs/` — `vision.md`, `architecture.md`, `decisions/` (ADRs).
- `contracts/` — one JSON Schema per JSON-RPC result shape.
- `AGENTS.md` — this file. `CLAUDE.md` only points here.
- Code directories follow the module map in `docs/architecture.md`.

## The tracker: `br`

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

## Code search

Use `grep`, `glob` and reading the file to answer _does this exist, and who calls it_.
For history, risk and module relationships, inspect git history and the code directly.
Do not rely on generated summaries as facts about the tree; confirm claims against source.

## Your machine is not the product's

**Your dev profile is not the installed app's.** Anything you build or run from this repo —
`make dev`, `make dev-web`, `make build`, and the Playwright suite, which launches a backend
of its own — resolves `nocx-dev` rather than `nocx`, because the directory is chosen by the
build tag and only `-tags release` picks the shipped one
(`internal/storage/appdir.go`). So a dev stand starts with no profiles and no vault, and
that is correct: before it, an e2e run wrote the developer's real settings and reset their
theme on every pass. If you want your real SSH profiles in the dev stand, copy them across
by hand — nothing migrates them for you, and nothing should.

**A dev build logs everything, and that includes what you typed.** The default level is
the BUILD's (`internal/log`'s `DefaultLevel`, split on the `release` tag), so a dev stand
writes debug from its first line without being asked — the owner's decision of 2026-09-10,
because a debug line nobody can reach without a restart is a debug line nobody writes.
The data plane's arrival log (`internal/transport/ws.go`) is one of those lines, and that
plane carries exactly what the person at the keyboard pressed: every password typed into a
running `ssh` for a host nocx holds no credentials for. `log.Sensitive` still redacts it in
a shipped build, chosen by the build tag and not by the level, so nothing a user runs is
affected. What is affected is `~/.local/share/nocx-dev/nocx.log` on YOUR machine:
**it is not a file to paste into an issue, a bead or a pull request.** Quote the lines you
need.

**The e2e suite gets a disposable `$HOME`.** There is one stand and Playwright owns it
(`e2e/stand.ts`), so the boundary is applied to every backend the suite starts — the shared
one and the ones individual specs raise — by `e2e/home-isolation.ts`, which RAISES rather
than warns if a caller tries to opt out. There is no second path to remember:
`e2e/preflight.ts` refuses a run with `NOCX_WS_PORT` set, because nothing reads it any more
and a run that thinks it is driving a backend of its own is measuring the wrong process.
The boundary is what keeps a run off your settings, your vault documents and your shell rc
files.

**`$HOME` moves directories and cannot move a per-user OS service** — the keychain, the
Secret Service, a launchd agent, D-Bus. `go-keyring` talks to the Keychain service, not to
a directory, and a probe of the system vault provider is a real keychain **write**: under a
disposable `$HOME` with no keychain in it, a read fails silently while a write raises, once
per backend start.

The fix is therefore not isolation but DECLARATION (design D10): the keystore stance is
stated before anything is built, never discovered by writing to one. A Go test that has not
said whether it may reach the OS keystore is refused by `app.New`; a backend binary takes
the stance from its BUILD, so `cmd/nocx-server` compiled without `-tags nocx_login_session`
has no OS keystore to reach and the e2e suite has nothing to remember to switch off. Expect
the next per-user service to arrive the same way.

**Run e2e in the container — it is CI's environment and it is far faster** than a cold
desktop build per spec, because it runs the headless path (`cmd/nocx-server` plus vite).

```bash
e2e/run-in-container.sh                        # whole suite, both browsers
PW_PROJECTS=chromium e2e/run-in-container.sh e2e/sidebar.spec.ts
```

**Its failure set is not CI's, and CI is the source of truth.** The container runs Linux
WebKit at a container-default viewport; the shipped app is macOS WKWebView. Layout-sensitive
specs fail there and pass in CI. Use it to iterate, confirm in CI, and never "fix" a test
that is only red in the container without working out which one is lying.

**A failing e2e test prints its own context, at the moment it fails** (nocx-n14oo.11): the
backend log lines its own connection caused (matched by a `trace_id` the harness mints per
test and the renderer sends as `traceparent`), the browser console, the control-plane's
JSON-RPC frames, and the accessibility snapshot — all in the reporter output, with no
artifact download needed. Read that block before forming a hypothesis; it is usually the
whole answer, and guessing from the DOM or re-running locally to reproduce what the block
already said is the failure mode this exists to end.

**On macOS a temporary directory is reached through a symlink, and git answers the
RESOLVED spelling.** So a test that compares two paths puts the directory behind a symlink,
or it agrees with the product on a machine where both spellings are the same and disagrees
only on the platform we ship. Measured 2026-09-19/20 (`nocx-xn63t.1`, PR #208): six sites
compared paths — the record's own boundary, the removal, the sweep, the close, the store's
SQL keys and the tests' own expectations — and every one was green on Linux and wrong on
macOS, where the removal refused every checkout as "not ours", the close answered "could
not read this checkout" instead of "it holds uncommitted work", the sweep could remove a
checkout a live pane was standing in, and a removal could answer removed while removing
nothing. Four of that stage's five CI rounds were this one defect. The code half is settled
— one canonical owner for the spelling, per "Look for the existing answer" below — and the
half no assertion can carry is the test: **put the directory behind a symlink, and the
Linux run fails too.**

## Where heavy suites run

**Where heavy suites run is the developer's choice.** The containerized runners are the
project's default — `./scripts/ci-*.sh` and `e2e/run-in-container.sh` — because they mirror
CI. If `AGENTS.local.md` exists at the checkout root, read it — it holds this machine's own
setup and is never committed.

## How we work

1. Run `take-task` for the next admitted task — see [What to work on next](#what-to-work-on-next).
2. Read the relevant `AD`(s) before touching a boundary.
3. **TDD**: red → green → refactor. The failing test comes first.
4. Keep it green, and let the gate cost what it is worth. `pre-commit` is static and takes
   seconds — formatting, linting, the ratchets, the wire contracts, the type checkers — so
   committing in small steps stays cheap. `pre-push` runs no product tests: it checks
   the task links of the commits it introduces. The suites remain one command away by hand
   (`.githooks/containerized-tests.sh`); CI and the merged-tree gate check product behavior.
5. Update the bead; record any non-obvious decision as an ADR in `docs/decisions/`.

## Session completion

Subordinate to whatever the user actually asked for. `br` will not do any of the git
steps for you.

1. **File retained discoveries through `to-backlog`**, which decides their lane and budget.
2. **Run the quality gates** if code changed. Which ones, and whose job they are, is under
   [Git authority](#git-authority): a worker runs the unit tests for what it touched, the
   coordinator runs `make ci-full` on the merged tree — unless nothing in it can touch
   product code, which owes review and its own tooling's tests instead.
3. **Accept and close through `close-out`**, never merely because implementation ended.
   Preserve `submitted` and `implemented` results waiting for integration or acceptance.
   Release unfinished work when its holder stops; an external wait needs a durable record.
4. **Publish only your tracker delta**, using the integration's publish procedure. The
   machine's store can contain another agent's unpublished work, so publish the ref, never
   a code-tree file.

5. **Write down anything that was bought.** If something in this session cost a
   measurement or a wrong turn and is not derivable from the repository, it goes in this
   file, which has the three tests. Nothing does this for you: a session transcript
   is a record of what you did, not a rule anybody will review.
6. **Hand off through `handoff`** — evidence, tracker status, branch and actionable blockers.

## Testing: five rules, each bought by a green suite over a broken product

**1. A test asserts what a user can do, not what the code currently does.** Exercise the
feature through the seam a person actually reaches — the button exists, it is enabled from
the state a user starts in, activating it reaches the client method, and the result appears
afterwards. A test written by reading the implementation cannot report a missing feature; it
can only confirm that what was written does what it was written to do.

> The connection manager once shipped with no way to create a group, behind a fully green
> frontend suite in which every test mounted the component and asserted what it rendered.
> Every unit was correct and the user's task was impossible.

**2. Every epic that is not a chore proves its happy path.** Name in one sentence what a
user can do that they could not before, and close the epic only when one automated check
has watched them do it end to end. Write that check when the epic is created — by the end
you know what the code does, and that is the knowledge that makes you write the test the
implementation passes. `cmd/nocx-server` runs the real backend headless — the shipped
coordinator, not a harness beside it — so there is no excuse about the harness.

**`deadcode` and coverage are floors, never criteria. Neither can report a feature that is
missing — only that written code is used.**

> An epic called "your commands survive a restart" shipped an encrypted store, a key
> lifecycle, a retention policy, a query method with a schema and a page of Settings
> controls. Its `Add` had no caller outside its own tests: no command was ever recorded. The
> acceptance criterion was "`deadcode` is empty", and it was — a reachable read path hid an
> unreachable write path in the same package. A worker had reported "production wiring is
> blocked"; the next round said "deadcode empty" and it was read as "history works".
> **A reported blocker becomes a bead with a dependency edge in the same minute, or it
> evaporates between rounds.**
>
> Same epic, second way: the key package had a test for every failure path and none
> asserting the key is obtainable on an ordinary machine — where it never was. **For every
> "returns an error when…" there is a paired "and on a normal machine it succeeds".**

**Ask `deadcode -whylive <symbol>`, not `deadcode -filter <package>`.** `deadcode`'s RTA
marks every method reached through an interface as reflection-reachable, so on the packages
we most want to check the filter form has always printed nothing and cannot be made to
print anything. A criterion written on it is not merely satisfiable while the write path is
dead — it is unfalsifiable. `-whylive` answers the question actually being asked, and the
contrast is what makes it evidence:

```
deadcode -tags gtk3 -whylive '…/internal/content.sqliteContent.Submit' ./...
  → main → App.Run → … → sqliteContent.Submit        # wired
deadcode -tags gtk3 -whylive '…/internal/content.sqliteContent.AddEdge' ./...
  → "reachable only through reflection"              # not wired
```

Note `-tags gtk3`, without which cgo fails on Linux before `deadcode` reaches our code.

**The blind spot is RTA's, so the ratchet has it too.** Measured with three probes in one
run: a plain unwired function **is** reported; the same shape wired from one call site is
not; and a dead **method on a type reached only through an interface** is **not reported
either**. That third case is most of this codebase, since AD-8 puts every module behind an
interface.

**Therefore: `deadcode` can tell you a symbol is dead. It can never tell you a feature is
wired.** For that, name the seam and ask `-whylive` for it, or write the test that watches a
user do the thing. On an interface-first codebase, rule 2 is not a supplement to the
ratchet; it is the only check that works.

**3. Test the failure paths, and state invariants as intervals.** For every external call
your code makes, there is a test where that call fails — mechanical, cheap, and the single
highest-yield check we have. For a procedure touching several stores, enumerate the partial
failures: a middle step fails — what is now true on disk, in the keychain and in memory,
and how does the next start recover? And write invariants with **both ends**: not "`Create`
writes `PhasePrepared` before calling the provider" (a moment) but "the record exists from
before the write until metadata references the secret" (a span). If you cannot name the
closing event, you do not yet understand the invariant.

> `internal/vault` was clean under `go vet`, `golangci-lint` and `-race`, with a full suite
> behind it. An adversarial read then found ten defects, two release-blocking — a `Setup`
> that returned while holding its mutex, deadlocking everything after it, and a `Create`
> that deleted the journal record it had just written. No test made a dependency fail, and
> every deadlocking return had zero coverage. A criterion that named only the start of the
> interval bought a test that guarded only the start.

**4. Do not let the author of the code be the only author of its tests.** A test written by
the implementer in the same pass encodes the implementer's model, including the parts that
are wrong — the code and the test agree, and are wrong together. Cheapest fix, almost always
worth it: **write acceptance criteria as assertions rather than prose**, in the bead itself.
Expensive and reserved for code where a defect is costly (the vault, the updater, the
transport): have someone who did not write the implementation write the tests from the spec.
That second reading found most of the vault defects above, for one round trip.

**5. The wire is a party to the contract.** Every JSON-RPC result shape is declared once, as
a JSON Schema in `contracts/`. The renderer's types are **generated** from it (committed,
never hand-edited); the Go side is **validated** against it. `additionalProperties: false`
plus an explicit `required` is what makes it exact — a schema without both is theatre. Three
checks, and the third is the point:

- `npm run contracts:check` (pre-commit) — the committed generated file matches the schema.
- `…_DTOConformsToContract` — the Go struct marshals to something the schema accepts.
- `…_OverTheWireConformsToContract` — **the real result, off the real socket**. A test that
  validates a payload the test itself built proves the struct is well-formed, not that the
  server sends it.

`contracts/` is filled in **as methods are touched** — a method you add or change gets its
schema in the same commit. See `contracts/README.md`.

> `vault.status` had never sent `defaultProvider`. The renderer's type declared it, the
> Vault page read it every render, and the setter wrote a value nobody could read back. Both
> suites were green: Go tests decode into anonymous structs naming the fields that test is
> about, with no assertion for "and nothing else", and the frontend's hand-written fixtures
> were written _from the interface_, so they contained the field because the renderer wanted
> it.

**A soft degrade must be visible in the product, not only in a log.** A store failing to
open is a `slog.Warn` while Settings goes on offering a toggle, a retention age and a budget
that govern nothing. A silent degrade the UI contradicts is how a feature that does not
exist survives a release.

## There is no "not ours"

**"Not mine, it was already broken" is not a finding, and it is never an answer.** Whoever
is looking at the broken thing owns it — a red CI job, a failing local test, a defect
noticed in passing, a bead somebody else filed weeks ago, a feature adjacent to the one you
were sent to build. The repository has one queue and everything in it is ours.

Establishing that a defect predates your branch is still worth doing — but as the FIRST
line of the diagnosis, never as its conclusion. It tells you where the defect lives; it
does not tell you to stop. So the shape of the answer is always: name the failing assertion
or the wrong behaviour exactly, say where it lives (`git diff origin/main...HEAD -- <path>`
settles "did I bring this"), and then fix it. If a bead already owns it, work that bead —
another "occurrence" note is worth less than one line of fix.

**"A bead already tracks it" is not a reason to leave it either — and neither is "another
epic owns it".** A bead is where the fix is recorded, not a licence to walk past the red.
**The rule binds a coordinator exactly as hard as a worker:** a brief or a review never
tells a worker to leave a failing test alone. If the worker found it, the worker fixes it or
reports why it cannot; if it lands in a package someone else is mid-flight in, the
coordinator dispatches the fix in the same minute and names who has it.

> 2026-09-15 (`nocx-gantk`). A worker reported a real-helper test in `internal/app` red on
> the unmodified baseline. The coordinator's review answered "tracked under
> `nocx-6q1uh.14`, leave it alone" — and that bead named a different test. The failure was
> filed nowhere, and the answer would have carried it into the merged tree.

This is about BREAKAGE YOU HAVE ENCOUNTERED, and it does not license widening the task you
were given. New work still comes off the queue, and a brief still means what it says. The
distinction: nobody asked you to build the adjacent feature, and everybody expects you to
fix the adjacent thing that is broken.

**A rerun is legitimate exactly once**, to see a failure a second time. A green rerun is not
evidence the defect is gone, only that it did not fire. **A flake is a defect, not weather:**
a test that fails occasionally is reporting a real race, in the product or in itself, and
the run that passed is the one that got lucky. Never "fix" it by widening a timeout or
adding a retry — that converts a report into silence, which is the failure mode the testing
rules exist to prevent.

**A known flake is quarantined by its bead, never by a retry**
([ADR-xf4p9fzd](docs/decisions/xf4p9fzd-a-flaky-test-is-quarantined-by-its-open-bead.md)).
File the flake, then add `{test, bead}` to `docs/testing/quarantine.json` with the key the
suite printed (`go:<TestName>` or `e2e:<spec> › <title path>`, no line numbers). A commit
that only adds an entry names the bookkeeping task publishing it, never the flake's bead:
`merged-but-open` reads a header id as the leaf landing, and the bead must stay open for the
entry to protect anything ([ADR-h1n5ren6](docs/decisions/h1n5ren6-a-quarantine-commit-names-the-bookkeeping-task.md);
the rules are in [`docs/testing/quarantine.md`](docs/testing/quarantine.md)). A pull
request's own CI then accepts a red job whose every failed test is quarantined by a bead
that is still open
([ADR-0bawnmfg](docs/decisions/0bawnmfg-a-pull-requests-ci-honours-the-test-quarantine.md));
the stable promotion reads no pull request's CI at all, because the owner's trial of the
nightly is the release's authority
([ADR-gvnw2nv8](docs/decisions/gvnw2nv8-a-stable-promotion-trusts-the-owners-trial.md)):
each gated job's last step compares the failures it already printed with this file, passes
while printing every quarantined one with its bead, and stays red on anything else. Closing
the bead ends the protection by itself. The entry is not the fix — the bead still has to be
worked, under every rule above. Measured 2026-10-29: 17 flakes fixed in
one day and a fully green product run about one in five, which is what roughly 340 e2e tests
at half a percent each predict.

**After an asynchronous action, assert through a waiting matcher on what that action
produces, never by reading a value once.** Eight of that day's seventeen were tests, not
products, and all eight had this shape: sleeping one poll interval when the next poll is due
two intervals later; counting notifications the moment the record that precedes them landed;
reading `document.activeElement` in one browser round trip and typing in the next while the
product's focus repair ran between them; reading the activity bar before the app had
connected. No `sleep` appears in any of them — which is why "a test may not depend on timing"
did not catch them. The rule is about the moment, not the clock: `expect(locator).toHave…`,
`waitFor`, `waittest.WaitFor` on the observable the action causes, and an assertion about a
premise made at the event that consumes it.

**When you genuinely cannot fix it in this session** — the cause sits in a package another
worker is mid-flight in, or the fix is an epic — say that IN THOSE WORDS, with what you
found, what is left and what it would take, and ask. That is a report. "Not ours" is not.

## Before you fix anything

A bug report is a symptom, not a mandate to edit. Five checks, in order — skipping them is
how two agents ship two answers to one question.

1. **Already filed?** Area first — it is the only listing short enough to read whole:

   ```bash
   br list --label <area> --status all
   br search <phrase> --all              # then words, for the bead filed in other words
   ```

   **`br search` HIDES closed matches unless you pass `--all`**, and it says so in one
   line under the results that is easy to read past. For "has this already been fixed"
   the closed ones are the entire answer, so the bare form answers the opposite of the
   question you are asking. Measured 2026-09-20: a concurrency defect recovered from an
   abandoned worktree was filed as new, with a fix and a test, after a search that
   printed `note: 8 closed match(es) hidden`. It had been fixed the day before — the
   bead was closed, the commit was an ancestor of `main`, and the recovered file was
   byte-identical to `main`'s. **Then confirm against the tree**, which settled it in
   one command: `git merge-base --is-ancestor <commit> origin/main`, and a `git diff`
   of the file against `origin/main`.

   A hit is not automatically your task — read it. It may be claimed, blocked, or record
   that the behaviour is deliberate. Work the existing bead rather than opening a second.

   **Search for the behaviour, not for your name for it.** Duplicates here are rarely
   near-copies — the same defect gets filed twice in two paraphrases, by a filer who did
   search. When you cannot phrase it two ways, read the whole area listing instead; that is
   what the area label is for.

2. **Deliberate?** `docs/vision.md` and the owning epic say what is explicitly out. The
   empty "Sessions" panel is a placeholder a comment in `main.ts` declares; "fixing" it
   invents a feature nobody asked for.

3. **Which `AD`?** Check before, not after. A fix that routes PTY bytes through JSON-RPC or
   lets the backend sniff the stream is not a fix.

4. **Decided in an ADR?** `ls docs/decisions/`. Re-deciding a settled question inside a
   bugfix is how it stops being settled.

   **An accepted ADR is never edited. A change is a NEW record that supersedes it.**
   The owner's rule, 2026-09-10. An ADR is evidence of what was decided and why, at a
   date — edit it and the evidence is gone, while every citation written against it now
   points at a decision nobody took. The index already carries the spelling
   (`Superseded by ADR-zv62fyqg`, and `Accepted (§7 superseded by ADR-0027)` where only a
   section moved), so this costs one row. The new record names what it supersedes and
   why the old answer stopped holding; citations elsewhere — `contracts/`, code
   comments, protocol docs — move to the new identifier in the same commit.

   **A new record's identifier is drawn, never counted** — `node .githooks/adr-identifier.mjs`
   prints one, the file becomes `docs/decisions/<identifier>-<slug>.md`, and `INDEX.md`
   takes the row in its date slot. A number is what two branches used to take from under each other, and the
   renumber that repaired it stranded every citation written in between
   ([ADR-zv62fyqg](docs/decisions/zv62fyqg-a-new-records-identifier-is-drawn-never-counted.md)).
   Records 0001–0105 keep the numbers and filenames they were written with: an accepted
   record is never edited, and a citation to a number has to go on resolving. So both
   spellings are live — a supersession written before the draw still names a number
   (`Superseded by ADR-0049`) — and what a reader needs is the record the citation
   points at, never the era it was written in.

   This overrules the practice visible in the tree: ADR-0024 carries two `## Amendment`
   sections written into the record itself. Do not copy them. They are what the rule
   was made against.

5. **Is the code reachable?** A file on `main` is not a feature in the product.

   ```bash
   deadcode -filter 'nocx/internal/<pkg>' ./...              # unreachable from main()
   grep -rn "New<Thing>(" --include=*.go . | grep -v _test   # who constructs it?
   ```

   Read `internal/app/app.go` and confirm the thing is wired in. Then check the other
   direction too — rule 2 above: a package can be reachable and still have a dead half.

   When you are the one PLANNING the work, this check has a second edge: a task that adds a
   Go package lands together with the wiring that makes it reachable, or its commit cannot
   pass the deadcode ratchet at all. The gate is the hook, not the brief, so a worker cannot
   be briefed out of it — a plan that separates them forces `--no-verify`.

> A closed-unmerged pull request whose commit was already an ancestor of `main` nearly had
> an agent rebuild thousands of lines. Then, the files being on `main` having been
> established, the next claim was "so the vault shipped" — while `deadcode` reported every
> one of its functions unreachable. The tests hid it and the deferral lived only in a code
> comment. **A `TODO` in source is not a task — file the bead before you write the comment.**

### The five checks gate the brief, not the diff

If you are a coordinator writing a brief, a spec or a plan for somebody else to implement,
**the checks above are yours and they apply before you write it.** The brief is where the
architecture is decided; by the time a worker is editing files the decision has been made,
and the checks can only confirm it. "I am not touching code" is not an exemption — it is
the moment the exemption costs the most.

A brief that crosses a boundary **names the `AD`s and ADRs it touches and what they already
decided, before it says what to build.** Checked by eye at review, like the commit-message
rule.

> One session produced three of these. A spec proposed the three techniques ADR-0004 names
> and rejects, in the order it rejects them. A brief told a worker to shell out to per-OS
> network tools on the local machine, against "Interface-first + DI" and against a package
> that already solves that per-OS problem here. A report to the owner claimed nocx never
> deploys a binary to a remote host, while `architecture.md` defers exactly that helper and
> an `AD` names it a build target. One cause each time: writing from what the conversation
> remembered instead of reading the binding document for the boundary being crossed.

## Before you investigate: two checks that beat reasoning

**Read what was already tried before fighting the environment.** The session transcripts
of every agent on this machine are on disk; reading the relevant one costs seconds.

> A session spent installing Xvfb and rebuilding the OS twice to run Playwright ended when a
> lookup turned up the headless backend — a path needing no display, in the repo the whole
> time.

**When a branch behaves differently from `main`, diff it against `main` first** — before
measuring, instrumenting or theorising:

```bash
git diff origin/main...HEAD -- <path> | grep '^-'
```

> A large refactor silently dropped one subscription, and the symptom was a Playwright click
> timing out on a visible button. Hours of geometry reasoning; the removed-lines diff found
> it in a minute.

**And when a gate fails only for you, suspect how you launched it before you suspect the
code.** A long run wants detaching, and the reflex is `nohup` — which sets SIGHUP to
`SIG_IGN`. That disposition survives `exec`, and Go deliberately preserves signals ignored
at program entry, so it reaches the test binary, the shell an `internal/pty` test spawns
and everything that shell runs. `LocalPty.Close` then cannot hang its program up; the
program keeps the slave open; the master's `Read` never returns; Go defers the real
`close(2)` behind that in-flight read, so the kernel's own last-close hangup never fires
either — and the package deadlocks to its ten-minute panic. **Detach with `setsid` alone.**
It does not touch signal dispositions.

`grep SigIgn /proc/<pid>/status` settles it in one line: bit 0 set means SIGHUP is ignored
in that process, and the mask is inherited, so reading it on a leaked child names the
ancestor that did it.

> 2026-09-06 (`nocx-pibr3`). Three `make ci` runs red on `internal/pty`, 600 s each, on
> `origin/main` and on a branch alike — while the package was green run by hand every
> time. Two causes were written down and committed before the third was measured: five
> leaked `tail -f` from five runs all carried `SigIgn 0x1`, survived an explicit
> `kill -HUP` and died instantly on `kill -TERM`. Removing `nohup` and changing nothing
> else: `ok internal/pty 1.510s`. A worker had already been dispatched to fix the pty.

## What to work on next

Asked to "keep going", use `take-task`. It reads the installation and current slice
before choosing work. Commands and the exclusive claim protocol live in
[`docs/agents/backlog.md`](docs/agents/backlog.md), not a competing workflow here.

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
  module map in [`docs/architecture.md`](docs/architecture.md), then the areas that map
  predates:

  `transport` `session` `pty` `ssh` `shellintegration` `settings` `terminal` `ui`
  `ui-kit` — the module map itself, with `config` under its code name `settings`, and the
  frontend's `ipc` folded into `transport` because one protocol has one owner.

  `remote-host` `assistant` `api` `connmgr` `vault` `sandbox` `lifecycle` `content`
  `workspace` `files` `git` `editor` `update` `coordinator` `notify` `pets` `e2e`
  `infra` `docs` — the rest of the tree. `remote-host` keeps that name, not `helper`,
  because this file and `architecture.md` both cite `br list --label remote-host`.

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
  [`docs/agents/triage-labels.md`](docs/agents/triage-labels.md).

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
   end-to-end check that watches them do it** (rule 2 above). No such sentence means it is a
   chore — label it — or an area of code wearing an epic's clothes.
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

## Git authority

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
[`docs/agents/backlog.md`](docs/agents/backlog.md).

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

## Engineering rules (non-negotiable)

- **Interface-first + DI.** Every module behind an interface, wired at one composition root.
  Depend on abstractions, obey SRP, keep modules trivially replaceable.
- **Quality gates from every commit** — format, lint, test. Go and TypeScript held to the
  same bar.
- **Observability:** structured logging via `log/slog` behind the logging interface — no
  ad-hoc `fmt.Println`. Get the logger with `log.From(ctx)` (`internal/log`), never a stored
  field: it carries module, request id, trace and span from whatever the context holds, with
  no call site passing any of the four by hand, and a pre-commit ratchet refuses a new call
  that does not go through it (`.githooks/check-log-context.mjs`). In a test, get the logger
  from `internal/log/logtest.New(t)` instead of a discard sink: it is private to that test and
  prints itself, grouped by trace, only when the test fails — never hand production code a
  bare `io.Discard`-backed logger again. `go test -tags gtk3 -failfast -run '<Name>' ./<pkg>`
  is the local command that shows a failing test's own debug log this way.
- **Clean-only:** no backward-compatibility shims (greenfield — break and refactor freely),
  no dead code, no quick-win hacks. YAGNI.
- **Respect the spine.** Never wrap PTY bytes in JSON-RPC (AD-1); the backend never sniffs
  the byte stream (AD-6); session-id is server-authoritative (AD-7). If an `AD` is wrong,
  change it in `docs/architecture.md` deliberately rather than routing around it.

### Look for the existing answer before you write a second one

**Before you add logic, find out whether the codebase already answers that question, and
extend that answer instead.** A second implementation of one concept is not duplication you
can clean up later — it is a regression with a delay fuse, because the two agree everywhere
you look and disagree somewhere you did not.

This is AD-8 stated as a working habit rather than a module boundary: one owner per
behaviour, and the owner is whoever already has it. It applies to a predicate, a derivation,
a table or a surface just as much as to a package.

Three questions, before the first line:

1. **Does something already decide this?** `grep` for the concept, not your name for it —
   "is this an ssh context", "which command is this token under", "may this be integrated".
   The existing answer is often two words away under a different word.
2. **Can it be extended?** A table that grows by addition, a parameter, one more variant.
   Extending keeps one truth; adding keeps two and hopes they stay in step.
3. **If it genuinely cannot**, say in the code why the existing one did not fit — the next
   person needs to know it was considered, not guess that it was missed.

**Two surfaces may never own the same input.** If a key, a position or a document state can
be claimed by two components, that is the defect, whichever one wins by evaluation order:
the loser goes on advertising what it can no longer deliver.

> "Am I in an ssh context" had two derivations, one on the completion side and one in the
> editor. They agreed for every case anyone tried and disagreed on exactly one: `ssh` with
> no trailing space, which is the state a user is in when they press Tab **instead of** the
> space. So the suppressed surface un-suppressed itself at the only moment it mattered and
> inserted a saved host over the user's choice. Underneath it, a whole second suggestion
> surface had been kept alive beside the completion dropdown, which already rendered the
> same candidates. The fix was to delete it, and the bug existed only because it had been
> built rather than found.

### Before you build a UI component: read the kit

**Read [`frontend/src/ui/README.md`](frontend/src/ui/README.md) and list `frontend/src/ui/`
first.** The inventory names every component, its identity classes and its variance.

1. **Does the kit have it?** Import it. A "toggle" is `Checkbox variant="switch"`; a status
   message is `showToast`; a titled group is `Section`/`PageSection`. At near-fit, add the
   missing variance as a typed `data-*` rather than forking.
2. **Close enough?** Extend that component in `ui/` — the kit grows by variants, not
   near-duplicates.
3. **Genuinely new?** Into `ui/`: one module, one CSS file in `styles/components/`, a stable
   identity class, a test, a row in the README table.

Never build the control **inside the surface** — a hand-rolled `<div>` with its own colours,
a bespoke button, a "temporary" status div. Each is a second vocabulary for one concept,
which is the defect two whole epics spent themselves unwinding.

A surface may **place** a kit component (`flex`, `margin`, `width`, `order`, `align-self`,
`position`) and may never **repaint** it (`background`, `border`, `color`, `font-*`,
`padding`, `box-shadow`). Wanting to repaint means the component is missing a variant — add
it there. If the kit is genuinely wrong, change the kit deliberately, the way an `AD` gets
changed.

## Stack

- **Backend:** Go — `pty`, `ssh` (`golang.org/x/crypto/ssh`), `session`, `transport`,
  `settings`. One core, multiple build targets.
- **Frontend:** TypeScript, CodeMirror 6 for the editor. The live grid is painted from the
  session runtime's screen frames by the client's cell model and painter
  ([ADR-0072](docs/decisions/0072-xterm-is-removed-first-and-the-interval-record-follows-the-cell-model.md));
  xterm.js is gone from the build (`nocx-zg3k3.8`); `frontend/src/xterm-absence.test.ts`
  keeps it out.
- **Desktop shell:** Wails v3 (macOS first).
- **Transport:** one WebSocket — raw **binary** data plane + **JSON-RPC 2.0** control plane
  (AD-1).

## Agent skills

The `mattpocock/skills` engineering skills and the `shady2k-skills` backlog set read
their per-repo configuration from `docs/agents/`. Four files, and they are the skills'
view of rules this file owns:

| File                                                           | What it tells a skill                                                                                                |
| -------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------- |
| [`docs/agents/issue-tracker.md`](docs/agents/issue-tracker.md) | Issues live in **`br`**, not GitHub Issues and not markdown — the verbs, and the wayfinder mapping.                  |
| [`docs/agents/triage-labels.md`](docs/agents/triage-labels.md) | The five triage roles as `br` labels, orthogonal to the one mandatory area label.                                    |
| [`docs/agents/domain.md`](docs/agents/domain.md)               | Single-context: this file is the `CONTEXT.md`, and ADRs are in `docs/decisions/`, never `docs/adr/`.                 |
| [`docs/agents/backlog.md`](docs/agents/backlog.md)             | The backlog integration: the gate and its config, the commit-link check, execution settings and the `br` operations. |

They restate; they do not decide. Where one disagrees with this file, this file wins and
the `docs/agents/` copy is the bug.

## This file wins over a skill

A `beads-superpowers` install from an older setup is not to be used here. Its tracker half
was written for the retired Go `bd` under a different binary name, and its `SessionStart`
hook calls `bd` when it finds one on `PATH` or offers to install it, so a session begun with
the plugin active sends an agent back to the retired binary. Disable the plugin in your
agent; the skills this repository works through — `shady2k-skills` for the backlog and
planning, `mattpocock/skills` for engineering practice — are installed on their own, and
nothing replaces the hook.

Where a skill does carry a tracker command, **translate it to `br`.** One does not survive
the rename: publishing is the `tracker-sync publish` command above, never a commit of a
tracker file.

The official `br` skill is installed too and carries the same kind of leftovers — config
keys that do not exist in `br config schema`, an id prefix that was never ours, and a guide
that suggests committing the export. Believe the binary over any skill, and this file over
both.
