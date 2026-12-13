/**
 * Toast — a transient notification that does not occupy layout.
 *
 * Built because every surface was inventing one. The export page kept a
 * `.st-export-status` div under each action: it reserved a line of vertical space
 * whether or not there was anything to say, and when there was, the message pushed
 * the controls below it down. A notification is not part of the document flow — it
 * is an overlay that appears, is read, and goes away.
 *
 * ## Levels and dismissal
 *
 * Two dismissal modes, both required by real callers:
 *
 * - **auto** — the toast disappears after `duration` ms. This is the default and
 *   the right answer for an outcome the user asked for and can see the result of
 *   ("Exported — file downloaded", the file lands in Downloads).
 * - **sticky** — `duration: 0`. The toast stays until the user closes it. This is
 *   the right answer for anything that failed, because a failure the user did not
 *   happen to be looking at is a failure they never saw.
 *
 * The per-level defaults encode exactly that: `info` and `success` auto-dismiss,
 * `warning` gets longer because it usually says something the user must act on,
 * and `danger` is sticky. An explicit `duration` always wins over the default,
 * including `duration: 0` on a `success`.
 *
 * ## Why a module-level queue rather than a context
 *
 * The app has several Solid roots — the shell plus one per tab surface (see
 * App.tsx) — and a toast raised inside a per-tab root has to render in the shell's
 * host, above everything. A context would have to be threaded through every
 * mount() boundary between them; module state crosses those boundaries for free
 * and Solid's reactivity works across roots. The cost is that it is a singleton,
 * which is what a screen-level notification area actually is.
 */
import { Dynamic, Portal } from 'solid-js/web'
import { For, Show, onCleanup, type Component } from 'solid-js'
import { createStore } from 'solid-js/store'
import { topOverlayElement } from './overlay/stack'
import { Button } from './button'
import { IconButton } from './icon-button'
import { ProgressBar } from './progress-bar'
import { CloseIcon, InfoIcon, CheckCircleIcon, AlertTriangleIcon, AlertCircleIcon } from './icons'

export type ToastLevel = 'info' | 'success' | 'warning' | 'danger'

/** One action a toast offers. Kit `Button`s, not caller markup — a caller
 *  hand-rolling its own row inside a toast would be a second vocabulary for
 *  one concept, which is what this kit exists to prevent (nocx-1ebrs.54).
 *  Running an action answers the toast, so the kit dismisses it: no action is
 *  its own dismiss button too. */
interface ToastAction {
  label: string
  onClick: () => void
  /** `primary` paints the action the toast exists to offer; at most one. */
  variant?: 'primary' | 'default'
}

/** A link a toast carries — where the thing it names can be read. */
interface ToastLink {
  label: string
  href: string
}

/** How far a long-running thing the toast reports has got (nocx-vh2hr.1.25).
 *
 *  The bar is the kit's own ProgressBar — a toast that drew its own bar would
 *  be a second vocabulary for one measure, which is what the kit exists to
 *  prevent — and the figure beside it is the CALLER's words, because the kit
 *  does not know what the numbers count and does not translate. */
export interface ToastProgress {
  /** 0..1. ProgressBar clamps it and folds NaN to 0. */
  value: number
  /** The figure a person reads beside the bar: '42% · 63 of 150 MB'. */
  label: string
  /** What is progressing, for assistive technology: the bar announces a
   *  number about nothing without it. */
  ariaLabel: string
}

export interface ToastOptions {
  message: string
  level?: ToastLevel
  /**
   * Milliseconds before the toast dismisses itself. `0` keeps it up until the
   * user closes it. Omit to take the level's default.
   */
  duration?: number
  /** An inline link after the message, e.g. the release notes an update
   *  toast names. The host hands it to its injected URL opener. */
  link?: ToastLink
  /** Actions after the message, in order. A toast with actions should be
   *  raised sticky (`duration: 0`): one that dismisses itself takes its own
   *  buttons with it. */
  actions?: ToastAction[]
  /** A determinate measure the toast reports while it lasts — the download
   *  an update is fetching. Absent for every toast that is only a sentence. */
  progress?: ToastProgress
  /**
   * The EVENT this toast reports, when two of them can be about the same
   * thing (nocx-aua3h). Raising a toast with a key evicts the toast already
   * standing under that key, so a person reads the latest state once instead
   * of a stack of superseded ones — a session that ended and then ended
   * again, a retry that reports the same failure twice.
   *
   * `key` is a name, not a description: two callers that pass the same key
   * are saying they report the same event. Keep it stable and derived from
   * the thing (`session-lifecycle:<sessionId>`), never from the message.
   */
  key?: string
}

export interface Toast {
  id: number
  message: string
  level: ToastLevel
  duration: number
  link?: ToastLink
  actions?: ToastAction[]
  progress?: ToastProgress
  /** The event this toast reports, when it can be superseded (nocx-aua3h). */
  key?: string
}

/** Per-level auto-dismiss defaults, in ms. `0` is sticky — see the doc comment. */
const DEFAULT_DURATION: Record<ToastLevel, number> = {
  info: 4000,
  success: 4000,
  warning: 8000,
  danger: 0,
}

/** The queue, as a STORE rather than a signal of an array: a progress
 *  report updates one field of one toast, and a replaced element would be a
 *  new row to `For` — a fresh bar at the new fraction, a fresh animation and
 *  a fresh announcement every tick (nocx-vh2hr.1.25). */
const [toastStore, setToasts] = createStore<Toast[]>([])

/** Read-only view of the queue, for the host and for tests. */
export const toasts = () => toastStore

let nextId = 1
const timers = new Map<number, ReturnType<typeof setTimeout>>()

/**
 * Is the standing toast the SAME SAYING as the one being raised?
 *
 * Level, words, link target and the labels of the buttons it offers. The
 * buttons are part of the identity because a toast is something to ACT ON as
 * well as to read: suppressing a live offer because a differently-buttoned
 * sentence was already up would take away the only control the person has.
 * Its measure is deliberately absent — an owner moves a measure with
 * `updateToast`, and a re-raised measure is still the same saying.
 */
function sameSaying(standing: Toast, level: ToastLevel, options: ToastOptions): boolean {
  if (standing.level !== level || standing.message !== options.message) return false
  if ((standing.link?.href ?? '') !== (options.link?.href ?? '')) return false
  const standingLabels = (standing.actions ?? []).map((action) => action.label)
  const offeredLabels = (options.actions ?? []).map((action) => action.label)
  return (
    standingLabels.length === offeredLabels.length &&
    standingLabels.every((label, index) => label === offeredLabels[index])
  )
}

/**
 * Raise a toast. Returns its id so a caller that owns a long-running operation can
 * dismiss its own message early.
 */
export function showToast(options: ToastOptions): number {
  const level = options.level ?? 'info'
  const duration = options.duration ?? DEFAULT_DURATION[level]
  const key = options.key
  // ONE TOAST PER EVENT (nocx-aua3h): the key names what this toast is
  // about, so a newer report of the same event replaces the older one rather
  // than stacking beside it. The older toast's timer is cleared with it —
  // dismissToast owns that, and leaving it would fire against an id no longer
  // on screen.
  if (key !== undefined && key !== '') {
    for (const standing of toastStore.filter((t) => t.key === key)) {
      dismissToast(standing.id)
    }
  }
  // ONE ELEMENT PER SAYING (ALX-3501 round 3). The same words at the same
  // level, already on screen, are one notification said twice — the shape a
  // refusal takes when a retry fails the same way — and a second card would
  // stack over the work the person is trying to do. The standing toast
  // answers for it: no new element and NO NEW TIMER, so a repeat neither
  // grows the stack nor buys the notice another lifetime. A caller that wants
  // a new notice says something new; a caller that reports an EVENT names it
  // with `key`, which is the richer identity this kit already has.
  if (key === undefined || key === '') {
    const standing = toastStore.find((candidate) => sameSaying(candidate, level, options))
    if (standing) return standing.id
  }
  const toast: Toast = {
    id: nextId++,
    message: options.message,
    level,
    duration,
    ...(key !== undefined && key !== '' ? { key } : {}),
    ...(options.link ? { link: options.link } : {}),
    ...(options.actions ? { actions: options.actions } : {}),
    ...(options.progress ? { progress: options.progress } : {}),
  }
  setToasts(toastStore.length, toast)
  if (duration > 0) {
    timers.set(
      toast.id,
      setTimeout(() => dismissToast(toast.id), duration),
    )
  }
  return toast.id
}

export function dismissToast(id: number): void {
  const timer = timers.get(id)
  if (timer !== undefined) {
    clearTimeout(timer)
    timers.delete(id)
  }
  setToasts((current) => current.filter((t) => t.id !== id))
}

/** Say something new on a toast that is already up: the same element, the
 *  same timer, the same actions, with its message and/or its measure
 *  replaced. False when that toast is gone — a caller that owns a report
 *  decides whether a dismissed notice comes back, and only it knows. */
export function updateToast(
  id: number,
  patch: Pick<ToastOptions, 'message' | 'progress'>,
): boolean {
  const index = toastStore.findIndex((t) => t.id === id)
  if (index < 0) return false
  if (patch.message !== undefined) setToasts(index, 'message', patch.message)
  if (patch.progress !== undefined) setToasts(index, 'progress', patch.progress)
  return true
}

/** Drops every toast and its pending timer. For tests and for teardown. */
export function clearToasts(): void {
  for (const timer of timers.values()) clearTimeout(timer)
  timers.clear()
  setToasts([])
}

/**
 * The level says itself, in a glyph as well as in a colour. Colour alone fails
 * anyone who cannot tell the accent blue from the success green, and it fails
 * everyone at a glance — a shape is read faster than a hue.
 */
const LEVEL_ICON: Record<ToastLevel, Component> = {
  info: InfoIcon,
  success: CheckCircleIcon,
  warning: AlertTriangleIcon,
  danger: AlertCircleIcon,
}

/**
 * ToastHost — the fixed overlay the toasts render into. Mounted once, in the app
 * shell. Mounting it twice would render every toast twice.
 *
 * `aria-live="polite"` on the region rather than `role="alert"` per toast: the
 * region is announced as its contents change, which is one announcement per toast
 * instead of one per re-render of the list.
 */
/** The words the host draws itself: the dismiss control's name, and the
 *  failure a link raises when the browser refuses it. The caller builds them. */
export interface ToastHostLabels {
  dismiss: string
  browserOpenFailed: string
}

/** Platform capability injected at the shell root. The kit never imports a
 * transport, and calls the opener synchronously to preserve browser gestures. */
export interface ToastHostProps {
  labels: ToastHostLabels
  openUrl?: (url: string) => Promise<void>
  onOpenUrlError?: (error: unknown) => void
}

export function ToastHost(props: ToastHostProps) {
  onCleanup(clearToasts)
  // Rendered into the topmost open overlay when there is one, and into the body
  // otherwise. A modal `<dialog>` lives in the browser's top layer, which is
  // above every z-index in the normal layer — so while one was open, every
  // toast was painted UNDER it and its scrim: the message arrived, was
  // announced to a screen reader, and was invisible to everyone else. Being on
  // top of a top-layer element is not a number, it is a parent.
  //
  // `keyed` is load-bearing: Portal reads `mount` once, so the host has to be
  // rebuilt when the topmost overlay changes. The toasts themselves live in a
  // module signal and survive that.
  return (
    <Show when={topOverlayElement()} keyed fallback={renderHost(props)}>
      {(el) => <Portal mount={el}>{renderHost(props)}</Portal>}
    </Show>
  )
}

function renderHost(props: ToastHostProps) {
  const openLink = (url: string): void => {
    const refused = (error: unknown): void => {
      props.onOpenUrlError?.(error)
      showToast({
        level: 'danger',
        message: props.labels.browserOpenFailed,
      })
    }
    try {
      if (!props.openUrl) throw new Error('URL opener is not configured')
      void props.openUrl(url).catch(refused)
    } catch (error) {
      refused(error)
    }
  }
  return (
    <div class="ui-toast-host" role="status" aria-live="polite">
      <For each={toasts()}>
        {(toast) => (
          <div class="ui-toast" data-level={toast.level}>
            <span class="ui-toast__icon" aria-hidden="true">
              <Dynamic component={LEVEL_ICON[toast.level]} />
            </span>
            <span class="ui-toast__message">
              {toast.message}
              <Show when={toast.link}>
                {(link) => (
                  <>
                    {' '}
                    <a
                      class="ui-toast__link"
                      href={link().href}
                      onClick={(event) => {
                        event.preventDefault()
                        openLink(link().href)
                      }}
                    >
                      {link().label}
                    </a>
                  </>
                )}
              </Show>
              <Show when={toast.progress}>
                {(progress) => (
                  <span class="ui-toast__progress">
                    <ProgressBar
                      value={progress().value}
                      ariaLabel={progress().ariaLabel}
                      size="md"
                    />
                    <span class="ui-toast__figure">{progress().label}</span>
                  </span>
                )}
              </Show>
            </span>
            <Show when={toast.actions?.length}>
              <span class="ui-toast__actions">
                <For each={toast.actions}>
                  {(action) => (
                    <Button
                      variant={action.variant ?? 'default'}
                      size="sm"
                      onClick={() => {
                        // The action answers the toast: run it, then close.
                        // An action that left its toast standing made the
                        // label half of a dismiss button nobody pressed.
                        action.onClick()
                        dismissToast(toast.id)
                      }}
                    >
                      {action.label}
                    </Button>
                  )}
                </For>
              </span>
            </Show>
            <IconButton
              size="xs"
              ariaLabel={props.labels.dismiss}
              onClick={() => dismissToast(toast.id)}
            >
              <CloseIcon />
            </IconButton>
          </div>
        )}
      </For>
    </div>
  )
}
