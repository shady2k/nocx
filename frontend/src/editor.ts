// Passive DOM command editor (ADR-0004 §3, ADR-0010). Holds text + selection
// only; a registered action decides where a submit goes. Keyboard routing
// to/from the PTY is by FOCUS: while the editor owns the keyboard it captures
// keys; once it has given them up — which a submit does at once, ADR-tqjt5rkk —
// the terminal input surface has focus and key intents flow to the session.
// The box may still be DRAWN for the submit grace while it owns nothing.
//
// The input surface is a CodeMirror 6 EditorView mounted inside the
// `.nocx-editor` card (ADR-0010 §1), which since the mockup pass
// (.internal/specs/2026-09-15-terminal-screen-mockup-decision.md §4) wraps
// the kit ComposerFrame: an outer inset card plus an inner bordered field
// shared by the target switch, CM6 and the submit control (ui/composer-
// frame.ts). `.nocx-editor` itself stays the thin placement wrapper it
// already was (the overlay/summon-stack selectors and `ed.root` all key off
// it); the frame owns every card/field appearance declaration.
//
// Key handling deliberately stays a native capture-phase listener on `root`,
// NOT a CM6 keymap: the listener runs before CM6's own contentDOM handlers
// for whatever extension list the caller installs, so Enter/Escape/Ctrl-C
// decide exactly as they did on the textarea. Binding these keys as a CM6
// keymap at Prec.highest is W2's job; W1 only preserves today's behaviour.

import { currentPlatform } from './platform'
import { log, logKeydown } from './log'
import { Compartment, EditorState, Extension } from '@codemirror/state'
import { drawSelection, EditorView, keymap } from '@codemirror/view'
import { defaultKeymap, history, historyKeymap } from '@codemirror/commands'
import { blockCursor, caretBlink, CURSOR_BLINK_MS, cursorBlinkRate } from './block-cursor'
import { setSecretCandidate } from './secret-candidate'
import {
  firstUnresolved,
  setUnresolvedSpans,
  unresolvedRedactionField,
  type UnresolvedSpan,
} from './unresolved-redactions'
import type { SubmitPlan } from './submit'
import type { ModelChipState } from './agent-readiness'
import { ModelPicker, type ModelPickerOptions } from './model-picker'
import { cwdLabel } from './cwd-label'
import { createButton } from './ui/button-element'
import { createIconButton } from './ui/icon-button-element'
import { ArrowUpIcon, ChevronDownIcon, SquareIcon, iconElement } from './ui/icons'
import { createComposerFrame, type ComposerFrameHandle } from './ui/composer-frame'
import { describeTarget } from './ui/target-label'
import { markShellCommand } from './ui/shell-command'
import {
  createPromptContext,
  updatePromptContext,
  type PromptContextFacts,
} from './ui/prompt-context'
import { SETTLE_EASING, SETTLE_MS, motionAllowed } from './motion'
import { locale, t } from './i18n/locale-model'
import { createEffect, createRoot } from 'solid-js'

/**
 * The indent a pasted command arrives with, when it arrives at the very
 * start of the line — and only there, and only the first line.
 *
 * This is not cosmetics. A leading space is the shell's `HISTCONTROL=
 * ignorespace` flag: the command runs and the shell does not record it. Every
 * documentation site indents its examples, so pasting one silently sets a
 * flag the user never chose and cannot see, and the command goes missing from
 * their shell history with no explanation.
 *
 * Only the FIRST line, and only on a paste:
 *
 *  - Later lines are left exactly as they are. Inside quotes whitespace is
 *    data — a here-doc, a `python -c '…'`, an embedded JSON string — and the
 *    only generic transform that is safe there (drop the common prefix) does
 *    nothing for the shapes people actually paste, where the closing `}'`
 *    already sits in column zero.
 *  - A space TYPED at the start of a line is untouched, because there it is
 *    the deliberate gesture this flag exists for. Paste is not intent;
 *    typing is.
 *
 * And it is undoable: Ctrl+Z is wired now, so a paste we changed can be put
 * back exactly as it came.
 */
export function stripPastedIndent(text: string, atLineStart: boolean): string {
  if (!atLineStart) return text
  return text.replace(/^[ \t]+/, '')
}

/** The row count at which `resized` stops firing — it must match the CSS cap
 *  in styles/surfaces/composer.css (`.nocx-editor .cm-editor`, 30 lines),
 *  because past the cap the box no longer grows and the scrollback has
 *  nothing to follow. Raise both or neither. */
const MAX_ROWS = 30

export interface EditorActions {
  submit: (doc: string, plan?: SubmitPlan) => void
  /** Stop the turn the assistant is writing, if one is. The composer's send
   *  control becomes Stop while a turn runs over an empty draft (ALX-3359),
   *  and this is the same one owner Escape and the block header's `□` reach.
   *  Absent in a bare-bones embedding, and then the control stays a send
   *  control — a button that advertised a stop nothing could perform would be
   *  worse than no button. */
  stopAnswer?: () => void
  /** Enter on an empty (or whitespace-only) draft. It is not a command — no
   *  block, no attempt, no ledger record — but it IS a keystroke a shell
   *  answers with a fresh prompt, so the newline still has to reach the pty.
   *  Separate from submit() because the two differ in exactly that: one
   *  opens an execution, the other only echoes a line (nocx-292k). */
  submitEmpty?: () => void
  /** Address Ctrl-C, then return whether the editor should clear the draft.
   *  The host owns that decision because a summoned running command receives
   *  the interrupt while the half-typed question must remain intact. */
  cancel: () => boolean
  /** The host's first refusal on Escape, before the editor clears the draft.
   *  Return true to consume the key.
   *
   *  It exists because Escape has one more meaning than the editor knows
   *  about: when the editor was SUMMONED over a running command
   *  (nocx-92gfl), Escape means "put this away and give the keys back to the
   *  process" — and it must not throw the half-typed question away on the
   *  way out. Anywhere else the host declines and Escape is the clear it has
   *  always been.
   *
   *  Consulted from BOTH Escape entry points — the editor's own keydown and
   *  the host's document rescue — so the decision order is one order and not
   *  two (AD-8). The editor stays passive: it asks, it does not decide. */
  onEscape?: () => boolean
  /** Fired on every user-driven document change with the current value.
   *  Use to drive external filter logic without coupling the data source
   *  to the editor. */
  onInputChange?: (text: string) => void
  /**
   * Fired when the editor's own height changes, because that changes how much
   * room the scrollback has. Optional: an editor with nothing above it — a test,
   * or a future host — has nobody to tell.
   */
  resized?: () => void
  /** Fired when the user presses Up with the caret already on the first line
   *  (or an empty draft): there is no further upward movement, so the caller
   *  may open recall instead of moving the caret (design §8.10 v6 — Up is
   *  caret movement first). */
  onUpAtTop?: () => void
  /** Fired when Tab is pressed with the completion dropdown closed. Tab opens
   *  the dropdown (design §8.7's decided option 1: with no candidates it
   *  sends nothing — never a raw `\t`, which would complete the shell's
   *  empty buffer). While the dropdown is open, the completion arbiter
   *  consumes Tab to CYCLE the selection (Shift+Tab back; accept stays
   *  Enter), so this fires only when closed. Tab never moves the focus
   *  either way (nocx-w7h.2/.3). */
  onTab?: () => void
  /**
   * Optional async planning seam, run BEFORE the atomic handoff. The host
   * resolves references (vault.resolveLine) and vetoes masked history rows
   * here: return a plan to submit the RESOLVED line while recording the
   * reference-intact one, false to keep the draft (the host has already
   * reported why), or 'held' when the host has TAKEN the line and will
   * deliver it later (nocx-evj4b.1.6: a submit held while an ssh session
   * proves its shell's integration). 'held' empties the draft — the line left
   * the person's hands — so the next Enter is a second command rather than
   * more of the first. While a plan's verdict is in flight a second Enter is
   * swallowed and an edit to the draft drops the stale plan.
   */
  beforeSubmit?: (doc: string) => SubmitPlan | Promise<SubmitPlan | false | 'held'> | false | 'held'
  /**
   * The session this editor's submissions belong to, asked at each Enter
   * (review round 10). The host answers the pane's current bind, and a
   * submission in flight remembers the answer: a verdict that lands after the
   * session changed belongs to the session that is gone, and it may neither
   * clear nor keep the NEXT session's in-flight state. `resetSubmitInFlight`
   * is the other half — the host calls it when a bind starts.
   */
  submitToken?: () => unknown
  /** Fired when the user types `@` at a WORD START — the reference picker's
   *  trigger (the owner's decision). `triggerPos` is the caret position the
   *  '@' lands at: the picker's replacement range starts there. The '@'
   *  itself is NOT consumed — it lands in the document, and the picker
   *  replaces the trigger word with the chosen reference; dismissing leaves
   *  the literal '@' the user typed. */
  onSecretPicker?: (triggerPos: number) => void
  /** Fired after the document is cleared programmatically (submit, Esc,
   *  Ctrl-C) — the host drops its floating surfaces and offer memory. */
  onDocCleared?: () => void
  /**
   * Fired on the save chord (⌘S / Ctrl-S, ⇧⌘S with Shift) — the host's
   * save seam: a live after-submit receipt's primary action (Shift moves
   * focus into the receipt for review), or the composition-time secret
   * save. Returns true when something was triggered. The editor consumes
   * the chord either way — the browser's Save Page must never fire from
   * inside the prompt.
   */
  onSave?: (shift: boolean) => boolean
  /**
   * Whether a commit performs the SHELL handoff (ADR-0004 §2 step 1, as
   * ADR-tqjt5rkk amends it: the DOM editor gives up the KEYBOARD before
   * anything is sent, and its paint waits for the submit grace). The target
   * declares what it is (routesToShell) and the composition root wires this
   * accessor to InputTargetRegistry.active() — one authority reads it, never
   * a mode boolean, never a per-call parameter. Absent (or true): the
   * editor's original contract, every submit is a shell submit and is handed
   * off. The agent target's question is not a handoff — nothing is pasted
   * into a pty, the grid is not given the keys, and the editor stays on
   * screen for the next question (nocx-wmy4).
   */
  handoffToShell?: () => boolean
  /** Wrap a transition that changes the editor's own box, so the host can
   *  play the displacement back instead of letting it land in one frame.
   *  Absent in tests and in any host without a scrollback: the transition
   *  then simply happens, which is the same result without the animation. */
  settleAround?: (mutate: () => void) => void
}

export class CommandEditor {
  readonly root: HTMLElement
  /** The kit card + field (ui/composer-frame.ts, spec 2026-09-15 §4): the
   *  outer inset card and the one bordered box the target switch, CM6 and
   *  the submit control share. `root` stays the thin `.nocx-editor`
   *  placement wrapper around it — every external reference to `ed.root`
   *  (terminal-content.ts, the e2e suite, `data-placement`) is unaffected. */
  private frame: ComposerFrameHandle
  private chrome: HTMLElement
  private view: EditorView
  /** The submit control (spec §4): an IconButton calling `submit()` and
   *  nothing else — it never writes to the session directly. Enabled only
   *  on a non-empty draft; the accessible name follows the active target
   *  (`Run command` / `Send question`), refreshed from setTargetExtensions,
   *  the same seam the host already calls on every switch. */
  private submitButton: HTMLButtonElement
  /** Whether a turn is being answered right now. Written by the ONE host
   *  writer that already paints the target chips (`renderTargetChips`), so
   *  the composer and the answer block read one fact, not two. */
  private _answerRunning = false
  /** Which surface currently places the composer card (ui/composer-frame.ts):
   *  the pane's own `inline` card, or the drawer's docked `summon` band. The
   *  hints follow it — in the drawer the chord HIDES the drawer rather than
   *  flipping the target. */
  private _composerSurface: 'inline' | 'summon' = 'inline'
  /** Disposes the reactive scope that repaints the composer's words when the
   *  language changes (see the constructor). */
  private disposeLabels: (() => void) | undefined

  /** The permanent grant chip in the chrome row. */
  private grantChip: HTMLButtonElement
  private _onGrantChipClick: (() => void) | null = null
  /** The row's two groups (spec §5.2): where the pending command runs, and
   *  the controls for the target Enter reaches. */
  private context: HTMLElement
  private controls: HTMLElement
  /** The one prompt-line primitive (spec 2026-09-15 §2, §6): host (strong,
   *  remote only) · path · branch, dimmed while unfocused. The SAME
   *  primitive a block's header draws (scrollback/blocks.ts), so the
   *  composer and a finished block cannot start naming "where" two ways
   *  (AD-8). */
  private contextEl: HTMLSpanElement
  private _cwd = '~'
  /** This session's home, once nocx-9bpeq.16 wires a source in — undefined
   *  until then, which cwdLabel already reads as "show the absolute path"
   *  (never a guessed `~`). Set only via setWhereFacts. */
  private _home?: string
  /** The pane's branch when the pending command was queried against it —
   *  undefined with no source, no repository, or consent required (spec
   *  §3): ambient decoration, never a derivation of its own. Set only via
   *  setWhereFacts. */
  private _branch?: string
  private _focused = false
  /** Recovery action chip — hidden in the healthy state, shows one action
   *  label in an exception state. The chip IS the action: one click, no
   *  popover (nocx-atyf.2). */
  private recoveryChip: HTMLButtonElement
  private _recoveryOnClick: (() => void) | null = null
  private readonly modelChip: HTMLButtonElement
  private readonly modelChipLabel = document.createElement('span')
  private readonly modelChipChevron = iconElement(ChevronDownIcon)
  private readonly modelPicker: ModelPicker
  private readonly newChatButton: HTMLButtonElement
  private modelActions: (ModelPickerOptions & { newChat: () => Promise<void> }) | null = null
  private repairModel = false
  /** Where the pending command would land: the SAME string the block header
   *  shows (routed from locationLine, never derived a second way). Empty
   *  for a local session, where the absence of a chip is the information. */
  private _location = ''
  /** What the person called the saved connection behind `_location`, or ''
   *  (nocx-ouru5.1.2). Set with the location, because the two are one fact
   *  about one place — a name without a host would name a connection the
   *  command is not going to. */
  private _locationName = ''

  /** The row count (capped at MAX_ROWS) the host was last told about. */
  private _lastRowCount = 1
  /** True while a programmatic document edit is in flight: such edits set the
   *  value the way `textarea.value = …` did, which fired no input event, so
   *  they must not fire onInputChange either. */
  private _programmatic = false
  /** Input ownership is independent of layout: a submitted command leaves
   *  the empty composer's box reserved while the terminal owns keys. */
  private _inputActive = false
  /** The box's return fade in flight (nocx-1ebrs.40). hide() cancels it and
   *  hands its reached ink to the ghost. */
  private _returnAnim: Animation | null = null
  /** The departure's ghost: the box's frozen copy, fixed where the box was,
   *  fading while the box itself is already display:none. */
  private _ghost: HTMLElement | null = null
  private _ghostAnim: Animation | null = null
  /** Optional keyboard arbiter: called (capture phase) BEFORE the editor's
   *  own key handling. Return true to consume the key. One arbiter chain,
   *  composed at the root (terminal-content.ts): recall first, completion
   *  second, editor defaults last.
   *
   *  THE OWNERSHIP RULE (design §8.9.4 — two state machines, one keyboard):
   *  recall is the higher-priority surface. While it is open it owns every
   *  key, and the composition dismisses the completion dropdown the moment
   *  recall opens — the two never stack, so there is never a question of
   *  which surface Tab reaches while recall is open (recall's navigating
   *  state hands Tab to the editor via abandonToEdit, and the editor's Tab
   *  then opens completion on the restored draft). While the completion
   *  dropdown is open it owns ↑/↓ (navigate, wrapping), Tab (cycle the
   *  selection, Shift+Tab back — accept stays Enter), Escape (close exactly
   *  one surface per press) and Right/End (ghost accept when every §8.7
   *  precondition holds). Everything else falls through to this editor's own
   *  handling and then to CM6. */
  private keyArbiter: ((e: KeyboardEvent) => boolean) | null = null

  /** Register (or clear) the keyboard arbiter. Cleared on dispose. */
  setKeyArbiter(arbiter: ((e: KeyboardEvent) => boolean) | null): void {
    this.keyArbiter = arbiter
  }

  /**
   * The editor's own surface styling. Kept as a CM6 theme (not a stylesheet)
   * because a theme extension deterministically overrides the base theme,
   * which is what these rules must do: kill the base theme's dotted focus
   * outline (the textarea had `outline: none`) and paint the caret and the
   * selection in the app's own colours (the base theme uses black/white and
   * a pair of hard-coded greys).
   *
   * The selection colour is `--terminal-selection` and not a second token of
   * its own: the composer is a surface INSIDE the terminal, sharing its font
   * and its colours, and "what a selection looks like here" already has an
   * owner. A new token would be a second answer to that question, per theme.
   */
  private static readonly editorTheme = EditorView.theme({
    // The blink period the mark half animates on, handed to the stylesheet
    // from the one place it is declared (block-cursor.ts). Reduced motion is
    // NOT handled here — composer.css guards its own animation with the
    // media query, the way the rest of this app's animations are guarded.
    '&': { '--nocx-cursor-blink': `${CURSOR_BLINK_MS}ms` },
    '&.cm-focused': { outline: 'none' },
    '.cm-content': { caretColor: 'var(--color-text)' },
    '.cm-cursor': { borderLeftColor: 'var(--color-text)' },
    '.cm-selectionBackground': { background: 'var(--terminal-selection)' },
    '&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground': {
      background: 'var(--terminal-selection)',
    },
  })

  /**
   * Bridge from CM6 transactions to the host's callbacks.
   *
   * - onInputChange mirrors the old textarea `input` event, but only for
   *   user-driven changes: programmatic edits are flagged and must not fire it
   *   (a paste never fired `input` on the textarea).
   * - resized is the _grow() port: the host is told when the capped row count
   *   (1..MAX_ROWS) changes. The box's real height is CSS (max-height:
   *   ten lines, overflow-y: auto), so the row count is the trigger, exactly
   *   as rows were before.
   *
   * Both callbacks are wrapped: an exception from a consumer must not corrupt
   * CM6's update cycle (fail-open).
   */
  private readonly onViewUpdate = EditorView.updateListener.of((update) => {
    if (!update.docChanged) return
    const text = update.state.doc.toString()
    this.repaintSubmit()
    if (!this._programmatic) {
      try {
        this.actions.onInputChange?.(text)
      } catch (err) {
        console.error('nocx: onInputChange failed', err)
      }
    }
    const rows = Math.min(MAX_ROWS, Math.max(1, text.split('\n').length))
    if (rows !== this._lastRowCount) {
      this._lastRowCount = rows
      try {
        this.actions.resized?.()
      } catch (err) {
        console.error('nocx: resized failed', err)
      }
    }
  })

  /** The ACTIVE target's extensions, in a compartment so they can be
   *  swapped when the person switches where Enter goes (ADR-0004 §3). The
   *  shell's highlighting is the shell's — prose typed at Ask is not a
   *  command and must not be painted as one. The editor still chooses
   *  nothing: it only holds the slot, and the host reconfigures it from
   *  the registry's active target (setTargetExtensions). */
  private readonly targetCompartment = new Compartment()

  constructor(
    private readonly actions: EditorActions,
    extensions: Extension[] = [],
  ) {
    this.root = document.createElement('div')
    this.root.className = 'nocx-editor'
    this.root.style.display = 'none'

    // ── Editor chrome: the meta row (spec 2026-09-14 §5.2) ──────────────
    // The same anatomy a block header has: where on the left, and here the
    // controls for the target Enter reaches on the right. Placement only —
    // every element in it is the kit's (styles/surfaces/composer.css). Built
    // here, not inside ui/composer-frame.ts (below): it is unchanged surface
    // content and the kit-identity scanner (lint-fixtures/scan-kit-
    // identities.mjs) would otherwise read its existing appearance rules as
    // a surface repainting kit markup — see composer-frame.ts's file header.
    this.chrome = document.createElement('div')
    this.chrome.className = 'nocx-editor-chrome'

    this.context = document.createElement('div')
    this.context.className = 'nocx-editor-context'
    this.contextEl = createPromptContext({ path: '~' }, { tone: 'dim', presentation: 'composer' })
    this.contextEl.title = '~'
    this.context.append(this.contextEl)

    this.controls = document.createElement('div')
    this.controls.className = 'nocx-editor-controls'

    // Recovery: hidden in the healthy state; one label in an exception state.
    // The control IS the action — one click, no popover (nocx-atyf.2).
    this.recoveryChip = createButton({
      label: '',
      variant: 'ghost',
      size: 'sm',
      mono: true,
      onClick: () => this._recoveryOnClick?.(),
    })
    this.recoveryChip.dataset.control = 'recovery'
    this.recoveryChip.style.display = 'none'

    this.modelChip = createButton({
      label: '',
      variant: 'ghost',
      size: 'sm',
      truncate: true,
      mono: true,
      onClick: () => {
        if (this.repairModel) this.modelActions?.openSettings()
        else void this.modelPicker.toggle()
      },
    })
    this.modelChip.dataset.control = 'model'
    this.modelChip.dataset.trailingIcon = 'true'
    this.modelChipLabel.className = 'ui-button__label'
    this.modelChip.append(this.modelChipLabel, this.modelChipChevron)
    this.modelChip.style.display = 'none'
    this.modelPicker = new ModelPicker(this.root, this.modelChip)
    this.newChatButton = createButton({
      label: '',
      variant: 'ghost',
      size: 'sm',
      onClick: () => {
        const actions = this.modelActions
        if (actions) void actions.newChat().catch(actions.reportError)
      },
    })
    this.newChatButton.dataset.control = 'new-chat'
    this.newChatButton.style.display = 'none'

    // The grant control: the editor owns the element and its place;
    // GrantController owns everything it says (nocx-5u3oz.13).
    this.grantChip = createButton({
      label: '',
      variant: 'ghost',
      size: 'sm',
      truncate: true,
      mono: true,
      onClick: () => this._onGrantChipClick?.(),
    })
    this.grantChip.dataset.control = 'grant'
    this.grantChip.style.display = 'none'

    this.controls.append(this.recoveryChip, this.modelChip, this.newChatButton, this.grantChip)
    this.chrome.append(this.context, this.controls)

    // The kit card + field (ui/composer-frame.ts, spec §4): the outer inset
    // card and the bordered box the target switch, CM6 and the submit
    // control share. `this.root` stays the thin placement wrapper; the
    // frame owns every appearance declaration for what is inside it. The
    // already-built chrome row is placed inside the card, above the field
    // (composer-frame.ts's file header says why it is a parameter here
    // rather than something the frame builds itself).
    this.frame = createComposerFrame(this.chrome, {
      submit: t('editor.hint.run', 'run'),
      newline: t('editor.hint.newline', 'newline'),
    })
    this.root.appendChild(this.frame.root)
    // The card names the surface placing it from its first paint, so the
    // caller never has to guess whether an absent attribute means `inline`.
    this.frame.setSurface('inline')

    // Focus dims the context (spec §5.3). focusin/focusout on the root rather
    // than CM6's focus tracking: a click on a control keeps the composer
    // "focused", and a move to another pane does not.
    this.root.addEventListener('focusin', this.onFocusIn)
    this.root.addEventListener('focusout', this.onFocusOut)

    // ── CodeMirror 6 surface (ADR-0010) ────────────────────────────────
    // The extension list is a constructor parameter: the editor must not
    // hard-code its language or decoration set (spec §Decision 4). What is
    // hard-coded here is the editor's own identity — line wrapping matches
    // the old pre-wrap textarea, and the surface theme above.
    this.view = new EditorView({
      state: EditorState.create({
        doc: '',
        extensions: [
          EditorView.lineWrapping,
          // THE COMPOSER DRAWS ITS OWN CARET, and the engine draws none.
          //
          // A native caret is painted by the browser, outside the DOM, and
          // WKWebView does not always invalidate the rectangle it painted it
          // in: remove the inline widget the caret was standing next to — the
          // completion ghost, the only one this editor has — and the pixels
          // stay behind. What the owner saw was a second caret that did not
          // blink and did not move, at the position the caret held before the
          // erase, cleared by any repaint of the content and by nothing else
          // (nocx-dvdfx: the bead assumed a second caret-owning surface; the
          // evidence says there is only one caret and one stale painting).
          //
          // drawSelection makes the caret a DOM element CM positions from its
          // own state and hides the native one (`caret-color: transparent`),
          // so there is no browser-painted rectangle to be left behind — the
          // defect is removed rather than repainted over. It also makes the
          // `.cm-cursor` rule in editorTheme live: it was written for this
          // extension and had been vestigial since.
          //
          // The blink rate is passed rather than defaulted because the OTHER
          // half of this cursor blinks from a stylesheet, and the two must
          // agree: block-cursor.ts declares the period once and this hands it
          // to CM6, while editorTheme below hands the same number to the CSS.
          // It also carries the reduced-motion answer, which has to be
          // decided here: the layer's animation is an inline `animation-name`
          // it writes on itself, so no rule in a stylesheet can reach it.
          drawSelection({ cursorBlinkRate: cursorBlinkRate() }),
          // …and the cursor it draws is the terminal's block, not a bar
          // (block-cursor.ts owns the rule and the reason).
          blockCursor(),
          // …which holds still while keys are arriving and blinks only once
          // they stop. Both halves of the cursor read the phase this writes
          // on the editor element, so neither can drift into a rhythm of its
          // own; the constant and the answer for caret-moving keys are in
          // block-cursor.ts.
          caretBlink(),
          // Undo, and it belongs to the editor's own identity rather than to
          // whatever the caller installs: `@codemirror/commands` was a
          // dependency and `history()` was installed nowhere, so Ctrl+Z in
          // the prompt did nothing at all. In a one-line prompt that is a
          // nuisance; in a box that now holds thirty pasted lines it is the
          // difference between a slip and lost work — and it is the
          // precondition for ever transforming a paste, because a change we
          // cannot take back is one we must not make silently.
          history(),
          keymap.of(historyKeymap),
          // The standard editing keymap — the editor's baseline, not the
          // caller's: the vault chip's atomicity is a real behavior ("the
          // caret steps over it as one unit and Backspace removes the whole
          // reference"), and without these bindings the production prompt
          // had NO arrow-key caret movement and NO Backspace at all. Our
          // capture-phase listener still decides Enter/Escape/Tab/Ctrl-C
          // before this keymap ever sees them (tested: 'Enter still submits
          // even when a default-precedence keymap binds it').
          keymap.of(defaultKeymap),
          EditorView.domEventHandlers({
            paste: (event, view) => {
              const text = event.clipboardData?.getData('text/plain')
              if (!text) return false
              const sel = view.state.selection.main
              const atLineStart = sel.from === view.state.doc.lineAt(sel.from).from
              const cleaned = stripPastedIndent(text, atLineStart)
              if (cleaned === text) return false
              event.preventDefault()
              view.dispatch({
                changes: { from: sel.from, to: sel.to, insert: cleaned },
                selection: { anchor: sel.from + cleaned.length },
                userEvent: 'input.paste',
              })
              return true
            },
          }),
          CommandEditor.editorTheme,
          this.onViewUpdate,
          // The active target's layer sits where the shell's used to: the
          // caller's stable extensions (the target indicator) follow it,
          // so a swap never disturbs them.
          this.targetCompartment.of([]),
          ...extensions,
        ],
      }),
      // CM6 mounts into the FRAME's editor slot, not `this.root` directly
      // (spec §4): the field's own border now lives on
      // `.ui-composer-frame__field`, an ancestor of `.cm-editor` that CM6
      // never touches, rather than on a class installed onto `.cm-editor`
      // itself via `editorAttributes` — which used to be needed exactly
      // because CM6 owns `.cm-editor`'s class attribute and rewrites it
      // (via `combineAttrs`) on every update whose facet-derived string
      // changed, in particular the FIRST focus (measured: a class added by
      // hand there was present unfocused and gone the instant the field
      // focused). Moving the bordered element one level up removes the
      // need to fight that rewrite at all — see composer-frame.ts's file
      // header for the fuller account, kept there because the border no
      // longer lives in this file.
      parent: this.frame.editor,
    })
    this.view.contentDOM.classList.add('nocx-editor-input')
    this.view.contentDOM.spellcheck = false
    this.view.contentDOM.setAttribute('autocapitalize', 'off')
    // The terminal-command presentation (spec §1.6): the same `.tok-*`
    // tokens a block's header paints (blocks.ts's own `markShellCommand`
    // call), scoped here to the editor's owning host — `contentDOM` IS
    // `.cm-content`, the ancestor the shell tokenizer already decorates —
    // so a draft's `git checkout -b feat/fonts` reads with the same accent
    // executable / body-text arguments a settled block does, never the
    // generic `.tok-*` rainbow. Applied once, unconditionally: with Ask
    // active there are no `.tok-*` spans inside this host to repaint, so
    // marking it costs nothing and needs no per-target toggle.
    markShellCommand(this.view.contentDOM)

    // The submit control (spec §4): an IconButton calling `submit()` only —
    // it never writes to the session directly, so the existing secret
    // resolution, submission guards, multiline handling and target dispatch
    // in submit()/commit() below are the ONLY path a click can reach.
    this.submitButton = createIconButton({
      ariaLabel: t('editor.runCommand.aria', 'Run command'),
      icon: () => iconElement(ArrowUpIcon),
      size: 'sm',
      onClick: () => this.activateSubmit(),
    })
    this.frame.submit.appendChild(this.submitButton)
    this.repaintSubmit()
    // Establish the correct initial label from `actions` directly, rather
    // than leaving the button's construction-time default ('Run command')
    // to stand until the host's first setTargetExtensions() call. Every
    // current caller happens to call setTargetExtensions immediately after
    // constructing the editor (terminal-content.ts), so this was never
    // visibly wrong in the shipped app — but it made the button's
    // correctness an implicit ordering contract with the caller instead of
    // a fact this class establishes about itself. A host constructed with a
    // non-default active target (or a future caller that defers the first
    // setTargetExtensions) would otherwise show "Run command" while Enter
    // actually asks a question, until the next switch repainted it.
    this.disposeLabels = createRoot((dispose) => {
      createEffect(() => {
        locale()
        this.updateSubmitLabel()
        this.frame.setNewlineHint(t('editor.hint.newline', 'newline'))
      })
      return dispose
    })

    // Key handling: capture on the card, so our decisions run before CM6's
    // own contentDOM handlers no matter what keymap the caller installs
    // (verified empirically: a capture-phase listener on an ancestor
    // preempts the defaultKeymap's Enter binding).
    this.root.addEventListener('keydown', this.onKeydown, true)
  }

  /** What a click on the send control does, decided at the click from the two
   *  facts that define it: a turn being answered, and an empty draft. */
  private activateSubmit(): void {
    if (this.stoppingTurn()) {
      this.actions.stopAnswer?.()
      return
    }
    this.submit()
  }

  /** True while the control IS the Stop: a turn is being answered and there
   *  is no draft to send. With text in the box the person is saying something
   *  to the running turn, and the control stays the send it always was —
   *  steering is the same Enter, not a second button. */
  private stoppingTurn(): boolean {
    return (
      this._answerRunning &&
      this.actions.stopAnswer !== undefined &&
      this.view.state.doc.toString().trim() === ''
    )
  }

  /** The submit control's ONE painter — appearance, enabled state, name and
   *  icon, all from the same two facts.
   *
   *  Enabled only on a non-empty draft, EXCEPT while it is the turn's Stop: a
   *  disabled empty pointer button otherwise changes nothing about the
   *  existing keyboard behaviour for an empty Enter (submit() below still runs
   *  its own empty-doc branch regardless of this button's state; `disabled`
   *  governs pointer activation only). The outlined submit register is kept in
   *  every state — the button does not change its clothes, only what it says
   *  and what it does (the kit's variance, placed not repainted). */
  private repaintSubmit(): void {
    const hasDraft = this.view.state.doc.toString().trim() !== ''
    this.submitButton.dataset.appearance =
      this.frame.root.dataset.surface === 'inline' && !this.stoppingTurn() ? 'primary' : 'submit'
    if (this.stoppingTurn()) {
      this.submitButton.disabled = false
      this.submitButton.dataset.submit = 'stop'
      const label = t('editor.stopAnswer.aria', 'Stop')
      this.submitButton.setAttribute('aria-label', label)
      this.submitButton.title = label
      this.submitButton.replaceChildren(iconElement(SquareIcon))
      return
    }
    delete this.submitButton.dataset.submit
    this.submitButton.disabled = !hasDraft
    // The active target's own word, resolved HERE rather than kept in a field
    // (the catalogue's timing rule: a t() at build time keeps the language the
    // window started in, and this control is repainted for years afterwards).
    const toShell = this.actions.handoffToShell?.() ?? true
    const label = toShell
      ? t('editor.runCommand.aria', 'Run command')
      : t('editor.sendQuestion.aria', 'Send question')
    this.submitButton.setAttribute('aria-label', label)
    this.submitButton.title = label
    this.submitButton.replaceChildren(iconElement(ArrowUpIcon))
  }

  /** Whether a turn is being answered in this pane — the host's word, from
   *  the one writer that already knows (`renderTargetChips`). Idempotent, so
   *  a repaint for an unchanged state costs nothing. */
  setAnswerRunning(running: boolean): void {
    if (this._answerRunning === running) return
    this._answerRunning = running
    this.repaintSubmit()
  }

  /** Put the composer card on the surface placing it and restate the hints
   *  that surface makes true (ALX-3374 / nocx-ti30g). In the drawer
   *  (`summon`) Enter asks, the chord hides the drawer, and Shift+Enter is a
   *  newline — the target flip is impossible there, so the old `run` hint
   *  named an action the surface could not perform. */
  setComposerSurface(surface: 'inline' | 'summon'): void {
    if (this._composerSurface === surface) return
    this._composerSurface = surface
    this.frame.setSurface(surface)
    this.updateSubmitLabel()
  }

  /** The submit control's accessible name follows the active target (spec
   *  §4: "Run command" / "Send question") — read from the SAME
   *  `handoffToShell` authority `commit()` already reads, at the SAME seam
   *  the host already calls on every switch (setTargetExtensions below),
   *  so no second "which target is active" channel is introduced. */
  private updateSubmitLabel(): void {
    // The drawer's hints are its own: Enter asks, the chord puts the drawer
    // away, and there is no target to flip while it is up.
    if (this._composerSurface === 'summon') {
      this.repaintSubmit()
      this.frame.setSubmitHint(t('editor.hint.ask', 'ask'))
      const mod = currentPlatform() === 'darwin' ? '⌘' : 'Ctrl'
      this.frame.setSwitchHint([mod, '↵'], t('editor.hint.hide', 'hide'))
      return
    }
    const toShell = this.actions.handoffToShell?.() ?? true
    // The name and the icon belong to the ONE painter, which knows whether
    // the control is currently a Stop; this method owns only the hints and
    // that one repaint.
    this.repaintSubmit()
    this.frame.setSubmitHint(toShell ? t('editor.hint.run', 'run') : t('editor.hint.ask', 'ask'))
    // The ⌘/Ctrl+Enter chord flips where Enter goes (ADR-0004 §3); the hint
    // names what it does from here. The mark follows the host the person is
    // typing on: ⌘ on macOS, Ctrl elsewhere.
    const mod = currentPlatform() === 'darwin' ? '⌘' : 'Ctrl'
    this.frame.setSwitchHint(
      [mod, '↵'],
      toShell ? t('editor.hint.ask', 'ask') : t('editor.hint.run', 'run'),
    )
  }

  /** Install the extensions of the target Enter currently goes to. Called
   *  by the host on wire-up and on every switch — the editor never reads
   *  the registry itself (it stays passive) and never keeps a mode of its
   *  own: what is installed IS the mode. */
  setTargetExtensions(extensions: Extension[]): void {
    this.view.dispatch({ effects: this.targetCompartment.reconfigure(extensions) })
    this.updateSubmitLabel()
  }

  mount(container: HTMLElement): void {
    container.appendChild(this.root)
  }

  /** Set or clear the recovery action chip. `label` is the action text
   *  the user reads ("Enable command editor", "Retry integration",
   *  "Restore command editor"). Pass null to hide — the healthy state
   *  shows nothing (nocx-atyf.2). */
  setRecoveryAction(label: string | null, onClick: () => void): void {
    this._recoveryOnClick = label === null ? null : onClick
    if (label === null) {
      this.recoveryChip.style.display = 'none'
      this.recoveryChip.textContent = ''
      return
    }
    this.recoveryChip.style.display = ''
    this.recoveryChip.textContent = label
  }

  configureModelPicker(actions: ModelPickerOptions & { newChat: () => Promise<void> }): void {
    this.modelActions = actions
    this.modelPicker.configure(actions)
  }

  setModelChip(state: ModelChipState | null, chatActive = false, busy = false): void {
    this.newChatButton.style.display = state && chatActive ? '' : 'none'
    this.newChatButton.textContent = t('editor.model.newChat', 'New chat')
    this.newChatButton.disabled = busy
    this.modelChip.style.display = state ? '' : 'none'
    if (!state) this.modelPicker.close()
    if (!state) return
    this.repairModel = state.kind === 'action' && !state.canChoose && state.page !== null
    const canChoose = state.kind === 'ready' || state.canChoose === true
    this.modelChip.disabled = busy || (!canChoose && !this.repairModel)
    // The chip is the SWITCH whenever there is something to switch with. An
    // exception that can still be repaired by choosing another model keeps the
    // pair on the chip and carries its sentence in the title/aria, and the
    // person sees the full sentence where it is acted on — the refusal of a
    // question (beforeAsk) and Settings. Letting the message BE the label is
    // what pushed the model switch off the row (ALX-2605).
    const label =
      state.kind === 'ready'
        ? `${state.agentId} · ${state.model}`
        : state.canChoose === true
          ? `${state.agentId ?? ''} · ${state.model ?? t('roles.agentDefault', 'Agent default')}`
          : state.text
    const message = state.kind === 'ready' ? '' : state.text
    this.modelChip.title = message === '' || message === label ? label : `${label} — ${message}`
    this.modelChipLabel.textContent = label
    this.modelChipChevron.style.display = canChoose ? '' : 'none'
    if (canChoose) {
      this.modelChip.setAttribute('aria-haspopup', 'dialog')
    } else {
      this.modelPicker.close()
      this.modelChip.removeAttribute('aria-haspopup')
    }
    this.modelChip.setAttribute(
      'aria-label',
      this.repairModel
        ? t('editor.chip.opensSettings', '{text}. Opens settings.', { text: this.modelChip.title })
        : this.modelChip.title,
    )
    this.modelPicker.setCurrent(state.kind === 'ready' ? (state.modelId ?? '') : null)
  }

  private readonly onFocusIn = (): void => {
    this._focused = true
    this.renderContext()
    // The field's border projection (spec §4) — a typed attribute driven
    // from THIS existing notification, never from CM6's own `cm-focused`
    // class (composer-frame.ts's file header says why).
    this.frame.setFocused(true)
  }

  private readonly onFocusOut = (e: FocusEvent): void => {
    if (e.relatedTarget instanceof Node && this.root.contains(e.relatedTarget)) return
    this._focused = false
    this.renderContext()
    this.frame.setFocused(false)
  }

  /** Update the directory the pending command will run in. */
  setCwd(cwd: string): void {
    this._cwd = cwd.trim() || '~'
    this.renderContext()
  }

  /**
   * Where the pending command would land — the same string the block header
   * shows, routed from the one locationLine derivation rather than computed
   * a second way (two derivations of "which host" are how they start
   * disagreeing). Empty for a local session: no host, and the absence is
   * the information.
   *
   * `name` is the saved connection's own name, when the pane was opened from
   * one (nocx-ouru5.1.2): the line reads "Production · dev@host : ~", the name
   * first because it is what the person chose, the host beside it because it
   * is where Enter goes. It is an argument rather than a second setter so the
   * two halves of one fact cannot be set apart.
   */
  setLocation(location: string, name = ''): void {
    this._location = location
    this._locationName = location === '' ? '' : name
    this.renderContext()
  }

  /** The home and branch nocx-9bpeq.16 feeds in once a source reports one
   *  (spec 2026-09-15 §3's composer seam — scrollback/blocks.ts's
   *  `setBlockWhere` is the block's half of the same seam). Stored so the
   *  cwd/location setters above keep re-rendering through the same facts
   *  without the caller having to repeat them on every cwd change. Nothing
   *  calls this yet; nocx-9bpeq.16 wires the sources in. */
  setWhereFacts(facts: { home?: string; branch?: string }): void {
    this._home = facts.home
    this._branch = facts.branch
    this.renderContext()
  }

  /** The context's one writer: host (strong — it answers "where does Enter
   *  go", spec §5.2) · path · branch, dimmed when the composer is not
   *  focused (spec §6: `tone: 'dim'` unfocused, `'normal'` focused — CM6's
   *  own focus state, not a second mechanism). The host is routed from the
   *  one locationLine derivation; empty for a local session, where its
   *  absence is the information. ADR-0024 §6: no stream sequence promotes
   *  or revokes it. */
  private renderContext(): void {
    const facts: PromptContextFacts = { path: cwdLabel(this._cwd, this._home) }
    if (this._location) {
      if (this._locationName !== '') facts.name = this._locationName
      facts.host = this._location
      facts.hostStrong = true
    }
    if (this._branch) facts.branch = this._branch
    updatePromptContext(this.contextEl, facts, {
      tone: this._focused ? 'normal' : 'dim',
      presentation: 'composer',
    })
    this.frame.setTargetLabel(describeTarget(this._location))
    this.contextEl.title = this._cwd
  }

  // ── keyboard ──────────────────────────────────────────────────────────

  /**
   * Replace the whole document without firing onInputChange (the textarea's
   * `value = ''` fired no input event).
   */
  private clearDoc(): void {
    this._programmatic = true
    try {
      this.view.dispatch({
        changes: { from: 0, to: this.view.state.doc.length },
      })
    } finally {
      this._programmatic = false
    }
    this._lastRowCount = 1
    // The host's floating surfaces (the secret offer, the picker) hold
    // stale findings after a clear; programmatic clears fire no input
    // events, so this is the one seam that tells the host.
    this.actions.onDocCleared?.()
  }

  /** Clear the document through the same seam a submit uses: programmatic,
   *  firing no input events, but announcing the clear (onDocCleared) so
   *  the host's floating surfaces hold no stale findings over the empty
   *  line. The per-target draft swap uses this for a target with no saved
   *  draft (nocx-4ff.7) — the incoming mode's line is genuinely empty. */
  clear(): void {
    this.clearDoc()
  }

  /** The token of the submit whose beforeSubmit verdict is in flight: a
   *  second Enter in that window must not start a second resolve (each would
   *  commit a duplicate ledger record on success), and a verdict that lands
   *  after the SESSION changed must not clear a newer submit's token (review
   *  round 10 — the bind boundary calls resetSubmitInFlight). */
  private _submitToken: object | null = null

  /** The session this editor submits into has changed: whatever verdict is
   *  still in flight belongs to the old one and must not keep the new
   *  session's first Enter out (review round 10, P2). Its own callback will
   *  find its token gone and touch nothing. */
  resetSubmitInFlight(): void {
    this._submitToken = null
  }

  /** Submit the current document, then hide and clear (ADR-0004 §2). Also
   *  the overlay's execution path: RecallOverlay calls this so Enter in the
   *  palette runs the previewed command through exactly the same path a
   *  typed Enter takes. With a beforeSubmit hook registered, the atomic
   *  handoff waits for the verdict — a reference line resolves first, a
   *  veto keeps the draft with the host's report already on screen. */
  submit(): void {
    const doc = this.view.state.doc.toString()
    // An empty prompt is not a command, and this is the only place that can
    // say so before any state moves. CommandLedger.open already owns the rule
    // — it refuses an empty string — but it is downstream of commit(), which
    // clears and hides FIRST (the atomic handoff below). So an empty Enter
    // threw out of onKeydown with the editor already hidden and no input-state
    // transition to show it again: the prompt vanished for the rest of the
    // session. Asking the question here keeps one answer to "is this a
    // command" and keeps it on the side of the handoff that can still decline.
    // Whitespace alone counts as empty for the same reason — it would open a
    // block for a command nobody typed. Only the DECISION trims; what a real
    // command sends is still the document byte-for-byte, so a leading-space
    // line (` ls`, kept out of shell history on purpose) is untouched.
    // Not a command — but still a keystroke. The draft is cleared (it holds
    // only whitespace) and the bare newline goes to the pty, so the shell
    // answers with a fresh prompt exactly as it would in a plain terminal.
    // Neither the ledger nor the attempt path is entered, which is what
    // keeps the editor from being hidden by a handoff that then throws.
    // And the bare newline goes to the pty only when the line was going to
    // the SHELL. With Ask active there is nothing to ask and no reason to
    // poke the shell — an empty Enter in a mode the person chose must not
    // reach a program that is waiting on stdin. The seam is the same one
    // authority the handoff reads (the registry's active target), never a
    // second answer to "where does Enter go".
    if (doc.trim() === '') {
      this.clearDoc()
      this.noteSubmit('empty', doc)
      if (this.actions.handoffToShell?.() ?? true) this.actions.submitEmpty?.()
      return
    }
    const hook = this.actions.beforeSubmit
    if (!hook) {
      this.noteSubmit('command', doc)
      this.commit(doc)
      return
    }
    if (this._submitToken !== null) {
      this.noteSubmit('vetoed', doc)
      return
    }
    let result: SubmitPlan | Promise<SubmitPlan | false | 'held'> | false | 'held'
    try {
      result = hook(doc)
    } catch {
      // Fail-open: a throwing planner keeps the draft; the host reports.
      this.noteSubmit('vetoed', doc)
      return
    }
    if (result === false) {
      this.noteSubmit('vetoed', doc)
      return
    }
    if (result === 'held') {
      // The host has the line and will deliver it when the session can take
      // it. The draft goes with it: an Enter is a command, and a person who
      // presses Enter five times during startup has made five commands, not
      // one draft with four stray newlines swallowed out of it.
      this.clearDoc()
      this.noteSubmit('held', doc)
      return
    }
    if (typeof (result as Promise<SubmitPlan | false>).then === 'function') {
      // The verdict is in flight (a line with references resolves over the
      // wire). A second Enter is swallowed; an edit to the draft drops the
      // stale plan — the user's new text is the draft.
      const token = { bind: this.actions.submitToken?.() ?? null }
      this._submitToken = token
      void Promise.resolve(result as Promise<SubmitPlan | false | 'held'>)
        .then(
          (plan) => {
            if (plan === 'held') {
              // The host took the RESOLVED line for a later delivery. Only the
              // line it took leaves; a person's newer text is their draft.
              if (this.view.state.doc.toString() === doc) this.clearDoc()
              this.noteSubmit('held', doc)
              return
            }
            if (plan !== false && this.view.state.doc.toString() === doc) {
              this.noteSubmit('command', doc)
              this.commit(plan.sendLine, plan)
            } else {
              this.noteSubmit('vetoed', doc)
            }
          },
          () => {
            // Fail-open: the draft stays, and nothing went out.
            this.noteSubmit('vetoed', doc)
          },
        )
        .catch(() => {
          // Fail-open: the draft stays.
        })
        .finally(() => {
          // ONLY THIS SUBMISSION'S TOKEN: a verdict that outlived its session
          // must not unblock (or re-block) the replacement's first Enter.
          if (this._submitToken === token) this._submitToken = null
        })
      return
    }
    // A SYNCHRONOUS verdict (a plain line — no references, no wire call):
    // the atomic handoff runs NOW, with no microtask gap. A gap would let a
    // fast-typed key change the draft and drop the commit under the stale-
    // plan guard, and it would break the sync-after-Enter observers.
    const plan = result as SubmitPlan
    this.noteSubmit('command', doc)
    this.commit(plan.sendLine, plan)
  }

  /** Say which way ONE Enter went, and how long the line was — never the line
   *  (nocx-atpw5.1.36).
   *
   *  WHY IT EXISTS. A `clear` that never reached the shell and a `clear` the
   *  shell refused to run look identical from every other surface: the block
   *  before it stays on screen and nothing else happens. The failure context
   *  this suite prints carries the console, so this one line is what tells the
   *  next red run whether the Enter met an empty document (`empty`), was
   *  declined before any state moved (`vetoed`), was taken by the host for a
   *  later delivery (`held`), or produced a command that
   *  then went missing further down (`command`). The count is the whole of
   *  what is knowable here and the whole of what may be written down: what a
   *  person typed is theirs, and AGENTS.md keeps it out of logs. */
  private noteSubmit(path: 'command' | 'empty' | 'vetoed' | 'held', doc: string): void {
    log.info('nocx: submit', { path, chars: doc.length })
  }

  /** The atomic handoff (ADR-0004 §2, as ADR-tqjt5rkk amends its step 1):
   *  release the keyboard BEFORE sending, so the committed command is painted
   *  once by the shell, not echoed twice, and no keystroke lands in a draft
   *  that is already on its way to the pty.
   *  `plan` is present only after a beforeSubmit planner succeeded:
   *  the resolved sendLine goes to the PTY, the reference-intact recordLine
   *  to the ledger.
   *
   *  What the step does NOT do any more is take the box off the screen: the
   *  hand-off gives up ownership here, and what is SHOWN waits for the submit
   *  grace the host runs (ADR-tqjt5rkk), so a command that comes back inside
   *  it never flickers the composer. A commit whose destination is not the
   *  shell (the agent target — routesToShell false, read through the
   *  handoffToShell seam) is not a hand-off at all: nothing is released and
   *  the question stays in the editor for the next one (nocx-wmy4). The clear
   *  is unconditional: a submitted question, like a submitted command, leaves
   *  the editor empty. */
  private commit(sendLine: string, plan?: SubmitPlan): void {
    // The plan is present only after a beforeSubmit planner succeeded; the
    // plain path keeps the exact one-argument call (no resolution happened,
    // so there is nothing to resolve for the ledger either).
    const submit = (): void => {
      if (plan) this.actions.submit(sendLine, plan)
      else this.actions.submit(sendLine)
    }
    if (this.actions.handoffToShell?.() ?? true) {
      // ONE TRANSITION, ONE SETTLE. Emptying the draft and opening the running
      // block both move the scrollback, they all run in this task with no
      // paint between them, so to a person they are a single movement. Each
      // used to be animated separately, and the block's own glide then
      // cancelled the composer's mid-flight — which is what the jitter was.
      // The box's own departure is no longer part of this transition: it
      // happens at the grace's deadline, or not at all, and the host settles
      // it there (ADR-tqjt5rkk). Absent a host that can settle, the mutations
      // simply happen.
      //
      // The handoff is still atomic where it matters: releaseInput() runs
      // before submit(), so the grid is writable and no keystroke can reach
      // the draft before a byte can flow (nocx-u7uh.23).
      const settle = this.actions.settleAround ?? ((m: () => void) => m())
      settle(() => {
        this.clearDoc()
        this.releaseInput()
        submit()
      })
      return
    }
    // Nothing is handed off — the question stays in the editor and its box
    // never leaves the layout, so there is no displacement to play back.
    this.clearDoc()
    submit()
  }

  private onKeydown = (e: KeyboardEvent): void => {
    // What this handler was actually given, before any early return below
    // (nocx-1ebrs.32): a key consumed further down reads as "does nothing" from
    // outside, and this line is what says whether the composer ever saw it.
    logKeydown('composer', e)
    if (e.key === 'Escape' && e.defaultPrevented) return
    // IME in progress: the composition owns the key stream, and CM6 handles
    // composition itself. Interpreting a composing Enter as submit or a
    // composing Ctrl-C as interrupt would destroy the composition (spec
    // W1 check 3). keyCode 229 is the legacy WebKit composition sentinel.
    // The key is CONSUMED, not merely ignored: with the standard editing
    // keymap installed, an unguarded composing Enter would reach CM6's
    // insertNewline and corrupt the draft mid-composition.
    if (e.isComposing || e.keyCode === 229) {
      e.preventDefault()
      e.stopPropagation()
      return
    }

    // The keyboard arbiter (recall overlay) gets first refusal: while it is
    // open, Up/Down/Enter/Escape and the open shortcut belong to it, and
    // nothing the editor handles — submit, clear, interrupt — may fire.
    if (this.keyArbiter?.(e)) return

    // A key typed into a nested form control (the vault offer's name field
    // and buttons) belongs to that control, not to the prompt surface: the
    // editor must never interpret Enter inside the name field as submit, or
    // Escape as clearing the draft under it.
    const target = e.target as HTMLElement | null
    if (target && target.closest('input, textarea, select, button')) return

    // '@' at a WORD START opens the reference picker (the owner's trigger):
    // after whitespace or at line start. An '@' inside a word — user@host,
    // git@github.com, an email — is ordinary text and never fires. The word
    // start is the same rule the ghost text uses (ghostTail's prevChar check
    // in suggest/controller.ts): prevChar '' (line start) or whitespace.
    // The '@' itself is NOT consumed — it lands in the document, and the
    // picker replaces it with the chosen reference; dismissing leaves the
    // literal '@' the user typed.
    if (e.key === '@' && !e.ctrlKey && !e.metaKey && !e.altKey) {
      const head = this.view.state.selection.main.head
      const prevChar = head > 0 ? this.view.state.doc.sliceString(head - 1, head) : ''
      if (prevChar === '' || /\s/.test(prevChar)) {
        this.actions.onSecretPicker?.(head)
      }
    }

    // The save chord (⌘S / Ctrl-S — the same dual-modifier rule recall's
    // Ctrl/Cmd+R uses): the host's save seam. Handled BEFORE Enter/Escape,
    // and consumed even when nothing is saveable — the browser's Save Page
    // must never fire from inside the prompt.
    if ((e.key === 's' || e.key === 'S') && !e.altKey && (e.metaKey || e.ctrlKey)) {
      e.preventDefault()
      e.stopPropagation()
      this.actions.onSave?.(e.shiftKey)
      return
    }

    // Up is caret movement first (design §8.10 v6): recall opens only when
    // there is no further upward movement — caret on the first line or an
    // empty draft. Otherwise the key falls through to CM6's caret handling.
    //
    // And only from a SINGLE-LINE draft. Recall previews the selected command
    // over the draft, so on a multi-line draft one stray Up puts somebody
    // else's command where twenty pasted lines were. Esc restores it and Tab
    // is not destructive, but the next keystroke need not be either of those:
    // Enter runs the recalled command, and an edit keeps it as the new draft.
    // The risk is not symmetric — losing `git ` costs a retype, losing a
    // pasted curl costs the paste — and neither is the gesture: `git ` + Up
    // is how every shell works and must keep working, while a multi-line
    // draft is a block being edited, where Up plainly means "up". The
    // explicit shortcut still opens recall from anywhere.
    if (e.key === 'ArrowUp' && !e.shiftKey && !e.ctrlKey && !e.metaKey && !e.altKey) {
      if (this.caretAtTop() && this.view.state.doc.lines <= 1) {
        e.preventDefault()
        e.stopPropagation()
        this.actions.onUpAtTop?.()
      }
      return
    }

    // ⌘/Ctrl+Enter is NOT handled here (nocx-a7mw7.6). The target chord
    // has one owner, a capture listener at the document root, because the
    // gesture must mean the same thing from the composer, from the grid and
    // from a scrollback selection that has released the focus — and a
    // listener on this root can only ever see the first of those. It runs
    // before this one, so the chord never reaches CM6's Mod-Enter binding.

    // Standard editor keys.
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault()
      e.stopPropagation()
      this.submit()
      return
    }
    // Tab opens the completion dropdown (design §8.7's decided option 1: our
    // dropdown only; with no candidates it sends nothing — never a raw `\t`,
    // which would complete the shell's empty buffer, since ADR-0004 hands
    // the line over atomically at submit). The key stays SWALLOWED so it can
    // never move the focus out of the prompt (measured 2026-08-02:
    // document.activeElement went from cm-content to nothing). While the
    // dropdown is open, the completion arbiter consumes Tab to cycle the
    // selection (and Shift+Tab to go back), so this branch only fires when
    // the dropdown is closed.
    if (e.key === 'Tab' && !e.ctrlKey && !e.metaKey && !e.altKey && !e.shiftKey) {
      e.preventDefault()
      e.stopPropagation()
      this.actions.onTab?.()
      return
    }
    // Shift+Tab with the dropdown closed: Tab opens; Shift+Tab goes BACK,
    // which only means something once the dropdown is up. Closed, it is
    // swallowed all the same — never the browser's focus-move, which would
    // silently strand the next keystroke (the 2026-08-02 measurement above).
    if (e.key === 'Tab' && !e.ctrlKey && !e.metaKey && !e.altKey) {
      e.preventDefault()
      e.stopPropagation()
      return
    }
    // Escape clears the draft without interrupting the shell (Ctrl-C) —
    // unless the host claims the key first (onEscape).
    if (e.key === 'Escape') {
      e.preventDefault()
      e.stopPropagation()
      if (this.actions.onEscape?.()) return
      this.escapeClear()
      return
    }
    // Ctrl-C cancels the composed line like a shell prompt. A real selection is
    // left alone so Ctrl-C still copies; with nothing selected, interrupt.
    if (e.ctrlKey && !e.metaKey && !e.altKey && (e.key === 'c' || e.key === 'C')) {
      const sel = this.view.state.selection.main
      if (sel.from !== sel.to) return
      e.preventDefault()
      e.stopPropagation()
      if (this.actions.cancel()) this.clearDoc()
    }
  }

  /** True when the caret is on the first line (or the doc is empty): Up has
   *  no further upward movement, so recall may open (design §8.10 v6). */
  private caretAtTop(): boolean {
    const head = this.view.state.selection.main.head
    return this.view.state.doc.lineAt(head).number <= 1
  }

  /**
   * The Escape tail shared by the editor's own keydown and the host's
   * document rescue: the clear. The keyboard arbiter
   * is NOT consulted here — the internal path already consulted it for the
   * whole key, and the external path consults it before calling, so an open
   * recall overlay dismisses itself (restoring its captured draft) instead
   * of having the draft cleared under it.
   */
  private escapeClear(): void {
    this.clearDoc()
  }

  /**
   * Route an Escape that reached the HOST's document listener, not this
   * editor's own keydown: the editor is on screen but a click elsewhere
   * moved the focus out of its surface, so the key never traversed `root`
   * and onKeydown never saw it. The decision order mirrors the internal
   * one — the keyboard arbiter gets first refusal, then the clear — and
   * focus returns so the next keystroke lands in the
   * prompt, exactly as the typing rescue promises. Returns true when the
   * key was consumed (the caller preventDefaults).
   */
  handleExternalEscape(e: KeyboardEvent): boolean {
    if (e.isComposing || e.keyCode === 229) return false
    if (this.keyArbiter?.(e)) return true
    // The same order the internal path takes: the host's claim, then the
    // clear. A summoned editor dismissed from out here leaves nothing to
    // focus, so the focus call belongs after the claim, not before it.
    if (this.actions.onEscape?.()) return true
    this.escapeClear()
    this.view.focus()
    return true
  }

  // ── visibility ────────────────────────────────────────────────────────

  /**
   * Show the input-owning composer.
   *
   * The composer rejoins the layout and takes its flex slot back, which moves
   * the scrollback by its own height — so the caller settles around this (see
   * `_syncLifecycleOwnership`), and holds the bottom while it does.
   *
   * The return's INK is a transition, not a pop (nocx-1ebrs.40): the box
   * re-enters the layout at its full height in one step — the fit numbers the
   * grid and the pty are sized from move here or nowhere — and its ink fades
   * in over SETTLE_MS from nothing, so a quick command's prompt is never
   * seen to vanish: the departure it missed is on the ghost, and this return
   * cancels that ghost rather than painting over it. Ownership is not
   * deferred by this: `_inputActive` is true immediately. A lifecycle reveal
   * may leave focus with another control that still owns the keyboard.
   */
  show(options?: { readonly focus?: boolean }): void {
    this._inputActive = true
    // A departure still on screen is a ghost, not the box: the box's own
    // timeline is main's exact one — display:none landed in the same frame
    // as the blur — so a return is always a return from display:none. The
    // ghost goes first: its half-faded ink over a returning box would read
    // as a second flicker.
    this._cancelGhost()
    const wasHidden = this.root.style.display === 'none'
    this.root.style.display = ''
    this.root.removeAttribute('inert')

    // CLEARED, not set to 'visible'. An inactive pane is hidden with
    // `visibility: hidden` on purpose (base.css) so its renderer keeps measuring
    // a real size — and `visibility`, unlike `display`, is overridable by a
    // descendant. An inline `visible` here therefore re-painted the editor of a
    // tab the user had switched away from, on top of the active tab's editor at
    // the very same coordinates: you typed into the one below and watched the
    // empty one above. Clearing the property lets the pane decide, which is
    // where that decision belongs.
    this.root.style.visibility = ''
    // A view that was display:none can cache zero or stale geometry; ask CM6
    // to re-measure before it is painted and focused (spec W1 check 5).
    this.view.requestMeasure()
    if (wasHidden) this._fadeBackIn()
    if (options?.focus !== false) this.view.focus()
  }

  /** Fade the box's ink back to full over SETTLE_MS. Opacity only: the box's
   *  LAYOUT height never animates, so no fit number the grid or the pty are
   *  sized from moves mid-transition (CI run 39563565073). */
  private _fadeBackIn(): void {
    if (!motionAllowed(this.root)) return
    const anim = this.root.animate([{ opacity: '0' }, { opacity: '1' }], {
      duration: SETTLE_MS,
      easing: SETTLE_EASING,
    })
    this._returnAnim = anim
    void anim.finished.then(
      () => {
        if (this._returnAnim !== anim) return
        this._returnAnim = null
      },
      () => {
        /* cancelled — hide() owns the element now */
      },
    )
  }

  private _cancelReturnAnim(): void {
    this._returnAnim?.cancel()
    this._returnAnim = null
  }

  /** The departure's ghost (nocx-1ebrs.40): the box's frozen copy, fixed at
   *  the rectangle the box occupied, fading while the box itself is already
   *  display:none.
   *
   *  Why a copy, and why the copy: the box's own timeline has to stay main's
   *  exact one — display:none in the same frame as the blur — because every
   *  consumer that waits for the composer to be VISIBLE (the e2e helpers
   *  included) has to wait for a box that owns input. The first cut kept the
   *  real box on screen for the fade (fixed, inert, blurred), and a submit
   *  typed into that dying window fell through to the pty: the command ran
   *  and no block was ever recorded (nocxify-journey, run 39592338852). The
   *  ghost owns paint only — `inert`, `pointer-events: none`, `aria-hidden`
   *  — and is gone when its fade ends, cancelled or not. */
  private _fadeAway(): void {
    // The reached ink is read BEFORE the return is cancelled: cancelling
    // reverts the animation's effect, and the value it hands the ghost must
    // be the one the person is looking at.
    const reachedInk = getComputedStyle(this.root).opacity
    this._cancelReturnAnim()
    if (!motionAllowed(this.root)) return
    const rect = this.root.getBoundingClientRect()
    if (rect.width < 1 || rect.height < 1) return
    const ghost = this.root.cloneNode(true) as HTMLElement
    // The composer's identity stays unique to the box: e2e/harness.ts promises
    // that a bare `.nocx-editor` / `.nocx-editor-input` locator answers ONE
    // element per tab, and Playwright's strict mode reads two as a product bug
    // (run 39602953353: both identity classes rode the clone, and the first
    // strict poll after Enter failed on all four e2e shards). The ink classes
    // — cm-editor, cm-content, the chrome rows, the tokens — stay, because
    // they are the ink; only the two names the suite locates the composer by
    // do not ride the clone. `nocx-editor-ghost` is the completion tail's own
    // span, so the departure is named after what it is. composer.css mirrors
    // the ink onto those names.
    ghost.classList.replace('nocx-editor', 'nocx-editor-departure')
    ghost
      .querySelector('.nocx-editor-input')
      ?.classList.replace('nocx-editor-input', 'nocx-editor-departure-input')
    ghost.setAttribute('inert', '')
    ghost.setAttribute('aria-hidden', 'true')
    ghost.setAttribute('data-nocx-motion-ghost', '')
    ghost.style.position = 'fixed'
    ghost.style.left = `${rect.left}px`
    ghost.style.top = `${rect.top}px`
    ghost.style.width = `${rect.width}px`
    ghost.style.height = `${rect.height}px`
    ghost.style.margin = '0'
    ghost.style.pointerEvents = 'none'
    // The ink it starts from is the ink the person is looking at — a return
    // mid-flight hands over the opacity it had reached.
    const from = reachedInk
    // BODY, not the pane: a ghost inside the pane would answer the suite's
    // `.pane.active .nocx-editor-input` locators twice for 140ms and trip
    // Playwright's strict mode on every submit. At body level no pane-scoped
    // locator can see it, and the departure's own class name (below) keeps
    // the document-wide composer locators single-answer too. The cost is the
    // overlay placement's sibling selector (`.nocx-summon-stack > …`) during
    // a summon's own hide — the ghost then wears the base chrome for its
    // 140ms.
    this.root.ownerDocument.body.appendChild(ghost)
    const anim = ghost.animate([{ opacity: from || '1' }, { opacity: '0' }], {
      duration: SETTLE_MS,
      easing: SETTLE_EASING,
    })
    this._ghost = ghost
    this._ghostAnim = anim
    void anim.finished.then(
      () => this._removeGhost(ghost),
      () => this._removeGhost(ghost),
    )
  }

  private _removeGhost(ghost: HTMLElement): void {
    if (this._ghost === ghost) {
      this._ghost = null
      this._ghostAnim = null
    }
    ghost.remove()
  }

  private _cancelGhost(): void {
    if (this._ghostAnim !== null) {
      // The cancel settles `finished` in rejection, whose handler removes
      // the element; nothing else to clear here.
      this._ghostAnim.cancel()
    }
  }

  /** The caret's x, in px relative to the editor root — the anchor for a
   *  floating surface that opens at the caret (the secret picker). Null when
   *  the view has no coordinates yet. */
  caretAnchorLeft(): number | null {
    const head = this.view.state.selection.main.head
    const coords = this.view.coordsAtPos(head)
    if (!coords) return null
    return coords.left - this.root.getBoundingClientRect().left
  }

  /** Focus the editor if it is visible. Safe to call when hidden. */
  focus(): void {
    if (this.isVisible) this.view.focus()
  }

  /** The current document text. */
  getDoc(): string {
    return this.view.state.doc.toString()
  }

  /** The current selection. */
  getSelection(): { from: number; to: number } {
    const sel = this.view.state.selection.main
    return { from: sel.from, to: sel.to }
  }

  /** Replace the whole document programmatically (fires no input events),
   *  placing the caret at `from` (default: the end of the text). The recall
   *  overlay uses this to preview a history row and to restore the draft. */
  replaceDoc(text: string, from?: number, to?: number): void {
    this._programmatic = true
    try {
      const anchor = from ?? text.length
      this.view.dispatch({
        changes: { from: 0, to: this.view.state.doc.length, insert: text },
        selection: { anchor, head: to ?? anchor },
      })
    } finally {
      this._programmatic = false
    }
  }

  /** The editor's vertical scroll offset — for exact draft restoration. */
  getScrollTop(): number {
    return this.view.scrollDOM.scrollTop
  }

  setScrollTop(top: number): void {
    this.view.scrollDOM.scrollTop = top
  }

  /**
   * Replace a document span programmatically — the completion controller
   * applies a candidate over its replacement range through this seam, and
   * the vault controller replaces a credential literal with its reference
   * (design §8.9: insertText is what is inserted; displayText is never).
   * Fires no input events, so onInputChange does not re-trigger (a
   * programmatic edit is exactly what the `_programmatic` flag exists
   * for). The caret lands after the inserted text.
   */
  applyReplacement(from: number, to: number, text: string): void {
    this._programmatic = true
    try {
      this.view.dispatch({
        changes: { from, to, insert: text },
        selection: { anchor: from + text.length },
      })
    } finally {
      this._programmatic = false
    }
  }
  /**
   * Insert text at the caret, replacing any selection, then focus.
   * Used by right-click/middle-click paste while the editor owns input: at the
   * prompt the terminal is read-only (setReadOnly), so a paste must land in the
   * composed command, not the (disabled) grid.
   */
  insertText(text: string): void {
    const sel = this.view.state.selection.main
    this._programmatic = true
    try {
      this.view.dispatch({
        changes: { from: sel.from, to: sel.to, insert: text },
        selection: { anchor: sel.from + text.length },
      })
    } finally {
      this._programmatic = false
    }
    this.view.focus()
  }

  /** Paint or clear the quiet composition-time candidate mark. The
   *  controller owns WHEN a candidate exists; this is the editor's half of
   *  the StateField the host's extension installed. */
  setCandidateDecoration(span: { from: number; to: number } | null): void {
    this.view.dispatch({ effects: setSecretCandidate.of(span) })
  }

  /** Replace the unresolved-redaction spans (recalled masked text). The
   *  spans map through the user's subsequent edits; the host refuses to
   *  submit while any remain. */
  setUnresolvedSpans(spans: ReadonlyArray<UnresolvedSpan>): void {
    this.view.dispatch({ effects: setUnresolvedSpans.of(spans) })
  }

  /** The first unresolved span still in the document, or null — the one
   *  Enter opens resolution on. Reads the field the host installed;
   *  undefined (not installed) reads as none. */
  firstUnresolvedSpan(): UnresolvedSpan | null {
    const spans = this.view.state.field(unresolvedRedactionField, false) ?? []
    return firstUnresolved(spans)
  }

  /** True while the document still carries any unresolved span. */
  hasUnresolvedSpans(): boolean {
    const spans = this.view.state.field(unresolvedRedactionField, false) ?? []
    return spans.some((s) => s.to > s.from)
  }
  /**
   * Give the keyboard up and keep the box on screen (ADR-tqjt5rkk).
   *
   * ADR-0004 §2 step 1 hid the DOM editor before sending anything, and what
   * the hand-off needs from that step is OWNERSHIP: once the line is out, no
   * keystroke may reach the draft and no character of it may be painted twice.
   * So the box stops being an input surface here — blurred, `inert`, and no
   * longer `isVisible`, which is the one meaning that word has ever carried —
   * while its paint waits for the submit grace the host runs. `inert` is the
   * containment: a click during the wait cannot put the caret back into a
   * draft that is already on its way to the pty (nocx-j9v81).
   */
  private releaseInput(): void {
    this._inputActive = false
    this.view.contentDOM.blur()
    this.root.setAttribute('inert', '')
  }

  /**
   * Remove the composer from presentation entirely — its box with it.
   *
   * The one way the composer leaves, and it leaves whole. It used to have a
   * second, `suspend()`, which kept the flex slot while hiding the chrome, so
   * that releasing 77px could not move a scrollback that hangs from the
   * scroller's bottom edge. That was traded away: the settle glide plays the
   * displacement back instead, and the reserved box was costing an inline TUI
   * on the normal buffer four rows of pane while `htop` on the alternate
   * buffer got all of them (nocx-g6hnk, reversing part of nocx-i4h04).
   *
   * The caller that changes layout owns the settle. After a submit that
   * caller is the host's submit grace (ADR-tqjt5rkk): the box leaves at its
   * deadline, inside the host's own settle, and only when the shell was not
   * back at its prompt inside the grace.
   */
  hide(): void {
    this.modelPicker.close()
    this._inputActive = false
    this.view.contentDOM.blur()
    this.root.removeAttribute('inert')
    if (this.root.style.display === 'none') return
    // The departure's ink goes to the ghost FIRST — it has to read the box's
    // rectangle while the box still has one — and the box leaves in the SAME
    // frame as the blur, exactly as main's hide() always did. The layout
    // change is the caller's settle to glide (see `commit`); the ghost is
    // paint the layout never sees.
    this._fadeAway()
    this.root.style.display = 'none'
  }

  /** Whether the box OWNS THE KEYBOARD, which is not the same question as
   *  whether it is on screen: a submit gives the keyboard up at once and the
   *  box may stay drawn for the submit grace (ADR-tqjt5rkk), so a drawn box
   *  that has already handed the keys over answers false here. Every routing
   *  decision that asks "does the composer get this key" reads this, and must
   *  go on doing so — asking `display` instead is what would type the next
   *  command into a program that is already listening. */
  get isVisible(): boolean {
    return (
      this._inputActive &&
      this.root.style.display !== 'none' &&
      this.root.style.visibility !== 'hidden'
    )
  }

  /** Whether the editor's root element contains `el`. Used to scope the
   *  focus-bounce so clicks on the editor surface / composer context
   *  are not swallowed. CM6's contentDOM lives inside root, so the contract
   *  the focus-bounce tests against holds unchanged. */
  rootContains(el: Node | null): boolean {
    return this.root.contains(el)
  }

  /** Install the host's grant-popover opener once. */
  onGrantChipClick(handler: () => void): void {
    this._onGrantChipClick = handler
  }

  dispose(): void {
    this.modelPicker.destroy()
    // The arbiter outlives the overlay it points at otherwise; a closed tab
    // must not keep consuming keys through a dead closure.
    this.keyArbiter = null
    this._cancelReturnAnim()
    if (this._ghost !== null) this._removeGhost(this._ghost)
    this._onGrantChipClick = null
    this.disposeLabels?.()
    this.root.removeEventListener('keydown', this.onKeydown, true)
    this.root.removeEventListener('focusin', this.onFocusIn)
    this.root.removeEventListener('focusout', this.onFocusOut)
    this.view.destroy()
    this.root.remove()
  }
}
