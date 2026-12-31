# ADR-bh7gzj3p — omp is its own connector, and a shim keeps only nocx's tools

- **Status:** Accepted (2026-12-22, `ALX-5239`, `nocx-a62cl.7`; supersedes the `pi / omp` row and
  the "omp is pi's connector with omp's launch" sentence of ADR-anntnxdj)
- **Date:** 2026-12-22
- **Reads:** [ADR-anntnxdj](anntnxdj-the-agent-loop-leaves-nocx-and-authority-is-a-pipeline-around-every-tool-call.md),
  [ADR-4khgzeyp](4khgzeyp-an-agent-process-lives-for-its-conversation-and-the-agent-ends-its-turn.md),
  [ADR-h2r2thr7](h2r2thr7-pi-readiness-is-the-rpc-catalogue-it-already-answered.md),
  [`docs/milestones/v0-11.md`](../milestones/v0-11.md)

## Context

ADR-anntnxdj put `omp` in the `pi` RPC family: "omp is pi's connector with omp's launch". A
read-only measurement of the installed `omp` 19.7.0 on 2026-12-22 (`nocx-a62cl.7`) showed that
assumption does not hold. `omp` is a fork of `pi`, but its extension API, launch flags and RPC
terminal frames have diverged:

- `pi.registerMcpServer` is absent from the extension API, and `before_agent_start` carries
  `systemPrompt` as `string[]` rather than a string. The `pi` extension fails to load.
- `--no-builtin-tools` does not exist. `--no-tools` disables MCP and cannot be combined with
  `-e`; `--tools` rejects MCP names and the wildcard. `--tools '' --only-mcp <server>` leaves
  built-ins off and MCP on, and `PI_AUTO_QA=0` stops Auto-QA from injecting `report_issue`.
- A turn ends with `prompt_result` (correlated by command id, with `status`
  `completed`/`error`/`aborted`) followed by `session_settled`; `agent_settled` never appears.
  `clear_queue` is rejected as an unknown command.
- `--session-id` requires a lowercase UUID, so a nocx `ConversationID` cannot be passed through.
- `omp` mints MCP tool names as `mcp__<server>_<tool>` with one underscore, while `pi` and
  `internal/workers/preamble.go` use `mcp__nocx__<tool>`.
- `--no-extensions` suppresses ambient plugins, but it also removes providers registered by
  user-installed extension packages (for example `shady2k-gateway`). Without it, ambient
  extension custom tools are always advertised even with `--tools ''`, and an ambient
  `$PI_CODING_AGENT_DIR/mcp.json` server named `nocx` can shadow the connector's server.

The earlier stop-gate treated "nocx's tools only" and "keep package-installed providers" as a
choice. They are not: `omp` 19.7.0 can enforce the tool boundary from an extension while leaving
ambient plugins loaded.

## Decision

**`omp` gets its own connector, `internal/harness/omp`, implementing the same `internal/harness`
contract and passing `internal/harness/harnesstest`.** It does not share `internal/harness/pi`'s
protocol code or branch on the agent name in the core. The shared launcher, session actor and
MCP bridge stay as they are.

### Launch

Run `omp` without `--no-extensions`:

```
omp --mode rpc --tools '' --only-mcp <unique> -e <nocx-shim> [--session-dir <nocx data>]
    [--session-id <uuid>] [--model <chosen>]
```

with `PI_AUTO_QA=0` in the environment. `--no-extensions` is not used, because it removes
providers registered by installed extension packages; `PI_AUTO_QA=0` keeps Auto-QA's tool out of
the surface.

The connector's extension package carries `.mcp.json` with a **deterministic per-conversation
unique server name** (for example `nocx_<short-hash>`, derived from the same deterministic
conversation UUID or namespace as `--session-id`), and `--only-mcp <unique>` admits only that
server. Restarting the same conversation therefore keeps the byte-identical `body.tools` prefix
for prompt caching (`ADR-4khgzeyp` §7, `ADR-anntnxdj` §8) and keeps past tool-call names in the
resumed session history valid, while a user's ambient `$PI_CODING_AGENT_DIR/mcp.json` server named
`nocx` still cannot shadow or join the turn's MCP surface and the user's keys, `models.json`
providers and package-installed providers stay available. The extension entry file is `.js` or
`.ts`; `index.mjs` is silently ignored by `omp`.

### Tool boundary inside the shim

The `-e <nocx-shim>` extension enforces `ToolBoundary = NocxToolsOnly` itself:

- on `session_start` and `before_agent_start`, call
  `await pi.setActiveTools(pi.getAllTools().map(t => t.name).filter(n => n.startsWith("mcp__<unique>_")))`;
- register a fail-closed `tool_call` hook that returns
  `{ block: true, reason: "Only nocx tools are allowed" }` for any `toolName` not starting with
  `mcp__<unique>_`.

The shim also appends nocx's system prompt to the `string[]` `systemPrompt` and injects the
per-call `__nocx_tool_call_key` on allowed MCP calls, as the `pi` extension does. Because MCP
startup can race the first prompt, the connector waits deterministically for MCP readiness by
event or condition (until the session/shim reports the `mcp__<unique>_*` tools ready, bounded by
the startup/context deadline) rather than with a fixed `sleep` or timing delay, before sending the
first prompt.

### Tool naming stays inside the connector

`omp` mints `mcp__<unique>_<tool>` for the model request and RPC events, and strips the
`mcp__<unique>_` prefix itself when issuing MCP `tools/call` requests to `nocx-helper mcp`
(`internal/mcpstdio`), so the authority pipeline (`internal/toolendpoint`) receives the raw
`<tool>` name directly without any MCP proxy in the connector. `internal/harness/omp` normalizes
`mcp__<unique>_<tool>` → `mcp__nocx__<tool>` one way when decoding RPC events
(`tool_execution_start`/`tool_execution_end`) into `harness.Event`, and uses `mcp__<unique>_`
inside its own shim (`setActiveTools`, `tool_call`, `__nocx_tool_call_key`).
`internal/harness/pi` and `internal/workers/preamble.go` are unchanged; no other module learns
about `omp`'s single-underscore form.

### Conversation identity and turn terminal

`ConversationID` maps deterministically to a lowercase UUID (for example UUIDv5 over a fixed nocx
namespace and the conversation id), so the same conversation always resumes the same `omp`
session and a different conversation never collides. The connector uses `--session-id <uuid>`
and `--resume`/`get_state` as needed, and keeps the existing stale/missing-record policy and
first-turn model pinning.

A turn's terminal is `prompt_result` correlated by command id, followed by `session_settled`:
`completed` maps to the turn's end, `error` to failure, and `aborted` to cancellation. The
connector does not wait for `agent_settled`. Because `clear_queue` is unknown to `omp` and the
connector holds no turn state (`ADR-4khgzeyp`), `internal/harness/omp` declares
`Facts().Steering = harness.QueuesNextQuestion` and its codec's `SteerCommand` returns
`ok = false`. Messages sent while a turn runs are queued on the `nocx` side as the
conversation's next question with no message loss and no `clear_queue`, matching
`harnesstest.Steering` and `ADR-anntnxdj` §4. Cancellation sends `abort`, settles on
`prompt_result` (`aborted`) / `session_settled`, and ends the session per `ADR-4khgzeyp` §3.
Supporting `harness.Steers` later requires a new ADR describing `harness.SteerRecovery`
(`QueueClear()` + `DroppedSteers()`) backed by an `omp` queue command.

### Readiness and catalogue

Readiness and catalogue run **without `--no-extensions`** so package-installed providers are
listed. They tolerate `stderr` warnings from broken ambient plugins (such as `@hicaru/pi-rlm`
importing `@earendil-works/pi-tui`): those warnings do not fail the RPC start. The catalogue is
read from the running session's `get_available_models`/`get_state`, as ADR-h2r2thr7 requires for
`pi`; there is no standalone auth check.

## Constraints and checks

- **Mandatory boundary test.** With a plugin that registers a provider and a custom tool, plus a
  broken ambient plugin (`import "@earendil-works/pi-tui"`), the connector must prove:
  - the model request's `body.tools` contains only `mcp__<unique>_*` names;
  - a forced call of the custom tool fails with an error and does not execute;
  - the package provider is visible in the catalogue.
- **Ambient MCP isolation.** With a user `$PI_CODING_AGENT_DIR/mcp.json` server named `nocx`,
  the turn's tools contain only the conversation's unique server tools (`mcp__<unique>_*`), and
  the user's keys and providers remain available. Restarting the same conversation reuses the
  same `<unique>` server name and keeps `body.tools` byte-identical.
- **Naming contract.** `mcp__<unique>_<tool>` is normalized one way to `mcp__nocx__<tool>` only
  when `internal/harness/omp` decodes RPC events (`tool_execution_start`/`tool_execution_end`)
  into `harness.Event`, and `mcp__<unique>_` stays inside its shim; `omp` calls `nocx-helper mcp`
  with raw `<tool>` directly, and `pi` and `internal/workers/preamble.go` keep
  `mcp__nocx__<tool>`.
- **Session and terminal.** The same `ConversationID` maps to the same lowercase UUID; a turn
  settles on `prompt_result`/`session_settled` for success, error and abort; `Facts().Steering` is
  `harness.QueuesNextQuestion` (`SteerCommand` returns `ok = false`), and cancel and steering pass
  `harnesstest` without `clear_queue`.
- **Readiness.** A broken ambient plugin's `stderr` warning does not fail readiness or catalogue,
  and a package-installed provider appears in the catalogue.

## Consequences

- `omp` is supported as its own connector; the `pi` connector is untouched and keeps its
  `mcp__nocx__<tool>` contract.
- The `pi / omp` row in ADR-anntnxdj no longer describes `omp`'s transport; this record is the
  binding description for `omp` under `v0-11`.
- The connector carries a small amount of `omp`-specific translation (tool names, session UUID,
  terminal frames) that `pi` does not need, and queues mid-turn messages on the `nocx` side
  (`QueuesNextQuestion`) until `omp` exposes a queue-recovery command. That is the cost of
  keeping the core and the `pi` connector free of `omp`'s differences.
