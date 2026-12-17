/**
 * Quick-connect picker — ONE surface with two presentations (nocx-4t37).
 *
 * The model is Raycast, not VS Code: one field, MIXED results, every row
 * carrying its TYPE on the right (Command / Host / Setting) and its context
 * as a subtitle. Nobody has to remember a prefix to reach anything.
 *
 * Two entry points, two presentations of the same dialog:
 *
 * - The tab-strip caret opens the PLAIN SERVER LIST (`variant: 'hosts'`):
 *   saved profiles, live aliases, the ad-hoc connect fallback — no commands,
 *   no type badges. One job, and its speed comes from that.
 * - Ctrl/Cmd+Shift+P opens the PALETTE (`variant: 'palette'`): commands and
 *   hosts mixed, each row typed on the right.
 *
 * ## Drill-in
 *
 * A command that needs a target DRILLS IN inside the same surface:
 * activating it replaces the list with the first step's choices, the chosen
 * steps accumulate as breadcrumbs in the field, and Backspace or Escape
 * walks back one step at a time. A command declares its `steps` and gets the
 * picker for free — the second command that needs a target must not
 * hand-roll its own second step.
 *
 * ## Degraded sources are typed facts
 *
 * An unavailable `ssh -G` resolver renders as a row naming the condition,
 * never as an empty list; a drill step that cannot produce choices says why.
 * A degraded source and an empty source are different facts.
 *
 * ## Provider interface
 *
 * Every source of items implements QuickConnectProvider. SSH profiles, live
 * aliases and the local shell are the first implementations; the local shell
 * is a provider so the interface is the same for all sources. Each item
 * declares its own `kind` — the palette's type vocabulary.
 *
 * ## Lifecycle
 *
 * QuickConnectController owns the Solid root. mount() must be called before
 * show(). destroy() tears down the root. show() opens the server list
 * (caret); showPalette() opens the palette (chord).
 *
 * ## Keyboard
 *
 * - Typing filters the list.
 * - Up/Down move selection.
 * - Enter activates.
 * - Escape closes via the overlay stack (Dialog's built-in handler); while a
 *   drill is in progress Escape walks back one step instead.
 * - Backspace on an empty filter walks a drill back one step.
 * - Filter input is focused on open.
 */
import {
  For,
  Show,
  createSignal,
  createMemo,
  createEffect,
  on,
  untrack,
  type Component,
  type JSX,
  type Setter,
} from 'solid-js'
import { render } from 'solid-js/web'
import { parseQuickConnect, type ProfileClient } from './profiles'
import type { Pane } from './panes'
import { Caption } from './ui/caption'
import { Badge } from './ui/badge'
import { Dialog } from './ui/dialog'
import { IconButton } from './ui/icon-button'
import { SearchField } from './ui/search-field'
import { VAULT_OFFER_SETUP, VAULT_OFFER_UNSEAL, addSecretLabel } from './ui/secret-picker'
import { aliasRows, profileRows, type AliasSnapshot } from './quick-connect-assembly'
import { t } from './i18n/locale-model'
import { remoteReconnectBusyMessage } from './remote-reconnect'

// ═══════════════════════════════════════════════════════════════════════════
// Public interfaces
// ═══════════════════════════════════════════════════════════════════════════

/** The palette's type vocabulary — rendered as the badge on the right of
 *  each row in palette mode (nocx-4t37). */
export type QuickConnectItemKind = 'command' | 'host' | 'setting' | 'secret' | 'snippet'

/** The palette's type vocabulary — rendered as the badge on the right of
 *  each row in palette mode (nocx-4t37). Display-only, so the words are
 *  looked up at the render site and a locale switch re-renders them. */
function kindLabel(kind: QuickConnectItemKind): string {
  switch (kind) {
    case 'command':
      return t('quickConnect.kind.command', 'Command')
    case 'host':
      return t('quickConnect.kind.host', 'Host')
    case 'setting':
      return t('quickConnect.kind.setting', 'Setting')
    case 'secret':
      return t('quickConnect.kind.secret', 'Secret')
    case 'snippet':
      return t('quickConnect.kind.snippet', 'Snippet')
  }
}

export interface QuickConnectItem {
  /** Stable identity — used as key in lists. */
  readonly id: string
  /** Primary label, e.g. "user@host" or the command name. */
  readonly label: string
  /** Additional context — the row's subtitle (profile name, what the
   *  command does). */
  readonly detail?: string
  /** When true, this entry comes from a system source (e.g. ~/.ssh/config),
   *  not from a user-saved connection. It reads at the same height and size as
   *  a saved row — the section heading and the source badge are what say where
   *  it came from — so this flag now decides the badge and the
   *  `quick-connect__item--system` observable, not a smaller row. */
  readonly system?: boolean
  /** Badge text for a row whose source is not ours — an `~/.ssh/config`
   *  alias, the ad-hoc entry. A kit `Badge` at the row's trailing edge, so it
   *  never reads louder than the row it belongs to. */
  readonly badge?: string
  /** The row's trailing column: HOW this destination signs in, from the one
   *  description of it (`profiles.describeHostAuth`, ALX-3576). Text, not a
   *  badge, so the column reads evenly down a list of saved connections
   *  (ALX-3577 §2). Never derived here — a second branch over
   *  `keySecret`/`passwordSecret`/`keyPath`/`auth` would be a second owner
   *  (AD-8). */
  readonly method?: string
  /** The row's type, shown as a badge on the right in palette mode. */
  readonly kind: QuickConnectItemKind
  /** When true, this row may appear in the caret's plain server list even
   *  though it is not a host. Opt-in per item, never per kind: admitting
   *  every command would put "Forward a port" in front of the caret, and
   *  forwarding a port is a different job from connecting to a machine.
   *  Only "New connection" sets it — creating a connection is still about
   *  connecting, one you have not saved yet (nocx-d4us). */
  readonly allowInHosts?: boolean
  /** When present, activating this command drills into its steps inside the
   *  same surface instead of running (nocx-4t37). */
  readonly drill?: DrillCommand
  /** A second thing this row can do, shown as an icon at its trailing edge.
   *  OPTIONAL and rare: a row's meaning is its `run`, and an action beside it
   *  is for a genuine SECOND destination rather than for a remedy after a
   *  refusal — snippets offer "copy this instead of inserting it", which a
   *  person wants before anything has gone wrong (nocx-8rtr.2).
   *
   *  It is a mouse affordance: the row is a listbox option, and a focusable
   *  control inside one breaks the roving the field owns, so the button is
   *  taken out of the tab order. A keyboard route is nocx-2jbxg, deliberately
   *  not invented here — a chord on this surface is inherited by the server
   *  list, the command palette and the secret picker at once. */
  readonly action?: {
    /** A THUNK, not an element: a provider builds its rows wherever it likes,
     *  including a test with no DOM, and an eagerly-built icon would need one
     *  there. It is called during render, where there is always a document. */
    readonly icon: () => JSX.Element
    /** Required: an icon-only control with no accessible name is a defect. */
    readonly ariaLabel: string
    readonly run: () => void
  }
  /** Invoked when the item is activated (click or Enter). */
  readonly run: () => void
}

export interface QuickConnectProvider {
  readonly id: string
  /** The section this provider's rows sit under. Rendered by the picker as a
   *  kit `Caption` — which upper-cases — so a label that is a literal path
   *  says so with `labelIsPath` and is drawn as the path it is. */
  readonly label: string
  /** The label is a literal path (`~/.ssh/config`), not a caption: drawn in
   *  the mono register and in its own case, because `CAPTION` would turn
   *  `~/.ssh/config` into `~/.SSH/CONFIG`. */
  readonly labelIsPath?: boolean
  /**
   * The kinds this provider can produce — declared, so a variant that shows
   * none of them is never CONSULTED (nocx-8rtr, owner review).
   *
   * Applicability has to be part of the contract, exactly as it is for the
   * completion providers: getItems is an RPC for most of these, and the
   * vault's is one that can raise the unlock prompt. Without this gate,
   * opening the snippet list — or the plain server list — asked the vault
   * for its inventory, which is a question nobody at that surface asked.
   */
  readonly kinds: readonly QuickConnectItemKind[]
  /** Return the current list of items. Called on every open, and only when
   *  the open variant shows one of `kinds`. */
  getItems(): QuickConnectItem[] | Promise<QuickConnectItem[]>
  /**
   * Optional query-dependent items. Consulted only when nothing from getItems
   * matched the filter — the free-form "connect to the typed host" fallback.
   * Runs on every keystroke, so it must stay synchronous.
   */
  getQueryItems?(query: string): QuickConnectItem[]
  /**
   * Optional rows that always sit LAST, whether or not anything matched — the
   * "the one you want is not here" offer, which is precisely the answer to an
   * empty list and must therefore survive one. Distinct from getQueryItems,
   * which is a fallback: a fallback that only appears when nothing matched
   * cannot offer to create the name you typed while a near-match is still on
   * screen. Runs on every keystroke, so it must stay synchronous.
   */
  getTrailingItems?(query: string): QuickConnectItem[]
}

// ── Drill-in (nocx-4t37) ────────────────────────────────────────────────
// A command that needs a target declares its steps; the surface walks them.
// Each step's choices are fetched with the selections so far, the trail
// renders as breadcrumbs, and the completed selection goes to `run`.

/** One choice made during a drill-in: which step and which item. */
export interface DrillSelection {
  readonly stepName: string
  readonly item: DrillChoice
}

/** One selectable row in a drill step. */
export interface DrillChoice {
  readonly id: string
  readonly label: string
  readonly detail?: string
  readonly system?: boolean
  readonly badge?: string
  /** Machine payload the command's `run` reads (e.g. the destination of a
   *  forward). The surface never displays it. */
  readonly value?: string
}

/** One drill step: a named picker over `fetch`'s choices. A step that needs
 *  a value nobody can offer choices for — a snippet's parameter field —
 *  is NOT this: it belongs in a form that asks for every field at once, and
 *  the palette closes to show it. A step that looked like a filter and was
 *  in fact an input read as a filter, which is exactly how it was used
 *  (owner review). */
export interface DrillStepSpec {
  /** Breadcrumb name for this step, e.g. "server" or "port". */
  readonly name: string
  /** Fetch this step's choices given the selections so far. A step that
   *  cannot produce choices returns a typed condition row — never an empty
   *  list. */
  fetch(selections: readonly DrillSelection[]): Promise<DrillChoice[]>
}

/** A command that needs targets. Activating it enters the drill: the list
 *  becomes each step's choices in turn, the trail accumulates in the field,
 *  and Backspace/Escape walks back out one step at a time. */
export interface DrillCommand {
  readonly id: string
  readonly label: string
  readonly detail: string
  /** Steps after the command itself, walked in order. */
  readonly steps: readonly DrillStepSpec[]
  /** Runs with the completed selection. A refusal is displayed in the open palette. */
  run(selections: readonly DrillSelection[]): string | void
}

// ═══════════════════════════════════════════════════════════════════════════
// Commands provider — the things that are not a connection
//
// One provider rather than two, because the group is what draws the separator:
// splitting the commands into separate providers would put a line between
// them. Every item here is a Command — it lives in the palette and never in
// the caret's plain server list (nocx-4t37).
// ═══════════════════════════════════════════════════════════════════════════

export function createRemoteReconnectCommand(
  targets: () => readonly {
    id: string
    sessionId: string
    title: string
    pending?: () => boolean
    run(): string | void
  }[],
): DrillCommand {
  return {
    id: '__remote_reconnect__',
    get label() {
      return t('processes.remoteReconnect', 'Reconnect remote helper')
    },
    get detail() {
      return t('processes.remoteDetail', 'The current terminal session and command keep running.')
    },
    steps: [
      {
        name: 'session',
        fetch: () => {
          const available = targets()
          if (available.length === 0) {
            return Promise.resolve([
              {
                id: '__no_remote_sessions__',
                label: t('processes.noRemoteSessions', 'No remote helper sessions to reconnect.'),
                system: true,
              },
            ])
          }
          return Promise.resolve(
            available.map((target) => ({
              id: target.id,
              label: target.title,
              value: target.sessionId,
            })),
          )
        },
      },
    ],
    run: (selections) => {
      const choice = selections[0]?.item
      const target = targets().find(
        (target) => target.id === choice?.id && target.sessionId === choice.value,
      )
      if (!target) {
        return t('processes.remoteFailed', 'Could not reconnect to the existing remote session.')
      }
      if (target.pending?.()) {
        return remoteReconnectBusyMessage()
      }
      return target.run()
    },
  }
}

/** An item for a target-needing command: activating it drills instead of
 *  running. */
function drillItem(cmd: DrillCommand): QuickConnectItem {
  return {
    id: cmd.id,
    kind: 'command',
    label: cmd.label,
    detail: cmd.detail,
    drill: cmd,
    run: () => {},
  }
}

export class ActionsQuickConnectProvider implements QuickConnectProvider {
  readonly id = 'actions'
  /** Display-only; a getter so a locale switch is picked up. */
  get label(): string {
    // "Actions", not "Commands": the same provider's rows are the palette's
    // command group and the caret's single "New connection" row, and one
    // section header has to be true over both (ALX-3577 §1).
    return t('quickConnect.group.commands', 'Actions')
  }
  readonly kinds = ['command', 'host'] as const

  constructor(
    private newPane: () => Pane,
    private newConnection: () => void,
    /** Optional target-needing command ("Forward a port"): activating it
     *  drills into its steps inside the palette. */
    private drillCommand?: DrillCommand,
    private restartServer?: QuickConnectItem,
    private remoteReconnect?: () => QuickConnectItem[],
  ) {}

  getItems(): QuickConnectItem[] {
    const items: QuickConnectItem[] = [
      {
        id: '__local__',
        kind: 'command',
        label: t('quickConnect.actions.localShell', 'Local shell'),
        detail: t('quickConnect.actions.localShellDetail', 'Open a new local terminal tab'),
        run: () => void this.newPane(),
      },
      {
        // The one command row the caret admits (nocx-d4us): creating a
        // connection is still connecting to a machine — one not saved yet —
        // the same need the ad-hoc "Connect to <host>" serves from the other
        // end. Admitted by this flag, never by kind, so "Forward a port" and
        // any future command stay out of the caret.
        allowInHosts: true,
        id: '__new_connection__',
        kind: 'command',
        label: t('quickConnect.actions.newConnection', 'New connection'),
        detail: t(
          'quickConnect.actions.newConnectionDetail',
          'Define an SSH connection in Settings',
        ),
        run: () => this.newConnection(),
      },
    ]
    // The target-needing command comes LAST: the first row is what Enter
    // activates on open, and that stays the muscle-memory "Local shell".
    // The drill is one typed word away ("forward").
    if (this.drillCommand) {
      items.push(drillItem(this.drillCommand))
    }
    if (this.restartServer) items.push(this.restartServer)
    if (this.remoteReconnect) items.push(...this.remoteReconnect())
    return items
  }
}

// ═══════════════════════════════════════════════════════════════════════════
// Host openers, and the arity the compiler holds them to
// ═══════════════════════════════════════════════════════════════════════════

/**
 * Opening a pane at the destination a host row names. `port` is not optional
 * decoration: the pane stores the endpoint it applies at, so a call that left
 * it off stored `:22` for every profile and the restore could no longer match
 * the pane back to the profile it was opened from (nocx-xhm9e).
 *
 * `name` is the saved connection's own name, and it is the fifth argument
 * rather than decoration too: without it every tab opened from this palette
 * was named by its IP, and the connection the person had named was nowhere on
 * screen (nocx-ouru5.1.2). The `CallableWith<F, 5>` guard below is what keeps
 * a lambda from silently dropping it the way one dropped `port`.
 */
export type SSHPaneOpener = (
  profileId: string,
  host: string,
  user?: string,
  port?: number,
  name?: string,
) => Pane

/** The same, for rows that have no profile behind them — ad-hoc hosts. */
export type HostPaneOpener = (host: string, user?: string, port?: number) => Pane

/** An alias row's opener: the alias itself, and the snapshot beside it. */
type AliasPaneOpener = (alias: string, snapshot?: AliasSnapshot) => Pane

declare const ARITY: unique symbol

/**
 * `F`, unless `F` cannot be CALLED with `N` arguments — then an unsatisfiable
 * intersection, so the call site is a type error naming the reason.
 *
 * This exists because nothing else catches the mistake that shipped
 * nocx-xhm9e. TypeScript assigns a narrower function to a wider function type
 * ON PURPOSE (`[1,2].forEach(n => …)` depends on it), so a lambda that spells
 * three of the four arguments is a legal opener and the port silently becomes
 * `undefined` — and a test that supplies its own opener cannot see the
 * composition root supplying a bad one. `Parameters<F>['length']` is a UNION
 * over the optional tail, so a method taking `(id, host, user?, port?)` has
 * length `2 | 3 | 4` and `4 extends that` holds, while a three-argument lambda
 * has length `3` alone and does not.
 *
 * The guard is arity only. It cannot see arguments passed in the wrong ORDER,
 * and a rest-parameter opener (`length: number`) satisfies it vacuously.
 * `quick-connect.test.tsx` pins it with `@ts-expect-error`, so if a future
 * TypeScript ever infers `F` as the constraint instead of the argument — which
 * would make this vacuous everywhere — that directive goes unused and the
 * type-check fails rather than the guard quietly evaporating.
 */
type CallableWith<
  F extends (...args: never[]) => unknown,
  N extends number,
> = N extends Parameters<F>['length']
  ? unknown
  : { readonly [ARITY]: 'this opener drops one of the destination arguments' }

// ═══════════════════════════════════════════════════════════════════════════
// SSH provider — first consumer of the interface
// ═══════════════════════════════════════════════════════════════════════════

export class SSHQuickConnectProvider<
  F extends SSHPaneOpener = SSHPaneOpener,
> implements QuickConnectProvider {
  readonly id = 'ssh'
  /** Display-only; a getter so a locale switch is picked up. */
  get label(): string {
    return t('quickConnect.group.ssh', 'Saved connections')
  }
  readonly kinds = ['host'] as const

  constructor(
    private profileClient: ProfileClient,
    /** The pane opener, taking the whole destination the row names. The
     *  composition root passes the manager's method itself rather than a
     *  lambda re-listing these arguments, so there is no second parameter
     *  list to forget one in; `CallableWith` refuses one that has fewer. */
    private newSSHPane: F & CallableWith<F, 5>,
  ) {}

  async getItems(): Promise<QuickConnectItem[]> {
    // The saved-profile half of the shared host assembly
    // (quick-connect-assembly.ts): the picker and completion list the same
    // rows — only the run callback is this provider's. A profile saved
    // before its host was filled in is filtered out there, not here.
    //
    // The groups are read together with the profiles because the row's second
    // line names the group path: two profiles on one address differ by group
    // as often as by name. A groups failure is not a hosts failure — the
    // group is a fact ABOUT a row, not the row — so it degrades to "no group
    // path" instead of taking the connections down with it (the dialog reads a
    // thrown host provider as "the saved list is unknown").
    const [profiles, groups] = await Promise.all([
      this.profileClient.listProfiles(),
      this.profileClient.listGroups().catch(() => []),
    ])
    return profileRows(profiles, groups).map((p) => ({
      id: p.id,
      kind: 'host' as const,
      // `displayLabel` carries the port a person reads; `label` is what `ssh`
      // takes and stays the completion's insert text.
      label: p.displayLabel,
      detail: p.subtitle,
      method: p.method,
      // `detail` IS the saved connection's display name on a profile row
      // (profileRows: `detail: p.name`), and it is what the tab and the
      // composer's place line name first, beside the host (nocx-ouru5.1.2).
      run: () => void this.newSSHPane(p.id, p.host, p.user, p.port, p.detail),
    }))
  }
}

// ═══════════════════════════════════════════════════════════════════════════
// SSH alias provider — live, read-only aliases from ~/.ssh/config
// ═══════════════════════════════════════════════════════════════════════════

export class SSHAliasQuickConnectProvider<
  F extends AliasPaneOpener = AliasPaneOpener,
> implements QuickConnectProvider {
  readonly id = 'ssh-aliases'
  /** Display-only; a getter so a locale switch is picked up. The section is
   *  the file the rows come from, so it is drawn as the path it is — not as a
   *  caption, which would upper-case it (ALX-3577 §1). */
  get label(): string {
    return t('quickConnect.group.sshAliases', '~/.ssh/config')
  }
  readonly labelIsPath = true
  readonly kinds = ['host'] as const

  constructor(
    private profileClient: ProfileClient,
    // The alias and its snapshot, and nothing else: a lambda that dropped the
    // snapshot would lose what "Save as connection" writes, so
    // `CallableWith` holds it to both arguments.
    private newPaneByAlias: F & CallableWith<F, 2>,
  ) {}

  async getItems(): Promise<QuickConnectItem[]> {
    const response = await this.profileClient.listSSHAliases()

    // Degraded resolver: surface the condition rather than hiding it. The
    // row is rendered from the typed condition (quick-connect-assembly.ts
    // carries it as data, never as a label) — an empty list would read as
    // "you have no hosts".
    if (response.unavailable != null) {
      return [
        {
          id: '__ssh_aliases_unavailable__',
          kind: 'host' as const,
          label: `${t('quickConnect.aliases.configHead', 'SSH config:')} ${response.unavailable.reason}`,
          detail: response.unavailable.detail,
          system: true,
          run: () => {},
        },
      ]
    }

    if (response.aliases.length === 0) {
      return []
    }

    // The live half of the shared host assembly: aliases, deduped against
    // the saved profiles (an alias covered by a profile is suppressed — the
    // profile is ours and wins). Only the run callback is this provider's.
    const { aliases } = aliasRows({
      profiles: await this.profileClient.listProfiles(),
      aliases: response.aliases,
      unavailable: null,
    })
    return aliases.map((a) => ({
      id: a.id,
      kind: 'host' as const,
      label: a.displayLabel,
      detail: a.detail,
      system: true,
      badge: t('quickConnect.item.aliasBadge', 'ssh config'),
      // THE ALIAS AND NOTHING ELSE opens this row. The user and port the
      // config listed are a snapshot for the actions that persist a profile,
      // not values to send: the backend resolves the alias when it dials, and
      // a snapshot sent as an override is the stale fact that lost the
      // alias's own Port and IdentityFile (nocx-u0yy1).
      run: () => void this.newPaneByAlias(a.alias, { user: a.user, port: a.port }),
    }))
  }
}

// ═══════════════════════════════════════════════════════════════════════════
// Secrets provider — insert a saved secret into the pane in front (nocx-fk32)
//
// Names only. vault.inventory is the list a person can read and the only
// identifier a reference can carry (ADR-0016); no material passes through
// this provider, and the row's run hands the NAME to the insert seam, which
// decides what actually happens by asking who owns input.
//
// Nothing here infers anything about what is on screen. nocx cannot know
// that a program is reading stdin (ADR-0004) and does not try: this is a
// surface the user reaches when they want it, which is why it is a picker
// beside quick connect rather than an offer that appears at a guessed
// moment.
// ═══════════════════════════════════════════════════════════════════════════

export interface SecretsProviderDeps {
  /** The vault's lifecycle state. Read BEFORE the inventory, because
   *  "there is no vault" and "the vault holds nothing" are different facts
   *  and only one of them is an empty list. */
  status(): Promise<{ state: 'uninitialized' | 'sealed' | 'unsealed' }>
  inventory(): Promise<{ entries: { id: string; name: string; kind: string }[] }>
  /** Insert the named secret where the user is typing. The provider never
   *  sees the value — resolution and the pty write belong to the pane. */
  insert(name: string): void
  /** "Add a secret…" was activated: the host opens the vault's own create
   *  dialog, which owns the surface from there. The SAME seam the prompt's
   *  '@' picker creates through (secret-picker.ts requestCreate) — a second
   *  way to make a secret would be a second set of rules about names, kinds
   *  and collisions. */
  create(name: string): void
  /** The inventory could not be read: raise the unlock dialog. */
  requestUnseal(): void
  /** No vault yet: raise the vault's own setup dialog. */
  requestSetup(): void
}

export class SecretsQuickConnectProvider implements QuickConnectProvider {
  readonly id = 'secrets'
  /** Display-only; a getter so a locale switch is picked up. */
  get label(): string {
    return t('quickConnect.group.secrets', 'Secrets')
  }
  readonly kinds = ['secret'] as const

  /** Whether the last getItems saw a vault that can hold a new secret. The
   *  create row is offered from getTrailingItems, which is synchronous and
   *  runs on every keystroke, so the asynchronous answer is carried here
   *  rather than re-asked. False until the inventory has actually been
   *  read: offering to add a secret to a vault that does not exist, or to
   *  one still locked, is an offer that cannot be kept. */
  private canHoldSecrets = false

  constructor(private deps: SecretsProviderDeps) {}

  async getItems(): Promise<QuickConnectItem[]> {
    this.canHoldSecrets = false
    // A vault that was never set up has no inventory to fail to read — say
    // that, and offer the one thing that changes it.
    const state = await this.deps.status().then(
      (s) => s.state,
      () => null,
    )
    if (state === 'uninitialized') {
      return [
        {
          id: SETUP_VAULT_ROW_ID,
          kind: 'secret',
          // Same keying-at-the-consumer rule as the unseal offer above.
          label: t('quickConnect.vault.offerSetup', VAULT_OFFER_SETUP),
          run: () => this.deps.requestSetup(),
        },
      ]
    }
    // Sealed is deliberately NOT an offer row here: the dispatcher's global
    // seam raises the unlock prompt for any RPC that lands on a sealed
    // vault and retries the call, so the ordinary path through a locked
    // vault ends with the list. The catch below is where that path did not
    // end there — a dismissed prompt, or any other failure — and an empty
    // list would report it as "you have no secrets".
    try {
      const inv = await this.deps.inventory()
      this.canHoldSecrets = true
      return inv.entries.map((e) => ({
        id: e.id,
        kind: 'secret' as const,
        label: e.name,
        detail: secretKindDetail(e.kind),
        run: () => this.deps.insert(e.name),
      }))
    } catch {
      return [
        {
          id: UNSEAL_VAULT_ROW_ID,
          kind: 'secret',
          // The offer's words are the picker's exported sentences, keyed
          // here — this surface's catalogue entry — rather than in ui/,
          // which never imports i18n. The constant stays the English
          // fallback.
          label: t('quickConnect.vault.offerUnseal', VAULT_OFFER_UNSEAL),
          run: () => this.deps.requestUnseal(),
        },
      ]
    }
  }

  /** The offer that outlives an empty list: the secret the vault does not
   *  hold yet is the one the person came here to type. It carries the typed
   *  filter as the name — the same judgement, and the same words, as the
   *  prompt picker's create row. Absent while the vault cannot hold one;
   *  the offer row above is the whole answer in that state. */
  getTrailingItems(query: string): QuickConnectItem[] {
    if (!this.canHoldSecrets) return []
    const typed = query.trim()
    return [
      {
        id: CREATE_SECRET_ROW_ID,
        kind: 'secret',
        // The picker's create sentence, keyed at this consumer: the
        // English head comes from addSecretLabel's own shape, the
        // catalogue carries the translation around the typed name.
        label:
          typed === ''
            ? t('quickConnect.vault.addSecret', addSecretLabel(typed))
            : `${t('quickConnect.vault.addNamedSecretHead', 'Add')} "${typed}" ${t('quickConnect.vault.addNamedSecretTail', 'to the vault…')}`,
        run: () => this.deps.create(typed),
      },
    ]
  }
}

/** Rows that are not vault entries, so they are addressed by reserved ids
 *  rather than by an inventory handle. */
const CREATE_SECRET_ROW_ID = '__create_secret__'
const SETUP_VAULT_ROW_ID = '__setup_vault__'
const UNSEAL_VAULT_ROW_ID = '__unseal_vault__'

/** What each vault kind is, in the words a person picking one would use.
 *  The vocabulary is the registry's closed set (contracts/vault.inventory).
 *  Display-only, so the words are looked up per call. */
function secretKindDetail(kind: string): string {
  switch (kind) {
    case 'password':
      return t('quickConnect.secretKind.password', 'Password')
    case 'key-passphrase':
      return t('quickConnect.secretKind.keyPassphrase', 'Key passphrase')
    case 'private-key':
      return t('quickConnect.secretKind.privateKey', 'Private key')
    case 'public-key':
      return t('quickConnect.secretKind.publicKey', 'Public key')
    case 'otp-seed':
      return t('quickConnect.secretKind.otpSeed', 'One-time-password seed')
    default:
      return kind
  }
}

// ═══════════════════════════════════════════════════════════════════════════
// Free-form connect provider — "I know this host and you do not"
//
// Contributes nothing to the static list. It answers the dialog's
// query-dependent fallback: when the typed query parses as a host, offer a
// Connect entry that opens the same newPaneByHost path the alias provider
// uses — nothing is persisted. The dialog only consults it when no saved
// profile or alias matched, so a mistyped alias can never silently become an
// ad-hoc connection to a host that merely shares its name.
// ═══════════════════════════════════════════════════════════════════════════

export class AdHocQuickConnectProvider<
  F extends HostPaneOpener = HostPaneOpener,
> implements QuickConnectProvider {
  readonly id = 'ad-hoc'
  /** Display-only; a getter so a locale switch is picked up. */
  get label(): string {
    return t('quickConnect.group.quickConnect', 'Quick Connect')
  }
  readonly kinds = ['host'] as const

  constructor(private newPaneByHost: F & CallableWith<F, 3>) {}

  getItems(): QuickConnectItem[] {
    return []
  }

  getQueryItems(query: string): QuickConnectItem[] {
    const trimmed = query.trim()
    if (!trimmed) return []

    const parsed = parseQuickConnect(trimmed)
    const host = (parsed.options.host ?? '').trim()
    // Same judgement as connections.tsx's quick-connect handler: input that
    // contained '@' or ':' yet parsed to an empty host was malformed and must
    // not connect to whatever fell out of the parser — the dialog explains why.
    if (!host) return []

    const user = parsed.options.user
    const port = parsed.options.port
    return [
      {
        id: '__ad_hoc_connect__',
        kind: 'host',
        label: `${t('quickConnect.adhoc.connectTo', 'Connect to')} ${user ? `${user}@` : ''}${host}`,
        // The port shown is the port TYPED, 22 included: a line that spelled
        // `:22` named a port, and saying so is the only way the row and the
        // open that follows can agree (nocx-u0yy1).
        detail: port != null ? `${t('quickConnect.adhoc.portDetail', 'port')} ${port}` : undefined,
        system: true,
        badge: 'ad-hoc',
        run: () => void this.newPaneByHost(host, user, port),
      },
    ]
  }
}

// ═══════════════════════════════════════════════════════════════════════════
// QuickConnect dialog component
// ═══════════════════════════════════════════════════════════════════════════

/** Which presentation of the one surface is showing. */
export type PaletteVariant = 'hosts' | 'palette' | 'secrets' | 'snippets'

/** Which kinds each variant shows — ONE table, read by both the row filter
 *  and the provider gate below, so a variant cannot admit a kind whose
 *  provider it never consulted (or consult one whose rows it then hides).
 *  'hosts' also admits a per-item opt-in ("New connection"), which is why
 *  its row filter is a shade wider than this table. */
const VARIANT_KINDS: Record<PaletteVariant, readonly QuickConnectItemKind[]> = {
  hosts: ['host', 'command'],
  palette: ['command', 'host', 'setting'],
  secrets: ['secret'],
  snippets: ['snippet'],
}

interface QuickConnectDialogProps {
  open: boolean
  onClose: () => void
  providers: QuickConnectProvider[]
  /** 'hosts' (the tab-strip caret): the plain server list — no commands, no
   *  type badges. 'palette' (the chord): commands and hosts mixed, typed.
   *  'secrets' (the tab-strip key icon, nocx-fk32): vault names only,
   *  inserted into whatever owns input in the pane in front. Secrets are
   *  deliberately absent from the palette — a list that mixes 'open a
   *  connection' with 'type a password into what is in front of you' would
   *  make one Enter mean two very different things. 'snippets' (⌥⌘P and the
   *  strip's snippets action) is the same shape for the same reason: its
   *  Enter fires a saved phrase into the pane in front. */
  variant: PaletteVariant
  /** A sentence to show above the list — the refusal a fire came back with
   *  (design §11): it renders here and STAYS, because the surface it is
   *  about is still on screen and a toast would take the explanation away
   *  from it. */
  notice?: string
  /** The person moved on — picked a row, entered a drill, walked back. The
   *  notice is about the choice they just made, so it dies with it: a
   *  refusal still on screen inside the NEXT row's questions is a sentence
   *  about something that is no longer in front of anybody. */
  onNoticeDone?: () => void
}

/**
 * An item plus the provider it came from. The provider is what the separator
 * below is drawn from: a rule that put a line after the actions would draw one
 * with nothing under it when no connection is defined, and this way the line
 * only exists where two populated groups meet — including while a filter is
 * emptying one of them.
 */
interface GroupedItem extends QuickConnectItem {
  readonly providerId: string
  /** The section's heading, from the provider the row came from — `undefined`
   *  for the drill's rows, whose path is the breadcrumb above the filter. */
  readonly groupLabel?: string
  /** The heading is a literal path, not a caption (see the provider field). */
  readonly groupLabelIsPath?: boolean
}

/** A section of the rendered list: consecutive rows from one provider. The
 *  flat `selectedIndex` still indexes `filteredItems()`, so `offset` is what
 *  turns a row's place inside its section into that index. */
interface QuickConnectSection {
  readonly id: string
  readonly label?: string
  readonly labelIsPath: boolean
  readonly offset: number
  readonly items: readonly GroupedItem[]
}

/** Attach the provider's identity and section heading to its rows. One
 *  function so a new row source cannot arrive without them. */
function grouped(
  provider: QuickConnectProvider,
  items: readonly QuickConnectItem[],
): GroupedItem[] {
  return items.map((item) => ({
    ...item,
    providerId: provider.id,
    groupLabel: provider.label,
    groupLabelIsPath: provider.labelIsPath === true,
  }))
}

/** The in-flight drill: the command and the steps chosen so far. */
interface DrillState {
  readonly command: DrillCommand
  readonly selections: DrillSelection[]
}

/** Group id for drill rows — one group, so no separator can appear. */
const DRILL_GROUP_ID = '__drill__'

/**
 * The match both modes filter with: every word of the query has to appear in
 * what the row says about itself.
 *
 * `extra` is the row's trailing column — the method — and it is what makes
 * `macmini vault` and `macmini home` find their own profile: the address is
 * on every row, the fact that picks one out is beside it (ALX-3577 §3). The
 * second line (`detail`) carries the group path, so a group name matches too.
 * Words are split because a person types what they see along the row, not one
 * substring of it.
 */
function matchesText(
  label: string,
  detail: string | undefined,
  q: string,
  extra: readonly (string | undefined)[] = [],
): boolean {
  const hay = [label, detail, ...extra]
    .filter((part): part is string => part !== undefined && part !== '')
    .join(' ')
    .toLowerCase()
  return q
    .split(/\s+/)
    .filter((word) => word !== '')
    .every((word) => hay.includes(word))
}

const QuickConnectDialog: Component<QuickConnectDialogProps> = (props) => {
  let panelRef: HTMLDivElement | undefined
  let gen = 0
  const [query, setQuery] = createSignal('')
  const [items, setItems] = createSignal<GroupedItem[]>([])
  /** True from the moment the dialog opens until every provider has answered.
   *  Read by the list: an ad-hoc row may not be offered while the saved list
   *  is still unknown (see filteredItems). */
  const [loadingItems, setLoadingItems] = createSignal(false)
  /** True when a provider that owns saved hosts FAILED to answer, so the
   *  absence of a matching row says nothing about the saved profiles. Read by
   *  the list: the free-form fallback may not be offered on an unknown list. */
  const [hostListUnknown, setHostListUnknown] = createSignal(false)
  const [selectedIndex, setSelectedIndex] = createSignal(0)
  const [drill, setDrill] = createSignal<DrillState | null>(null)
  const [drillRefusal, setDrillRefusal] = createSignal<string>()
  const notice = () => drillRefusal() ?? props.notice
  /** Choices per drill depth, so walking back restores a step without
   *  re-fetching it (the port step would otherwise re-sample). */
  const [stepCache, setStepCache] = createSignal<Record<number, DrillChoice[]>>({})

  /** The depth of the drill (0 = first step) and its current step. */
  const stepIndex = () => drill()?.selections.length ?? 0
  const currentStep = () => drill()?.command.steps[stepIndex()] ?? null

  /**
   * Load items from every provider once the dialog opens.
   *
   * Deliberately outside the tracked scope. An async createEffect stops
   * tracking at its first await, so half the reads in a body like this one are
   * reactive and half are not — with nothing in the code to say which. Reading
   * the props synchronously and handing the values to a plain async function
   * makes that boundary explicit instead of implicit.
   *
   * The generation counter guards a close/reopen race: a slow provider from a
   * previous open must not overwrite a later open's items.
   */
  const loadItems = async (
    providers: readonly QuickConnectProvider[],
    variant: PaletteVariant,
    currentGen: number,
  ): Promise<void> => {
    const all: GroupedItem[] = []
    const shown = VARIANT_KINDS[variant]
    for (const provider of providers) {
      // Not applicable to this variant: not consulted. getItems is a wire
      // call for most providers and a vault read for one of them.
      if (!provider.kinds.some((k) => shown.includes(k))) continue
      try {
        const providerItems = await provider.getItems()
        if (currentGen !== gen) return
        all.push(...grouped(provider, providerItems))
      } catch {
        // Provider failure is not user-visible — skip silently. It is not
        // "nothing matched" either, and the one thing that must not follow is
        // the free-form fallback pretending the list was consulted.
        if (provider.id !== 'ad-hoc' && provider.kinds.includes('host')) {
          setHostListUnknown(true)
        }
      }
    }
    if (currentGen !== gen) return
    setItems(all)
    setLoadingItems(false)

    // Focus the search input. requestAnimationFrame ensures the dialog's
    // showModal animation has completed before we focus.
    requestAnimationFrame(() => {
      if (currentGen !== gen) return
      panelRef?.querySelector<HTMLElement>('.quick-connect__search input')?.focus()
    })
  }

  /** Fetch one drill step's choices and cache them at its depth. A thrown
   *  fetch becomes a typed condition row — never a silent empty list. */
  const loadStep = async (state: DrillState, currentGen: number): Promise<void> => {
    const step = state.command.steps[state.selections.length]
    if (!step) return
    let choices: DrillChoice[]
    try {
      choices = await step.fetch(state.selections)
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e)
      choices = [
        {
          id: '__step_error__',
          label: `${t('quickConnect.drill.stepLoadFailedHead', 'Could not load')} ${step.name}${t('quickConnect.drill.pluralTail', 's')}`,
          detail: msg,
          system: true,
        },
      ]
    }
    if (currentGen !== gen) return
    setStepCache((prev) => ({ ...prev, [state.selections.length]: choices }))
  }

  // Reload items and reset every transient state when the dialog opens.
  createEffect(() => {
    gen++
    const currentGen = gen

    if (!props.open) {
      setLoadingItems(false)
      setHostListUnknown(false)
      return
    }

    // Read the providers and variant inside the tracked scope, so a change to
    // them re-runs this effect; everything after the handoff is untracked. An
    // async function runs synchronously up to its first await, so untrack() is
    // what stops a synchronous provider.getItems() from subscribing this effect
    // to unrelated signals (and wiping the user's filter mid-typing).
    const providers = props.providers
    const variant = props.variant

    setLoadingItems(true)
    setHostListUnknown(false)
    setItems([])
    setQuery('')
    setSelectedIndex(0)
    setDrill(null)
    setDrillRefusal(undefined)
    setStepCache({})

    untrack(() => {
      void loadItems(providers, variant, currentGen)
    })
  })

  /** Enter a command's drill: step 0 replaces the list. */
  /** Put the keyboard back in the filter field. The field is the ONLY place
   *  this surface takes input, so anything that keeps the dialog open —
   *  entering a drill step, walking back — has to leave the caret there.
   *  A typed step made this visible: its row says "type to replace it" and
   *  a person who reached it by clicking had nowhere for the typing to go
   *  (owner review). rAF for the same reason the open path uses one: the
   *  list is re-rendering. */
  const focusSearch = (): void => {
    requestAnimationFrame(() => {
      panelRef?.querySelector<HTMLElement>('.quick-connect__search input')?.focus()
    })
  }

  const enterDrill = (command: DrillCommand): void => {
    const state: DrillState = { command, selections: [] }
    setDrill(state)
    setQuery('')
    setSelectedIndex(0)
    void loadStep(state, gen)
    focusSearch()
  }

  /** Choose the current step's item: advance a step, or run the command
   *  when the selection is complete. */
  const chooseStep = (choice: DrillChoice): void => {
    const state = drill()
    if (!state) return
    const step = state.command.steps[state.selections.length]
    if (!step) return
    const selections = [...state.selections, { stepName: step.name, item: choice }]
    if (selections.length >= state.command.steps.length) {
      const refusal = state.command.run(selections)
      if (refusal !== undefined) {
        setDrillRefusal(refusal)
        void loadStep(state, gen)
        focusSearch()
        return
      }
      setDrill(null)
      props.onClose()
      return
    }
    const next: DrillState = { command: state.command, selections }
    setDrill(next)
    setQuery('')
    setSelectedIndex(0)
    void loadStep(next, gen)
    focusSearch()
  }

  /** Walk the drill back one step; at its root, back to the palette. */
  const walkBack = (): void => {
    setDrillRefusal(undefined)
    props.onNoticeDone?.()
    const state = drill()
    if (!state) return
    setQuery('')
    setSelectedIndex(0)
    focusSearch()
    if (state.selections.length === 0) {
      setDrill(null)
      return
    }
    setDrill({ command: state.command, selections: state.selections.slice(0, -1) })
  }

  /** The current step's choices, filtered by the query. */
  const drillFiltered = createMemo<DrillChoice[]>(() => {
    const q = query().trim().toLowerCase()
    return (
      stepCache()[stepIndex()]?.filter((c) => q === '' || matchesText(c.label, c.detail, q)) ?? []
    )
  })

  // Filtered list — derived from query, variant and drill state.
  const filteredItems = createMemo<GroupedItem[]>(() => {
    if (drill()) {
      // Drill step: this step's choices as rows of one group.
      return drillFiltered().map((c) => ({
        ...c,
        providerId: DRILL_GROUP_ID,
        kind: 'host' as const,
        run: () => {},
      }))
    }

    const q = query().trim().toLowerCase()
    // Each variant admits exactly one kind set, and 'secret' is in exactly
    // one of them: the palette must not offer a row whose Enter types into
    // the pane in front. The caret's one exception is per-item, not per-kind:
    // "New connection" (allowInHosts) is about connecting to a machine — one
    // not saved yet — so it belongs to the caret's single job, while "Forward
    // a port" and every other command stay out (nocx-d4us).
    const admits = (item: QuickConnectItem): boolean => {
      // The caret's one exception is per ITEM, not per kind: "New
      // connection" is about connecting to a machine, one not saved yet.
      if (props.variant === 'hosts') return item.kind === 'host' || item.allowInHosts === true
      return VARIANT_KINDS[props.variant].includes(item.kind)
    }
    // Rows that always sit last — the vault's "Add a secret…". Admitted by
    // the same kind rule as everything else, so the offer to create a secret
    // cannot appear in the palette or the server list.
    const trailing: GroupedItem[] = []
    for (const provider of props.providers) {
      const providerItems = (provider.getTrailingItems?.(query()) ?? []).filter((it) => admits(it))
      trailing.push(...grouped(provider, providerItems))
    }

    const matched = items().filter(
      (it) =>
        admits(it) && (q === '' || matchesText(it.label, it.detail, q, [it.method, it.badge])),
    )
    if (matched.length > 0) {
      if (props.variant === 'hosts') {
        // Hosts keep their order — Enter on an empty query still activates
        // the first saved host — and the admitted command row ("New
        // connection") follows them instead of jumping ahead of them (the
        // actions provider is first in the app's provider list).
        const hostRows = matched.filter((it) => it.kind === 'host')
        const caretRows = matched.filter((it) => it.kind !== 'host')
        return [...hostRows, ...caretRows, ...trailing]
      }
      return [...matched, ...trailing]
    }

    // Nothing static matched — but "nothing matched" is only knowable once the
    // providers have answered. Until then the saved list is EMPTY rather than
    // exhausted, and every fallback below would be answering a question that
    // has not been asked yet, so the list is empty and Enter is a no-op
    // (nocx-k1691).
    if (loadingItems()) return []
    // A provider that THREW is not an empty list either: its rows are unknown,
    // not absent. `loadItems` skips a failed provider silently, and the
    // fallback below then read the silence as "you know this host and we do
    // not" — so a saved profile whose name the person typed became
    // "Connect to e2e-reconnect-<n>", dialled root@<the profile name>, and
    // died in DNS (nocx-atpw5.1.31). Withheld until the list is really known.
    if (hostListUnknown()) return []

    // Nothing static matched — consult the query-dependent providers (the
    // ad-hoc "Connect to <host>" fallback). Only reached when every real
    // match missed, so the free-form entry can never outrank a saved profile
    // or an alias; a mistyped alias cannot silently become an ad-hoc
    // connection to a host that merely shares its name.
    const queryItems: GroupedItem[] = []
    for (const provider of props.providers) {
      const providerItems = provider.getQueryItems?.(query()) ?? []
      queryItems.push(...grouped(provider, providerItems))
    }
    return [...queryItems, ...trailing]
  })

  // The rendered list, cut into the sections the headings name. Derived from
  // the flat filtered list, so a filter that empties a section leaves no
  // heading behind, and the keyboard's `selectedIndex` keeps indexing rows
  // rather than sections — a header is never a stop on `ArrowUp`/`ArrowDown`.
  const sections = createMemo<QuickConnectSection[]>(() => {
    const out: QuickConnectSection[] = []
    let offset = 0
    for (const item of filteredItems()) {
      const last = out[out.length - 1]
      if (last !== undefined && last.id === item.providerId) {
        ;(last.items as GroupedItem[]).push(item)
      } else {
        out.push({
          id: item.providerId,
          label: item.groupLabel,
          labelIsPath: item.groupLabelIsPath === true,
          offset,
          items: [item],
        })
      }
      offset += 1
    }
    return out
  })

  // Parse-failure notice for the empty state. Reuses the connections.tsx
  // quick-connect judgement: input that contained '@' or ':' yet parsed to an
  // empty host was malformed — say why rather than showing a bare "No
  // matches" (or worse, connecting to whatever fell out of the parser).
  // Inside a drill there is no host parsing to fail.
  const parseFailureMessage = createMemo(() => {
    if (drill()) return null
    const q = query().trim()
    if (!q || filteredItems().length > 0) return null
    const hadAtOrColon = q.includes('@') || q.includes(':')
    if (!hadAtOrColon) return null
    const parsed = parseQuickConnect(q)
    if (parsed.options.host != null && parsed.options.host.trim() !== '') return null
    return `${t('quickConnect.state.parseFailedHead', 'Could not parse')} "${q}": ${t('quickConnect.state.parseFailedHint', 'try "user@host:port" or "ssh://user@host:port"')}`
  })

  // Clamp selected index when the filtered list changes.
  createEffect(() => {
    const len = filteredItems().length
    const cur = selectedIndex()
    if (cur >= len && len > 0) setSelectedIndex(len - 1)
    else if (len === 0) setSelectedIndex(0)
  })

  /**
   * Keep the row the keyboard is on INSIDE the list.
   *
   * The list scrolls (`.quick-connect__list` is the overflow box) and the
   * arrows move `selectedIndex`, never the browser's focus — the row is not a
   * focus target, by design, because the field owns input here. So nothing
   * scrolled the list on a keypress, and with more rows than fit, `ArrowDown`
   * walked the selection off the bottom edge: the highlighted destination
   * vanished and reappeared only when the index wrapped back to 0
   * (nocx-sjqca).
   *
   * `block: 'nearest'` is the whole of it: a row already in view stays exactly
   * where it is (no jumping on every keystroke), an off-screen one is brought
   * in by the minimum, and `scroll-padding-top` on the list keeps it out from
   * under the sticky section heading.
   *
   * THE SELECTION IS THE ONLY TRIGGER, not the list. A plain `createEffect`
   * also tracks `filteredItems()`, so typing a query that kept a long list —
   * after scrolling the list by hand, with the selection still on row 0 —
   * moved the scroll back to a row nobody had moved the keyboard to (review of
   * ALX-3756, §1). `on(selectedIndex, …)` says the rule out loud: the list
   * re-deriving is not a reason to scroll, and a selection that did move —
   * arrows, or the clamp after filtering shrank it — is.
   */
  createEffect(
    on(selectedIndex, (index) => {
      if (filteredItems().length === 0) return
      const row = panelRef?.querySelectorAll<HTMLElement>('.quick-connect__item')[index]
      // jsdom implements no layout and no scrollIntoView; the real geometry is
      // e2e's (`e2e/quick-connect*.spec.ts`).
      row?.scrollIntoView?.({ block: 'nearest' })
    }),
  )

  function activate(index: number) {
    setDrillRefusal(undefined)
    // Whatever this is — a row, a drill step, a walk-back — the person has
    // moved past the refusal that was on screen.
    props.onNoticeDone?.()
    if (drill()) {
      const choice = drillFiltered()[index]
      if (!choice) return
      chooseStep(choice)
      return
    }
    const list = filteredItems()
    const item = list[index]
    if (!item) return
    if (item.drill) {
      // A command that needs a target drills in — no second dialog, no
      // dead end (nocx-4t37).
      enterDrill(item.drill)
      return
    }
    // Activate the item, then close. The item's run() may open a tab.
    item.run()
    props.onClose()
  }

  /** Escape while a drill is in progress walks back one step instead of
   *  closing. The Dialog consults this in its close path (the overlay
   *  stack's Escape handler and the native cancel), so the dialog stays
   *  open until the drill is walked back to the palette root. */
  const onDialogEscape = (): boolean => {
    if (!drill()) return false
    walkBack()
    return true
  }

  function onKeyDown(e: KeyboardEvent) {
    // Backspace on an empty filter walks a drill back one step. Escape is
    // handled through the Dialog's onEscape veto, not here — the overlay
    // stack's document-capture handler owns Escape and would close the
    // dialog before this bubble-phase handler could walk back.
    if (e.key === 'Backspace' && query() === '' && drill()) {
      e.preventDefault()
      walkBack()
      return
    }
    const list = filteredItems()
    if (list.length === 0) return
    switch (e.key) {
      case 'ArrowDown':
        e.preventDefault()
        setSelectedIndex((prev: number) => (prev + 1) % list.length)
        break
      case 'ArrowUp':
        e.preventDefault()
        setSelectedIndex((prev: number) => (prev - 1 + list.length) % list.length)
        break
      case 'Enter':
        e.preventDefault()
        activate(selectedIndex())
        break
      // Escape is handled natively by the dialog's cancel event.
    }
  }

  const emptyMessage = createMemo(() => {
    if (loadingItems()) return t('quickConnect.state.loading', 'Loading…')
    if (parseFailureMessage() != null) return parseFailureMessage()
    if (drill())
      return `${t('quickConnect.state.noMatchingHead', 'No matching')} ${currentStep()?.name}${t('quickConnect.drill.pluralTail', 's')}`
    return t('quickConnect.state.noMatches', 'No matches')
  })

  return (
    <Dialog
      open={props.open}
      closeAria={t('ui.dialog.closeAria', 'Close dialog')}
      closeTitle={t('ui.dialog.closeTitle', 'Close')}
      onClose={props.onClose}
      onEscape={onDialogEscape}
      size="lg"
    >
      <div class="quick-connect" data-variant={props.variant} ref={panelRef} onKeyDown={onKeyDown}>
        {/* Drill-in breadcrumbs: the command's path, walked back one step at
            a time with Backspace or Escape. */}
        <Show when={drill()}>
          <div
            class="quick-connect__drill"
            role="presentation"
            aria-label={t('quickConnect.aria.drillPath', 'Drill-in path')}
          >
            <span class="quick-connect__drill-step">{drill()!.command.label}</span>
            <For each={drill()!.selections}>
              {(sel) => (
                <>
                  <span class="quick-connect__drill-sep" aria-hidden="true">
                    ›
                  </span>
                  <span class="quick-connect__drill-step">{sel.item.label}</span>
                </>
              )}
            </For>
            <span class="quick-connect__drill-sep" aria-hidden="true">
              ›
            </span>
            <span class="quick-connect__drill-step quick-connect__drill-step--current">
              {currentStep()?.name}
            </span>
          </div>
        </Show>
        <div class="quick-connect__search">
          <SearchField
            value={query()}
            onInput={setQuery}
            placeholder={
              drill()
                ? `${t('quickConnect.search.filterHead', 'Filter')} ${currentStep()?.name}${t('quickConnect.drill.pluralTail', 's')}…`
                : props.variant === 'hosts'
                  ? t('quickConnect.search.hosts', 'Type to filter…')
                  : props.variant === 'secrets'
                    ? t('quickConnect.search.secrets', 'Type to filter secrets…')
                    : props.variant === 'snippets'
                      ? t('quickConnect.search.snippets', 'Type to filter snippets…')
                      : t('quickConnect.search.palette', 'Search commands and hosts…')
            }
            ariaLabel={
              drill()
                ? `${t('quickConnect.search.filterHead', 'Filter')} ${currentStep()?.name}${t('quickConnect.drill.pluralTail', 's')}`
                : props.variant === 'hosts'
                  ? t('quickConnect.aria.filterHosts', 'Quick connect filter')
                  : props.variant === 'secrets'
                    ? t('quickConnect.aria.filterSecrets', 'Secret filter')
                    : props.variant === 'snippets'
                      ? t('quickConnect.aria.filterSnippets', 'Snippet filter')
                      : t('quickConnect.aria.filterPalette', 'Command palette filter')
            }
          />
        </div>
        {/* What a refused fire came back with, kept on the surface it is
            about (design §11): the list stays underneath, so the person can
            pick something else without reopening anything. */}
        <Show when={notice()}>
          {(text) => (
            <div class="quick-connect__notice" role="alert">
              {text()}
            </div>
          )}
        </Show>
        {/* No listbox at all when nothing matches: the empty notice takes the
            list's place in the layout rather than sitting under a list box that
            stretches to the bottom of the panel, and an empty `role="listbox"`
            is not something to announce either. */}
        <Show
          when={filteredItems().length > 0}
          fallback={<div class="quick-connect__empty">{emptyMessage()}</div>}
        >
          <div
            class="quick-connect__list"
            role="listbox"
            aria-label={t('quickConnect.aria.connectionList', 'Connection list')}
          >
            {/* One section per provider, headed by the provider's own name.
                The wrapper is `role="group"`: a bare `role="presentation"`
                heading inside `role="listbox"` gives a screen reader nothing,
                while `group` is exactly how ARIA sections a list — and the
                heading is not an `option`, so the keyboard never stops on it
                (ALX-3577 §1). */}
            <For each={sections()}>
              {(section) => (
                <div
                  class="quick-connect__group"
                  role="group"
                  aria-label={section.label}
                  data-section={section.id}
                >
                  <Show when={section.label !== undefined}>
                    <div class="quick-connect__group-header" role="presentation">
                      <Show
                        when={section.labelIsPath}
                        fallback={<Caption>{section.label}</Caption>}
                      >
                        {/* A path, drawn as one: the Caption's upper-case
                            register would spell `~/.SSH/CONFIG`. */}
                        <span class="quick-connect__group-path">{section.label}</span>
                      </Show>
                    </div>
                  </Show>
                  <For each={section.items}>
                    {(item, i) => {
                      // The flat index the keyboard and Enter speak: the row's
                      // place in the whole filtered list, not in its section.
                      const index = () => section.offset + i()
                      return (
                        <div
                          class="quick-connect__item"
                          classList={{
                            'quick-connect__item--selected': selectedIndex() === index(),
                            // Marks a row that is not ours (an alias, the
                            // ad-hoc entry). It carries NO styling any more —
                            // a system row reads at the same height and size as
                            // a saved one — but it is the only observable that
                            // tells the two sources apart from outside
                            // (`e2e/*` select a saved row by :not(--system)).
                            'quick-connect__item--system': item.system === true,
                          }}
                          role="option"
                          aria-selected={selectedIndex() === index()}
                          // The row is not a focus target: the field is. Without
                          // this the mouse silently moves the caret out of the
                          // one place this surface takes input, and the next
                          // keystroke goes nowhere.
                          onMouseDown={(e) => e.preventDefault()}
                          onClick={() => activate(index())}
                          onMouseEnter={() => setSelectedIndex(index())}
                        >
                          <span class="quick-connect__item-label">{item.label}</span>
                          <Show when={item.detail !== undefined}>
                            <span class="quick-connect__item-detail">{item.detail}</span>
                          </Show>
                          {/* The trailing column. In the caret it is HOW the
                              connection signs in — or where a row that is not
                              ours came from — because that is the fact the
                              address above it does not carry. The palette keeps
                              its type badge instead. */}
                          <Show when={props.variant === 'hosts' && item.method !== undefined}>
                            <span class="quick-connect__item-method">{item.method}</span>
                          </Show>
                          <Show when={item.system === true}>
                            <span class="quick-connect__item-badge">
                              <Badge tone="neutral">
                                {item.badge ?? t('quickConnect.item.aliasBadge', 'ssh config')}
                              </Badge>
                            </span>
                          </Show>
                          <Show when={props.variant === 'palette' && drill() === null}>
                            <span class="quick-connect__item-kind">{kindLabel(item.kind)}</span>
                          </Show>
                          <Show when={item.action !== undefined} keyed>
                            <span class="quick-connect__item-action">
                              <IconButton
                                ariaLabel={item.action!.ariaLabel}
                                title={item.action!.ariaLabel}
                                size="sm"
                                // Out of the roving order: see QuickConnectItem.action.
                                tabIndex={-1}
                                onClick={(e: MouseEvent) => {
                                  // The row's own onClick would activate the PRIMARY
                                  // action underneath this one, so the second
                                  // destination would always fire the first as well.
                                  e.stopPropagation()
                                  item.action!.run()
                                }}
                              >
                                {item.action!.icon()}
                              </IconButton>
                            </span>
                          </Show>
                        </div>
                      )
                    }}
                  </For>
                </div>
              )}
            </For>
          </div>
        </Show>
      </div>
    </Dialog>
  )
}

// ═══════════════════════════════════════════════════════════════════════════
// Controller — owned by the composition root
// ═══════════════════════════════════════════════════════════════════════════

export class QuickConnectController {
  private dispose: (() => void) | null = null
  private _setOpen: Setter<boolean> | null = null
  private _setVariant: Setter<PaletteVariant> | null = null
  private _setNotice: Setter<string | undefined> | null = null
  private _mounted = false

  mount(container: HTMLElement, providers: QuickConnectProvider[]): void {
    if (this._mounted) return
    this._mounted = true

    const [open, setOpen] = createSignal(false)
    const [variant, setVariant] = createSignal<PaletteVariant>('hosts')
    const [notice, setNotice] = createSignal<string | undefined>(undefined)
    this._setOpen = setOpen
    this._setVariant = setVariant
    this._setNotice = setNotice

    this.dispose = render(
      () => (
        <QuickConnectDialog
          open={open()}
          onClose={() => setOpen(false)}
          providers={providers}
          variant={variant()}
          notice={notice()}
          onNoticeDone={() => setNotice(undefined)}
        />
      ),
      container,
    )
  }

  /** Open the plain server list — the tab-strip caret's fast path: hosts
   *  only, no commands, no type badges (nocx-4t37). */
  show(): void {
    this._setNotice?.(undefined)
    this._setVariant?.('hosts')
    this._setOpen?.(true)
  }

  /** Open the palette — Ctrl/Cmd+Shift+P: commands and hosts mixed, each
   *  row typed, target-needing commands drilling in (nocx-4t37). */
  showPalette(): void {
    this._setNotice?.(undefined)
    this._setVariant?.('palette')
    this._setOpen?.(true)
  }

  /** Open the snippet list — ⌥⌘P and the strip's snippets action: the saved
   *  phrases, fired into whatever owns input in the pane in front. Same
   *  surface as every other list this palette shows; `notice` carries a
   *  refusal from the last fire, which is why reopening with one is how a
   *  refusal stays on screen (design §11). */
  showSnippets(notice?: string): void {
    this._setNotice?.(notice)
    this._setVariant?.('snippets')
    this._setOpen?.(true)
  }

  /** Open the secret list — the tab-strip key icon (nocx-fk32): vault names
   *  only, inserted into whatever owns input in the pane in front. */
  showSecrets(): void {
    this._setNotice?.(undefined)
    this._setVariant?.('secrets')
    this._setOpen?.(true)
  }

  destroy(): void {
    this.dispose?.()
    this.dispose = null
    this._setOpen = null
    this._setVariant = null
    this._mounted = false
  }
}
