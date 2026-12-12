# Before you fix anything

The five checks that gate a bugfix or a brief, and the two checks that beat reasoning before an investigation.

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
   ([ADR-zv62fyqg](../../docs/decisions/zv62fyqg-a-new-records-identifier-is-drawn-never-counted.md)).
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
   direction too: a package can be reachable and still have a dead half
   ([rule 2 of testing](testing.md#2-every-epic-that-is-not-a-chore-proves-its-happy-path)).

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
