// The pane's head: what its connection is doing, in one line, with the one
// action a person may take (design §5.8, nocx-oalo1.5.5).
//
// WHY IT IS A HEAD AND NOT A CARD. The connection is a persistent condition,
// so it is not a toast: a toast fades whether or not the condition has come
// back. It is also not a card in the flow, because a card takes the pane's
// space and the person is looking at the terminal. One line above the
// transcript says the stage, the time in it and — when the backend offers one —
// Reconnect; the fuller timeline is vision.
//
// IT IS THE TYPED `connection` VARIANCE OF THE COMMAND-BLOCK FRAME (design
// §5.8, "status in a head extends command-block-frame with a typed variance,
// never a repaint"): the same kit identity and anatomy as the block heads it
// stands above, with the one line this surface needs. The component owns no
// colours and no padding of its own; the frame's stylesheet does.
//
// THE RENDERER TICKS THE TIMER LOCALLY. stateMs is the time in the state at
// OBSERVATION, never a duration to wait out; a head that refreshed only when
// the backend published would show a frozen clock between observations. The
// tick is presentation of a fact the backend already stated.
//
// THE BUTTON IS THE BACKEND'S OFFER. `reconnect` present means Reconnect is
// shown, absent means nothing is offered; no policy lives here, and a press is
// one call to the backend (`pane.reconnect`) with the epoch of the observation
// that offered it. The count it carries is how many shells pressing would end,
// said before the press rather than after it.

import { Show, createEffect, createRoot, createSignal } from 'solid-js'
import { render } from 'solid-js/web'

import type { PaneConnection } from '../generated/pane.connection'
import type { ConnectionStore } from './connection-store'
import type { OpenTypedPlain } from '../generated/open.typedPlain'
import { createCommandBlockFrame } from '../ui/command-block-frame'
import { Button } from '../ui/button'
import { AlertTriangleIcon, CheckIcon, PlugIcon } from '../ui/icons'
import { Spinner } from '../ui/spinner'
import { t } from '../i18n/locale-model'
import { elapsedLabels } from '../i18n/kit-labels'
import { formatClock, formatElapsed } from '../ui/format-time'
import { helperAxis, withSavedConnection, type HelperAxis } from './helper-axis'

export interface ConnectionHeadHandle {
  setPlainExitStatus(status: number): void
  /** The strip itself, so the pane can place it once its scrollback exists. */
  readonly element: HTMLElement
  /** A sentence the backend's answer left behind, in its own words — today the
   *  host's mode that could not be remembered. It rides the one line (design
   *  §5.8: one line above the transcript), and null clears it. A statement
   *  about the HOST outlives the attempt that produced it, so this is not a
   *  toast: it stays for as long as the pane does. */
  note(sentence: string | null): void
  /** The press did not happen after all — a question the press had to ask was
   *  answered "no" (design §5.4). A press that ends nothing has to give the
   *  button back, and no observation follows a cancelled press, so nothing
   *  else can release it. */
  releasePress(): void
  dispose(): void
}

type Tone = 'busy' | 'ok' | 'warn' | 'bad' | 'muted'

interface HeadFacts {
  /** `starting` is the absence of an observation, not a connection state: the
   *  head is painted on the first frame but claims nothing until the backend
   *  speaks. */
  state: PaneConnection['transport']['state'] | 'starting'
  text: string
  tone: Tone
  busy: boolean
  offer: { endsShells: number; shellOnly: boolean } | null
  /** The stage word, when the state is one that has stages. It comes from the
   *  observation and nowhere else. */
  stage?: string
  /** The far helper's axis, folded once (helper-axis.ts). Null when the
   *  observation has not arrived, and null for serving because a serving
   *  helper has nothing to say. */
  axis?: HelperAxis | null
  /** What the open order's hidden attempt means to a person, when it means
   *  anything (design §5.2, §5.8; nocx-oalo1.8.4). `ready` is the proved shell
   *  waiting for a press; `failed` is why the plain shell is still what it is.
   *  Absent for `trying` and for an integrated shell — a race still running is
   *  not news, and the shell the person has is the whole answer. */
  candidate?: 'ready' | 'failed'
}

/** The transport states whose line may carry the helper axis beside it. These
 *  are the states that say a shell is CARRIED: the helper's own state is a
 *  second fact about a connection that exists.
 *
 *  In every other state the helper axis is a CONSEQUENCE of the transport —
 *  `paused` is the axis's word for "this connection is not carrying anything"
 *  — so there is no second fact to add, and appending it contradicts the
 *  transport's own sentence. */
const AXIS_BESIDE_TRANSPORT: ReadonlySet<HeadFacts['state']> = new Set([
  'connected',
  'plain',
  'unknown',
])

/** The helper axis rides the line the head already draws (design §5.8: one
 *  line above the transcript), except when it serves: "the helper is fine" is
 *  not news, and a green word about an invisible daemon is noise.
 *
 *  AND NEVER BESIDE A TRANSPORT THAT IS NOT CARRYING THE SHELL (nocx-61bl1,
 *  ALX-3211). A connection that failed or ended has a reason, and the helper's
 *  state at that instant is a consequence of the failure rather than a second
 *  fact: the owner read `Failed · the server rejected the sign-in · Preparing
 *  the nocx helper` and the last clause made the sentence say the product was
 *  still working on something it had just given up on.
 *
 *  The same rule covers the states between connected and failed, which the
 *  owner then read in a screenshot after a night's sleep: `Waiting for the
 *  server · attempt 4 · 0:02 · The connection is paused, so the nocx helper is
 *  not reachable.` The pause is the axis's paraphrase of `reconnecting`; the
 *  two halves of one line said "waiting for the server" and "there is no
 *  connection" at once. `opening` and `waiting_person` are the same shape: the
 *  helper decision cannot have been made on a connection that is not up, so a
 *  `Preparing the nocx helper` there claims progress on something that has not
 *  begun.
 *
 *  The axis keeps its own surface (`helper-axis-card.tsx`) and the head keeps
 *  `data-helper`, so a surface that asks what the helper is doing still gets
 *  its answer; the one line carries one answer. */
function withAxis(facts: HeadFacts, axis: HelperAxis | null): HeadFacts {
  if (axis === null || axis.sentence === null) return { ...facts, axis }
  if (!AXIS_BESIDE_TRANSPORT.has(facts.state)) return { ...facts, axis }
  return {
    ...facts,
    text: `${facts.text} \u00b7 ${axis.sentence}`,
    // A warning outranks a healthy or muted transport tone; a failure keeps
    // its own, because the failure is the larger fact.
    tone: facts.tone === 'bad' ? facts.tone : axis.tone === 'warning' ? 'warn' : facts.tone,
    axis,
  }
}

const STAGE_WORDS: Record<string, string> = {
  resolve: 'resolving the route',
  tcp: 'reaching the host',
  'ssh-version': 'waiting for the SSH answer',
  'key-exchange': 'agreeing encryption keys',
  'sign-in': 'signing in',
  shell: 'opening a shell',
}

const PERSON_WORDS: Record<string, string> = {
  'host-key': 'Waiting for you to trust the host key',
  'helper-consent': 'Waiting for you to allow the nocx helper',
  'vault-unlock': 'Waiting for you to unlock the vault',
  passphrase: 'Waiting for the key\u2019s passphrase',
  password: 'Waiting for the password',
  'second-factor': 'Waiting for the second factor',
  'key-signature': 'Waiting for the key\u2019s signature; it may need a touch',
}

const FAILED_WORDS: Record<string, () => string> = {
  'host-key-changed': () =>
    t(
      'connection.failed.hostKeyChanged',
      'the host key changed, and nothing signs in over a new one',
    ),
  'auth-rejected': () => t('connection.failed.authRejected', 'the server rejected the sign-in'),
  'no-auth-method': () =>
    t(
      'connection.failed.noAuthMethod',
      'nothing to sign in with — this connection has no key, agent or password',
    ),
  'plain-only': () => t('connection.failed.plainOnly', 'this connection needs plain ssh'),
  'profile-gone': () => t('connection.failed.profileGone', 'the saved connection is gone'),
  'readopt-bind': () => t('connection.failed.readoptBind', 'could not restore the SSH connection'),
  'no-channel': () => t('connection.failed.noChannel', 'the server refused every session channel'),
}

function failedReason(
  transport: Extract<PaneConnection['transport'], { state: 'failed' }>,
  attemptReason?: string,
): string {
  // THE HOST'S OWN WORDS WIN, when the order has them (design §5.2,
  // nocx-oalo1.8.8): `failed(no-channel)` exists so a person reads the
  // refusal the server gave, not our paraphrase of it. The order writes that
  // sentence on the attempt frame it published for the same failure; a
  // sentence about the same event is not a second opinion, it IS the answer.
  if (transport.cause === 'no-channel' && attemptReason !== undefined && attemptReason !== '') {
    return attemptReason
  }
  if (transport.cause === 'known-hosts-invalid') {
    const kh = transport.knownHosts
    if (kh !== undefined && kh.line !== undefined) {
      return t(
        'connection.knownHostsParseFailed',
        'this machine\u2019s known_hosts file does not parse ({path}, line {line})',
        { path: kh.path, line: kh.line },
      )
    }
    if (kh !== undefined) {
      return t(
        'connection.knownHostsReadFailed',
        'this machine\u2019s known_hosts file cannot be read ({path})',
        { path: kh.path },
      )
    }
    return t('connection.knownHostsInvalid', 'this machine\u2019s known_hosts file cannot be read')
  }
  return FAILED_WORDS[transport.cause]?.() ?? transport.cause
}

const ENDED_WORDS = {
  released: () => t('connection.ended.closed', 'the connection closed'),
  silence: () => t('connection.ended.silence', 'the connection was closed after going silent'),
  tainted: () => t('connection.ended.tainted', 'the connection was closed after a stuck write'),
  'lost-link': () => t('connection.ended.lostLink', 'the connection was lost'),
}

/** What the open order behind the shown shell means to a person (design §5.2,
 *  §5.8).
 *
 *  `candidate: ready` is the announcement the design asks for: the integrated
 *  shell proved itself behind the plain one, and the only way onto it is a NEW
 *  shell, because replacing a shell somebody has typed into is never a quiet
 *  act. `candidate: failed` is the one-line reason the plain shell is still
 *  what it is — the shell stays live and nothing is offered, because there is
 *  nothing left to take. `trying` says nothing at all: the person has a working
 *  shell, and a sentence about a race they cannot see would appear and change
 *  on its own.
 *
 *  ONLY `shown: plain` is drawn. An integrated shell IS the blocks, so the
 *  connected line is already the whole truth about it. */
function withAttempt(facts: HeadFacts, observation: PaneConnection): HeadFacts {
  const attempt = observation.attempt
  if (attempt.shown !== 'plain') return facts
  if (attempt.candidate === 'ready') {
    return {
      ...facts,
      text: `${facts.text} \u00b7 ${t('connection.blocksReady', 'Blocks are ready')}`,
      // Good news is not a warning: a failure of the transport keeps its tone,
      // and everything else reads as the healthy shell it is.
      tone: facts.tone === 'bad' || facts.tone === 'warn' ? facts.tone : 'ok',
      candidate: 'ready',
    }
  }
  if (attempt.candidate === 'failed') {
    const reason = attempt.reason.trim()
    return {
      ...facts,
      text: `${facts.text} \u00b7 ${t('connection.blocksUnavailable', 'Blocks unavailable')}${
        reason === '' ? '' : ` \u00b7 ${reason}`
      }`,
      tone: facts.tone === 'bad' ? facts.tone : 'warn',
      candidate: 'failed',
    }
  }
  return facts
}

export function plainReason(
  // THE CAUSE IS REQUIRED HERE AND OPTIONAL ON THE WIRE (nocx-btsii): a
  // restored shell may record none, and the caller states that absence as its
  // own sentence rather than handing this fold an `undefined` it would have to
  // invent words for.
  reason:
    | NonNullable<Extract<PaneConnection['transport'], { state: 'plain' }>['reason']>
    | OpenTypedPlain['data']['reason'],
): string {
  switch (reason) {
    case 'typed-option':
      return t('connection.plain.typedOption', 'SSH forwarding or an option requires OpenSSH')
    case 'proxy-command':
      return t('connection.plain.proxyCommand', 'The host uses ProxyCommand')
    case 'proxy-jump-unresolvable':
      return t('connection.plain.proxyJump', 'The jump route is configured in OpenSSH')
    case 'certificate-file':
      return t('connection.plain.certificate', 'The host uses a certificate file')
    case 'pkcs11-provider':
      return t('connection.plain.pkcs11', 'The host uses a PKCS#11 provider')
    case 'identity-agent':
      return t('connection.plain.identityAgent', 'The host specifies an identity agent')
    case 'sk-identity-file':
      return t('connection.plain.securityKey', 'The host uses a security key')
    case 'local-integration-required':
      return t(
        'connection.plain.localIntegrationRequired',
        'The local shell has no command integration',
      )
    case 'no-saved-profile':
      return t('connection.plain.noSavedProfile', 'No saved connection matches this destination')
    case 'ambiguous-profiles':
      return t(
        'connection.plain.ambiguousProfiles',
        'Several saved connections match this destination',
      )
    case 'typed-config-unavailable':
      return t('connection.plain.configUnavailable', 'OpenSSH configuration could not be resolved')
    case 'user-requested':
      return t('connection.plain.requested', 'Opened on request')
  }
}

/** The one line. `elapsed` is the observation's stateMs plus the time since it
 *  was observed; a state that is not a wait carries no clock. */
function factsFor(
  observation: PaneConnection | null,
  startedAt: number,
  now: number,
  offerEnds: number | null,
): HeadFacts {
  if (observation === null) {
    // NOTHING TOLD, NOTHING CLAIMED (ADR-ba6xet1b): no stage and no clock
    // until the backend publishes its first observation.
    //
    // AND IT MEANS A DIAL IS EXPECTED, which is why the shell's own existence
    // is not a reason to hide it (nocx-btsii). A pane with a session may be
    // waiting for its first typed-`ssh` answer over a shell that is already
    // there — the case this line exists for — and the backend's answer is what
    // takes the line away: a restored shell publishes `plain` (with or
    // without its recorded cause) or `unknown`, never nothing.
    return {
      state: 'starting',
      text: t('connection.connecting', 'Connecting'),
      tone: 'busy',
      busy: true,
      offer: null,
    }
  }
  const transport = observation.transport
  const observed = Date.parse(observation.observedAt)
  const elapsed = Math.max(0, transport.stateMs + (Number.isFinite(observed) ? now - observed : 0))
  const offer =
    observation.reconnect === undefined
      ? null
      : { endsShells: offerEnds ?? 0, shellOnly: observation.shellFailure !== undefined }
  const ends =
    offer !== null && offer.endsShells > 0
      ? ` \u00b7 ${t('connection.endsShells', 'ends {n} shell(s)', { n: offer.endsShells })}`
      : ''
  switch (transport.state) {
    case 'opening':
      return {
        state: 'opening',
        text: `${t('connection.connecting', 'Connecting')} \u00b7 ${formatClock(elapsed)} \u00b7 ${
          STAGE_WORDS[transport.stage] ?? transport.stage
        }`,
        tone: 'busy',
        busy: true,
        offer,
        stage: transport.stage,
      }
    case 'waiting_person':
      return {
        state: 'waiting_person',
        text: PERSON_WORDS[transport.person] ?? t('connection.waiting', 'Waiting for you'),
        tone: 'busy',
        busy: false,
        offer,
      }
    case 'connected': {
      // A HEALTHY TRANSPORT WITH A FAILED SHELL IS NOT "CONNECTED". The
      // refusal is the backend's own message and the offer beside it retries
      // only the shell; saying "Connected" here would hide the pane's one
      // problem behind a green word.
      if (observation.shellFailure !== undefined) {
        // AND A WAIT SAYS SO (design §5.4, C16): `retryable` means nobody
        // could be asked whether the shell is still there, the automatic loop
        // is still trying, and the pane is waiting rather than failed. Saying
        // "Shell failed" over a shell that may be alive and accepting input is
        // the soft degrade the product may not show; the offer stays, so a
        // person who does not want to wait can still press.
        if (observation.shellFailure.retryable) {
          return {
            state: 'connected',
            text: `${t('connection.shellWaiting', 'Waiting for the host to answer')} \u00b7 ${
              observation.shellFailure.message
            }`,
            tone: 'busy',
            busy: true,
            offer,
          }
        }
        return {
          state: 'connected',
          text: `${t('connection.shellFailed', 'Shell failed')} \u00b7 ${
            observation.shellFailure.message
          }`,
          tone: 'bad',
          busy: false,
          offer,
        }
      }
      // SSH can be authenticated while the selected helper is still preparing
      // this pane. Only the pane's adopted session makes its shell available.
      if (observation.sessionId === undefined) {
        return {
          state: 'starting',
          text: `${t('connection.connecting', 'Connecting')} · ${formatClock(Math.max(0, now - startedAt))}`,
          tone: 'busy',
          busy: true,
          offer,
        }
      }
      const duration = formatElapsed(elapsed, elapsedLabels())
      return {
        state: 'connected',
        text:
          duration === ''
            ? t('connection.connected', 'Connected')
            : `${t('connection.connected', 'Connected')} \u00b7 ${duration}`,
        tone: 'ok',
        busy: false,
        offer,
      }
    }
    case 'stalled': {
      const answers =
        transport.lookAnsweredAt === undefined
          ? ''
          : ` \u00b7 ${t('connection.answersNew', 'the server answers new connections')}`
      return {
        state: 'stalled',
        text: `${t('connection.noAnswer', 'No answer for')} ${formatClock(elapsed)}${answers}${ends}`,
        tone: 'warn',
        busy: false,
        offer,
      }
    }
    case 'reconnecting': {
      const cause = transport.cause === undefined ? '' : ` · ${ENDED_WORDS[transport.cause]()}`
      return {
        state: 'reconnecting',
        text: `${t('connection.waitingServer', 'Waiting for the server')} \u00b7 ${t(
          'connection.attempt',
          'attempt {n}',
          { n: transport.attempt },
        )} \u00b7 ${formatClock(elapsed)}${cause}${ends}`,
        tone: 'busy',
        busy: true,
        offer,
      }
    }
    case 'failed':
      return {
        state: 'failed',
        text: `${t('connection.failed', 'Failed')} \u00b7 ${failedReason(
          transport,
          observation.attempt.reason,
        )}${ends}`,
        tone: 'bad',
        busy: false,
        offer,
      }
    case 'ended':
      return {
        state: 'ended',
        text: `${t('connection.ended', 'Connection ended')} \u00b7 ${ENDED_WORDS[
          transport.cause
        ]()}${ends}`,
        tone: 'bad',
        busy: false,
        offer,
      }
    case 'plain':
      // A CAUSE NOBODY RECORDED IS STATED AS ITS ABSENCE (nocx-btsii): the
      // process is what the backend proved, and inventing a cause over it
      // would describe how this pane reached the host with a fact the backend
      // never sent.
      return {
        state: 'plain',
        text:
          transport.reason === undefined
            ? t('connection.plain', 'Plain SSH')
            : `${t('connection.plain', 'Plain SSH')} \u00b7 ${plainReason(transport.reason)}`,
        tone: 'muted',
        busy: false,
        offer,
      }
    case 'unknown':
      // A SHELL THAT EXISTS, AND A TRANSPORT NOBODY CONFIRMED (nocx-btsii).
      // Not `Connecting` (no dial is running) and not `Connected` (nothing
      // proved a connection), so the line says the one thing that is true.
      return {
        state: 'unknown',
        text: t('connection.transportUnverified', 'SSH state not confirmed'),
        tone: 'muted',
        busy: false,
        offer,
      }
  }
}

/** The mark beside the sentence, from the state's own tone. The kit's icons
 *  and spinner, never a hand-drawn glyph: one vocabulary for one meaning. */
function HeadMark(props: { facts: HeadFacts }) {
  return (
    <Show
      when={!props.facts.busy}
      fallback={<Spinner size="sm" label={t('connection.busy', 'Connecting')} />}
    >
      <Show
        when={props.facts.tone === 'ok'}
        fallback={
          <Show
            when={props.facts.tone === 'bad' || props.facts.tone === 'warn'}
            fallback={
              <span class="ui-connection-head__icon">
                <PlugIcon />
              </span>
            }
          >
            <span class="ui-connection-head__icon">
              <AlertTriangleIcon />
            </span>
          </Show>
        }
      >
        <span class="ui-connection-head__icon">
          <CheckIcon />
        </span>
      </Show>
    </Show>
  )
}

export interface ConnectionHeadDeps {
  readonly store: ConnectionStore
  readonly command?: string
  /** Called on every press. The press's epoch is read from the store at the
   *  moment of the press, never captured at mount. */
  readonly onReconnect: () => void
  readonly onOpenPlain?: (paneId: string, connectionEpoch: number) => void
  /** The helper axis's one action: redial a helper that was serving and is
   *  gone. The connectionEpoch is the observation's own — the one whose
   *  button the person pressed. */
  readonly onRefreshHelper: (paneId: string, connectionEpoch: number) => void
  /** The other axis action: open the SAVED connection's host-integration
   *  field. Meaningful only when `profileId` names a saved connection. */
  readonly onHostSettings: () => void
  /** The saved connection this pane was opened from, or null. An ad-hoc tab —
   *  including Quick Connect's empty `profileId` — has no host record whose
   *  mode could be edited, so the axis says to save the connection instead of
   *  offering a door that does not exist. The fold that turns it into that
   *  sentence is `withSavedConnection`, shared with the Git panel. */
  readonly profileId: string | null
}

/**
 * Mount the head at the top of one pane.
 *
 * The frame is built once and rewritten by observation, which is how the
 * terminal's other imperative chrome works (ADR-0012): the pane owns a vanilla
 * subtree and this module owns the small part that changes.
 */
export function mountConnectionHead(
  target: HTMLElement,
  deps: ConnectionHeadDeps,
): ConnectionHeadHandle {
  const frame = createCommandBlockFrame({ variant: 'connection' })
  // THE FRAME'S IDENTITY, NOT A BLOCK'S. `.cmd-header` belongs to command
  // blocks and every surface that asks for "the header" takes the first one;
  // a pane head wearing it would answer for a block it is not. The typed
  // variance is the contract (design §5.8), so the base class is dropped and
  // the connection variant carries its own anatomy.
  frame.header.classList.remove('cmd-header')
  frame.header.classList.add('ui-connection-head')
  frame.header.dataset.testid = 'connection-head'
  frame.metaRow.className = 'ui-connection-head__line'
  frame.status.className = 'ui-connection-head__action'
  frame.header.append(frame.metaRow, frame.status)

  const [observation, setObservation] = createSignal<PaneConnection | null>(
    deps.store.current()?.observation ?? null,
  )
  const [note, setNote] = createSignal<string | null>(null)
  const [plainExitStatus, setPlainExit] = createSignal<number | null>(null)
  const [restartEnded, setRestartEnded] = createSignal(deps.store.restartEnded())
  const [pressed, setPressed] = createSignal(false)
  const startedAt = Date.now()
  const [now, setNow] = createSignal(startedAt)
  const tick = window.setInterval(() => setNow(Date.now()), 1000)

  // THE NOTE IS THE SECOND HALF OF THE SAME SENTENCE, not a second surface.
  // It comes from an answer the backend gave about the HOST (a mode it could
  // not remember), so the line still says what the connection is doing and
  // then, after a separator, what the person should know about it. A state
  // that was healthy reads as a warning when there is something to warn about;
  // a failure keeps its own tone, because the failure is the larger fact.
  const withNote = (facts: HeadFacts): HeadFacts => {
    const profileMatch = observation()?.attempt.profileMatchAmbiguous
      ? t(
          'connection.profileMatchAmbiguous',
          'Multiple saved connections match. Using OpenSSH settings.',
        )
      : null
    const sentence = [profileMatch, note()].filter(Boolean).join(' \u00b7 ')
    if (sentence === '') return facts
    return {
      ...facts,
      text: `${facts.text} \u00b7 ${sentence}`,
      tone: facts.tone === 'ok' ? 'warn' : facts.tone,
    }
  }

  const facts = (): HeadFacts => {
    const status = plainExitStatus()
    if (status !== null && !restartEnded()) {
      return {
        state: 'ended',
        text: t('connection.plain.exitStatus', 'System SSH exited with status {status}', {
          status,
        }),
        tone: 'bad',
        busy: false,
        offer: null,
      }
    }
    if (restartEnded())
      return withNote({
        state: 'ended',
        text: t('connection.backendRestarted', 'The backend restarted and this shell is gone'),
        tone: 'bad',
        busy: false,
        offer: { endsShells: 0, shellOnly: false },
      })
    const offer = deps.store.offer()
    const observed = observation()
    const base = withNote(
      observed === null
        ? factsFor(null, startedAt, now(), offer?.endsShells ?? null)
        : withAttempt(factsFor(observed, startedAt, now(), offer?.endsShells ?? null), observed),
    )
    const axis = withSavedConnection(helperAxis(observation()?.helper ?? null), deps.profileId)
    // TWO FACTS THAT ALREADY NAME THE HELPER'S ABSENCE (nocx-btsii). A plain
    // shell and a shell whose transport nobody confirmed both have a helper
    // that cannot serve them, and the line beside the reason would say the
    // same thing in the helper's words. One surface per fact.
    return base.state === 'plain' ||
      (observed?.helper.state === 'unavailable' &&
        observed.helper.reason === 'transport-unverified')
      ? base
      : withAxis(base, axis)
  }

  const unsubscribe = deps.store.onChange(() => {
    setObservation(deps.store.current()?.observation ?? null)
    setRestartEnded(deps.store.restartEnded())
    // A NEW OBSERVATION IS A NEW ANSWER: the press that was in flight has been
    // answered (or the connection moved on), so the button is live again.
    setPressed(false)
  })

  const textHost = document.createElement('span')
  textHost.className = 'ui-connection-head__text'
  textHost.setAttribute('role', 'status')
  textHost.setAttribute('aria-live', 'polite')
  frame.metaRow.appendChild(textHost)

  const markHost = document.createElement('span')
  markHost.className = 'ui-connection-head__mark'
  frame.metaRow.insertBefore(markHost, textHost)

  const actionHost = document.createElement('span')
  frame.status.appendChild(actionHost)

  const press = (): void => {
    if (pressed()) return
    setPressed(true)
    deps.onReconnect()
  }

  // THE HEAD OWNS THE BUTTON'S PRESSED STATE, so it owns the one way a press
  // can end without an observation: the person declined the question the press
  // asked. Everything else waits for a new observation, which is a new answer.
  const releasePress = (): void => {
    setPressed(false)
  }

  /** The axis action's press. A refresh carries the epoch of the observation
   *  that offered it — read now, from the same observation the button was
   *  drawn from — and a settings press opens the saved connection's editor. */
  const pressAxis = (): void => {
    const current = observation()
    const axis = withSavedConnection(helperAxis(current?.helper ?? null), deps.profileId)
    if (current === null || axis === null || axis.action === null) return
    if (axis.action === 'refresh') {
      if (pressed()) return
      setPressed(true)
      deps.onRefreshHelper(current.paneId, current.connectionEpoch)
      return
    }
    deps.onHostSettings()
  }

  const disposeMark = render(() => <HeadMark facts={facts()} />, markHost)
  const disposeText = render(
    () => (
      <>
        {deps.command ? `${deps.command} · ` : ''}
        {facts().text}
      </>
    ),
    textHost,
  )
  // ONE BUTTON IN THE LINE, AND THE TRANSPORT'S OFFER WINS (task .6.3c-1):
  // Reconnect is about the pane's own way in, the axis action is about a
  // daemon a panel needs; showing both in one line would put the smaller fact
  // beside the larger one. The axis action stays visible in the Git panel.
  const disposeButton = render(
    () => (
      <Show
        when={facts().offer !== null}
        fallback={
          <Show when={facts().axis?.action !== null && facts().axis?.action !== undefined}>
            <Button
              variant="default"
              size="sm"
              disabled={pressed()}
              title={axisTitle(facts().axis)}
              ariaLabel={axisLabel(facts().axis)}
              onClick={pressAxis}
            >
              {axisLabel(facts().axis)}
            </Button>
          </Show>
        }
      >
        <Button
          variant="primary"
          size="sm"
          disabled={pressed()}
          title={offerTitle(facts().offer, facts())}
          ariaLabel={offerLabel(facts().offer, facts())}
          onClick={press}
        >
          {offerLabel(facts().offer, facts())}
        </Button>
      </Show>
    ),
    actionHost,
  )

  const plainActionHost = document.createElement('span')
  frame.status.appendChild(plainActionHost)
  const disposePlainAction = render(
    () => (
      <Show when={facts().state === 'failed' && deps.onOpenPlain !== undefined}>
        <Button
          variant="default"
          size="sm"
          disabled={pressed()}
          onClick={() => {
            const offer = deps.store.plainOffer()
            if (pressed() || offer === null) return
            setPressed(true)
            deps.onOpenPlain?.(offer.paneId, offer.connectionEpoch)
          }}
        >
          {t('connection.openPlain', 'Open with plain ssh')}
        </Button>
      </Show>
    ),
    plainActionHost,
  )

  // The frame declares its state and tone for the stylesheet and for a spec
  // that has to say WHICH part of the promise failed. The effect tracks the
  // signals `facts()` reads — a new observation and the one-second clock — so
  // the attributes follow the same answer the sentence does.
  const applyState = (): void => {
    const current = facts()
    frame.header.dataset.state = current.state
    frame.header.dataset.tone = current.tone
    frame.header.dataset.condition = deps.store.condition()
    if (current.stage === undefined) delete frame.header.dataset.stage
    else frame.header.dataset.stage = current.stage
    if (observation()?.shellFailure !== undefined) {
      frame.header.dataset.shellFailure = 'true'
    } else {
      delete frame.header.dataset.shellFailure
    }
    const axis = current.axis ?? null
    if (axis === null) delete frame.header.dataset.helper
    else frame.header.dataset.helper = axis.state
    // THE OPEN ORDER'S OWN STATE, for the stylesheet and for a spec that has to
    // name which half of the promise moved (design §5.2). `none` is the pane no
    // order has reached, and saying it out loud would be a claim about a race
    // that does not exist.
    const observed = observation()
    // A new connection event can repeat the same refusal. The generation
    // identifies the open attempt the head is showing.
    if (observed === null) delete frame.header.dataset.connectionGeneration
    else frame.header.dataset.connectionGeneration = String(observed.generation)
    const attempt = observed?.attempt
    if (attempt === undefined || attempt.shown === 'none') {
      delete frame.header.dataset.attempt
    } else {
      frame.header.dataset.attempt = `${attempt.shown}:${attempt.candidate}`
    }
  }
  const disposeState = createRoot((dispose) => {
    createEffect(applyState)
    return dispose
  })

  target.insertBefore(frame.header, target.firstChild)

  return {
    element: frame.header,
    setPlainExitStatus: setPlainExit,
    note(sentence: string | null): void {
      setNote(sentence)
    },
    releasePress,
    dispose(): void {
      window.clearInterval(tick)
      unsubscribe()
      disposeState()
      disposeMark()
      disposeText()
      disposeButton()
      disposePlainAction()
      frame.header.remove()
    },
  }
}

function axisLabel(axis: HelperAxis | null | undefined): string {
  if (axis?.action === 'host-settings') return t('helper.hostSettings', 'Host settings')
  return t('helper.refresh', 'Refresh')
}

function axisTitle(axis: HelperAxis | null | undefined): string {
  if (axis?.action === 'host-settings')
    return t('helper.hostSettingsTitle', 'Open the saved connection\u2019s integration method')
  return t('helper.refreshTitle', 'Redial the nocx helper on this connection')
}

function offerLabel(offer: HeadFacts['offer'], facts: HeadFacts): string {
  // A PROVED SHELL BEHIND THE PLAIN ONE IS TAKEN WITH A NEW SHELL, not a
  // reconnect (design §5.2): the label says what the press does, and the press
  // itself is the backend's own offer either way.
  if (facts.candidate === 'ready') return t('connection.switchToBlocks', 'Switch to blocks')
  if (offer?.shellOnly === true) return t('connection.retryShell', 'Retry shell')
  return t('connection.reconnect', 'Reconnect')
}

function offerTitle(offer: HeadFacts['offer'], facts?: HeadFacts): string {
  if (facts?.candidate === 'ready') {
    return t(
      'connection.switchToBlocksTitle',
      'Open a shell with blocks; your plain shell, and what it is running, ends',
    )
  }
  if (offer?.shellOnly === true) {
    return t('connection.retryShellTitle', 'Open a new shell on this connection')
  }
  if (offer === null || offer.endsShells === 0) {
    return t('connection.reconnectTitle', 'Reconnect this connection')
  }
  return t('connection.reconnectEnds', 'Reconnect ends {n} shell(s) on this connection', {
    n: offer.endsShells,
  })
}
