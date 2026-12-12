# There is no "not ours"

Who owns a broken thing, and how a flake is quarantined rather than retried.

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
([ADR-xf4p9fzd](../../docs/decisions/xf4p9fzd-a-flaky-test-is-quarantined-by-its-open-bead.md)).
File the flake, then add `{test, bead}` to `docs/testing/quarantine.json` with the key the
suite printed (`go:<TestName>` or `e2e:<spec> › <title path>`, no line numbers). A commit
that only adds an entry names the bookkeeping task publishing it, never the flake's bead:
`merged-but-open` reads a header id as the leaf landing, and the bead must stay open for the
entry to protect anything ([ADR-h1n5ren6](../../docs/decisions/h1n5ren6-a-quarantine-commit-names-the-bookkeeping-task.md);
the rules are in [`docs/testing/quarantine.md`](../testing/quarantine.md)). A pull
request's own CI then accepts a red job whose every failed test is quarantined by a bead
that is still open
([ADR-0bawnmfg](../../docs/decisions/0bawnmfg-a-pull-requests-ci-honours-the-test-quarantine.md));
the stable promotion reads no pull request's CI at all, because the owner's trial of the
nightly is the release's authority
([ADR-gvnw2nv8](../../docs/decisions/gvnw2nv8-a-stable-promotion-trusts-the-owners-trial.md)):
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
