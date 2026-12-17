// The renderer's ONE owner of a pane's connection (ADR-ba6xet1b).
//
// A pane.connection notification is the backend's answer to "what is this
// pane's connection doing", and it is the only answer the renderer may draw.
// This module subscribes to it, refuses observations that cannot be newer than
// the one it holds, and folds the result into the two things a surface asks:
// the one condition (connection-condition.ts) and the one offer (the button
// that appears exactly when the backend offers it).
//
// IT DECIDES NOTHING. It does not retry, does not reconnect, does not infer a
// loss from an error, and does not mint a state the backend did not send. A
// missing observation is `reachable` — the same nothing the corner mark draws
// in the healthy state — and a pane with no connection at all is a LOCAL pane,
// which has no connection to have a state about.
//
// WHY PER PANE. The contract is keyed by paneId because an SSH pane's
// connection exists before its session does (design §5.5). A store instance
// belongs to one pane and filters the notifications it sees; every instance is
// a subscriber of the same dispatcher, and the pane is what routes between
// them. That is also what makes the pane's own tests able to drive one pane
// without inventing a second wire.

import type { PaneConnection } from '../generated/pane.connection'
import type { PaneOpened } from '../generated/pane.opened'
import type { Exit } from '../generated/exit'
import { connectionCondition, type ConnectionCondition } from '../connection-condition'

/** The narrow subscription seam this module needs. The dispatcher implements
 *  it; a test passes a recorder. Taking the shape rather than the dispatcher
 *  keeps this module out of the transport's implementation. */
export interface ConnectionSource {
  subscribe(method: string, handler: (params: unknown) => void): () => void
}

/** One pane's applied connection observation. A restart's explicit session
 * end is stored separately; it never becomes an invented observation. */
export interface PaneConnectionState {
  readonly observation: PaneConnection
}

/** What a Reconnect press must carry: the epoch of the observation that
 *  offered it, and how many shells pressing would end. */
export interface ConnectionOffer {
  readonly connectionEpoch: number
  readonly endsShells: number
}

interface OfferConfirmation {
  readonly observation: PaneConnection
  readonly offer: ConnectionOffer
  readonly switchesToBlocks: boolean
}

const STAGES = ['resolve', 'tcp', 'ssh-version', 'key-exchange', 'sign-in', 'shell'] as const
const PERSONS = [
  'host-key',
  'helper-consent',
  'vault-unlock',
  'passphrase',
  'password',
  'second-factor',
  'key-signature',
] as const
const FAILED_CAUSES = [
  'host-key-changed',
  'auth-rejected',
  'no-auth-method',
  // THIS machine's trust store, not the host's answer: a file that cannot be
  // read, or a line in it that does not parse. It is in the failed set and not
  // among the waits because nobody can answer it from a host-key sheet —
  // accepting would write into the file that cannot be read — and nothing
  // retries from it.
  'known-hosts-invalid',
  'plain-only',
  'profile-gone',
  // THE HOST ANSWERED AND GRANTED NO SESSION CHANNEL (design §5.2,
  // nocx-oalo1.8.8). It is a failed state and not a wait: nothing retries until
  // a person presses, and that press is the pane's own open again.
  'no-channel',
  'readopt-bind',
] as const
const PLAIN_REASONS = [
  'typed-option',
  'proxy-command',
  'proxy-jump-unresolvable',
  'certificate-file',
  'pkcs11-provider',
  'identity-agent',
  'sk-identity-file',
  'user-requested',
] as const
const RECONNECTING_CAUSES = ['silence', 'lost-link'] as const
const ENDED_CAUSES = ['released', 'tainted', ...RECONNECTING_CAUSES] as const
const SHOWN = ['none', 'integrated', 'plain'] as const
const CANDIDATE = ['trying', 'ready', 'failed', 'none'] as const
const HELPER_DECIDED_REASONS = [
  'plain-ssh',
  // A LIVE SHELL WHOSE TRANSPORT NOBODY CONFIRMED (nocx-btsii): the helper is
  // not reachable from a connection this backend cannot name, and no action
  // can change that from here.
  'transport-unverified',
  'consent-pending',
  'consent-denied',
  'unsupported-platform',
  'install-failed',
  'exec-forbidden',
  'version-mismatch',
  'connection',
] as const

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function onlyKeys(value: Record<string, unknown>, allowed: readonly string[]): boolean {
  return Object.keys(value).every((key) => allowed.includes(key))
}

function isString(value: unknown): value is string {
  return typeof value === 'string' && value.length > 0
}

function isNonNegativeInteger(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
}

function isPositiveInteger(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 1
}

function isEnum<T extends string>(value: unknown, values: readonly T[]): value is T {
  return typeof value === 'string' && (values as readonly string[]).includes(value)
}

/**
 * Whether a payload is a pane.connection this contract admits.
 *
 * The schema's oneOf is restated branch by branch, including what each branch
 * FORBIDS: a connected connection carrying a stage is not a shape this
 * renderer may draw, and a malformed notification is dropped rather than
 * coerced into the branch written last. The fields with no branch of their own
 * (paneId, connectionId, epoch, attempt, observedAt, quality, reconnect,
 * helper) are checked once.
 */
export function parsePaneConnection(value: unknown): PaneConnection | null {
  if (!isRecord(value)) return null
  if (
    !onlyKeys(value, [
      'paneId',
      'connectionId',
      'connectionEpoch',
      'generation',
      'instanceId',
      'sessionId',
      'remoteBridge',
      'transport',
      'quality',
      'attempt',
      'reconnect',
      'shellFailure',
      'helper',
      'observedAt',
    ])
  ) {
    return null
  }
  if (!isString(value.paneId) || !isString(value.connectionId)) return null
  if (!isPositiveInteger(value.connectionEpoch)) return null
  if (!isPositiveInteger(value.generation)) return null
  if (!isString(value.instanceId)) return null
  if (value.sessionId !== undefined && !isString(value.sessionId)) return null
  if (
    value.remoteBridge !== undefined &&
    (value.remoteBridge !== true || !isString(value.sessionId))
  )
    return null
  if (!isString(value.observedAt) || Number.isNaN(Date.parse(value.observedAt))) return null
  if (!parseAttempt(value.attempt)) return null
  if (!parseQuality(value.quality)) return null
  if (!parseHelper(value.helper)) return null
  if (!parseReconnect(value.reconnect)) return null
  if (!parseShellFailure(value.shellFailure)) return null
  if (!parseTransport(value.transport)) return null
  if (!shellFailureRelations(value)) return null
  const transport = value.transport as PaneConnection['transport']
  if (transport.state === 'plain') {
    const helper = value.helper as PaneConnection['helper']
    if (
      helper.state !== 'unavailable' ||
      helper.reason !== 'plain-ssh' ||
      value.quality !== undefined ||
      value.reconnect !== undefined ||
      value.shellFailure !== undefined
    )
      return null
  }
  // THE SAME RELATION FOR A SHELL NOBODY CONFIRMED (nocx-btsii): the helper's
  // axis says the transport is unverified and offers nothing, because an
  // action would be a claim about a connection this observation does not
  // describe.
  if (transport.state === 'unknown') {
    const helper = value.helper as PaneConnection['helper']
    if (
      helper.state !== 'unavailable' ||
      helper.reason !== 'transport-unverified' ||
      value.quality !== undefined ||
      value.reconnect !== undefined ||
      value.shellFailure !== undefined
    )
      return null
  }
  return value as unknown as PaneConnection
}

function parseAttempt(value: unknown): boolean {
  if (
    !isRecord(value) ||
    !onlyKeys(value, ['shown', 'candidate', 'reason', 'profileMatchAmbiguous'])
  )
    return false
  return (
    isEnum(value.shown, SHOWN) &&
    isEnum(value.candidate, CANDIDATE) &&
    typeof value.reason === 'string' &&
    (value.profileMatchAmbiguous === undefined || value.profileMatchAmbiguous === true)
  )
}

function parseQuality(value: unknown): boolean {
  if (value === undefined) return true
  if (!isRecord(value) || !onlyKeys(value, ['slow', 'roundTripMs'])) return false
  return typeof value.slow === 'boolean' && isNonNegativeInteger(value.roundTripMs)
}

function parseReconnect(value: unknown): boolean {
  if (value === undefined) return true
  if (!isRecord(value) || !onlyKeys(value, ['endsShells'])) return false
  return isNonNegativeInteger(value.endsShells)
}

/** The far helper axis, restated branch by branch: each state admits exactly
 *  its own fields and the ones the ADR gives it. Refresh never appears on a
 *  decision a button cannot change (ADR-727g63tr decision 2). */
function parseHelper(value: unknown): boolean {
  if (!isRecord(value) || !isString(value.state)) return false
  switch (value.state) {
    case 'starting':
    case 'serving':
      return onlyKeys(value, ['state', 'action']) && value.action === 'none'
    case 'paused':
      return (
        onlyKeys(value, ['state', 'reason', 'action']) &&
        value.reason === 'connection' &&
        value.action === 'none'
      )
    case 'unavailable':
      if (!onlyKeys(value, ['state', 'reason', 'action'])) return false
      if (value.reason === 'mode-raw' || value.reason === 'mode-script') {
        return value.action === 'host-settings'
      }
      if (value.reason === 'helper-lost') {
        return value.action === 'refresh' || value.action === 'none'
      }
      return isEnum(value.reason, HELPER_DECIDED_REASONS) && value.action === 'none'
    default:
      return false
  }
}

function parseShellFailure(value: unknown): boolean {
  if (value === undefined) return true
  if (!isRecord(value)) return false
  if (!onlyKeys(value, ['code', 'message', 'data', 'sequence', 'retryable'])) return false
  return (
    typeof value.code === 'number' &&
    Number.isSafeInteger(value.code) &&
    typeof value.message === 'string' &&
    isPositiveInteger(value.sequence) &&
    // REQUIRED BY THE CONTRACT (protocol 48): a refusal a surface cannot tell
    // a wait from an answer by would either offer a button for a wait or hide
    // one for an answer, and both are wrong about the same fact.
    typeof value.retryable === 'boolean'
  )
}

/** The schema's cross-field rules for a healthy transport whose shell failed:
 *  the failure and a shell-only retry travel together, the retry ends no
 *  shells, and a failed shell never carries the session id of one that does
 *  not exist.
 *
 *  AND THE ORDER'S ONE PRESS (design §5.2, nocx-oalo1.8.4): a healthy
 *  connection whose plain shell was shown and whose integrated attempt proved
 *  itself behind it carries an offer that is NOT a shell retry — the press
 *  opens a new shell over that integration, so the pane's plain shell ends and
 *  the count is at least one. Every other healthy-connection offer still means
 *  the shell-only retry, and a connected observation carrying neither is
 *  refused. */
function shellFailureRelations(value: Record<string, unknown>): boolean {
  const transport = value.transport as Record<string, unknown>
  const connected = transport.state === 'connected'
  const failure = value.shellFailure !== undefined
  if (failure && value.sessionId !== undefined) return false
  if (connected && value.reconnect !== undefined) {
    const offer = value.reconnect as Record<string, unknown>
    if (failure) return offer.endsShells === 0
    return promisesTheNewShell(value.attempt, offer.endsShells)
  }
  if (connected && failure && value.reconnect === undefined) return false
  return true
}

/** Whether the offer is the open order's: a proved candidate behind the shown
 *  plain shell, taken with a new shell that ends at least this pane's own. */
function promisesTheNewShell(attempt: unknown, endsShells: unknown): boolean {
  return (
    isRecord(attempt) &&
    attempt.shown === 'plain' &&
    attempt.candidate === 'ready' &&
    typeof endsShells === 'number' &&
    endsShells >= 1
  )
}

function parseKnownHostsFailure(value: unknown): boolean {
  if (value === undefined) return true
  if (!isRecord(value) || !onlyKeys(value, ['path', 'line'])) return false
  if (!isString(value.path)) return false
  return value.line === undefined || isPositiveInteger(value.line)
}

/** The transport branch, by its state's own required and forbidden fields. */
function parseTransport(value: unknown): boolean {
  if (!isRecord(value) || !isString(value.state)) return false
  const allowedFor = (fields: readonly string[]): boolean =>
    onlyKeys(value, ['state', 'stateMs', ...fields])
  if (!isNonNegativeInteger(value.stateMs)) return false
  switch (value.state) {
    case 'opening':
      return allowedFor(['stage']) && isEnum(value.stage, STAGES)
    case 'waiting_person':
      return allowedFor(['person']) && isEnum(value.person, PERSONS)
    case 'connected':
      return allowedFor(['plainShells']) && isNonNegativeInteger(value.plainShells)
    case 'stalled':
      return (
        allowedFor(['plainShells', 'lookAnsweredAt']) &&
        isNonNegativeInteger(value.plainShells) &&
        (value.lookAnsweredAt === undefined ||
          (typeof value.lookAnsweredAt === 'string' &&
            !Number.isNaN(Date.parse(value.lookAnsweredAt))))
      )
    case 'reconnecting':
      return (
        allowedFor(['attempt', 'cause']) &&
        isPositiveInteger(value.attempt) &&
        (value.cause === undefined || isEnum(value.cause, RECONNECTING_CAUSES))
      )
    case 'failed':
      if (value.cause === 'known-hosts-invalid') {
        return allowedFor(['cause', 'knownHosts']) && parseKnownHostsFailure(value.knownHosts)
      }
      return allowedFor(['cause']) && isEnum(value.cause, FAILED_CAUSES)
    case 'ended':
      return allowedFor(['cause']) && isEnum(value.cause, ENDED_CAUSES)
    case 'plain':
      // THE REASON IS OPTIONAL. A pane restored from a row written before the
      // cause was recorded reports the process and no cause (nocx-btsii), and
      // dropping that notification would draw nothing over a shell that is
      // signed in and drawing — the defect this field's absence must not
      // recreate.
      return (
        allowedFor(['reason']) &&
        (value.reason === undefined || isEnum(value.reason, PLAIN_REASONS))
      )
    case 'unknown':
      // A LIVE SHELL WHOSE TRANSPORT NOBODY CONFIRMED: no stage, no cause, no
      // measurement and no offer, because there is no dial to describe.
      return allowedFor([])
    default:
      return false
  }
}

/**
 * The transport states whose head line ALREADY names what a press would end.
 *
 * The head appends "ends N shell(s)" to the states that have stopped working:
 * `stalled`, `reconnecting`, `failed` and `ended` (connection-head.tsx). The
 * person has read the number before reaching for the button, so the press is
 * the answer (design §5.4: "When `stalled` has already said so on the head,
 * the press is the answer").
 */
const STATES_THAT_SAY_WHAT_A_PRESS_ENDS: ReadonlySet<string> = new Set([
  'stalled',
  'reconnecting',
  'failed',
  'ended',
])

/**
 * Whether pressing the backend's offer has to ask first, naming the plain
 * shells it ends.
 *
 * THE QUESTION BELONGS TO THE CONNECTION, NOT TO THE PANE PRESSED (design
 * §5.4). An offer that ends plain shells — the connection's own and those of
 * everything dialled through it — takes those shells' work with it, so the
 * number is said BEFORE the press rather than after it. A state whose line has
 * already named the number is the exception, and it is the whole exception:
 * there the press is the answer, and a dialog would be the product asking
 * twice. `endsShells: 0` is not a question at all — nothing ends.
 *
 * The renderer decides nothing about WHEN the offer exists; that is the
 * backend's (ADR-ba6xet1b). This function only says what a press of an offer
 * that exists has to say first.
 */
export function reconnectAsksFirst(observation: PaneConnection | null): boolean {
  if (observation === null) return false
  const offer = observation.reconnect
  if (offer === undefined || offer.endsShells === 0) return false
  return !STATES_THAT_SAY_WHAT_A_PRESS_ENDS.has(observation.transport.state)
}

/**
 * One pane's connection, as the backend last answered it.
 *
 * Two refusals, and both are the same rule at two boundaries: an observation
 * from another backend instance is about a connection this renderer is not
 * drawing, and an epoch that is not greater than the last applied describes a
 * moment that has already been overtaken. Neither may reach a surface.
 */
export class ConnectionStore {
  private state: PaneConnectionState | null = null
  private endedAfterRestart = false
  private lastEpoch = 0
  private generation = 0
  private openedGeneration = 0
  private readonly openedListeners = new Set<(fact: PaneOpened) => void>()
  /** The backend this store's epochs are ordered against. Only the CLIENT's
   *  current identity may move it; a new value resets the epoch counter,
   *  because a replacement backend starts its per-pane epochs over. */
  private observedBackend: string | null = null
  private readonly listeners = new Set<() => void>()
  private readonly unsubscribe: (() => void)[]

  constructor(
    source: ConnectionSource,
    readonly paneId: string,
    /** The client's CURRENT backend identity, or null before it knows one.
     *  Never learned from this store's own observations: a first observation
     *  can be a stale one, and pinning it would refuse the replacement
     *  backend for the life of the window. */
    private readonly backendIdentity: () => string | null = () => null,
  ) {
    this.unsubscribe = [
      source.subscribe('pane.connection', (params) => this.receive(params)),
      source.subscribe('pane.opened', (params) => this.receiveOpened(params)),
    ]
  }

  /** The latest observation, or null for a pane that has never had one — a
   *  local pane, or an SSH pane whose first observation has not arrived. */
  current(): PaneConnectionState | null {
    return this.state
  }

  /** A session end is distinct from a connection observation. Only the
   * backend's explicit restart verdict permits ordinary open again. */
  sessionEnded(exit: Pick<Exit, 'cause'>): void {
    if (exit.cause !== 'backend-restarted') return
    this.endedAfterRestart = true
    this.state = null
    this.emit()
  }

  restartEnded(): boolean {
    return this.endedAfterRestart
  }

  beginOpen(): void {
    this.endedAfterRestart = false
    this.state = null
    this.lastEpoch = 0
    this.generation = 0
    this.openedGeneration = 0
    this.observedBackend = null
    this.emit()
  }

  /** The one condition a mark or a tab draws, from the one fold. */
  condition(): ConnectionCondition {
    return this.endedAfterRestart ? 'lost' : connectionCondition(this.state?.observation ?? null)
  }

  /** The button's offer, or null when the backend offers nothing. Its
   *  PRESENCE is the whole rule: a pane that has an offer shows Reconnect,
   *  and no renderer-side policy can add or withhold one. */
  offer(): ConnectionOffer | null {
    const observation = this.state?.observation
    if (observation === undefined || observation.reconnect === undefined) return null
    return {
      connectionEpoch: observation.connectionEpoch,
      endsShells: observation.reconnect.endsShells,
    }
  }

  plainOffer(): { paneId: string; connectionEpoch: number } | null {
    const observation = this.state?.observation
    if (this.endedAfterRestart || observation?.transport.state !== 'failed') return null
    return { paneId: observation.paneId, connectionEpoch: observation.connectionEpoch }
  }

  /** Whether this store's current offer ends plain shells the head has not yet
   *  named — the one case a press has to ask about (design §5.4). Read from
   *  the same observation as `offer()`, so the question and the press cannot
   *  disagree about which moment they are about. */
  offerAsksFirst(): boolean {
    return reconnectAsksFirst(this.state?.observation ?? null)
  }

  /** Capture the question and the observation that authorized it. */
  offerForConfirmation(): OfferConfirmation | null {
    const observation = this.state?.observation
    const offer = this.offer()
    if (observation === undefined || offer === null || !this.offerAsksFirst()) return null
    return {
      observation,
      offer,
      switchesToBlocks:
        observation.transport.state === 'connected' &&
        promisesTheNewShell(observation.attempt, offer.endsShells),
    }
  }

  /** Consent applies to the same action, shell count and binding. An
   * updated measurement may advance the epoch without changing any of them. */
  confirmedOffer(confirmed: OfferConfirmation): ConnectionOffer | null {
    const current = this.offerForConfirmation()
    if (current === null) return null
    const before = confirmed.observation
    const after = current.observation
    if (
      current.switchesToBlocks !== confirmed.switchesToBlocks ||
      current.offer.endsShells !== confirmed.offer.endsShells ||
      after.transport.state !== before.transport.state ||
      after.instanceId !== before.instanceId ||
      after.connectionId !== before.connectionId ||
      after.generation !== before.generation ||
      after.sessionId !== before.sessionId
    ) {
      return null
    }
    return current.offer
  }

  onChange(listener: () => void): () => void {
    this.listeners.add(listener)
    return () => {
      this.listeners.delete(listener)
    }
  }

  onOpened(listener: (fact: PaneOpened) => void): () => void {
    this.openedListeners.add(listener)
    return () => this.openedListeners.delete(listener)
  }

  dispose(): void {
    for (const stop of this.unsubscribe) stop()
    this.openedListeners.clear()
    this.listeners.clear()
    this.state = null
  }

  private acceptInstance(instanceId: string): boolean {
    const backend = this.backendIdentity()
    if (backend === null) return true
    if (this.observedBackend !== backend) {
      this.observedBackend = backend
      this.lastEpoch = 0
      this.generation = 0
      this.openedGeneration = 0
      this.state = null
    }
    return instanceId === backend
  }

  private receiveOpened(params: unknown): void {
    if (!isRecord(params) || params.paneId !== this.paneId) return
    if (!isPositiveInteger(params.generation) || !isRecord(params.open)) return
    if (!isString(params.open.instanceId) || !this.acceptInstance(params.open.instanceId)) return
    if (params.generation < this.generation || params.generation <= this.openedGeneration) return
    this.generation = params.generation
    this.openedGeneration = params.generation
    for (const listener of [...this.openedListeners]) listener(params as unknown as PaneOpened)
  }

  private receive(params: unknown): void {
    const observation = parsePaneConnection(params)
    if (observation === null || observation.paneId !== this.paneId) return
    if (!this.acceptInstance(observation.instanceId)) return
    if (observation.generation < this.generation) return
    if (observation.connectionEpoch <= this.lastEpoch) return
    this.lastEpoch = observation.connectionEpoch
    this.generation = observation.generation
    this.state = { observation }
    this.emit()
  }

  private emit(): void {
    for (const listener of [...this.listeners]) listener()
  }
}
