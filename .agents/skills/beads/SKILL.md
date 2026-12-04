---
name: beads
description: Use when working in a repository that tracks project work in Beads through the `br` CLI, for durable task tracking, issue dependencies, blocker management, multi-session handoff, or shared work memory. Trigger when the user asks to find ready work, claim or close tasks, create follow-up work, inspect blockers, recover project context, or choose between local planning and persistent project tracking.
---

# Beads

Use Beads as the shared project task system. Local plans, scratch files, and personal memories are useful, but they are not the durable source of truth for project work.

## First Step

Read this repository's procedure before running any `br` command:

- [`AGENTS.md`](../../../AGENTS.md) — the tracker's storage, the claim protocol, and the rules that bind every task.
- [`docs/agents/backlog.md`](../../../docs/agents/backlog.md) — the backlog integration: the exact commands, the gate, and the execution settings.

They own the workflow and win over this skill wherever they disagree. Three facts they state, and this skill keeps no second copy of:

- `br` is a single binary over **SQLite**. There is no daemon, no Dolt and no memory store.
- `.beads` in every checkout and worktree of a machine is a **symlink to that machine's store**; no branch carries `.beads/issues.jsonl`.
- Publication goes to **`refs/tracker/state`**, never into a code commit: `br` never runs git, and the export is not committed with code.

Check that the repository has an active Beads workspace:

```bash
br where
```

It prints the store this checkout resolves, even from a linked worktree.

## Preferred Route

Use the `br` CLI when shell access is available. It is the most compact and direct Beads interface.

## Choosing, Claiming, Filing, Closing

These four are the skills' work, not a sequence of raw `br` commands:

1. **Choose and claim** through `take-task`. `br ready` is how you look at the queue, never a list to take the top of: it can offer a non-epic parent that still has open children, and it does not know the stage and checkout evidence this repository requires. `take-task` applies those rules and claims through the repository's adapter.
2. **Inspect before editing**:

   ```bash
   br show <id> --json
   ```

3. **File durable follow-up work** through `to-backlog`. A bare `br create` picks no lane, sets none of the area, milestone and finding labels, and counts nothing against the finding budget, so the backlog stops knowing where the work belongs.
4. **Close** through `close-out`, and only after stage acceptance. Implementation ending is not acceptance: `close-out` records the evidence a stranger can check, and a bare `br close` skips that check.

## Command Reference

Syntax only. Which command to run, by whom, and when is `AGENTS.md`'s and `docs/agents/backlog.md`'s business.

| Need                                             | Command                                                                      |
| ------------------------------------------------ | ---------------------------------------------------------------------------- |
| the queue, for reading                           | `br ready --json` · `br list --status open` · `br list --status in_progress` |
| one issue                                        | `br show <id> --json`                                                        |
| the store this checkout resolves                 | `br where`                                                                   |
| claim, coordinator only, outside a feature stage | `br update <id> --claim --actor "<full-agent-name>"`                         |
| create                                           | `br create "<title>" -t task -l <area> -d "<why and what>" -p 2`             |
| comment                                          | `br comments add <id> -f <file> --actor <agent>`                             |
| close                                            | `br close <id> --reason "<evidence a stranger can check>"`                   |

The native claim above is the coordinator's operation for a leaf outside a feature stage
(`docs/agents/backlog.md`, "Tracker operations"); inside a stage, `take-task` claims.
Prefer `--json` when parsing `br` output programmatically.

`br robot-docs guide` is a syntax reference and nothing more. Where it tells you to add the
`.beads` export to a commit, this repository's answer is the First Step above: the export is
a machine link to the store and travels on `refs/tracker/state`.

## In this repository

[`AGENTS.md`](../../../AGENTS.md) and [`docs/agents/backlog.md`](../../../docs/agents/backlog.md) win over this skill wherever they disagree:

- **Publication** is the repository's own procedure: `br` never runs git, the tracker's state lives outside every code branch, and the export is never hand-edited or committed with code.
- **`in_progress` means a worker holds the issue now** — not "started once", not "nearly done". Stopping means putting it back to `open` in the same minute.
- **Nothing starts the tracker for you.** `br` installs no session hook, and this repository ships none; `AGENTS.md` is the context you read yourself.

## What Belongs In Beads

Use Beads for:

- shared project tasks
- blockers and dependencies
- discovered follow-up work
- work that must survive thread reset, compaction, or handoff
- status that another person or agent should be able to resume

Use agent-local planning tools only for the current turn's execution checklist. Do not treat them as shared project state.

## Rules

- Do not create markdown TODO files as the source of truth when Beads is available.
- Do not edit the export by hand. Change an issue with `br update` flags; multi-paragraph text goes through `--description-file`, because a shell-quoted `-d` can reflow it.
- Do not close or mutate tasks unless the work is complete and accepted.
