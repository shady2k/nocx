/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/pane.connection.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * The pane.connection JSON-RPC notification: what a pane's SSH connection is doing, from the moment the pane opens (design §5.6, nocx-oalo1.5.3). Server-initiated and unsolicited, so the same three checks every notification gets apply. It is keyed by paneId and not sessionId because NO SESSION ID EXISTS WHILE OPENING (AD-7): the pane is the renderer's identity from its first frame, and the session id arrives later, in this same notification, when a shell is adopted. connectionEpoch is monotonic per pane and minted at observation, so a receiver can refuse a late observation; it is distinct from sessionEpoch, which names an incarnation, and from livenessEpoch. The transport object is a oneOf discriminated by state: a shape that cannot exist — a stage on a connected connection, a cause on an opening one — is not admitted. `plain` is in the set for the system's own ssh process, which only sees a process and its exit status; the reason identifies why it was selected.
 */
export type PaneConnection = {
  [k: string]: unknown
} & {
  /**
   * Whether the far helper serves this connection, and if not, why and what a person can do about it (ADR-727g63tr decision 2). It is a fact of the CONNECTION and is published on every pane riding it, so two panes on one host can never disagree. The object is required on every observation: a decision that has not finished yet is `starting`, never an absent member. `reason` is a closed set and is absent while starting or serving. `action` is the one thing a surface may offer and it never installs or accepts anything (ADR-0068): host-settings opens the host record's mode; refresh redials a helper that was serving and is gone and is offered for helper-lost alone.
   */
  helper:
    | {
        state: 'starting'
        action: 'none'
      }
    | {
        state: 'serving'
        action: 'none'
      }
    | {
        state: 'paused'
        reason: 'connection'
        action: 'none'
      }
    | {
        state: 'unavailable'
        reason: 'mode-raw' | 'mode-script'
        action: 'host-settings'
      }
    | {
        state: 'unavailable'
        reason: 'helper-lost'
        action: 'refresh' | 'none'
      }
    | {
        state: 'unavailable'
        reason:
          | 'consent-pending'
          | 'consent-denied'
          | 'unsupported-platform'
          | 'install-failed'
          | 'exec-forbidden'
          | 'version-mismatch'
          | 'plain-ssh'
          | 'transport-unverified'
          | 'connection'
        action: 'none'
      }
  /**
   * The driver's binding generation, shared with pane.opened; older opening results and failures do not apply to a newer binding.
   */
  generation: number
  /**
   * The pane this observation belongs to (AD-7). It is the durable identity the renderer minted, and it is what makes the first observation expressible before any session exists. A receiver routes by this and never by the session id.
   */
  paneId: string
  /**
   * The backend's identity for the connection the pane's shell rides: stable per supervisor entry, and shared by every pane on that connection. It is a derived digest of endpoint, account, credential principal and route, so two panes that share a connection carry one value and two connections to one host under different credentials carry two.
   */
  connectionId: string
  /**
   * Monotonic per pane, minted when the observation was made. A receiver drops a notification whose epoch is not greater than the last it applied; a connection that moved on and sent a late observation therefore cannot overwrite the newer state.
   */
  connectionEpoch: number
  /**
   * The backend instance that made the observation. It is compared against the value this renderer's backend has always carried, so an observation out of a previous backend instance is refused rather than applied to the current pane.
   */
  instanceId: string
  /**
   * The session the pane's shell became, once one is adopted. ABSENT until then, which is the ordinary state during opening: the connection is registered before the shell exists, and that is the whole reason this notification is keyed by pane. When present with instanceId/sessionEpoch it names the incarnation the pane is attached to.
   */
  sessionId?: string
  /**
   * The recorded session is hosted by a remote helper and can be reattached over a fresh bridge.
   */
  remoteBridge?: true
  /**
   * The connection's state, in the state machine's own vocabulary (design §5.3). Each branch names exactly the fields its state makes true, so an impossible combination cannot be sent. stateMs is time in this state at observation and the renderer ticks it locally.
   */
  transport:
    | {
        state: 'opening'
        /**
         * Where the dial is: resolve, tcp, ssh-version, key-exchange, sign-in, shell. The list is the design's own; a coarser list is the documented fallback if a stage boundary cannot be observed.
         */
        stage: 'resolve' | 'tcp' | 'ssh-version' | 'key-exchange' | 'sign-in' | 'shell'
        stateMs: number
      }
    | {
        state: 'waiting_person'
        /**
         * What the answer is for. key-signature is an unanswered agent sign call, which cannot be told from a slow agent; its text says a touch may be needed.
         */
        person:
          | 'host-key'
          | 'helper-consent'
          | 'vault-unlock'
          | 'passphrase'
          | 'password'
          | 'second-factor'
          | 'key-signature'
        stateMs: number
      }
    | {
        state: 'connected'
        stateMs: number
        /**
         * How many shells would end if this connection closed: its own and those of everything dialled through it. It is what makes a reconnect's warning true.
         */
        plainShells: number
      }
    | {
        state: 'stalled'
        /**
         * How long the connection has been stalled, at observation. The renderer ticks it from here.
         */
        stateMs: number
        plainShells: number
        /**
         * When a look-only dial was answered during this stall, RFC3339 in UTC. It says the HOST accepts new connections while this flow is silent — evidence for a person, never a verdict on the flow. Absent until a look answers.
         */
        lookAnsweredAt?: string
      }
    | {
        state: 'reconnecting'
        /**
         * How many attempts have been made since it last worked.
         */
        attempt: number
        /**
         * Why the link was lost, the last dial failed, or the silent link was closed. Absent when restoring a surviving shell’s connection binding without a supervisor cause.
         */
        cause?: 'lost-link' | 'silence'
        stateMs: number
      }
    | {
        state: 'failed'
        /**
         * host-key-changed, auth-rejected, no-auth-method, plain-only, profile-gone, no-channel, readopt-bind. Each needs a person, and nothing retries from here. no-channel says the host refused every session channel of this open, so the pane has no shell and its Reconnect is the pane's own open again. readopt-bind means the connection could not be verified for an already registered shell.
         */
        cause:
          | 'host-key-changed'
          | 'auth-rejected'
          | 'no-auth-method'
          | 'plain-only'
          | 'profile-gone'
          | 'no-channel'
          | 'readopt-bind'
        stateMs: number
      }
    | {
        state: 'failed'
        /**
         * This machine's trust store could not be read or parsed.
         */
        cause: 'known-hosts-invalid'
        /**
         * Path to this machine's known_hosts file and (when a specific line failed to parse) the 1-based line number; omitted when the whole file could not be read.
         */
        knownHosts?: {
          path: string
          line?: number
        }
        stateMs: number
      }
    | {
        state: 'ended'
        /**
         * released is the last holder letting go; silence is the closing policy ending a connection that carried no plain shell.
         */
        cause: 'released' | 'silence' | 'tainted' | 'lost-link'
        stateMs: number
      }
    | {
        state: 'plain'
        reason?:
          | 'typed-option'
          | 'proxy-command'
          | 'proxy-jump-unresolvable'
          | 'certificate-file'
          | 'pkcs11-provider'
          | 'identity-agent'
          | 'sk-identity-file'
          | 'user-requested'
        stateMs: number
      }
    | {
        state: 'unknown'
        stateMs: number
      }
  /**
   * The pane shell failed while transport may remain healthy. Carries the same actionable refusal as open; retained until a replacement session is adopted, so the same refusal is republished under many epochs and a rebind during a retry keeps it on purpose. sequence is the refusal's own identity, monotonic per pane: it is what tells a republication of the refusal a person has already answered apart from a genuinely new one (nocx-oalo1.25). retryable says which kind of refusal it is (design §5.4, C16): true means NOBODY COULD BE ASKED whether the shell is still there — the helper's inventory timed out or would not answer — so the pane is waiting and the automatic attempt loop keeps trying; false means the backend has an ANSWER (a route that no longer leads there, a helper that answered and does not hold it, one that would not give it back) and a person's Reconnect is the way forward.
   */
  shellFailure?: {
    code: number
    message: string
    data?: unknown
    /**
     * Which refusal this is, counting from 1 for the pane's binding. Two frames carrying the same sequence are the same refusal however many epochs apart they were published.
     */
    sequence: number
    /**
     * Whether this refusal is a WAIT rather than an answer. True while the automatic attempt loop is still running because nobody could be asked; false once the backend has a verdict a retry cannot change.
     */
    retryable: boolean
  }
  /**
   * The newest round-trip measurement and its grade, exactly as session.liveness carries them. ABSENT when nothing measured one: an unanswered probe has no duration, and absent and zero are the same statement — no measurement, never instant. slow is the backend's grade with hysteresis; a reader holding only the milliseconds cannot reproduce it.
   */
  quality?: {
    slow: boolean
    roundTripMs: number
  }
  /**
   * The open order's candidates, and nothing else. It says which way of opening the pane was shown and what became of the current candidate; it asserts NOTHING about whether a shell is integrated, because integration stays on lifecycle.changed (ADR-0024). Every member may be 'none' until the open order lands; the object is required so a renderer reads one shape.
   */
  attempt: {
    shown: 'none' | 'integrated' | 'plain'
    candidate: 'trying' | 'ready' | 'failed' | 'none'
    /**
     * Several saved connections matched this pane's address. The destination used its own OpenSSH configuration.
     */
    profileMatchAmbiguous?: true
    /**
     * Why the candidate is where it is, in the backend's own words. Empty when there is nothing to say.
     */
    reason: string
  }
  /**
   * When the backend observed this, RFC3339 in UTC. The projection's freshness, which is a different question from its order: connectionEpoch decides which of two observations is newer, and this says how old the belief is when it is displayed.
   */
  observedAt: string
  /**
   * The one action a person may take on this pane (design §5.4, §5.6; nocx-oalo1.5.4). Its PRESENCE is the offer: an object means Reconnect is shown, and its absence means nothing is offered. It does not depend on ssh.reconnect — that setting decides what the BACKEND does by itself, and every value leaves the person a way out. endsShells is how many shells would end if it is pressed, from the connection's plain-shell count, hops included; 0 is a real answer (a connection carrying only helper-owned work), and it is what makes 'Reconnect ends 2 shells' sayable For connected transport with shellFailure, this action retries only the pane shell and endsShells is 0; it does not disconnect the shared transport. A proved open-order candidate behind a shown plain shell (`attempt` with shown plain and candidate ready) is offered in the same place, because replacing a shell somebody has typed into is never quiet: the press opens a NEW shell over the integration that proved itself (design §5.2, “a new shell only on request”), and endsShells is the pane’s own shell that ends with it.
   */
  reconnect?: {
    /**
     * How many plain shells would end if the action is taken: the connection's own, plus those of every connection dialled through it. A pane whose connection is already gone reports 0 — those shells already ended.
     */
    endsShells: number
  }
}
