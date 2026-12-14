// notify.toast — the toast sink's renderer half (nocx-c6ef, plan D2).
//
// A toast is a SINK on the backend, not a decision made here: the router
// resolved the route before any sink ran (ADR-0047 §2.3), and what arrives is
// an instruction to present, never an invitation to decide whether to. So
// this module has exactly one job — hand the event to the kit's toast — and
// no policy of its own.
//
// The kit's toast, deliberately. `showToast` already owns levels, dismissal,
// stacking and the overlay it draws in (frontend/src/ui/toast.tsx), and a
// second toast built for notifications would be a second vocabulary for one
// concept — the defect two epics spent themselves unwinding.
//
// Title and body are untrusted presentation data written by whatever the user
// ran (ADR-0047 §2.3). They are rendered as TEXT by the kit and are never
// spliced into markup or any other syntax here.

import type { Dispatcher } from '../dispatcher'
import type { NotifyToast } from '../generated/notify.toast'
import { t } from '../i18n/locale-model'
import { showToast } from '../ui/toast'

/** One reason a refusal can carry, as the contract's closed enum names it. */
type DenialReason = NonNullable<NotifyToast['denial']>['reason']

/**
 * WHAT A REFUSAL MEANS, in the reader's words (nocx-e6kmg.48).
 *
 * The refusal used to arrive as the backend's English sentence in `body`, so a
 * Russian window showed a Russian title over an English explanation — no
 * catalogue can reach a sentence another process minted. The wire now carries
 * the code and the words are resolved here, exactly as `STANDING_REFUSAL_LABEL`
 * does for the approval prompt's standing row (nocx-0mvpy.10); the English
 * fallback below is the sentence the backend used to send, unchanged.
 *
 * Typed by the generated union rather than by `string`, so a reason ADDED to
 * the contract without words here is a compile error and a reason removed
 * leaves a key nothing can reach.
 */
const DENIAL_WORDS: Record<DenialReason, string> = {
  confirm: 'The panel policy requires confirmation and the operation was not approved.',
  unmatched:
    'No standing rule of the panel policy covers this operation, so the policy requires confirmation and the operation was not approved.',
  prohibited: 'The panel policy prohibits this operation.',
  scope: 'The panel policy does not allow this operation to access the requested resource.',
  floor: "The operation accesses a resource outside this panel's allowed boundary.",
  duplicate: 'The panel already submitted this operation.',
  unattributed: 'The panel operation could not be authorized.',
}

/** The refusal's code, translated — or this build's own generic line for a
 *  reason a newer backend knows and this build does not. A code that is not
 *  even in the enum never reached a surface with words, so it reads as the
 *  generic line too: a person is owed a sentence, not the fact.
 *
 * The key must be the object's OWN (review of nocx-e6kmg.48). `in` walks the
 * prototype chain, so a reason spelled `constructor` or `toString` would pass
 * the test, `DENIAL_WORDS[reason]` would hand the catalogue a function, and
 * the toast would be dropped by the translation instead of saying the one
 * sentence this build has for a code it does not know. */
function denialWords(reason: string): string {
  return Object.prototype.hasOwnProperty.call(DENIAL_WORDS, reason)
    ? t(`notify.denial.${reason}`, DENIAL_WORDS[reason as DenialReason])
    : t(
        'notify.denial.unknown',
        'The operation was refused and this version of nocx has no words for the reason.',
      )
}

/** The subset of Dispatcher this needs. Narrowed rather than re-declared. */
export type ToastDispatcherLike = Pick<Dispatcher, 'subscribe'>

/** The levels the wire may carry, which are the kit's own four — the contract
 *  pins the enum so the renderer never has to invent a fifth. */
const LEVELS = new Set<NotifyToast['level']>(['info', 'success', 'warning', 'danger'])

/** One line for a two-field notification. OSC 9 carries a body alone and no
 *  title; a title with no body is equally legitimate. The separator appears
 *  only when there are two things to separate — "deploy failed — exit status
 *  1" — because a toast is one line and a dangling dash is not information. */
export function toastMessage(title: string, body: string): string {
  if (title === '') return body
  if (body === '') return title
  return `${title} — ${body}`
}

/**
 * Subscribe to toast pushes and present each one with the kit's toast.
 * Returns the unsubscribe.
 */
export function subscribeNotifyToast(dispatcher: ToastDispatcherLike): () => void {
  return dispatcher.subscribe('notify.toast', (params: unknown) => {
    const push = params as NotifyToast | null
    if (typeof push?.title !== 'string' || typeof push.body !== 'string') return
    // A REFUSAL IS STATED IN THIS WINDOW'S LANGUAGE (nocx-e6kmg.48): the title
    // and body the backend sent are its English prose, and `denial` is the code
    // this renderer owns the words for. A toast a program asked for carries no
    // denial and is presented exactly as the program wrote it — that text is
    // the program's, and translating it is not this window's business.
    const message =
      push.denial === undefined
        ? toastMessage(push.title, push.body)
        : toastMessage(
            t('notify.denial.title', 'Server panel operation denied'),
            denialWords(push.denial.reason),
          )
    // Nothing to present is not a toast. A blank one would occupy the
    // overlay saying nothing, which is worse than the drop.
    if (message === '') return
    showToast({
      message,
      // The level is nocx's stamp, never the program's — a program cannot
      // forge danger. An unknown value means the wire and this build
      // disagree about the enum, and info is the reading that presents the
      // message without claiming a severity nobody declared.
      level: LEVELS.has(push.level) ? push.level : 'info',
    })
  })
}
