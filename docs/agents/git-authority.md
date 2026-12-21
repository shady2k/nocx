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
- **A commit that only moves other tasks names the bookkeeping task.** Put the ids
  of any deferred, relabelled, reparented or published tasks in the body.
- **Every release updates the README** (owner, 2026-10-26): its status line names the
  released version and links that version's notes in `docs/release-notes/`, and any install
  or feature text the release changed is changed with it. The README still said `v0.6.1`
  after 0.7.0, 0.7.1 and 0.7.2 had shipped. The promotion refuses a version the README's
  status line does not name (`nocx-1ebrs.35.3`).

Review checks that each commit names its leaf task.

### The agent platform baseline is not yours to link

A Multica task run begins in a private worktree on a branch whose first commit the platform
writes before any work exists:

```
chore(agent): baseline — the task worktree started here
```

This empty commit belongs to the workspace run. Keep it on the run branch and
leave it out of the pull request history.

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
pushes with `--force-with-lease`. The publisher leaves the run checkout intact.

Add tests for repository tools to the relevant test invocation in the `ci-pipeline`
job of [`ci.yml`](../../.github/workflows/ci.yml). The `Workflow decision and refusal
tests` step runs the workflow and repository-tool tests on pull requests.

The GitHub App token cannot push changes under `.github/workflows/`. Publishing
a change there needs a credential with workflow write access and the
`.github/CODEOWNERS` review.

### Deterministic merge gate (`nocx-dc935`, `nocx-sasr4`)

Measured 2026-12-21 via read-only GitHub API: `shady2k-dev-bot` lacks `Administration: Read`
(HTTP 403 on `/branches/main/protection`, GraphQL `branchProtectionRules`, and
`/actions/permissions`) and `Workflows` (`nocx-vh2hr.1.38`), while `allow_auto_merge` is `true`
and `GET /repos/shady2k/nocx/branches/main` reports `protected: true` with
`required_status_checks.enforcement_level: "off"`. Recent merged PRs (`#1277`–`#1284`) carry
no `APPROVED` GitHub review event, PR `#1161` was merged by `shady2k-dev-bot[bot]` with no
review event, and PR `#1061` was merged by `shady2k-dev-bot[bot]` (`auto_merge: null`) before
`ci-pipeline`/`changes`/`ci-backlog` started (with `ci-e2e (webkit, 2)` later failing).

Enforcing the merge rule requires **Option 2 (separate identities) paired with Option 1
(`main` rulesets)**: a single shared App identity cannot both open/push a PR and satisfy an
independent `APPROVED` review event, and `shady2k/nocx` is owned by a personal `User` account
(`owner_type: "User"`, `visibility: "public"`). On personal repositories classic branch
protection does not offer "Restrict who can push to matching branches" (organization-only per
GitHub Docs), whereas repository rulesets support `Restrict updates` with a GitHub App bypass
list on public personal repositories. Configure two layered active rulesets on `refs/heads/main`
(or move the repository to an organization to use classic branch restrictions):

1. **Ruleset `main-quality` (no bypass actors):** require a pull request with at least one
   `APPROVED` review event, `Dismiss stale pull request approvals`, `Require approval of the
most recent reviewable push`, block force pushes, restrict deletions, and require a single
   aggregating status check `ci-gate` (below).
2. **Ruleset `main-merger-only` (bypass list: coordinator GitHub App / owner only, never
   `shady2k-dev-bot`):** enable `Restrict updates` so the worker App keeps write access to
   feature branches and Draft PRs while only the coordinator identity can update `main`.
   Because rulesets aggregate (most restrictive rule wins), confirm in the UI that the
   coordinator bypass mode on `main-merger-only` still enforces `main-quality` (review +
   `ci-gate`).

**Do not use `changes` and `ci-pipeline` alone as server-side required checks.** In
[`.github/workflows/ci.yml`](../../.github/workflows/ci.yml), those two jobs finish while
`ci-mac`, `ci-backend`, `ci-linux`, `ci-frontend`, and `ci-e2e` (e.g. WebKit legs) can still
be queued or running, leaving the `#1061` bypass open. Because `shady2k-dev-bot` lacks
`Workflows` permission (`nocx-vh2hr.1.38`), the owner or a workflow-capable credential must
add a final aggregator job before locking server-side status checks:

```yaml
ci-gate:
  if: always()
  needs: [changes, ci-pipeline, ci-mac, ci-backend, ci-linux, ci-frontend, ci-e2e]
  runs-on: ubuntu-24.04
  env:
    PRODUCT: ${{ needs.changes.outputs.product }}
    RES_CHANGES: ${{ needs.changes.result }}
    RES_PIPELINE: ${{ needs.ci-pipeline.result }}
    RES_MAC: ${{ needs.ci-mac.result }}
    RES_BACKEND: ${{ needs.ci-backend.result }}
    RES_LINUX: ${{ needs.ci-linux.result }}
    RES_FRONTEND: ${{ needs.ci-frontend.result }}
    RES_E2E: ${{ needs.ci-e2e.result }}
  steps:
    - name: Verify every required CI job succeeded
      run: |
        set -eu
        [ "$RES_CHANGES" = "success" ] && [ "$RES_PIPELINE" = "success" ]
        for res in "$RES_MAC" "$RES_BACKEND" "$RES_LINUX" "$RES_FRONTEND" "$RES_E2E"; do
          if [ "$PRODUCT" = "true" ]; then
            [ "$res" = "success" ]
          else
            case "$res" in success|skipped) ;; *) exit 1 ;; esac
          fi
        done
```

Require `ci-gate` in `main-quality`: on docs/tooling-only PRs intentional `skipped` product
jobs pass, while on product PRs every product job (including drafts, where they skip) must
succeed before `main` can merge.

Until the owner applies those settings,
[`scripts/release/merge-gate.mjs`](../../scripts/release/merge-gate.mjs) provides the
deterministic, non-LLM pre-merge and post-merge check (client-side guard only — not a
substitute for the rulesets above):

```bash
node scripts/release/merge-gate.mjs --pr <n> --repo shady2k/nocx
node scripts/release/merge-gate.mjs --merge --pr <n> --allowed-merger <coordinator-login> --method squash --delete-branch
node scripts/release/merge-gate.mjs --audit --pr <n> --repo shady2k/nocx --format json
```

It refuses draft PRs, non-`clean` `mergeable_state`, unverified `lastPushActor` (resolved from
GitHub branch activity for `push`/`force_push`/`branch_creation` and timeline
`head_ref_force_pushed`), missing/stale/self/comment-only approvals, active
`CHANGES_REQUESTED`, missing/queued/in-progress/failed checks across all check runs (latest
run per name by ID), non-success commit statuses, and incomplete `pull_request` workflow runs.
With `--merge`, it resolves the caller via GraphQL `viewer { login }` (works for GitHub App
installation tokens where REST `GET /user` returns 403), requires explicit `--allowed-merger`
independent of PR author and last pusher, and passes `--match-head-commit <sha>` to
`gh pr merge`. With `--audit`, it also requires `merged_by` independence and timestamps
`<= merged_at` for reviews, check runs, legacy commit statuses (refusing missing/truncated
payloads), and `pull_request` workflow runs. It lives in `scripts/release/` so `ci-pipeline`
executes `scripts/release/*.test.*` on every PR without modifying `.github/workflows/ci.yml`.
