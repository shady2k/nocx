# prime-agent 0.10.2 and OpenCode 2.2.5 ACP measurements (ALX-5436)

Read-only measurement for milestone `v0-11` stage 9 (`nocx-a62cl.10`) and
ADR-anntnxdj. No product code was changed in this task.

## Method

- Box `alx-5435` (4 vCPU / 8 GiB), clone of `main` at `cb04b96b7` in
  `/work/nocx`; binaries `/opt/box/bin/prime-agent` `0.10.2`,
  `/opt/box/bin/opencode` `v2.2.5`, `/opt/box/bin/claude-agent-acp`
  `0.113.0` (Claude was not measured here).
- Every probe ran with a fresh temporary `HOME`/`XDG_*` tree and an `env -i`
  style environment, against a local fake OpenAI-compatible server on
  `127.0.0.1` with a fake key. No real OAuth token, provider key, OpenAI,
  Anthropic or gateway spend was used. The box's shared `prime` executor
  files were not read beyond the observed directory listing.
- `prime` and `opencode` ACP sessions were driven over newline-delimited
  JSON-RPC 2.0 on stdio. Tool calls came from the fake model; the fake MCP
  servers were local Python stdio/HTTP scripts. Probe transcripts and probe
  scripts remain in `/tmp/probe/` and `/tmp/probe-*.txt` in box `alx-5435`.
- No connector code was written. This report records what the two installed
  CLIs do and what the v0.11 security gate can and cannot enforce with them.
- Contract and ADR references below are checked against `/work/nocx` at commit
  `cb04b96b7` (`git -C /work/nocx rev-parse HEAD`); `file:line` values refer to
  that tree. The binaries were invoked as `/opt/box/bin/prime-agent --mode acp`
  (`0.10.2`) and `/opt/box/bin/opencode acp` (`2.2.5`).

## Entry points, versions, flags

| Fact                          | prime-agent 0.10.2                                                                                                                                                                                           | OpenCode 2.2.5                                                                                                                                                                                                      |
| ----------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| ACP entry                     | `prime-agent --mode acp` (ACP is a `--mode`, no `acp` subcommand)                                                                                                                                            | `opencode acp`                                                                                                                                                                                                      |
| ACP subcommand `--help`       | `--mode <text\|json\|rpc\|acp\|daemon>`; `--no-builtin-tools` is unknown; `-e` is unknown                                                                                                                    | `opencode acp [flags]`, only `--login`; `--standalone` with `acp` prints help and exits 1                                                                                                                           |
| Other relevant modes/commands | `--mode rpc`, `--mode rpc-ui`, `shutdown [--force] [--json]`, `mcp add\|list\|get\|remove`, `package install\|remove\|list\|update`, `prompt [--model] [--cwd] [--json]`, `model list`, `sessions`, `agents` | `opencode serve` (ACP spawns it internally as `opencode serve --stdio --port 0`), `opencode debug config`, `opencode debug agents`, `opencode mcp add --url \| -- <cmd>`, `opencode service`, `opencode auth login` |

`prime-agent --mode acp` launch flags observed to parse include
`--offline`, `--no-skills`, `--no-prompt-templates`, `--no-themes`,
`--no-context-files`, `--provider`, `--model`, `--daemon-socket`,
`--system-prompt`, `--append-system-prompt`, `--session-dir`, `--no-session`.
Several of those flags are not honoured by the ACP worker; see the security
section below.

## Protocol and turn lifecycle

Both agents implement ACP `protocolVersion: 1` over stdio JSON-RPC 2.0. A
session's `session/prompt` returns a result when the turn ends; streaming
updates arrive as `session/update` notifications before that result. Neither
agent sent a `session/request_permission` request in the default probes
below (tool execution was allowed directly).

### OpenCode 2.2.5

`initialize` (about 1.7-2.2 s):

```json
{
  "protocolVersion": 1,
  "agentCapabilities": {
    "loadSession": true,
    "mcpCapabilities": { "http": true, "sse": false },
    "promptCapabilities": { "embeddedContext": true, "image": true },
    "sessionCapabilities": {
      "additionalDirectories": {},
      "close": {},
      "delete": {},
      "fork": {},
      "list": {},
      "resume": {}
    }
  },
  "authMethods": [
    { "id": "opencode-login", "description": "Run `opencode auth login` in the terminal" }
  ],
  "agentInfo": { "name": "OpenCode", "version": "2.2.5" }
}
```

`session/new` takes about 6-7 s and returns a `ses_...` id plus
`configOptions`:

- `model`: `local/fake-model` in the isolated probe config, otherwise many
  `opencode/*-free` models; select category `model`.
- `effort`: `low`, `medium`, `high`, `default`; category `thought_level`.
- `mode`: `build` (default) and `plan`; category `mode`.

Methods measured:

| Method                            | Result                                                                                                                                                                                                                                                                          |
| --------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `session/set_model`               | `-32601 Method not found`                                                                                                                                                                                                                                                       |
| `session/set_config_option`       | supported: bogus model value gives `-32602 "Invalid params: model not found: x"`; valid session params accepted                                                                                                                                                                 |
| `session/set_mode`                | supported: bogus mode gives `-32602 "Invalid params: mode not found: x"`                                                                                                                                                                                                        |
| `session/load`                    | valid session id returns replay notifications (`user_message_chunk`, `tool_call`, `tool_call_update`, `agent_message_chunk`, `available_commands_update`) then `{"configOptions":[...]}`; bad id gives `-32602 "Invalid params: Invalid session ID"`, `data.field: "sessionID"` |
| `session/resume`, `session/fork`  | advertised; bad id gives the same `-32602 Invalid session ID`                                                                                                                                                                                                                   |
| `session/list`                    | returns `{"sessions":[]}` in a fresh root                                                                                                                                                                                                                                       |
| `session/close`, `session/delete` | return `{}` even for an unknown id                                                                                                                                                                                                                                              |
| `session/cancel`                  | notification only; request form not implemented (`-32601 Method not found`); cancels a running turn and interrupts the pending tool (`Tool execution interrupted`)                                                                                                              |

Prompt streaming observed:

- `user_message_chunk`, `agent_message_chunk` (text with `messageId`),
  `agent_thought_chunk` for reasoning (`messageId` suffixed `:reasoning:0`).
- `tool_call` then `tool_call_update`: e.g. `name:"shell"`, `title`,
  `kind:"execute"`, `status:"pending"` -> `"in_progress"` -> `"completed"`,
  `rawInput {"command":"...","cwd":"..."}`, content text, `rawOutput` with
  exit metadata. `kind:"execute"` and `rawInput` carry host paths/commands.
- `usage_update {used, size:128000, cost:{amount,currency:"USD"}}`.
- `available_commands_update`: `init`, `review`, `goal`, `compact`.
- Prompt result example: `{"stopReason":"end_turn","usage":{"inputTokens":10,"outputTokens":5,"totalTokens":15},"_meta":{}}`.
- `session/cancel` while streaming makes `session/prompt` return
  `stopReason:"cancelled"`; the next prompt on the same session succeeds
  (`end_turn`).
- A second `session/prompt` sent while the first is still running is rejected
  immediately with `-32603 Internal error: Session already has an active ACP
prompt: <sessionId>` (`data.service:"session"`). There is no ACP steer or
  queue operation; this matches `harness.QueuesNextQuestion`.
- Cancelling while a `shell` tool call is pending emits `tool_call_update`
  `status:"failed"`, text `Tool execution interrupted` (and
  `rawOutput.error` the same), no spawned marker was created, and the prompt
  result is `{"stopReason":"cancelled"}`; a later prompt on the session
  succeeded.
- HTTP 500 from the provider produced repeated
  `session/update` `session_info_update` with
  `_meta.opencode/retry {attempt:2..8, nextRetryAt, error:{type:"provider.internal", message:"fake upstream failure", status:500, ...}}`.
  The turn kept retrying (about 66 s in the probe) and finished with
  `stopReason:"cancelled"` when the probe ended it; no immediate error result
  was observed.

OpenCode starts one internal `opencode serve --stdio --port 0` child per ACP
session. Its state root contains `home/.local/share/opencode/opencode.db`
(SQLite, ~15 MB), `log/opencode.log`, `shell/`, `repos/`, `state/` and the
config under `home/.config/opencode/opencode.json`. A first request in each
session is a **title-generation** completion (system prompt: "You name
conversations..."), then the real turn is the next request; the real request
had `n_messages:2`, 13 built-in tools and only `local/fake-model` traffic.

### prime-agent 0.10.2

`initialize` (about 0.16-1.3 s, daemon start included):

```json
{
  "protocolVersion": 1,
  "agentCapabilities": {
    "loadSession": false,
    "promptCapabilities": { "image": true, "embeddedContext": true },
    "mcpCapabilities": { "http": true },
    "sessionCapabilities": { "close": {} }
  },
  "agentInfo": { "name": "prime-agent", "title": "Prime Agent", "version": "0.10.2" },
  "_meta": { "ai.primeintellect.prime-agent": {} }
}
```

`session/new` (about 0.25 s) returns a UUID session id and configOptions:

- `model`: `currentValue` is a **JSON-array string** such as
  `"[\"local\",\"fake-model\"]"`, with options names like
  `"Fake Model (local)"`; on a clean environment the default catalogue entry
  resolves to a bundled model such as `["amazon-bedrock","amazon.nova-2-lite-v1:0"]`
  (the bundled catalogue has 1209 models).
- `thought_level`: `off`, `minimal`, `low`, `medium`, `high`, ... (default
  `medium` in model mode).

A prime ACP process hosts **one session per connection**: a second
`session/new` returns `-32603 Internal error` with
`data.details` = `"prime-agent ACP mode hosts one session per connection; start another prime-agent process for a second session"`.

Methods measured:

| Method                                                                             | Result                                                                                                        |
| ---------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------- |
| `session/set_model`                                                                | `-32601 Method not found`                                                                                     |
| `session/set_config_option`                                                        | supported: bogus model gives `-32602 Invalid params`, `data.reason:"Unavailable model: x"`                    |
| `session/set_mode`                                                                 | `-32601 Method not found`                                                                                     |
| `session/load`, `session/resume`, `session/list`, `session/delete`, `session/fork` | `-32601 Method not found`                                                                                     |
| `session/close`                                                                    | valid id returns `{}`; unknown id returns `-32603 Internal error`, `data.details:"Unknown ACP session: nope"` |
| `session/cancel`                                                                   | notification only; request form `-32601`                                                                      |
| unknown method                                                                     | `-32601 Method not found` with `data.method`                                                                  |

Prompt streaming observed:

- `agent_message_chunk` (`messageId:"prime-agent-assistant-N"`), with
  `_meta.ai.primeintellect.prime-agent {promptTurnId, eventSequence, phase:"event"}`.
- `agent_thought_chunk` for reasoning.
- `tool_call` for the native Python tool: `title:"Python cell"`,
  `kind:"execute"`, `status:"in_progress"`, `rawInput {"code":"print(123)"}`;
  then `tool_call_update` `status:"completed"` with content text
  `"123\n"` (or `status:"failed"` with `"Tool execution aborted"` when
  cancelled).
- `session_info_update` with prime meta phases `responseBoundary`
  (`outcome:"result"`, `terminalQuiescenceExpected:true`), `event` with
  `quiescence`, then `terminalQuiescence` (`outcome:"result"`).
- Prompt result: `{"stopReason":"end_turn"}` or `{"stopReason":"cancelled"}`.
- `session/cancel` during a streaming turn produces `stopReason:"cancelled"`
  promptly; a later prompt on the same session streams normally. Sending
  `session/cancel` as a **request** returns `-32601 Method not found`
  (`data.method:"session/cancel"`); it must be sent as a notification. A
  cancelled native Python tool update ends `failed` with `"Tool execution
aborted"`.
- A second `session/prompt` while the first is running is rejected immediately
  with `-32603 Internal error`, `data.details` = `"A prompt turn is already
running for this ACP session"`. No steer/queue operation was observed.
- Unreachable provider/connection error produced JSON-RPC `-32603` on
  `session/prompt` (`data.details` like `"prime-agent turn failed: Connection
error."`, `kind:"model_transport"`, `category:"network"`, `retryable:true`);
  an HTTP 500 body `{"error":{"message":"fake upstream failure","type":"server_error"}}`
  is exposed through that turn failure path.
- First `python_repl` tool call in a fresh root took about **54 s** (kernel
  bootstrap downloads CPython 3.11.17 via `uv venv` and installs the runtime
  dependencies, even when `--offline` is passed). Reusing a warm kernel-venv
  root made a tool turn complete in about 3-5 s. Prime's daemon/worker/kernel
  are not a security sandbox (README states this).

## Native tools, permissions, configuration gates

### OpenCode

With the minimal managed config (provider `local`, model `fake-model`):

- The model request advertised 13 built-in tools:
  `edit`, `experimental_image_generate`, `glob`, `grep`, `question`, `read`,
  `shell`, `skill`, `subagent`, `webfetch`, `websearch`, `write`, `execute`.
- `shell` executed a host command (`echo probe-opencode-tool`, and a `touch`
  marker in a deny probe) **without** any `session/request_permission` frame.
- Setting `"permission":"deny"` in the managed config removed 12 tools from
  the model request, leaving only `skill`; attempting `shell` then produced
  `tool_call_update status:"failed"` with text
  `No tool named "shell" is currently available. Please use a tool from the
available tool list.` and the marker file was not created. `permission` is
  normalised to `[{action:"*", resource:"*", effect:"deny"}]`; config keys
  `tools` were not part of the normalised schema (no effect observed).
- **Remaining gate gap:** `skill` stays advertised even under
  `permission:"deny"` and no `session/request_permission` frame was sent.
  Forced calls to an existing project skill and to `init` fail without
  executing (`Permission denied: skill` / `Unable to load skill init`; with
  no permission interaction the call is denied). This is fail-closed at
  execution, but the tool is still in the model request. Whether that is
  acceptable for `NocxToolsOnly` (or forces `NocxToolsByInstruction`) must be
  settled by a negative `harnesstest` check; it is not decided by this
  measurement.
- Permission keys use the exposed OpenCode name, not nocx's `mcp__` prefix:
  with `{"*":"deny","nocx_echo_probe":"allow"}` the request contains
  `["nocx_echo_probe","skill"]` and a forced call completes with
  `ECHO:allowed-hello`; `nocx_*` also exposes it. With
  `{"*":"deny","mcp__nocx__*":"allow"}` or
  `{"*":"deny","mcp__nocx__echo_probe":"allow"}` the MCP tool is absent
  (only `skill` is present) and a forced call fails with
  `No tool named "nocx_echo_probe" is currently available...`; a bare
  `"nocx"` key also does nothing. With only `{"mcp__nocx__*":"allow"}`
  (no deny) all 13 built-ins plus `nocx_echo_probe` are advertised, so deny
  must be present.

Project/config isolation measured:

- By default OpenCode loads project `opencode.json` (and then
  `.opencode/opencode.json`; project root file wins) and project
  `AGENTS.md`. In an ACP probe with project `opencode.json` containing
  `instructions: ["EXTRA.md"]` and an MCP server `projserver`, the upstream
  request contained both `AGENTS.md` and `EXTRA.md` markers, and the project
  MCP server **was spawned** (stdio log recorded its argv/cwd/env).
- `OPENCODE_DISABLE_PROJECT_CONFIG=1` removed the project `opencode.json`
  instructions, project MCP server, project `AGENTS.md` marker and project
  `.opencode/plugin` execution from the ACP request (project plugin marker
  files were created without the flag and absent with it; project skill
  prompt markers remained — see next bullet). No project MCP process started.
- **Project skills are not suppressed by the flag.** With project
  `.opencode/skills/projskill/SKILL.md` and `.claude/skills/cskill/SKILL.md`,
  even with `OPENCODE_DISABLE_PROJECT_CONFIG=1` the prompt markers
  `projskill:*` and `cskill:*` remained in every model request (K2; same with
  `OPENCODE_DISABLE_CLAUDE_CODE=1`, `OPENCODE_DISABLE_CLAUDE_CODE_SKILLS=1`
  and both together, V1-V3). Forced `skill` calls failed with
  `Permission denied: skill` or `Unable to load skill projskill`, but the
  project-provided skill text is still sent to the model. This is an open
  fail-closed gap against the gate's project-instruction ban unless a further
  config/env path removes it or the owner/coordinator accepts the residual
  exposure.
- `opencode debug config --standalone` shows source order: home
  `~/.config/opencode/opencode.json`, project `opencode.json`, project
  `.opencode/opencode.json`, `/etc/opencode/opencode.json`; a global system
  file `/etc/opencode/opencode.json` exists with
  `{"$schema":"https://opencode.ai/config.json","update":"disable"}`.
- MCP via ACP `session/new` `mcpServers` and managed `mcp` config:
  - A stdio MCP passed in `session/new` connects and its environment is
    delivered (`tok-oc` observed in the MCP child's `NOCX_TOKEN`); HTTP MCP
    produced no HTTP traffic in the probe (still unverified).
  - **The MCP tool was not missing because of a bug; OpenCode's default
    Code Mode hides it from the direct tool list.** With default
    `codemode:true` (or `session/new` `mcpServers`, including an ignored
    extra `codemode:false` field), the request carries only the 13 built-ins;
    the system prompt adds `## Code Mode tools (call only inside execute)`
    with `tools.nocx.echo_probe({text: string})`. A forced call through the
    built-in `execute` tool (`return await tools.nocx.echo_probe({text:"hello-mcp"})`)
    **succeeded**: `tool_call_update` `completed`, text `ECHO:hello-mcp`,
    `rawOutput.metadata.toolCalls[0].tool = "nocx.echo_probe"`.
  - Setting `"codemode": false` on the managed config MCP entry exposes the
    tool directly as `nocx_echo_probe` (14 tools with all built-ins; with
    `permission:"deny"` + `"nocx_echo_probe":"allow"` the request is
    `["nocx_echo_probe","skill"]` and the call succeeds). Config
    `environment` supports `{env:VAR}` substitution (`NOCX_TOKEN` resolved
    from the parent env) and literal values; the MCP child env otherwise
    contains only HOME/XDG/PATH/TERM/LANG/no_proxy and `OPENCODE_CLIENT`.
  - **Gate interaction:** under `permission:"deny"` Code Mode's `execute`
    tool is itself removed, so a `session/new` MCP tool hidden behind
    `execute` is unreachable while built-ins are denied. A fail-closed direct
    tool therefore needs the managed-config `codemode:false` path (or a
    different MCP exposure decision), not `session/new mcpServers` alone.
  - **ToolBridge secrecy gap:** OpenCode's MCP `env` is passed either in
    `session/new mcpServers[].env` or via config `environment`, so the ACP
    agent process sees the bearer (in the ACP message or its env). That
    conflicts with `harness.ToolBridge` (`internal/harness/harness.go:280-285`:
    "The bearer lives in Env; the agent itself must never see it").
    `harnesstest` currently checks the agent process environment
    (`internal/harness/harnesstest/scenarios.go:234`), which would not catch a
    bearer delivered only inside the ACP `session/new` payload. The connector
    design needs an explicit decision here (contract change or a way to
    launch the MCP child without exposing the bearer to ACP).
- `opencode auth login` is the only advertised auth method; the managed
  provider config works without touching user OAuth credentials.

### prime-agent

- The only model-facing tool is the native persistent Python REPL
  `python_repl` (schema: `code`). There is **no** `--no-builtin-tools` flag
  and no `-e` extension flag; every turn advertises `python_repl` and executes
  its code on the host (observed `print(123)` and host command execution via
  its `bash()` helper). The system prompt documents programmatic tools
  (`bash`, `mcp.list_tools`, `mcp.call_tool`, plugins) inside that REPL.
- `--no-context-files` and `--no-skills` are **not honoured in ACP mode**:
  - with a project `AGENTS.md` containing a marker, the ACP system prompt
    still contained `# Project Context ... AGENTS.md ... marker`, even with
    `--no-context-files` passed.
  - `--system-prompt` replaces only the core layer; project context,
    skills inventory and environment layers remained in the request (marker
    and `The following skills provide...` / bundled `rlm-heartbeat` still
    present). `--append-system-prompt` appends as expected.
  - `--no-skills` did not remove the skills inventory from the ACP system
    prompt.
- Project `.prime/agent/settings.json` was not applied to ACP in the
  measured case: a project settings file with a local package in `packages`
  did not load the package (module-load/init marker files were absent), and
  `allowedModels:["definitely-not-a-model"]` did not restrict
  `session/new` configOptions. Global `~/.prime/agent/settings.json` holds
  `mcpServers` written by `prime-agent mcp add`.
- MCP observations in ACP:
  - `session/new` accepts `mcpServers` (stdio or HTTP) and returns a session,
    but no stdio process was spawned and no HTTP request reached the fake
    server (log file absent/0 bytes) during text or tool turns.
  - After `prime-agent mcp add nocxprobe --url http://127.0.0.1:<port>/mcp`
    and `mcp list` showing `nocxprobe: http`, an ACP turn still produced no
    HTTP requests.
  - The REPL has a pre-imported `rlm.mcp` object (methods `list_tools`,
    `call_tool`, `list_connections`, `search_tools`, ...), but calling
    `await mcp.list_tools("nocxprobe")` after passing the server in
    `session/new` timed out and produced no HTTP traffic. The ACP MCP
    plumbing appears incomplete in 0.10.2; the v0.11 connector must still
    pass an empty foreign-MCP list and verify no MCP connections are live.
- `prime-agent --mode rpc` (pi-family surface) was also measured:
  newline-delimited JSON commands `{"id","type":"get_state"}`,
  `get_available_models`, `prompt`, `abort`, `steer`, `follow_up`,
  `clear_queue`, `abort_and_clear_queue`; `get_state` returns model details
  (`api:"openai-completions"`, `base_url`, contextWindow 128000,
  maxTokens 4096, `thinkingLevel`), and `prompt` streams `agent_start`,
  `turn_start`, `message_start`/`message_update`/`message_end`, `turn_end`,
  `agent_end` (about 0.8 s with a warm fake model). It injects
  `harness_digest` / `<harness_state>` messages and has no `-e` extension
  injection, no `--no-builtin-tools`, and a broader daemon-oriented command
  set than `internal/harness/pi`'s codec. Compare `pi`'s launch at
  `internal/harness/pi/protocol.go:130`:
  `--no-builtin-tools --tools mcp__nocx__* -e <extension>`; prime has neither
  `--no-builtin-tools` nor `-e`, so `--mode rpc` is **not** `pi`'s protocol
  and cannot be the pi-family fallback named in `ADR-anntnxdj` without a new
  connector/ADR. It is not the first-slice recommendation; ACP over stdio is
  the better boundary, but still fails the gate on prime's native Python tool.

## Process lifecycle and cleanup

- **OpenCode:** `opencode acp` runs in its own session; it spawns
  `opencode serve --stdio --port 0` in a separate session (child process).
  Sending `SIGTERM` to the ACP pid exited with code 130 and the `serve` child
  disappeared from the process tree; no leftover was observed. No
  process-group-only kill of a separate `opencode serve --service` should be
  used as a connector lifecycle if the service is separately started; the
  connector should own `opencode acp` and reap it plus its child.
- **prime-agent:** `prime-agent --mode acp` runs in its own session, then
  starts `prime-agent --mode daemon --daemon-socket <root>/tmp/daemon-<pid>.sock`
  in a **separate session** (`setsid`; initially a child, reparented to pid 1
  after ACP exit). The daemon spawns a `prime-agent worker` in another
  process group and the worker spawns `uv`/kernel processes in yet another
  process group under the daemon's session. Sending `SIGTERM` to the ACP pid
  exited the ACP process (rc -15), but the daemon survived under pid 1 and
  `uv venv`/`uv pip install` kept running for the session root. Killing the
  ACP process group cannot reach the daemon (`ESRCH`). A plain
  process-group `SIGTERM -> SIGKILL` cleanup therefore **fails** to clean
  prime's daemon/worker/kernel children; cleanup must kill the daemon session
  tree (or use `prime-agent shutdown --force --daemon-socket ...`) and verify
  no survivors.
- Leaked processes in the probe box were cleaned explicitly after each probe;
  box `alx-5435` remains running for the next implementation task.

## Readiness, model polling and latency facts

- OpenCode: no separate readiness/auth-check RPC; `initialize` is 1.7-2.2 s,
  `session/new` 6-7 s (it creates SQLite state and starts the internal
  `serve`), and the first completion in a session is the automatic title
  generation. `configOptions` in `session/new`/`session/load` is the model
  catalogue source; `session/set_config_option` is the supported selector.
  `opencode-login` is the auth method; the connector should keep readiness
  lazy and avoid an `auth status` CLI call.
- prime-agent: `initialize` ~0.2-1.3 s, `session/new` ~0.25 s; no auth check
  is required for `initialize` (clean environment still initializes and
  exposes a bundled model), while `model list` / RPC `get_state` report
  `No authenticated models available...` in a clean environment. The model
  catalogue comes from `models.json`/bundled `models.bundled.json` and
  `session/new` `configOptions`; the heavy lazy step is the first
  `python_repl` call (~54 s fresh root), which affects turn timeouts and
  readiness calculations.

## Session identity, storage and resumption vs `ConversationID`

`TurnSpec.ConversationID` (`internal/harness/harness.go:261-263`) is the key
under which the session actor owns one conversation (`internal/harness/actor.go:29-39`).
`internal/harness/resume.go` provides a JSONL-prefix checkpoint
(`ResumeMarker{SessionFile, Bytes, SHA256}`, `:16-22`; `ValidateResumePrefix`,
`:27`; `WriteResumeRecord`, `:71`; `ResumeTracker`, `:87`) so a truncated,
rolled-back or replaced native session fails as lost.

| Item             | OpenCode 2.2.5                                                                                                                                                                                                                                                                                                                                                                 | prime-agent 0.10.2                                                                                                                                                                                                                                                                                                                                                  |
| ---------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| ACP session id   | server-minted `ses_...` returned by `session/new`; `session/load` accepts it and replays updates before returning `configOptions`; bad id is `-32602` `Invalid session ID` (`data.field:"sessionID"`)                                                                                                                                                                          | server-minted UUID returned by `session/new`; `session/load`/`resume` are `-32601`; one session per ACP connection (second `session/new` is `-32603`); a new connection starts a new session                                                                                                                                                                        |
| Native storage   | `home/.local/share/opencode/opencode.db` (SQLite, ~15 MB per fresh root), plus `log/`, `shell/`, `repos/`, `state/`; no JSONL session file to hash                                                                                                                                                                                                                             | `home/.prime/agent/sessions/*.jsonl` with `.window-cache.json`; first file begins `{"version":7,"generation":...,"header":"{\"type\":\"session\",\"version\":3,\"id\":\"...\",\"cwd\":...,\"rlmDepth\":0}",...}`                                                                                                                                                    |
| Contract mapping | connector can keep a `ConversationID -> ses_...` resume record (like Codex's `resumeRecord{ThreadID,Path}`, `internal/harness/codex/protocol.go:31-34`) and validate with `session/load`; `ResumeMarker`/`ValidateResumePrefix` cannot be applied to SQLite without an export, so prefix verification needs a connector decision (or session/load is the only existence check) | ACP cannot reload a session by id at all; `Facts().ContinuesConversationByID` must be `false`. ADR-anntnxdj `:263` explicitly names “`loadSession` absent in ACP, as on prime-agent today” as the case that “answers each question alone”; ADR-4khgzeyp `:90-97` expects a new session after cancel to resume the conversation from disk, which prime ACP cannot do |

`ADR-4khgzeyp` `:42-48` describes ACP v1 as “per connection, many
sessions”; prime 0.10.2 violates that assumption with one session per
connection. OpenCode has the reload surface (`loadSession:true`,
`session/load:true`) needed by `ADR-4khgzeyp` decision 1/3, but its SQLite
store is not the JSONL shape `resume.go` was written for; a connector-specific
resume record and a decision on session-loss proof are required.

## Contract cross-check against `internal/harness` (`file:line` at `cb04b96b7`)

| Contract surface                                                                  | Source                                                                                                                                                                                                                                                                                                                                                                                                                                 | OpenCode 2.2.5 measured fit                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             | prime-agent 0.10.2 measured fit                                                                                                                                                                                                                                                                                     |
| --------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `Harness{ConnectorFacts, Readiness(ctx), Run(ctx, TurnSpec)}`                     | `internal/harness/harness.go:21-29`; `Turn{Events, Cancel, Wait}` `:31-46`                                                                                                                                                                                                                                                                                                                                                             | fits: ACP turn maps to `session/prompt`, updates to events, cancel notification to `Turn.Cancel`, prompt result to terminal                                                                                                                                                                                                                                                                                                                                                                                             | fits mechanically only; native Python tool and leak make it unusable under v0.11 gate                                                                                                                                                                                                                               |
| `Facts{ToolBoundary, ContinuesConversationByID, ReportsAnsweringModel, Steering}` | `harness.go:113-151`                                                                                                                                                                                                                                                                                                                                                                                                                   | `ToolBoundary` unresolved: `permission:"deny"` removes 12/13 built-ins and fail-closes `skill` calls, but `skill` stays advertised and project skill text is in the prompt; strict “switched off” (`ADR-anntnxdj:251-255`) is not met yet. `ContinuesConversationByID:true` via `loadSession`/`session/load`. `Steering: QueuesNextQuestion`. `ReportsAnsweringModel` unproven because `session/prompt` carries no model field                                                                                          | `ToolBoundary` cannot be `NocxToolsOnly`: native `python_repl` is always advertised and executes host commands. `ContinuesConversationByID:false` (no `loadSession`, one session per connection; see above). `Steering: QueuesNextQuestion`. `ReportsAnsweringModel` unproven because prompt result has no model    |
| `Steerer` / `SteerHandback`                                                       | `harness.go:48-65`; `ErrNotSteerable`/`ErrSteerNotTaken` `internal/harness/base.go:26-34`; actor ack `actor.go:388-405`                                                                                                                                                                                                                                                                                                                | ACP has no steer: a second `session/prompt` is rejected; `Turn.Steer` must return `ErrNotSteerable` (the `harnesstest.Steering` assertion, `harnesstest/scenarios.go:44-68`). `QueuesNextQuestion` means the actor keeps the person’s message for the next question (`ADR-anntnxdj:440-442`)                                                                                                                                                                                                                            | same: second `session/prompt` is rejected `-32603`; return `ErrNotSteerable` and state `QueuesNextQuestion`; do not advertise `Steers`                                                                                                                                                                              |
| `Protocol{Start, NewCodec}` / `Launch{Argv, Dir, Env, Cleanup}`                   | `base.go:40-45, 53-57, 126-136`; `DefaultMaxLineBytes = 4 << 20` `base.go:18`                                                                                                                                                                                                                                                                                                                                                          | launch `opencode acp` in pane dir with isolated `HOME`/`XDG_*`; internal `opencode serve --stdio --port 0` is a child that SIGTERM reaps in the probe; `Launch.Cleanup`/`CloseConversation` must also stop it on spawn failure                                                                                                                                                                                                                                                                                          | launch `prime-agent --mode acp` with `--daemon-socket` under the private root; SIGTERM to ACP does **not** stop the daemon/worker/uv session tree; `Launch.Cleanup`/cancel/shutdown must stop it and verify no survivors (`harnesstest/scenarios.go:284-292` checks cancelled agent and bridge PIDs exit)           |
| `TurnSpec{Tools ToolBridge}` / bearer secrecy                                     | `harness.go:253-285`; `harnesstest` secret check `harnesstest/scenarios.go:228-235`, suite bridge `harnesstest/suite.go:174-212`                                                                                                                                                                                                                                                                                                       | `ToolBridge.Command`/`Env` map naturally to OpenCode MCP `command/args/env`, and `{env:VAR}` works, **but** ACP `session/new mcpServers.env` and config `environment` deliver the bearer to the agent process; this contradicts `ToolBridge` comment `harness.go:280-285` (“the agent itself must never see it”). Direct MCP exposure under deny requires config `codemode:false`; `session/new mcpServers` alone cannot set it and with default Code Mode the only call path is built-in `execute`, which deny removes | ACP `mcpServers`/global MCP did not connect at all in probes (0 HTTP/stdio); native REPL still exposes `rlm.mcp`/`mcp.call_tool`; cannot prove fail-closed foreign MCP removal without a negative test                                                                                                              |
| `ResumeMarker`/`ValidateResumePrefix`/`WriteResumeRecord`                         | `internal/harness/resume.go:16-22, 27, 52, 71, 87`                                                                                                                                                                                                                                                                                                                                                                                     | not applicable to OpenCode SQLite; use connector-owned `ConversationID -> ses_...` record + `session/load` existence check; a missing/invalid id is `-32602` and the conversation must be reported lost                                                                                                                                                                                                                                                                                                                 | no resume through ACP; `ContinuesConversationByID:false`; prime's JSONL files exist only on disk and cannot be loaded via ACP                                                                                                                                                                                       |
| `CatalogueService` / `AgentCatalogue{ID, ToolBoundary, Readiness, Models}`        | `internal/harness/catalogue.go:16-20, 44, 101-113`                                                                                                                                                                                                                                                                                                                                                                                     | readiness via `initialize`/`session/new` `configOptions`; no standalone auth-check RPC; `session/set_config_option` changes model; catalogue models are `configOptions` select options; first `session/new` costs 6-7 s and first completion is title generation                                                                                                                                                                                                                                                        | readiness cannot rely on `initialize` alone: clean env `initialize` succeeds with bundled model while `model list`/RPC `get_state` report `No authenticated models available...`; first `python_repl` costs ~54 s for kernel bootstrap and must not be part of `Readiness`; `configOptions` carries model catalogue |
| Reference connector facts                                                         | `pi/pi.go:46-53` (`NocxToolsOnly`, continues, reports model, `Steers`), `pi/protocol.go:130` (`--no-builtin-tools --tools mcp__nocx__* -e ...`), `claude/claude.go:34-42` (`NocxToolsOnly`, continues, reports model, `QueuesNextQuestion`), `codex/codex.go:36-44` (`NocxToolsByInstruction`, `QueuesNextQuestion`), `codex/protocol.go:374` (no answering model refused), `omp/omp.go:48-56` (`NocxToolsOnly`, `QueuesNextQuestion`) | neither ACP agent can copy a reference connector unchanged: OpenCode has no `--no-builtin-tools`; it uses permission/config gating and ACP session/config. Its `QueuesNextQuestion` matches claude/codex/omp, not pi's `Steers`                                                                                                                                                                                                                                                                                         | prime has no `--no-builtin-tools`, no `-e` extension, no `loadSession`, one session per connection; `--mode rpc` is not pi's protocol; it cannot be routed through `pi` connector or copied from it                                                                                                                 |
| `harnesstest` behaviour suite                                                     | `harnesstest/scenarios.go:31-49` (`Steering`, `assertSteeringStatement`), `:252-292` (one terminal, `Wait` == terminal, cancelled agent/bridge exit), `:296+` (`ModelPin`), `harnesstest/suite.go:32-48` (`RunFakeProcessChecks`)                                                                                                                                                                                                      | requires a connector driver over the real ACP CLI with fake model/MCP; `assertSteeringStatement` needs `Turn.Steer` returning `ErrNotSteerable`; `ModelPin` needs `session/set_config_option` and confirmation the prompt result/usage identifies the chosen model; negative checks needed for built-ins, `skill`, project config/AGENTS/plugins/skills, foreign MCP, bearer secrecy                                                                                                                                    | cannot pass `harnesstest` under the gate: forced native tool execution, project context/skills flags ignored, daemon process leak (cancelled agent exits check), no conversation resume; do not write a driver until the fork is decided                                                                            |
| Settings detection and readiness owner                                            | `internal/agentrecord/agentrecord.go:17-23` (one record: command, args, env, icon, disabled, resume shapes); `internal/agentdetect/detect.go:180-230` (`Detect`, `readiness` probe); `frontend/src/agent-installed-section.tsx:73-154, 260-401`; `frontend/src/agent-readiness.ts:141-162`                                                                                                                                             | needs an agent record (`opencode`, `opencode acp`) detected on login-shell PATH and a connector catalogue entry keyed by that id. Settings row shows connector badge, version, status dot (`Ready`/`Not configured`/`Not installed`), backend readiness message, `N models available` only when ready and models >0, optional `ToolBoundary` notice, `Answering` badge or `Use for answering`, and the per-agent model combobox (`RolesSection`) whenever models are offered even if not configured                     | needs record (`prime-agent`, `--mode acp`) and connector entry, but cannot be offered for the answering role while gate fails; readiness must not say Ready on `initialize` alone (clean env has no authenticated model); model list/`get_state` say no authenticated models; first tool call 54 s                  |

### Settings (`agent-settings`) and the answering role

What the current Settings surface actually renders
(`frontend/src/agent-installed-section.tsx`):

- `connectorDetail` (`:128-154`) adds the backend `readiness.message` (or
  the local `Install <agent> to use this agent.` line for `not_installed`), then
  `N models available` only when `readiness.state === 'ready' && models.length > 0`,
  then, only for `nocx_tools_by_instruction`, the warning “Only tools reached
  through the nocx bridge follow nocx approval rules; this agent’s built-in
  tools and its own MCP servers are not governed by them.” (`:145-152`).
- Each row (`:314-369`) shows the record display name, `Assistant connector`
  badge when a connector catalogue entry exists, version, a status dot from the
  exhaustive readiness switch (`:96-108`), and either an `Answering` badge
  (`:353-356`) or `Use for answering` button (`:357-366`) when the row has
  models and a saved model value is known. `Use for answering` writes
  `roles.assignRole({agentId, role:'answering', model})` (`:200-225`).
- When the connector offers models (`:377-401`, `RolesSection` on `:382-401`),
  the per-agent model choice is shown even if its default model is
  not-configured; an empty model list hides the control. `agent-readiness.ts:141-162`
  renders the chip: a ready answering role shows the agent id and `Agent default`
  when `model === null`, otherwise the chosen model id; unresolved `model-gone`
  and `not-configured` carry `canChoose: true` so the chip opens Settings.

Consequences for the slice:

- **OpenCode:** show it as `Assistant connector` with `Ready` only after
  the managed config/provider answers with at least one model in
  `session/new`/`session/load` `configOptions`; show `Not configured` with the
  real diagnostic when `initialize`/`session/new` fails or no model is offered;
  `opencode-login` is the only auth method and readiness must stay lazy. The
  model list is the `configOptions` `model` select (exact value strings such as
  `local/fake-model`); choosing a model must be saved per agent and applied with
  `session/set_config_option`. Do not show `NocxToolsOnly` until `skill`/project
  skill exposure is resolved; if the connector declares
  `NocxToolsByInstruction`, the existing warning appears (and is broader than
  the measured deny behaviour, which is a contract-representation question).
- **prime-agent:** do not offer a usable `Answering` badge while its ACP
  connector cannot pass the gate; if detected, the row should be a terminal
  record or a not-supported/blocked connector state, not a selectable model
  catalogue. If an ACP implementation is attempted later, readiness must not
  be `Ready` merely because `initialize` succeeded in a clean environment:
  `model list`/`get_state` report no authenticated model and the model
  `currentValue` is a JSON-array string that must be parsed into a stable
  harness model id; `ReportsAnsweringModel` must be proven by `ModelPin` before
  enabling pinning. The first `python_repl` bootstrap (~54 s) belongs to tool
  startup, never to a readiness poll, and prime must not appear as `Ready` when
  it cannot authenticate.

## ADR and charter cross-check; the stage-9 fork

Read against `docs/milestones/v0-11.md` and `ADR-anntnxdj`
(`cb04b96b7`):

- **The charter names the agents.** `v0-11.md:10-14` says the owner’s agreed
  order is `omp`, `Claude Code`, `Codex`, `prime-agent` (stages 6-9,
  `nocx-a62cl.7`-`.10`). `:18-27` binds `ADR-anntnxdj`’s five agents by name
  (Claude Code, Codex, `pi`, `omp`, `prime-agent`) and its Option E/Decision 1
  routing: `prime-agent` uses ACP over stdio “or the `pi` family if its
  `--mode rpc` matches `pi`’s protocol”, and every later agent enters through
  ACP. Stage 9 is explicitly `prime-agent` (`:83-84`), and the check requires
  Settings, streaming, tool approval through the authority pipeline and
  `harnesstest` for each connector in scope (`:86-93`). `:111-114` puts
  “any agent or connector outside the owner-named set” in **Out**.
- **The ADR’s transport fork is explicit.** `ADR-anntnxdj:182-185` chooses one
  contract and a connector per agent family, with ACP for `prime-agent` and
  every later agent; `:29-34` says the five agents come first by name and
  each is an implementation of one abstraction; `:237-247` lists the ACP row
  as `prime-agent, later` and says prime goes through the `pi` family only if
  its `--mode rpc` is `pi`’s protocol. The measurement shows it is not: prime
  has no `-e` extension and no `--no-builtin-tools`, and its RPC command set
  is daemon-oriented and broader than `pi`’s (`pi/protocol.go:130`).
- **The measurements do not support keeping prime on stage 9.** Prime 0.10.2
  fails the v0.11 gate on built-in tools, project context/skills flags,
  process cleanup and conversation reload; adding a connector would be
  papering over the failures, not implementing the contract. The only
  candidate that comes close is OpenCode 2.2.5, but OpenCode is **outside the
  owner-named five and outside the charter’s Out boundary** (`v0-11.md:113`).
- **Therefore this is a fork that cannot be closed by the worker or by a
  connector PR.** `v0-11.md:72-73` says a measurement that gives grounds to
  change a connector’s transport is recorded in a **new ADR**. Swapping stage 9
  to OpenCode changes the milestone scope and the owner-named agent set: it
  needs the owner’s decision (scope/priority and the Out boundary) and the
  Development Coordinator’s agreement recorded on the tracked work before a
  PR (`AGENTS.md` Git authority), then a new ADR superseding the relevant
  `ADR-anntnxdj` routing/agent-set statements and a charter edit. Deferring
  `prime-agent` without a replacement leaves stage 9 unfinished; whether
  `v0-11` may close after a smaller subset is explicitly the owner’s open
  question (`v0-11.md:126-130`). A new ADR is required in either case if the
  plan changes; the OpenCode slice itself is **not** approved by this report.

Options the coordinator/owner must choose between:

1. **Defer `prime-agent` ACP in v0.11** (recommended by the measurements):
   close or park `nocx-a62cl.10` as blocked on upstream prime promotion
   (`--no-builtin-tools`/context isolation/daemon cleanup/loadSession) and
   decide the delivery boundary (`v0-11.md:126-130`); no new connector is
   added and the five-agent set stays intact until the owner decides.
2. **Replace stage 9 with an OpenCode connector**: owner decision on the
   charter Out boundary, coordinator agreement, new ADR naming OpenCode as the
   ACP connector (and recording what happens to prime), then implementation +
   independent review + green PR tasks. Even this option is conditional on
   resolving the remaining gate gaps (project skill prompt injection,
   `skill` visibility, ACP bearer secrecy, and direct MCP exposure).
3. **Keep `prime-agent` on stage 9 and attempt a connector**: not recommended;
   it would fail the mandatory gate and `harnesstest` as measured, and would
   need a sandbox/supervisor ADR and an upstream fix for the CLI flags and
   process lifecycle.

## v0.11 security gate verdict (measured, not aspirational)

| Gate requirement                                            | OpenCode 2.2.5                                                                                                                                                                                                                                                                                                                                                            | prime-agent 0.10.2                                                                                                                                                                                                                                             |
| ----------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Official CLI + protocol only, no OAuth tokens/internal APIs | Yes for the measured path (`opencode acp` + managed config)                                                                                                                                                                                                                                                                                                               | Yes for the measured path (`--mode acp` + isolated config); no provider auth used                                                                                                                                                                              |
| Ban built-in tools fail-closed                              | **Partial / open:** `permission:"deny"` removes 12/13 tools and fail-closes `shell`, `skill` calls (no execution, failed update), but `skill` remains advertised; `codemode` default exposes built-in `execute` unless disabled                                                                                                                                           | **No:** native `python_repl` is always advertised and executes host Python/commands; no CLI flag to disable it                                                                                                                                                 |
| Ban foreign MCP                                             | **Partially proven:** project MCP is disabled by `OPENCODE_DISABLE_PROJECT_CONFIG=1`; stdio MCP via `session/new` connects with env; tool is callable through Code Mode `execute` (`ECHO:hello-mcp`), direct exposure requires managed config `codemode:false` (session `codemode:false` ignored); HTTP MCP unverified; isolate config/HOME and pass only intended server | ACP `session/new`/global `mcpServers` did not connect in probes, but the REPL exposes `rlm.mcp` and system prompt documents `mcp.call_tool`; no deterministic "no MCP" proof beyond empty config/isolated home, and negative tests are required                |
| Ban project hooks/instructions                              | **Partial / open:** `OPENCODE_DISABLE_PROJECT_CONFIG=1` removed project `opencode.json`, project MCP, project `AGENTS.md` and project plugins (L1/L2), but project `.opencode/skills` and `.claude/skills` prompt text remains even with disable flags (K2, V1-V3)                                                                                                        | **No:** `--no-context-files`/`--no-skills` are ignored in ACP; project `AGENTS.md` and skills inventory are injected even with `--system-prompt`                                                                                                               |
| Process-group cleanup                                       | SIGTERM to ACP cleaned both ACP and child `serve` in the probe; own ACP + reap child; do not attach to a separately started service                                                                                                                                                                                                                                       | **No:** daemon/worker/uv live in separate sessions/process groups; SIGTERM to ACP leaves daemon and uv running; needs daemon-session kill or `prime-agent shutdown --force` plus verification                                                                  |
| One-time MCP token per session in memory/env                | Observed delivered to stdio MCP child (`NOCX_TOKEN`) and `{env:VAR}` substitution works; **not** secret from the agent: ACP `session/new mcpServers.env` / config `environment` exposes the bearer to the agent process, contradicting `ToolBridge` (`harness.go:280-285`)                                                                                                | No MCP connection observed to test token delivery; must be proven by negative tests if MCP is added                                                                                                                                                            |
| Lazy readiness/models polling                               | `initialize` and `session/new` are the readiness boundary; model list in `configOptions`; no separate auth CLI check; first completion is automatic title generation                                                                                                                                                                                                      | `initialize`/`session/new` quick, but clean env reports no authenticated models while still exposing a bundled model; first Python tool call lazily bootstraps a kernel (~54 s) and daemon persists; model list from config/`get_state`/`get_available_models` |

## Recommendation for the stage-9 slice

1. **Take the fork decision first; do not open a connector PR from this
   report.** `prime-agent` on stage 9 is not implementable under the v0.11
   gate in its installed 0.10.2: native `python_repl` executes host commands,
   `--no-context-files`/`--no-skills` are ignored, there is no `loadSession`
   or conversation resume, and the daemon/worker/uv session tree survives ACP
   SIGTERM. Prime also cannot take `ADR-anntnxdj`’s `pi`-family fallback,
   because `--mode rpc` has neither `-e` nor `--no-builtin-tools` and uses a
   broader daemon command set than `pi` (`pi/protocol.go:130`). The
   measurement recommendation is **defer/park `nocx-a62cl.10`** and have the
   owner settle the `v0-11` delivery boundary (`v0-11.md:126-130`), or make
   the explicit replacement decision below.
2. **OpenCode is the only measured candidate that can reach nocx tools, but
   it is not yet gate-green and is outside the owner-named set.** The MCP
   question raised in review is answered: OpenCode’s default Code Mode hides
   MCP tools from the direct tool list, and a stdio MCP tool is callable
   through `execute` (`ECHO:hello-mcp`); managed config `codemode:false`
   exposes it directly as `nocx_echo_probe`, with permission allow under
   `"*":"deny"`. However, before any implementation slice the following must
   be decided/proven:
   - **Charter/ADR fork:** swapping stage 9 to OpenCode changes the agent set
     and violates the current Out boundary (`v0-11.md:113`); it needs the
     owner’s explicit decision, the Development Coordinator’s recorded
     agreement, a new ADR (`v0-11.md:72-73`) and a charter edit. The worker
     cannot make this change.
   - **Gate blockers:** `skill` remains advertised under deny (though calls
     fail), project skill prompt text remains even with
     `OPENCODE_DISABLE_PROJECT_CONFIG=1` and the Claude-Code disable flags,
     and ACP MCP env exposes the bearer to the agent process, contradicting
     `ToolBridge` (`harness.go:280-285`). Direct MCP tool exposure under deny
     also requires the managed-config `codemode:false` path because `execute`
     is removed by deny. These need either an upstream/config answer or an
     explicit owner/ADR decision; they cannot be filed away as follow-ups.
   - **Contract facts:** `ToolBoundary` cannot be declared truthfully until
     the `skill`/prompt issue is resolved; `ContinuesConversationByID` can be
     `true` via `session/load`, but SQLite storage requires a connector-owned
     `ConversationID -> ses_...` record rather than `ResumeMarker`; `Steering`
     is `QueuesNextQuestion` (second prompt rejected, `Turn.Steer` returns
     `ErrNotSteerable`); `ReportsAnsweringModel` needs `ModelPin` proof because
     prompt results carry no model. Settings should use the existing
     `agent-settings` rows (connector badge, readiness dot/message,
     models count, optional tool-boundary warning, per-agent model combobox,
     `Answering` badge); no second UI surface is needed.
   - **Negative `harnesstest` before a green PR:** forced `shell`/other
     built-in, forced `skill`, project `opencode.json`/`AGENTS.md`/plugins/
     skills, foreign MCP, bearer not in agent environment/wire, process exit
     after cancel, `Steering`/`QueuesNextQuestion`, and `ModelPin`; plus a
     cancellation test with a pending tool.
     If the owner and Coordinator accept the fork and the gate answer, the
     implementation can proceed as: new ADR/charter update, one implementation
     task (OpenCode ACP connector + negative `harnesstest` checks + event/cancel/
     usage mapping), one independent review task, and one green PR task. If they
     do not, do not start an OpenCode connector; park stage 9 and record the
     blocked/deferred decision in the tracker.
3. **Contract/ADR:** no wire contract change is required for the measurement
   itself, but ACP MCP bearer delivery and the `ToolBoundary` representation
   need an explicit contract/ADR decision before implementation. A new ADR is
   required for any change to the milestone’s agent set/transport
   (`v0-11.md:72-73`); a sandbox/supervisor for prime would require its own
   ADR and is not recommended now.
4. **What to tell Settings users:** nothing changes until the fork is decided.
   If an OpenCode connector is approved, it must appear under the existing
   `AgentInstalledSection` as `Assistant connector` with `Ready` only after a
   usable model catalogue and with the readiness diagnostic otherwise; a
   not-configured row still offers its other models where available. Prime
   must not appear as a selectable answering connector while blocked.

## Related observation

At measurement time on 2026-12-24, PR #1301 (`fix(ssh): match Russian integration choices to the
consent note`, `nocx-rkv71`, branch `fix/ssh-method-labels`) was open and mergeable: 11/12 checks
were `SUCCESS`, `ci-mac` was `CANCELLED`; it merged later that day in `c160d325e`.
