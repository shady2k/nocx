---
name: beads
description: Use when working in a repository that tracks project work in Beads through the `br` CLI, for durable task tracking, issue dependencies, blocker management, multi-session handoff, or shared work memory. Trigger when the user asks to find ready work, claim or close tasks, create follow-up work, inspect blockers, recover project context, or choose between local planning and persistent project tracking.
---

# Beads

Use Beads as the shared project task system. Local plans, scratch files, and personal memories are useful, but they are not the durable source of truth for project work.

## First Step

Read the tool's own guide, written for agents:

```bash
br robot-docs guide
```

`br` is the tracker CLI: SQLite holds the store and `.beads/issues.jsonl` is the export that travels in git. There is no daemon and no Dolt, `br` never runs git, and it has no memory store.

If that prints nothing useful, check whether the repository has an active Beads workspace:

```bash
br where
```

## Preferred Route

Use the `br` CLI when shell access is available. It is the most compact and direct Beads interface.

## Core CLI Workflow

1. Find work:

```bash
br ready --json
br list --status open
br list --status in_progress
```

2. Inspect before editing:

```bash
br show <id> --json
```

3. Claim work atomically:

```bash
br update <id> --claim --actor "$AGENT_NAME"
```

4. Create durable follow-up work when implementation reveals new tasks:

```bash
br create "Short title" --description "Why this exists and what needs to be done" --type task --priority 2
```

5. Close completed work:

```bash
br close <id> --reason "Completed: <evidence a stranger can check>"
```

## In this repository

[`AGENTS.md`](../../../AGENTS.md) and [`docs/agents/backlog.md`](../../../docs/agents/backlog.md) own this repository's workflow and win over this skill wherever they disagree:

- **Filing is the `to-backlog` skill, not a bare `br create`** — it picks the lane, sets the finding and milestone labels, and gives the issue its one area label.
- **Claiming** is `br update <id> --claim`, and `in_progress` means a worker holds the issue now; stopping means putting it back to `open` in the same minute.
- **Publication** is the repository's own procedure: `br` never runs git, the tracker's state lives outside every code branch, and the export is never hand-edited or committed with code.
- **Nothing starts the tracker for you.** `br` installs no session hook, and this repository ships none; `br robot-docs guide` is the context you run yourself.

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
- Prefer `--json` when parsing `br` output programmatically.
- Do not auto-close or mutate tasks unless the work is actually complete.
