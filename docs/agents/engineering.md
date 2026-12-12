# Engineering rules: look for the existing answer, read the UI kit

One owner per behaviour, and how a UI component is built.

### Code search

Answer _does this exist, and who calls it_ with `grep`, `glob` and reading the file; a generated summary
is not evidence about the tree.

## Look for the existing answer before you write a second one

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

**Read [`frontend/src/ui/README.md`](../../frontend/src/ui/README.md) and list `frontend/src/ui/`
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

## Observability

**Structured logging via `log/slog` behind the logging interface — no ad-hoc `fmt.Println`.** Get the logger
with `log.From(ctx)` (`internal/log`), never a stored field: it carries module, request id, trace and span
from whatever the context holds, with no call site passing any of the four by hand, and a pre-commit ratchet
refuses a new call that does not go through it (`.githooks/check-log-context.mjs`). In a test, get the logger
from `internal/log/logtest.New(t)` instead of a discard sink: it is private to that test and prints itself,
grouped by trace, only when the test fails — never hand production code a bare `io.Discard`-backed logger
again. `go test -tags gtk3 -failfast -run '<Name>' ./<pkg>` is the local command that shows a failing test's
own debug log this way.

## Installing the skills plugin

Install once from the main checkout, then run setup in a new session of that agent:

- **Claude Code:** `claude plugin marketplace add shady2k/skills`, then
  `claude plugin install shady2k-skills@shady2k --scope project`; invoke `/shady2k-skills:take-task`.
- **omp:** `omp plugin marketplace add shady2k/skills`, then `omp plugin install shady2k-skills@shady2k`
  (user scope covers every checkout and worktree); invoke `/take-task`.
- **Codex:** `codex plugin marketplace add shady2k/skills`, then `codex plugin add shady2k-skills@shady2k`.
- **Pi:** `pi install git:github.com/shady2k/skills`.
- **Prime Agent:** `prime-agent package install git:github.com/shady2k/skills`.

When a skill reports the installation is out of date, run `setup-shady2k-skills`.

**A `beads-superpowers` install from an older setup is not used here: disable the plugin in your agent.** Its
tracker half was written for the retired Go `bd` under a different binary name, and its `SessionStart` hook
calls `bd` when it finds one on `PATH` or offers to install it, so a session begun with the plugin active
sends an agent back to the retired binary. The skills this repository works through — `shady2k-skills` for the
backlog and planning, `mattpocock/skills` for engineering practice — are installed on their own, and nothing
replaces the hook.

## Durable rules

**A durable rule goes in `AGENTS.md` — the root contract — and nowhere else: not into a detail document, not
into a recall index.** If a lesson is worth carrying it is worth reviewing, and the root is what gets read.
Only if all three tests hold:

- **Not derivable from the repository.** Code structure, git history and what `AGENTS.md` already says are
  not rules.
- **Evidence a stranger can check** — a number, a command with its output, a date, a file. "Indexing is
  heavy" is not a rule.
- **It would change what somebody does.** Otherwise it is trivia.

And **never write down what the code should carry instead** — if the lesson is "this must be called before
that", the fix is an assertion or a test, not a sentence.
