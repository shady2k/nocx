/**
 * A fake OpenAI-compatible /chat/completions SSE server for the e2e suite
 * (nocx-x8s2.2's proof).
 *
 * WHY A SECOND FAKE, WHEN internal/assistant/probe_test.go HAS ONE (AD-8).
 * The Go fake is an in-package httptest server living and dying inside one
 * `go test` process; nothing outside that process can reach it. The e2e
 * needs a server the BACKEND process dials — nocx-server is spawned by
 * Playwright and must reach the model endpoint over 127.0.0.1, so the server
 * has to be owned by the spec process itself. A Node http server in the
 * Playwright worker is that owner: same host network namespace as the
 * nocx-server child it spawns, scripted by the very test driving the browser.
 *
 * The wire shape is kept IDENTICAL to the Go fake's (probe_test.go:
 * streamOK/chunkJSON): each content delta is one
 * `data: {chat.completion.chunk JSON}\n\n` frame carrying
 * delta.role/content and finish_reason ("" on content chunks, "stop" on the
 * last), then a `data: [DONE]\n\n` terminator. Real pi consumes these
 * responses using the provider configured in the disposable home.
 *
 * AND THE MODEL CAN PROPOSE A TOOL. `toolCalls` scripts one
 * `delta.tool_calls` frame finishing the response with `tool_calls` — the
 * shape matched against the two Go fakes that already drive this client
 * (internal/assistant/policy_test.go streamToolCalls,
 * internal/transport/ws_readscreen_test.go streamToolCallChunk); see
 * toolCallFrame below for what each member is for. Without it the fake
 * could only make the model SPEAK, so the assistant's approval prompt had
 * no end-to-end coverage at all (nocx-aospw).
 *
 * SCRIPTED, NOT RANDOM: the test decides the answer, per request, in order.
 * `holdAfter` lets a response write its first N content chunks and then WAIT
 * for an explicit release() — the spec can hold one answer open while a
 * second ask is made, and can observe PARTIAL text in the flow (streaming)
 * before the answer closes. Nothing here sleeps: the spec polls request
 * state and releases explicitly, so the hold is a fact about the server,
 * never a timing bet.
 */
import { createServer, type Server, type IncomingMessage, type ServerResponse } from 'node:http'
import type { AddressInfo, Socket } from 'node:net'

export interface FakeRequest {
  readonly id: number
  /** Server-side TCP connection identity, stable across keep-alive requests. */
  readonly connectionId: number
  /** The raw request body the backend sent (the OpenAI chat-completions
   *  request: model, messages, stream). */
  readonly body: string
  /** The Authorization header, verbatim ('' when the client sent none). */
  readonly authorization: string
  /** The request path, e.g. /v1/chat/completions. */
  readonly path: string
  /** Every request header the backend sent, verbatim — the endpoints
   *  surface's custom headers (nocx-lyyk) are asserted here. */
  readonly headers: Record<string, string | string[] | undefined>
  /** received — connection open, no content chunk written yet
   *  streaming — holdAfter content chunks flushed, response held or writing
   *  done — the whole stream, [DONE] included, was written out */
  state: 'received' | 'streaming' | 'done'
  /** Content chunks flushed so far. */
  chunksSent: number
}

/** One tool call the scripted model PROPOSES (design §6): the tool by the
 *  name the registry declares (internal/agenttools/registry.go — files.read,
 *  readScreen, run, git.status) and the arguments it is called with.
 *
 *  `arguments` is an object here and a JSON STRING on the wire, which is
 *  what OpenAI's shape carries and what the client parses back into the
 *  object the tool's params schema (contracts/tools/<name>.schema.json) is
 *  applied to. The spec writes the object; the serialisation is this
 *  module's business.
 *
 *  A resource argument must name the resource EXACTLY as the backend spells
 *  it — readScreen's `sessionId` is compared for identity against the run's
 *  grant scope (internal/assistant/policy.go inScope), so an invented id is
 *  REFUSED before it can ask. A spec that wants the ask must pass the
 *  session id the product itself used. */
export interface ScriptedToolCall {
  /** The tool name the model calls, e.g. 'readScreen'. */
  name: string
  /** The call's arguments, serialised to the wire's JSON string. */
  arguments: Record<string, unknown>
  /** The call id the approval binding names (default 'call_<n>'). */
  id?: string
}

export interface StreamScript {
  /** One string per content delta. The concatenation is the answer.
   *
   *  A FUNCTION is given the request body this response is answering, and
   *  returns the chunks — so a script can write its answer FROM what the
   *  model was actually sent, tool results included, instead of from what
   *  the spec hoped would be sent.
   *
   *  That distinction is the whole point where a tool's RESULT is the thing
   *  under test. A fixed script says the marker because the spec typed the
   *  marker into the fixture; a derived one says it only if the marker
   *  reached the model, so the sentence a person reads in the answer block
   *  is evidence about the product rather than about the fake. Used by
   *  agent-reads-the-screen.spec.ts; every other script here is fixed, and
   *  should stay fixed unless it is asserting the same kind of thing. */
  chunks: string[] | ((body: string) => string[])
  /** Hold the response open after this many content chunks have been
   *  flushed (default: write all chunks without holding). A held response
   *  stays `streaming` until release(id) lets it finish. The hold is among
   *  CONTENT chunks only. */
  holdAfter?: number
  /** The model id echoed in the chunk frames (default 'e2e-model'). */
  model?: string
  /** OpenAI token counts; absent means the provider stated no usage. */
  usage?: {
    prompt_tokens: number
    completion_tokens: number
    total_tokens: number
    prompt_tokens_details?: { cached_tokens: number }
  }
  /** Tool calls this response PROPOSES, written as one frame after the
   *  content chunks and finishing the response with `tool_calls` instead of
   *  `stop`. Absent or empty: a content-only response, exactly as before.
   *
   *  A FUNCTION receives the request body so a measurement can call a tool
   *  with an id the product actually announced, rather than with a
   *  test-invented id. */
  toolCalls?: ScriptedToolCall[] | ((body: string) => ScriptedToolCall[])
}

/** Match semantic tool scripts to the MCP names the agent actually offered. */
function scriptedCalls(body: string, script: StreamScript): ScriptedToolCall[] {
  const calls =
    typeof script.toolCalls === 'function' ? script.toolCalls(body) : (script.toolCalls ?? [])
  if (calls.length === 0) return []
  const request = JSON.parse(body) as { tools?: { function: { name: string } }[] }
  return calls.map((call) => {
    const advertised = request.tools?.find(
      (tool) => tool.function.name === `mcp__nocx__${call.name.replaceAll('.', '_')}`,
    )
    return advertised ? { ...call, name: advertised.function.name } : call
  })
}

const CHUNK_ID = 'chatcmpl-e2e'

/** One OpenAI chat.completion.chunk frame, byte-identical in shape to
 *  internal/assistant/probe_test.go's chunkJSON. */
function chunkFrame(model: string, content: string, finish: string): string {
  return JSON.stringify({
    id: CHUNK_ID,
    object: 'chat.completion.chunk',
    created: 0,
    model,
    choices: [{ index: 0, delta: { role: 'assistant', content }, finish_reason: finish }],
  })
}

/** One chat.completion.chunk frame carrying TOOL CALLS — the whole proposal
 *  in a single frame, finishing the response with `tool_calls`.
 *
 *  MATCHED AGAINST, not invented from the OpenAI docs: this is field for
 *  field `internal/assistant/policy_test.go`'s streamToolCalls and
 *  `internal/transport/ws_readscreen_test.go`'s streamToolCallChunk — the
 *  two Go fakes whose frames our own client already parses. Every member is
 *  there for a reason on the client side: eino's openai adapter decodes the
 *  delta into `[]openai.ToolCall` and maps it to `schema.ToolCall`
 *  (eino-ext/libs/acl/openai chat_model.go, toMessageToolCalls), so `id`
 *  becomes the call id the approval binding names, `type` must be
 *  "function", and `function.arguments` is a STRING. `index` identifies the
 *  call within the streamed response, as pi's OpenAI client requires.
 *
 *  A REAL provider may split one call's arguments across several frames.
 *  This fake does not, because nothing in this suite tests eino's
 *  concatenation; if a spec ever needs that, it is a second frame shape and
 *  it gets its own matching exercise. */
function toolCallFrame(model: string, calls: readonly ScriptedToolCall[]): string {
  return JSON.stringify({
    id: CHUNK_ID,
    object: 'chat.completion.chunk',
    created: 0,
    model,
    choices: [
      {
        index: 0,
        delta: {
          role: 'assistant',
          tool_calls: calls.map((c, i) => ({
            index: i,
            id: c.id ?? `call_${i + 1}`,
            type: 'function',
            function: { name: c.name, arguments: JSON.stringify(c.arguments) },
          })),
        },
        finish_reason: 'tool_calls',
      },
    ],
  })
}

export class FakeOpenAI {
  private server: Server | null = null
  private baseUrl_ = ''
  private scripts: StreamScript[] = []
  private readonly requests_: FakeRequest[] = []
  private readonly releases = new Map<number, () => void>()
  private nextId = 1
  private nextConnectionId = 1
  private readonly connections = new Map<Socket, number>()
  private readonly closeOnReuse = new Set<number>()
  private readonly rejectedReuses_: { connectionId: number; path: string }[] = []

  /** Bind 127.0.0.1:0 (OS-assigned port). Resolves with the base URL the
   *  endpoint form should be given: http://127.0.0.1:<port>/v1. */
  start(): Promise<string> {
    const { promise, resolve, reject } = Promise.withResolvers<string>()
    const server = createServer((req, res) => this.handle(req, res))
    server.on('connection', (socket) => {
      const id = this.nextConnectionId++
      this.connections.set(socket, id)
      socket.once('close', () => {
        this.connections.delete(socket)
        this.closeOnReuse.delete(id)
      })
    })
    server.once('error', reject)
    server.listen(0, '127.0.0.1', () => {
      this.server = server
      const { port } = server.address() as AddressInfo
      this.baseUrl_ = `http://127.0.0.1:${port}/v1`
      resolve(this.baseUrl_)
    })
    return promise
  }

  /** Reject the next request that reuses any previously accepted socket,
   *  before reading its body or consuming a response script. No timeout:
   *  this models a peer close racing with reuse, only when the spec arms it.
   *  A client opening a fresh connection is unaffected. */
  closeOnNextReuse(): readonly number[] {
    if (!this.server) throw new Error('fake-openai: not started')
    this.closeOnReuse.clear()
    for (const request of this.requests_) this.closeOnReuse.add(request.connectionId)
    if (this.closeOnReuse.size === 0) throw new Error('fake-openai: no previous request')
    return [...this.closeOnReuse]
  }

  /** Requests rejected at the reuse boundary, not accepted model calls. */
  rejectedReuses(): readonly { connectionId: number; path: string }[] {
    return this.rejectedReuses_.map((r) => ({ ...r }))
  }

  /** The base URL the endpoint form should be given
   *  (http://127.0.0.1:<port>/v1). Valid after start(). */
  baseUrl(): string {
    if (!this.baseUrl_) throw new Error('fake-openai: not started')
    return this.baseUrl_
  }

  /** Close the listener. Idempotent. Held responses are released first so
   *  their sockets close and the listener can finish; a bounded fallback
   *  guarantees teardown never hangs the suite. */
  stop(): Promise<void> {
    const s = this.server
    this.server = null
    if (!s) return Promise.resolve()
    this.releaseAll()
    const { promise, resolve } = Promise.withResolvers<void>()
    const timer = setTimeout(() => {
      try {
        s.closeAllConnections()
      } catch {
        /* already closed */
      }
      resolve()
    }, 500)
    s.close(() => {
      clearTimeout(timer)
      resolve()
    })
    return promise
  }

  /** Script the NEXT request. Scripts are consumed in request order; a
   *  request with no script left answers with a single 'ok' chunk. */
  setScript(script: StreamScript): void {
    this.scripts.push(script)
  }

  /** Let a held request finish its remaining chunks and [DONE]. No-op for a
   *  request that is not held or already done. */
  release(id: number): void {
    const fn = this.releases.get(id)
    this.releases.delete(id)
    fn?.()
  }

  releaseAll(): void {
    for (const fn of this.releases.values()) fn()
    this.releases.clear()
  }

  /** A snapshot of every request received so far, oldest first. */
  requests(): readonly FakeRequest[] {
    return this.requests_.map((r) => ({ ...r }))
  }

  /** Poll until at least n requests have been received. Resolves with the
   *  requests; throws when the deadline passes. */
  async waitForRequests(n: number, timeoutMs = 15_000): Promise<readonly FakeRequest[]> {
    await this.poll(
      () => (this.requests_.length >= n ? this.requests() : undefined),
      `${n} request(s)`,
      timeoutMs,
    )
    return this.requests()
  }

  /** Poll until request id has reached the given state. */
  async waitForState(
    id: number,
    state: FakeRequest['state'],
    timeoutMs = 15_000,
  ): Promise<FakeRequest> {
    return this.poll(
      () => {
        const r = this.requests_.find((x) => x.id === id)
        return r && r.state === state ? { ...r } : undefined
      },
      `request ${id} → ${state}`,
      timeoutMs,
    )
  }

  private async poll<T>(probe: () => T | undefined, what: string, timeoutMs: number): Promise<T> {
    const deadline = Date.now() + timeoutMs
    for (;;) {
      const value = probe()
      if (value !== undefined) return value
      if (Date.now() > deadline) throw new Error(`fake-openai: timed out waiting for ${what}`)
      await new Promise((r) => setTimeout(r, 50))
    }
  }

  private handle(req: IncomingMessage, res: ServerResponse): void {
    const connectionId = this.connections.get(req.socket)!
    if (this.closeOnReuse.has(connectionId)) {
      this.closeOnReuse.clear()
      this.rejectedReuses_.push({ connectionId, path: req.url ?? '' })
      req.socket.destroy()
      return
    }
    const id = this.nextId++
    let body = ''
    req.on('data', (chunk: Buffer) => {
      body += chunk.toString('utf8')
    })
    req.on('end', () => {
      const record: FakeRequest = {
        id,
        connectionId,
        body,
        authorization: req.headers.authorization ?? '',
        path: req.url ?? '',
        headers: { ...req.headers },
        state: 'received',
        chunksSent: 0,
      }
      this.requests_.push(record)
      // The connection check (a GET to /models, nocx-q27y) is a real
      // endpoint request too: answer it with a model list so the check has
      // something to find, and record its headers the same way. Other GET
      // paths are probes from a provider client (omp asks for service
      // discovery endpoints) and are not chat completions.
      if (req.method === 'GET') {
        record.state = 'done'
        if ((req.url ?? '').split('?')[0].endsWith('/models')) {
          res.writeHead(200, { 'Content-Type': 'application/json' })
          res.end(JSON.stringify({ object: 'list', data: [{ id: 'e2e-model' }] }))
        } else {
          res.writeHead(404, { 'Content-Type': 'application/json' })
          res.end(JSON.stringify({ error: { message: 'not found' } }))
        }
        return
      }
      const script = this.scripts.shift() ?? { chunks: ['ok'] }
      let streamRequest = false
      try {
        const payload = JSON.parse(record.body) as { stream?: unknown }
        streamRequest = payload.stream === true
      } catch {
        // A malformed request has no true stream flag, so use the explicit
        // non-stream response shape below.
      }
      // The assistant makes two model-call shapes: the ordinary ask streams,
      // while a one-shot completion omits the `stream` field rather than
      // sending `stream: false`. An absent field is non-streaming here; only
      // `payload.stream === true` selects the SSE path. The fake answers both
      // honestly, so a caller that changes shape is measured rather than
      // silently answered in the wrong one.
      if (streamRequest) {
        this.stream(record, res, script)
      } else {
        this.complete(record, res, script)
      }
    })
    req.on('error', () => res.destroy())
  }
  private complete(record: FakeRequest, res: ServerResponse, script: StreamScript): void {
    const chunks = typeof script.chunks === 'function' ? script.chunks(record.body) : script.chunks
    if (script.holdAfter !== undefined && script.holdAfter < chunks.length) {
      record.state = 'done'
      res.writeHead(400, { 'Content-Type': 'application/json' })
      res.end(
        JSON.stringify({
          error: { message: 'fake-openai: holdAfter requires a streaming request' },
        }),
      )
      return
    }
    const calls = scriptedCalls(record.body, script)
    const model = script.model ?? 'e2e-model'
    const message: Record<string, unknown> = {
      role: 'assistant',
      content: chunks.join(''),
    }
    if (calls.length > 0) {
      message.tool_calls = calls.map((call, index) => ({
        id: call.id ?? `call_${index + 1}`,
        type: 'function',
        function: { name: call.name, arguments: JSON.stringify(call.arguments) },
      }))
    }

    record.chunksSent = chunks.length
    record.state = 'done'
    res.writeHead(200, { 'Content-Type': 'application/json' })
    res.end(
      JSON.stringify({
        id: CHUNK_ID,
        object: 'chat.completion',
        ...(script.usage ? { usage: script.usage } : {}),
        created: 0,
        model,
        choices: [
          {
            index: 0,
            message,
            finish_reason: calls.length > 0 ? 'tool_calls' : 'stop',
          },
        ],
      }),
    )
  }

  private stream(record: FakeRequest, res: ServerResponse, script: StreamScript): void {
    res.writeHead(200, {
      'Content-Type': 'text/event-stream',
      'Cache-Control': 'no-cache',
      Connection: 'keep-alive',
    })
    res.flushHeaders()

    const chunks = typeof script.chunks === 'function' ? script.chunks(record.body) : script.chunks
    const calls = scriptedCalls(record.body, script)
    const model = script.model ?? 'e2e-model'
    const holdAfter = script.holdAfter ?? chunks.length
    let i = 0

    const writeNext = (): void => {
      while (i < chunks.length) {
        // A response that goes on to PROPOSE finishes with `tool_calls` on
        // the proposal frame, so no content chunk of it may carry `stop`:
        // the finish reason belongs to the response, and two of them in one
        // response is a shape no provider sends.
        const isLast = i === chunks.length - 1 && calls.length === 0
        res.write(`data: ${chunkFrame(model, chunks[i], isLast ? 'stop' : '')}\n\n`)
        record.chunksSent = ++i
        record.state = 'streaming'
        // `i < chunks.length` rather than `!isLast`: the same condition for
        // a content-only script (holdAfter defaults to chunks.length, so the
        // end of the loop never holds), and the honest one now that `isLast`
        // also depends on whether a proposal follows.
        if (i === holdAfter && i < chunks.length) {
          // Held: the stream is genuinely open with partial content. The
          // test observes `streaming` + chunksSent and calls release(id)
          // when it is ready for the rest.
          this.releases.set(record.id, writeNext)
          return
        }
      }
      if (calls.length > 0) {
        res.write(`data: ${toolCallFrame(model, calls)}\n\n`)
        record.state = 'streaming'
      }
      if (script.usage) {
        res.write(
          `data: ${JSON.stringify({
            id: CHUNK_ID,
            object: 'chat.completion.chunk',
            created: 0,
            model,
            choices: [],
            usage: script.usage,
          })}\n\n`,
        )
      }
      res.write('data: [DONE]\n\n')
      record.state = 'done'
      res.end()
      this.releases.delete(record.id)
    }

    writeNext()
  }
}
