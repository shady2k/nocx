/**
 * AgentApprovalPrompt — the renderer half of an approval question (nocx-z9hj4,
 * design §7.2/§7.3): a run suspended and a person is being asked to decide.
 * One kind of question whether the risk was an effect coming in (a policy
 * escalation) or a secret going out (an egress finding) — the wire sends
 * agent.approvalRequested either way, and this surface renders it either way.
 *
 * Since nocx-gycwo an answer has a WIDTH as well as a direction. Before it,
 * every answer was `once` and bound to the exact proposal by call id and
 * argument hash, so a person who had just allowed the assistant to read the
 * screen was asked about the SAME screen on their next question, and the only
 * place to say "stop asking me this" was a settings page in a vocabulary they
 * had never seen. A policy question offers allow and deny at once, in this
 * session and always when the backend can supply the standing binding. For a
 * command that binding is the complete canonical invocation; for a
 * non-command proposal the effect row already carried on the wire names what
 * the standing answer covers. The BACKEND applies the width: this surface
 * never edits the policy matrix, which would put a second owner on the
 * document the settings page owns (design §"Three wire changes").
 *
 * Two things it must never do. It must never derive the effect from the tool
 * name — `effect` is on the wire precisely so it does not, because a rule
 * keyed by a tool name is what ADR-0028 decision 4 forbids. And it must never
 * offer a standing answer to an EGRESS question: an egress ask means a tool
 * result contained secret-shaped material and nothing has reached the model
 * provider yet, so "always" there would mean "always send secrets to the
 * provider", which is not a decision anyone should make by clicking a button
 * sitting next to five others. Egress keeps Allow / Deny, once only.
 *
 * WHAT THE SESSION IS CALLED (nocx-vnzek). The wire carries the derived
 * resource, and for `kind: 'session'` that derivation IS the session id — an
 * internal handle that says nothing to the person being asked to decide. So
 * the surface names the pane instead, through the SAME derivation the tab
 * strip and the answer's tool-call line use (PaneManager.sessionWhere, which
 * is sessionDisplayName plus the machine), and says nothing at all when no
 * pane can be named.
 *
 * AND WHAT THE CALL DOES, IN A SENTENCE (nocx-njn8s). That was not enough.
 * A person approving `run` was shown the effect, then the raw argument blob
 * — `{"command": "df -h", "sessionId": "ab607…cf95"}` — with the id nocx-vnzek
 * had just taken off the tool-call line still inside it, and the MACHINE,
 * the fact that decides whether a destructive command lands on this laptop
 * or on a production host, never named at all. So a `run` proposal now reads
 * as a sentence — the command verbatim in its own block — with the machine
 * and the tab as rows beneath it (nocx-0mvpy.2).
 *
 * THE BLOB IS THE FALLBACK, AND IT IS NOT A LESSER ONE. That block is the
 * model's own proposal quoted verbatim, and paraphrasing it is only honest
 * while the paraphrase is EXHAUSTIVE — every argument accounted for. That
 * rule stands; what changed under it is written next.
 *
 * EXHAUSTIVE BY CONSTRUCTION, NOT PER TOOL (nocx-n7xha). njn8s satisfied
 * the rule by writing a sentence for exactly one shape — `run` with the two
 * arguments its schema declares — and leaving every other shape the blob.
 * That reading was too narrow twice over. For `readScreen` the blob's only
 * content IS the session id nocx-vnzek had just taken off the tool-call
 * line and njn8s off the run sentence, so the one surface still printing
 * the handle was the one asking a person to decide. And a third argument
 * on `run` put the whole proposal back into JSON rather than adding one
 * line. A GENERIC renderer that lists EVERY parsed argument as a named row
 * is exhaustive by construction — nothing can be dropped, because nothing
 * is selected — and it is honest for tools nobody has written a sentence
 * for yet. So the arguments are rows now, the blob is kept for the case a
 * row list cannot describe (arguments that do not parse, or that are not an
 * object), and njn8s's `run` sentence is untouched: rows sit beside it.
 *
 * EVERY FACT IS A ROW (nocx-0mvpy.2). The machine, the tab, the directory,
 * the parsed arguments and the effect are all rows of the ONE fact list, in
 * that order, so a person reads where a call lands and what it can do at a
 * glance — the lead is one sentence, and the two paragraphs below the facts
 * say only what cannot be a row: what approving covers, and how wide an
 * answer reaches. The where and the effect are rows even when the arguments
 * do not parse: the blob is the fallback for the ARGUMENTS, and where a call
 * lands does not depend on them.
 *
 * WHERE THE CALL LANDS HAS ONE OWNER ON THIS SURFACE. The machine and the
 * tab are rows, so the argument that names the session is NOT also a row
 * whenever a pane can be named — the rows state it, once. Only when no pane
 * holds the session does that argument's row appear, and it says exactly
 * that. One statement either way — two would be two surfaces owning one
 * fact, and the loser goes on advertising what it can no longer deliver.
 *
 * AND A GUESS IS NOT A FACT (AD-5). The window now says which directory the
 * call lands in, which nothing on it said before. nocx distinguishes a cwd
 * an OSC 7 report confirmed from one a session was merely opened with, and
 * an approval window that printed the second as fact would lie at the exact
 * moment lying is most expensive — so both cases have their own words, on
 * the row, through the ONE derivation PaneManager.sessionWhere already
 * exists to be (a second injected callback could disagree with it). Neither
 * wording promises more than it knows: the directory is the pane's AS OF
 * NOW, and a shell can `cd` between the question and the answer. Binding an
 * effect to its preconditions is nocx-d6gn4.1 and is not claimed here.
 *
 * AND A FOURTH ANSWER, WHICH IS NOT A FOURTH WIDTH (nocx-4yjwk.1, design
 * §5.3). The three widths all answer "how long"; none of them moves the bound
 * that excluded a resource. So a call refused because a path fell outside a
 * row's scopes could be allowed `once` and would ask again on the next
 * identical call, for ever, because nothing widened what excluded it. When
 * the wire carries `outOfScope`, the question is that one, and `expand` is
 * the answer that settles it: it widens the effect row's scopes to cover the
 * resource that fell outside AND approves this call, as ONE act.
 *
 * The OFFER is read off the wire, never re-derived from `outOfScope.cause`.
 * The backend applies a widening, so the backend is what says whether it can
 * be given — the same rule that keeps the effect off this surface. Where the
 * bound is an immutable fence the backend sends no offer and a reason
 * instead, and the reason is on screen: a window that hit a bound and said
 * nothing about it would leave a person answering a question whose yes the
 * layer below refuses.
 *
 * AND THE SCRIPT A COMMAND NAMES IS SHOWN (nocx-872jc.3). `bash deploy.sh` is
 * eleven characters and the whole of its meaning is in a file this window said
 * nothing about, so approving it was approving a NAME. The file's current
 * contents are drawn beside the command, through the same viewer the rest of
 * this window uses, and labelled as what they are: a reading, not the thing
 * being approved. It changes nothing about the binding — what is
 * sent is byte for byte what it was — and it is not a scan: the bytes go to
 * the person, and reading them is theirs to do.
 *
 * What the surface must not overstate (design §7.2): approving covers the
 * call that is asking — it has NOT run, and no call after it in that response
 * will. It does NOT promise the domain is untouched: a permitted sibling
 * earlier in the same batch has already run. The sentence is on the surface,
 * where a person deciding reads it.
 */
import { For, Show } from 'solid-js'
import {
  ActionGroup,
  Badge,
  Button,
  CodeBlock,
  FactList,
  FileReadout,
  Prompt,
  Stack,
  type Fact,
  type FileReadoutOutcome,
} from './ui'
import { EFFECT_LABEL } from './effect-labels'
import { describeTarget, targetTierBadgeTone } from './ui/target-label'
import { t } from './i18n/locale-model'
import { codeBlockCopyWords } from './i18n/kit-labels'
import { fileReadoutLabels } from './i18n/kit-labels'
import type { AgentApprovalRequested } from './generated/agent.approvalRequested'
import type { AgentApprove } from './generated/agent.approve'

/** How far an answer reaches — the wire's own vocabulary, not a second one. */
type ApprovalScope = AgentApprove['scope']

/**
 * The two tools this window says something EXTRA about, named once each
 * (nocx-69sew).
 *
 * The window is generic — every proposal renders from `effect`, the parsed
 * arguments and the pane rows, and nothing here derives an effect from a
 * tool name (ADR-0028 decision 4 forbids that, and the header says so). Two
 * PRESENTATION branches are keyed on the name anyway, because they are
 * statements only true of one tool: the command carrier gets njn8s's
 * sentence and its verbatim block, and fetch.url gets the row saying the
 * call leaves this machine.
 *
 * Those two literals are the whole of the coupling, and they used to be a
 * silent one. `run` was renamed `session.run` in d71263ab; `if (ask().tool
 * !== 'run')` went on compiling, went on passing ten tests written from the
 * component, and every real command proposal fell through the branch — no
 * lead sentence, no command block, no variable expansion. Nothing could see
 * it: the wire type said `string`, so 'run' was as valid a comparand as any
 * other string, and the tests carried the component's own belief.
 *
 * `AgentApprovalRequested['tool']` is now a union generated from the
 * contract's enum, which a Go test holds equal to the declaration table
 * (TestApprovalRequestedToolEnumMatchesTheTable). So `satisfies` below fails
 * to compile the moment a name here stops being a name the backend can
 * send, and the comparisons that read these constants fail with it — a
 * rename cannot leave this file comparing against a dead string and a green
 * suite.
 */
const COMMAND_TOOL = 'session.run' satisfies AgentApprovalRequested['tool']
const NETWORK_TOOL = 'fetch.url' satisfies AgentApprovalRequested['tool']

/**
 * What the window keys its two by-name branches on, for the test that proves
 * the chain from this file to the declaration table is unbroken.
 */
export const TOOLS_THIS_WINDOW_NAMES = {
  command: COMMAND_TOOL,
  network: NETWORK_TOOL,
} as const

/**
 * The catalogue's words for why a standing answer is unavailable, keyed by
 * the CODE the backend sends (nocx-0mvpy.10).
 *
 * The backend used to send the sentence itself, so a Russian question read
 * `standing   the command uses an indirect wrapper or shell feature` — prose
 * no catalogue could reach. The wire now carries one of these codes and the
 * words are resolved here, exactly as `EFFECT_LABEL` does for the effect; the
 * English fallback is the sentence the backend used to send, unchanged.
 *
 * A code this build does not know falls back to its own translated generic
 * line, never to raw prose: a newer backend is a fact, and the person is owed
 * a sentence rather than that fact.
 */
type StandingRefusalCode = Exclude<AgentApprovalRequested['standing']['code'], ''>

/**
 * Typed by the generated union rather than by `string`, so a code ADDED to
 * the contract without words here is a compile error and a code removed
 * leaves a key nothing can reach — the same chain `COMMAND_TOOL` below holds
 * for tool names, applied to the vocabulary this row renders.
 */
const STANDING_REFUSAL_LABEL: Record<StandingRefusalCode, string> = {
  'no-effect': 'the question named no effect class',
  'no-invocation': 'the command has no complete invocation to show',
  'indirect-wrapper': 'the command uses an indirect wrapper or shell feature',
  'result-disclosure': 'standing answers are not offered for result disclosure',
}

const standingRefusalLabel = (code: string): string =>
  code in STANDING_REFUSAL_LABEL
    ? t(`approval.standing.${code}`, STANDING_REFUSAL_LABEL[code as StandingRefusalCode])
    : // A newer backend's code, this build's generic words — a key of its
      // own so the generic line is translated too, never the English literal.
      t('approval.standing.unknown', 'a standing answer cannot be offered for this question')

/** What the command's variables read as, as the backend derived it. */
type ExpansionFacts = NonNullable<NonNullable<AgentApprovalRequested['expansion']>>
type ExpansionPart = NonNullable<ExpansionFacts['parts']>[number]

/** One file the proposed command names, read as the question was asked. */
type ScriptReading = NonNullable<AgentApprovalRequested['scripts']>[number]

/**
 * What the command DOES with the file, in a person's words (nocx-872jc.3).
 *
 * The two verbs are not the same act and the difference is the kind a person
 * deciding is owed: `bash x.sh` starts a subprocess that ends, while
 * `source x.sh` runs the file in the shell the person is sitting in, so
 * everything it sets outlives it. The parser already distinguishes them —
 * internal/content routes source to the privilege-change effect row for
 * exactly this reason — and this is where that distinction reaches a reader.
 */
const SCRIPT_VERB_WORDS: Record<ScriptReading['verb'], string> = {
  execute: 'the command runs this file as a script',
  source: 'the command reads this file into the shell itself, so what it sets outlives it',
}

/**
 * One reading, as FileReadout's own four-way answer to "what is on screen".
 *
 * The mapping is a `switch` over the wire's closed union with no default, so
 * a fifth refusal fails this return type rather than rendering as a viewer
 * quietly showing nothing. And the wire's vocabulary is deliberately the
 * kit's, spelled the same because they are the same sentences about the same
 * facts, and FileReadout is the one place those sentences are written.
 */
const scriptOutcome = (reading: ScriptReading): FileReadoutOutcome => {
  switch (reading.refusal) {
    case '':
      return { kind: 'text', text: reading.text }
    case 'not-text':
      return { kind: 'not-text' }
    case 'too-large':
      return { kind: 'too-large', maxBytes: reading.maxBytes }
    case 'unreadable':
      // The backend's own sentence, verbatim. A fallback of ours here would
      // be a second author of "why this file is not on screen", and the two
      // would disagree the first day a new refusal arrived.
      return { kind: 'unreadable', message: reading.reason }
  }
}

/**
 * What a live shell said a program word IS (nocx-4h0m7.5). nocx does not read
 * anybody's rc files, so `ls` on the command line and `ls` on the PATH are
 * not the same claim — an alias or a function can make them differ, and this
 * is the one place a person is told which they are looking at.
 */
const PROGRAM_KIND_WORDS: Record<NonNullable<ExpansionFacts['programs']>[number]['kind'], string> =
  {
    alias: 'an alias in this shell, not the program of that name',
    function: 'a shell function, not the program of that name',
    builtin: "the shell's own builtin",
    file: 'the program of that name on the PATH',
    'not-found': 'not a command this shell knows',
  }

/**
 * One expansion, in the words a person reads. The three states are three
 * different facts and the surface keeps them apart deliberately: a value we
 * READ, a value we REFUSE to read because reading it would have an effect,
 * and a value we COULD NOT read at all. Merging the last two would tell
 * somebody their shell had been consulted when it had not.
 */
const expansionRowValue = (part: ExpansionPart): string => {
  switch (part.state) {
    case 'expanded':
      // A glob can match an enormous number of paths, so the count is the
      // fact and the paths are a sample beside it — never 143 paths inline.
      return part.count ? `${part.count} paths — ${part.value}` : (part.value ?? '')
    case 'unsafe':
      return 'left exactly as written'
    case 'unasked':
      return 'not read'
  }
}

const expansionRowNote = (part: ExpansionPart, facts: ExpansionFacts): string | undefined => {
  switch (part.state) {
    case 'expanded':
      return 'as the shell reads it now'
    case 'unsafe':
      return part.reason
    case 'unasked':
      return facts.reason || 'no shell could be asked for this value'
  }
}

/** One argument the window states as machine output rather than as a row:
 *  the model's own key, and the value it rendered to. */
type ArgumentBlock = { name: string; value: string }

/**
 * Whether a rendered argument value is machine text rather than a fact.
 *
 * A newline is the whole of the test, and it is asked of the VALUE because
 * that is where the property lives. The reason a long argument cannot be a row
 * is not what it is called; it is that it is several lines of machine text,
 * and a fact list states a value as one line beside its name, so a body of
 * instructions arrives looking like a caption on `name` and `description`. FactList's own header names the carve-out this
 * implements: a value that needs a code block is not a fact in a list, it is
 * a CodeBlock beside one.
 *
 * A list of known keys was the obvious alternative and it is wrong twice
 * over. It says nothing about the next tool's multi-line argument — the
 * second one would read as a caption until somebody noticed and added its
 * name here — and it would put this surface back in the business of knowing
 * what each tool's arguments mean, which is exactly what the exhaustive loop
 * below was built to stop doing.
 */
const isMachineText = (value: string): boolean => value.includes('\n')

/** SHA-256 of the empty string: the digest a proposal carries when its stdin
 *  is empty. A hash of nothing is not a fact a person deciding can read, and
 *  on the first screen it is a wall of hex that says "no input" — which the
 *  absence of an input row already says (ALX-3501 round 4). A non-empty
 *  stdin keeps its hash: there the digest is the only handle on bytes the
 *  command will read. */
const EMPTY_STDIN_SHA256 = 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855'

/** The bytes that make a shell read a token as more than one word, or as
 *  syntax rather than data — the set `shellintegration.needsQuoting`
 *  (internal/shellintegration/placeholders.go) wraps in quotes.
 *
 *  WHITESPACE IS NOT IN THIS SET, deliberately. The comparison below is exact
 *  — `argv.join(' ')` reproduces single spaces between words and nothing else
 *  — so a tab or a double space in the command already breaks the equality
 *  without a character test, and including whitespace here would make every
 *  multi-word command "syntactic", hiding nothing at all.
 *
 *  This is a CHARACTER test, never a reading of the command: nothing here
 *  splits a command line, because the program word on a permission surface is
 *  the backend's answer (`policy.classify`, AD-8). */
const SHELL_SYNTAX = /['"\\$`;&|()<>*?[#~]/

export interface AgentApprovalPromptProps {
  open: boolean
  /** The question as the backend sent it — the full binding plus the ask. */
  ask: AgentApprovalRequested
  /** The decision is in flight; the buttons are disabled. */
  busy: boolean
  /**
   * The person's answer: a direction and a width, in one act. One callback
   * rather than six, because the caller's job is to put both on the wire and
   * a surface that split them would invite a call site that forgot one.
   */
  onDecide: (approved: boolean, scope: ApprovalScope) => void
  /** Where a session IS, to a person: the pane's own display title, the
   *  machine its active domain is talking to (`user@host`, or '' for a local
   *  shell — the words for "here" are this surface's, not the pane layer's),
   *  and the directory it is in ('' when it has none to report).
   *  `cwdVerified` says whether an OSC 7 report confirmed that directory or
   *  it is only the one the session was opened with (AD-5); the two travel
   *  together because this surface must word them differently.
   *  Null when no pane in this window holds it, and then the prompt names
   *  the fact rather than printing the id back. Absent in a bare-bones
   *  embedding, which is the same case. */
  sessionWhere?: (
    sessionId: string,
  ) => { tab: string; machine: string; cwd: string; cwdVerified: boolean } | null
  /** Clipboard operation injected by the application composition root. */
  copy?: (text: string) => Promise<void>
}

/** The question's own title, resolved where it is read.
 *
 *  A Record built here at module evaluation would be a snapshot of the
 *  language the app started in: the catalogue is switched after this module
 *  is imported (main.tsx bootstraps the locale once the window is up), so a
 *  `t()` in a module-level literal freezes English onto a Russian start.
 *  Everything below that renders a string resolves it during render, which
 *  is what makes a switch re-render it. */
const titleFor = (reason: AgentApprovalRequested['reason']): string =>
  reason === 'egress'
    ? t('approval.title.egress', 'A tool result contained secret-shaped material')
    : t('approval.title.policy', 'This action needs your approval')

/**
 * The three widths, narrowest first, in the order both groups read.
 *
 * `once` leads because it is the answer a hurried person should land on: it
 * decides this proposal and commits to nothing. It is also what the prompt
 * focuses on open, since Prompt puts the caret on the first enabled button.
 */
/** Built per call, never once: the labels are translations, and a literal
 *  evaluated at module load keeps the startup language for the life of the
 *  process (see [titleFor]). */
const scopes = (): ReadonlyArray<{ scope: ApprovalScope; label: string }> => [
  { scope: 'once', label: t('approval.scope.once', 'once') },
  // "in this session", never "in this pane": the permission binds to the
  // terminal session, so restarting the shell is a new session and the
  // question comes back. Naming the pane would promise a lifetime it has not.
  { scope: 'session', label: t('approval.scope.session', 'in this session') },
  { scope: 'always', label: t('approval.scope.always', 'always') },
]

/**
 * The narrow answer covers this proposal. A command's standing answer carries
 * the backend's exact canonical invocation; a non-command answer covers the
 * effect row already sent on the wire. The surface never derives an effect
 * from arguments or the tool name.
 *
 * EXPORTED because the Assistant permissions page lists the answers this
 * prompt saved (nocx-hvb3r), and the sentence a person is shown on the page
 * must be character for character the one they agreed to here. Two builders
 * for one sentence would drift apart on the day one of them was reworded,
 * and the page would then describe an answer the person never gave.
 */
export const approvalScopeCoverage = (
  scope: ApprovalScope,
  standing: AgentApprovalRequested['standing'],
  effectLabel: string,
) => {
  const covered = standing.rule || effectLabel
  // EVERY BRANCH IS ONE WHOLE TRANSLATED SENTENCE (ALX-3501 round 4). The
  // four were English literals glued to translated scope words, so a Russian
  // prompt read `Allow один раз — this proposal only`: half a sentence in each
  // language. The rule/effect inside a branch is DATA (a canonical
  // invocation or the effect row's own name), which is why it travels as a
  // placeholder rather than being concatenated here — a language that puts it
  // in another place inside the sentence can say so in its own catalogue
  // entry. The English wording is unchanged, character for character: this
  // function also builds the sentence a saved answer is reported with.
  switch (scope) {
    case 'once':
      return t('approval.coverage.once', 'this proposal only')
    case 'session':
      return t('approval.coverage.session', '{covered} — until this terminal session ends', {
        covered,
      })
    case 'always':
      return t('approval.coverage.always', '{covered} — in every session, from now on', {
        covered,
      })
    case 'expand':
      // The widening does not save an invocation rule, so it does NOT read
      // `standing.rule`: what it edits is the effect ROW's scopes, and the
      // row is named by its effect. The resource it grows to cover is named
      // by the label beside this sentence, so "it" here is that resource and
      // never anything the surface derived for itself.
      return t(
        'approval.coverage.expand',
        '{effect} may then reach it, in every session, from now on',
        { effect: effectLabel },
      )
  }
}

/**
 * The verb an answer is given with. Two spellings of "Allow" would be two
 * vocabularies for one act — the buttons say it, the aria labels repeat it,
 * and the receipt afterwards has to say the same word or the person cannot
 * tell that it is reporting what they clicked.
 */
const approvalAnswerVerb = (approved: boolean) =>
  approved ? t('approval.verb.allow', 'Allow') : t('approval.verb.deny', 'Deny')

/**
 * One label builder for every answer, because two would be two spellings of
 * one concept. `expand` is not a fourth WIDTH — the three widths answer "how
 * long", and this one answers "over what" — so its words are built from the
 * resource that fell outside rather than looked up in [scopes].
 */
const approvalAnswerLabel = (verb: string, scope: ApprovalScope, wideningResource = '') =>
  scope === 'expand'
    ? t('approval.answer.expand', '{verb} and widen to {resource}', {
        verb,
        resource: wideningResource,
      })
    : // The verb and the width are each translated whole (they are catalogue
      // entries, never English prose), and the space between them is the one
      // thing this composes — a Russian button reads «Разрешить один раз».
      `${verb} ${scopes().find((candidate) => candidate.scope === scope)?.label ?? scope}`

/**
 * The WHOLE of one answer in one sentence: the direction and how far it
 * reaches. It is what the buttons' aria labels read, and — with "Saved:" in
 * front of it — what the receipt afterwards says, so the sentence a person is
 * told they configured is character for character the sentence they chose.
 */
const approvalAnswerSentence = (
  verb: string,
  scope: ApprovalScope,
  standing: AgentApprovalRequested['standing'],
  effectLabel: string,
  wideningResource = '',
) =>
  `${approvalAnswerLabel(verb, scope, wideningResource)} — ${approvalScopeCoverage(scope, standing, effectLabel)}`

/**
 * What a SAVED standing answer says it did (nocx-2019q). No second
 * sentence-builder: the whole line is the answer's own sentence with one word
 * in front of it, so it cannot drift from the button that produced it — and
 * when the button's words change, this changes with them.
 *
 * `Saved`, not `Allowed`: what the line reports is not that the call went
 * through — the person watched that — but that something was written down
 * which will govern calls nobody is looking at yet.
 */
export const standingAnswerReceipt = (
  approved: boolean,
  scope: ApprovalScope,
  /** The canonical invocation the answer covers, exactly as the question
   *  offered it; empty for a non-command answer, whose coverage is the row. */
  rule: string,
  effectLabel: string,
) =>
  `Saved: ${approvalAnswerSentence(
    approvalAnswerVerb(approved),
    scope,
    // The coverage builder reads a standing OFFER, because that is the shape
    // the question arrives in and the shape the buttons hold. A receipt has
    // only the two facts inside it, so it says so here rather than making
    // every caller assemble an offer for an answer already given.
    { available: true, rule, code: '' },
    effectLabel,
  )}`

export function AgentApprovalPrompt(props: AgentApprovalPromptProps) {
  const ask = () => props.ask
  // The catalogue's own words for the effect, with `EFFECT_LABEL` as the
  // English fallback it has always been beside the permissions page
  // (`perms.effect.*`) — one vocabulary, translated once (ALX-3501 round 4:
  // a Russian prompt showed `effect: read and inspect`).
  const effectLabel = () => t(`perms.effect.${ask().effect}`, EFFECT_LABEL[ask().effect])
  const title = () =>
    ask().operationId
      ? t('approval.serverPanel.title', 'Allow Server Panel action?')
      : titleFor(ask().reason)

  /** What a pane says about a session, through the ONE derivation the tab
   *  strip and the tool-call line read. Null when nothing on screen holds
   *  it — never the id, which is what this exists to keep off the surface. */
  const paneOf = (sessionId: string) => props.sessionWhere?.(sessionId) ?? null

  /** Where this call lands, when the resource is a session and a pane can
   *  say. Null otherwise — for a path, whose id is already the person's own
   *  word, and for a session nothing on screen holds. */
  const where = () => {
    const res = ask().resource
    if (!res || res.kind !== 'session') return null
    return paneOf(res.id)
  }

  /** The product's words for the machine a landed call touches. A local
   *  shell has no host, and '' is that fact — "this machine" is what a
   *  person calls it, and saying nothing there would leave the one question
   *  the sentence exists to answer unanswered. */
  const machineWords = (machine: string) => machine || 'this machine'

  /**
   * How the command is introduced, which is a matter of TENSE and not of
   * taste. A policy question is asked BEFORE the call: the command has not
   * run, and "wants to run" is the whole point of the prompt. An egress
   * question is asked AFTER it: the gate screens a tool RESULT, so the
   * command is already behind us and the thing being decided is whether what
   * it printed may leave for the provider. Saying "wants to run" there would
   * misreport what has already happened to the machine.
   */
  const runLead = () => {
    if (ask().reason !== 'egress') {
      return ask().operationId
        ? t('approval.serverPanel.command', 'Server Panel wants to run this command')
        : 'The assistant wants to run this command'
    }
    // "ran", unconditionally: the where used to hang off this sentence and
    // gave "ran" nowhere to land without a pane to name; the machine and the
    // tab are rows now, so the sentence stands alone either way.
    return 'The command that produced it ran'
  }

  /**
   * The model's proposal as an object, or null when it is not one — it did
   * not parse, or it parsed to an array or a scalar. Null means the
   * ARGUMENTS cannot be described as rows, and that is where the verbatim
   * blob survives: quoting what we cannot restate is honest, and inventing
   * rows for it would not be. The pane's rows and the effect do not depend
   * on this — they render beside the blob either way.
   */
  const parsedArguments = (): Record<string, unknown> | null => {
    let parsed: unknown
    try {
      parsed = JSON.parse(ask().arguments)
    } catch {
      return null
    }
    if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return null
    return parsed as Record<string, unknown>
  }

  /**
   * The command a `run` proposal proposes — njn8s's sentence, kept.
   *
   * The key-count gate is gone (nocx-n7xha): it existed so a third argument
   * could not vanish from the question, and the rows below now guarantee
   * that directly for every argument the sentence does not itself state. An
   * empty or non-string command is still no sentence — there is nothing to
   * put in the block — and then the command is simply one of the rows.
   */
  const proposedCommand = () => {
    if (ask().tool !== COMMAND_TOOL) return null
    const command = parsedArguments()?.command
    return typeof command === 'string' && command !== '' ? command : null
  }

  /**
   * What the command's variables read as — present only for a command
   * proposal the backend derived it for. It sits BESIDE the verbatim
   * command and never replaces it: the string in `arguments` is what runs
   * (nocx-y47mi SETTLED 1), and this window is the one place a person can
   * see what `$HOME` currently is before staking an `rm -rf` on it.
   */
  const expansion = (): ExpansionFacts | null => ask().expansion ?? null

  /**
   * The expanded form, shown only when it says something the verbatim line
   * does not. A command whose variables were all refused or unreadable
   * expands to itself, and a second identical code block would read as a
   * claim that something was resolved when nothing was.
   */
  const expandedCommand = (): string | null => {
    const facts = expansion()
    if (!facts || facts.command === '' || facts.command === proposedCommand()) return null
    return facts.command
  }

  /**
   * Every file the command names, read now (nocx-872jc.3). Empty is the
   * ordinary case and draws NOTHING — not a heading, not an empty viewer:
   * an affordance beside a command that names no file would read as "we
   * looked and there was nothing to show", which is a claim, and a command
   * that names none is not a command anything was looked for in.
   */
  const scripts = (): readonly ScriptReading[] => ask().scripts ?? []
  /**
   * The arguments the window has ALREADY stated, which are therefore not
   * repeated as rows. Derived from what is actually rendered rather than
   * from the tool name: `run`'s block states `command`, and the machine and
   * tab rows state the session whenever a pane can be named — with no pane
   * to name, the session argument still owes the person a row.
   */
  const statedInTheWindow = (): ReadonlySet<string> => {
    const keys = new Set<string>()
    if (proposedCommand() !== null) keys.add('command')
    if (where() !== null) keys.add('sessionId')
    return keys
  }

  /** One argument's value, in the product's words where the product has
   *  them. A `sessionId` that reaches the rows is one the machine and tab
   *  rows did not state — almost always a pane no one can name, but the row
   *  says what it finds either way, derived from the value and never
   *  assumed from where()'s resource. Everything else is the model's own
   *  value, a string as itself and anything else as the JSON it arrived as,
   *  which is exact and never a paraphrase. */
  const argumentValue = (key: string, value: unknown): string => {
    if (key === 'sessionId' && typeof value === 'string') {
      const pane = paneOf(value)
      return pane
        ? `${pane.tab} on ${machineWords(pane.machine)}`
        : 'a session no tab in this window holds'
    }
    return typeof value === 'string' ? value : (JSON.stringify(value) ?? String(value))
  }

  /**
   * The state a conditional write is fenced to, in a person's words
   * (nocx-e6kmg.46).
   *
   * `expect` is NOT an argument the model supplied: it is nocx's own pre-read
   * of the file — the evidence that the write will not land on top of a change
   * nobody saw. It arrives as the Go struct the host compares against,
   * `{"Version":{"Size":…,"MtimeNs":…,"SHA256":"…"},"Absent":false}`, and
   * the fact list drew it verbatim: the first screen a person accepts a write
   * on read as a debug dump — a nanosecond stamp, a hash nobody can check by
   * eye — beside the word `Effect`.
   *
   * What a person deciding can act on is WHICH state the write is fenced to, so
   * that is the fact; the size, the stamp and the digest are the machine's
   * spelling of it and are left out. The note carries the condition — the write
   * can be refused — on the row it qualifies, where it cannot drift away from
   * the value it qualifies.
   *
   * A shape this window does not know (an older or newer backend) returns null
   * and is stated as it arrived, under the model's own key: exact and
   * unparaphrased, which is what every unknown argument gets.
   */
  const expectationFact = (value: unknown): Fact | null => {
    // A record and nothing else: an array is an object by `typeof`, and it
    // would have been stated as "the version read a moment ago" (review of
    // nocx-e6kmg.46). Nor is a shape one of the two fences below a fence at
    // all — `{"Absent":true,"Version":{…}}` names two contrary conditions, and
    // restating it in product words would pick one of them to be true.
    if (typeof value !== 'object' || value === null || Array.isArray(value)) return null
    const fence = value as { Absent?: unknown; Version?: unknown }
    const name = t('approval.fact.expect', 'Expected version')
    if (fence.Absent === true && (fence.Version === null || fence.Version === undefined)) {
      return {
        name,
        value: t('approval.expect.absent', 'a file that is not there yet'),
        note: t(
          'approval.expect.absentNote',
          'if something is at that path when the write lands, nothing is saved',
        ),
      }
    }
    if (
      fence.Absent === false &&
      typeof fence.Version === 'object' &&
      fence.Version !== null &&
      !Array.isArray(fence.Version)
    ) {
      return {
        name,
        value: t('approval.expect.version', 'the version read a moment ago'),
        note: t(
          'approval.expect.versionNote',
          'if the file has changed since it was read, nothing is saved',
        ),
      }
    }
    return null
  }

  /**
   * The parsed arguments the window does not already state, split into the
   * two ways it can state one: a row of the fact list, or a block beside it
   * (nocx-m40iw). Both halves keep the model's own order and the model's own
   * key.
   *
   * ONE walk and ONE partition. Two derivations — a rows function and a
   * blocks function, each re-walking `Object.entries` and each re-applying
   * the predicate — would be two owners of a single rule, and the first day
   * they disagreed an argument would be stated twice or vanish from the
   * question altogether. Exhaustiveness is what the arguments are owed, and
   * a partition computed once is what keeps it true by construction: every
   * argument lands in exactly one half.
   */
  /**
   * An argument the window already states in a better form, or one whose
   * value carries nothing on this screen (ALX-3501 round 4; argv corrected
   * twice — the review's cases, then the AD-8 gate).
   *
   * `argv` beside a command block is the same command in another spelling and
   * adds nothing — but it is dropped only when comparing the two as STRINGS
   * proves it: a non-empty array of non-empty words with no whitespace inside
   * any of them, a command that carries no byte the shell would have had to
   * quote, and `join(' ')` equal to the command character for character.
   *
   * THE COMMAND LINE IS NOT SPLIT HERE. The first version asked whether each
   * word appeared somewhere in the block — true of a reordered argv, of a
   * prefix, of an argv whose wrapper the sentence dropped, and of an empty
   * array. The version that replaced it tokenized the command, which is a
   * second READING of a command on a permission surface: the program word is
   * the backend's answer (`policy.classify`, AD-8;
   * `policy-explain-is-not-reimplemented.test.ts` refuses that shape). With an
   * exact join, every case the review named stays visible by construction —
   * a reordered argv, a prefix, a dropped wrapper and an empty array all fail
   * `join(' ') === command`.
   *
   * `stdinSha256` is dropped only for the digest of empty input; a hash of
   * real bytes is the one handle a person has on what the command will read.
   */
  const redundantArgument = (key: string, value: unknown): boolean => {
    if (key === 'stdinSha256') return value === EMPTY_STDIN_SHA256
    if (key !== 'argv' || !Array.isArray(value) || value.length === 0) return false
    if (!value.every((word) => typeof word === 'string' && word !== '' && !/\s/.test(word))) {
      return false
    }
    const command = proposedCommand()
    if (command === null || SHELL_SYNTAX.test(command)) return false
    return (value as string[]).join(' ') === command
  }

  const partitionedArguments = (): { rows: Fact[]; blocks: ArgumentBlock[] } => {
    const rows: Fact[] = []
    const blocks: ArgumentBlock[] = []
    const args = parsedArguments()
    if (args === null) return { rows, blocks }
    const stated = statedInTheWindow()
    for (const [key, value] of Object.entries(args)) {
      if (stated.has(key)) continue
      if (redundantArgument(key, value)) continue
      // A fact nocx minted itself is stated in the product's words under the
      // product's name, before the model's own arguments are considered
      // (nocx-e6kmg.46): `expect` is the backend's pre-read, not a word the
      // model used, so it neither keeps the model's key nor arrives as JSON.
      if (key === 'expect') {
        const fence = expectationFact(value)
        if (fence !== null) {
          rows.push(fence)
          continue
        }
      }
      const rendered = argumentValue(key, value)
      if (isMachineText(rendered)) blocks.push({ name: key, value: rendered })
      else rows.push({ name: key, value: rendered })
    }
    return { rows, blocks }
  }

  const targetLabel = () => {
    const pane = where()
    if (pane !== null) return describeTarget(pane.machine)
    const panelHost = ask().panelHost
    if (panelHost) return describeTarget(panelHost)
    return null
  }

  /**
   * The facts of this call, each its own row (nocx-0mvpy.2): where it lands
   * — the pane's machine, tab and directory — then every parsed argument
   * the window does not already state, in the model's own order and under
   * the model's own names, then what the call can do.
   *
   * Exhaustive by construction — the partition above selects nothing, it only
   * decides WHERE each argument is stated, so nothing can be dropped. An
   * argument this surface has never heard of is a row with the key the model
   * used, which is the honest name for it, unless its value is machine text,
   * in which case it is a block under this list under the same key.
   */
  const facts = (): Fact[] => {
    const rows: Fact[] = []
    const pane = where()
    if (pane !== null) {
      rows.push({
        // One mono key per fact, like every row in this column (nocx-n7xha):
        // a spaced English phrase beside the model's own argument keys would
        // read as a different kind of thing. `machine` is the pane's word
        // for where the call lands (`user@host`, or the product's "this
        // machine" for a local shell), `tab` the pane's display title, and
        // `effect` the wire's own field name.
        // The fixed rows are named in the person's language; an ARGUMENT row
        // keeps the model's own key (ALX-3501 round 4: a Russian prompt read
        // `machine`/`tab`/`cwd`/`effect` in Latin beside translated prose).
        name: t('approval.fact.machine', 'Host'),
        value: machineWords(pane.machine),
      })
      rows.push({
        name: t('approval.fact.tab', 'Source'),
        value: pane.tab,
      })
      if (pane.cwd !== '') {
        rows.push({
          // `cwd`, not "working directory": this column is ONE vocabulary or
          // it is none. Every other row is an argument under the model's own
          // key — `sessionId`, `path` — in mono, and a spaced English phrase
          // beside them reads as a different kind of thing and pulls the eye
          // off the values, which are what a person is deciding on. `cwd` is
          // also the word nocx already uses for this fact everywhere else:
          // the block header's chip, the ledger's own column, SubmitEntry.
          // (nocx-n7xha follow-up.)
          name: t('approval.fact.cwd', 'Directory'),
          value: pane.cwd,
          // Two wordings, because nocx knows the difference and this window
          // is where pretending otherwise costs most (AD-5). Both say "as of
          // now": the pane's directory is what it is when the question is
          // asked, and nothing here binds it to the moment of the answer.
          note: pane.cwdVerified
            ? "the tab's directory as of now, reported by the shell"
            : "the tab's directory as of now, and the shell has not confirmed it",
        })
      }
    }
    // Only the ARGUMENTS are partitioned, and only they should be. The pane's
    // rows above and the expansion's rows below are single-line by
    // construction — a machine name, a tab title, a directory, one word of a
    // command and what it resolves to — so asking them whether they are
    // machine text would be answering a question none of them can raise.
    rows.push(...partitionedArguments().rows)
    // What the command's variables read as (nocx-4h0m7.5), as rows of the
    // ONE fact list — the assignments the command makes to itself first,
    // because they change what every expansion below them means, then each
    // expansion, then what each program word actually is.
    const exp = expansion()
    if (exp !== null) {
      for (const assignment of exp.assignments ?? []) {
        rows.push({
          name: assignment.name,
          value: assignment.value,
          note: 'the command sets this itself for this command, so the shell’s value is not what it reads',
        })
      }
      for (const part of exp.parts ?? []) {
        rows.push({
          name: part.text,
          value: expansionRowValue(part),
          note: expansionRowNote(part, exp),
        })
      }
      for (const program of exp.programs ?? []) {
        rows.push({
          name: program.word,
          value: PROGRAM_KIND_WORDS[program.kind],
          note: program.target || undefined,
        })
      }
    }
    if (ask().reason === 'policy' && ask().tool === NETWORK_TOOL) {
      rows.push({
        name: t('approval.fact.network', 'Network'),
        value: t('approval.network.reaches', 'reaches the network from this machine'),
      })
    }
    if (ask().reason === 'policy' && !ask().standing.available && ask().standing.code !== '') {
      rows.push({
        // Named by the catalogue, like every fact nocx mints itself: the
        // model's own argument keys stay the model's, and a product row
        // written in Latin beside them read as a different kind of thing
        // (nocx-e6kmg.46).
        name: t('approval.fact.standing', 'Standing answer'),
        // The code is the fact; the words are this surface's, in the
        // question's language. `reason` is the backend's log line and is
        // deliberately not on the wire (nocx-0mvpy.10).
        value: standingRefusalLabel(ask().standing.code),
      })
    }
    if (ask().reason === 'policy') {
      rows.push({
        // The effect is a row only for a policy question: an egress ask is
        // about what a result may do, not about the call that already
        // happened. The value is EFFECT_LABEL's — the ONE owner of the words.
        name: t('approval.fact.effect', 'Effect'),
        value: effectLabel(),
      })
    }
    return rows
  }

  const egressIntro = () => {
    if (ask().reason !== 'egress') return ''
    return ask().wasError
      ? 'The tool failed, and its error mentioned secret-shaped material. Nothing was sent to the model provider.'
      : 'A tool result contained secret-shaped material. Nothing was sent to the model provider.'
  }

  /**
   * A standing answer is offered only when the backend supplied a binding it
   * can save: a canonical invocation for a command or an effect row for a
   * non-command proposal. The button repeats that binding's coverage without
   * reconstructing one from arguments.
   */
  const offeredScopes = (approved: boolean) =>
    scopes().filter(
      ({ scope }) =>
        scope === 'once' ||
        (ask().standing.available && (!ask().operationId || (approved && scope === 'always'))),
    )

  /**
   * The fact that a resource fell outside a bound, or null when nothing did
   * — the ordinary question, which this whole section leaves untouched.
   */
  const outOfScope = () => ask().outOfScope ?? null

  /**
   * Whether the widening answer may be OFFERED, read off the wire and never
   * re-derived from `cause`. The backend is what applies a widening, so the
   * backend is what says whether it can be given: a surface that inferred
   * "row-scope means offer" would put a yes on screen that the layer below
   * refuses, which is the failure this whole shape exists to remove (design
   * §5.3, ADR-0028 decision 4 — the effect never comes from this side).
   */
  const wideningOffered = () => outOfScope()?.widening.available === true

  /**
   * Why no widening can be offered, when the backend said so — an immutable
   * fence, most often. A person who can see that a bound was hit is owed the
   * fact that this window cannot move it; the alternative is a question they
   * answer and a call that fails anyway.
   */
  const wideningRefused = () => {
    const fact = outOfScope()
    if (fact === null || fact.widening.available) return ''
    return fact.widening.reason
  }

  /** The resource the row would have to grow to cover, in the backend's own
   *  words. The surface prints the id it was given and derives nothing from
   *  the arguments — the widening is applied from the QUESTION. */
  const wideningResource = () => outOfScope()?.resource.id ?? ''

  /** The kit builders above, bound to this question's own facts. */
  const answerLabel = (verb: string, scope: ApprovalScope) =>
    approvalAnswerLabel(verb, scope, wideningResource())

  const answerAriaLabel = (verb: string, scope: ApprovalScope) =>
    approvalAnswerSentence(verb, scope, ask().standing, effectLabel(), wideningResource())

  const group = (approved: boolean, verb: string, variant: 'primary' | 'danger') => (
    <ActionGroup
      ariaLabel={
        approved
          ? t('approval.group.allow', 'Allow this action')
          : t('approval.group.refuse', 'Refuse this action')
      }
    >
      <For each={offeredScopes(approved)}>
        {({ scope }) => {
          const exactPanelAnswer = () => Boolean(ask().operationId) && scope === 'always'
          const label = () =>
            exactPanelAnswer()
              ? t('approval.serverPanel.allowExact', 'Always allow this exact command')
              : answerLabel(verb, scope)
          return (
            <Button
              variant={scope === 'once' ? variant : 'default'}
              secondary={`— ${approvalScopeCoverage(scope, ask().standing, effectLabel())}`}
              disabled={props.busy}
              ariaLabel={
                exactPanelAnswer()
                  ? `${label()} — ${ask().standing.rule}`
                  : answerAriaLabel(verb, scope)
              }
              onClick={() => props.onDecide(approved, scope)}
            >
              {label()}
            </Button>
          )
        }}
      </For>
    </ActionGroup>
  )

  return (
    <Prompt
      open={props.open}
      // Escape and a click on the scrim are the NARROWEST refusal. Dismissing
      // a question is not answering it for every call to come.
      onClose={() => props.onDecide(false, 'once')}
      ariaLabel={title()}
      placement="top-sheet"
      // THE PERSON MAY ANSWER IN WORDS INSTEAD (nocx-a62cl.6.2, ADR-anntnxdj
      // decision 4): typing a message into the composer declines this call
      // with their text as the reason and reaches the agent as a steer. A
      // modal scrim would make that impossible — it eats the click on the
      // composer and the focus guard takes the keyboard back — so the
      // ASSISTANT's question owns its panel and nothing else.
      //
      // A SERVER PANEL QUESTION OWNS THE WINDOW (ALX-3501 round 4). The one
      // reason for the non-modal shape is the composer, and a sentence typed
      // there goes to the assistant — it cannot answer a panel operation. Left
      // non-modal, the panel's question let a rail click switch the tab
      // underneath it, so the question hung over Docker and Logs while its own
      // tab was gone. Nothing is lost by being modal here: the panel operation
      // has two buttons, and Escape is the narrow refusal.
      modal={Boolean(props.ask.operationId)}
      title={title()}
      density="compact"
      actionsLayout={ask().reason === 'egress' ? 'row' : 'stacked'}
      actions={
        <Show
          when={ask().reason === 'policy'}
          fallback={
            <>
              <Button
                variant="primary"
                secondary={`— ${approvalScopeCoverage('once', ask().standing, effectLabel())}`}
                disabled={props.busy}
                ariaLabel={answerAriaLabel(approvalAnswerVerb(true), 'once')}
                onClick={() => props.onDecide(true, 'once')}
              >
                {t('approval.allowOnce', 'Allow once')}
              </Button>
              <Button
                variant="danger"
                secondary={`— ${approvalScopeCoverage('once', ask().standing, effectLabel())}`}
                disabled={props.busy}
                ariaLabel={answerAriaLabel(approvalAnswerVerb(false), 'once')}
                onClick={() => props.onDecide(false, 'once')}
              >
                {t('approval.denyOnce', 'Deny once')}
              </Button>
            </>
          }
        >
          <>
            {group(true, approvalAnswerVerb(true), 'primary')}
            {group(false, approvalAnswerVerb(false), 'danger')}
            {/*
              The widening answer sits LAST, in a group of its own, and that
              placement is the argument. It belongs to neither row: it is
              broader than `always` in the axis it moves — it edits the effect
              row's own scopes, which is administration and not a width — and
              narrower in another, since it grows the row by exactly the one
              resource that fell outside. Putting it in the Allow row would
              read as a fourth width and would sit where a hurried person's
              eye already is; last and named is where a deliberate answer
              belongs. It is never focused on open either way, because Prompt
              puts the caret on the first enabled button and that is still
              `Allow once` (the reason [scopes] leads with it).

              There is no Deny twin: a widening is an approval, and the wire
              refuses `expand` on a decline. Denying is what the Deny row
              already does.
            */}
            <Show when={wideningOffered()}>
              <ActionGroup
                ariaLabel={t(
                  'approval.allowWiden.aria',
                  'Allow this action and widen what it may reach',
                )}
              >
                <Button
                  variant="default"
                  secondary={`— ${approvalScopeCoverage('expand', ask().standing, effectLabel())}`}
                  disabled={props.busy}
                  ariaLabel={answerAriaLabel(approvalAnswerVerb(true), 'expand')}
                  onClick={() => props.onDecide(true, 'expand')}
                >
                  {answerLabel(approvalAnswerVerb(true), 'expand')}
                </Button>
              </ActionGroup>
            </Show>
          </>
        </Show>
      }
    >
      <Stack>
        <Show when={ask().operationId && ask().panelHost}>
          <p>
            {t('approval.serverPanel.host', 'Server Panel on {host}', { host: ask().panelHost! })}
          </p>
        </Show>
        <Show when={ask().reason === 'egress'}>
          <p>{egressIntro()}</p>
        </Show>
        <Show
          when={parsedArguments()}
          fallback={
            <>
              <p>
                {ask().operationId
                  ? t('approval.serverPanel.action', 'Server Panel is asking to call')
                  : t('approval.askingTool.withArgs', 'The assistant is asking to call')}{' '}
                <strong>{ask().tool}</strong>{' '}
                {t('approval.askingTool.argsTail', 'with these arguments:')}
              </p>
              <CodeBlock
                copy={{ ...codeBlockCopyWords(), write: props.copy! }}
                ariaLabel={t('approval.arguments.aria', 'Arguments of {tool}', {
                  tool: ask().tool,
                })}
              >
                {ask().arguments}
              </CodeBlock>
            </>
          }
        >
          <Show
            when={proposedCommand()}
            fallback={
              <p>
                {ask().operationId
                  ? t('approval.serverPanel.action', 'Server Panel is asking to call')
                  : t('approval.askingTool.plain', 'The assistant is asking to call')}{' '}
                <strong>{ask().tool}</strong>.
              </p>
            }
          >
            {(command) => (
              <>
                <p>{runLead()}:</p>
                <CodeBlock
                  copy={{ ...codeBlockCopyWords(), write: props.copy! }}
                  ariaLabel={t('approval.commandAbout.aria', 'The command this question is about')}
                >
                  {command()}
                </CodeBlock>
                {/*
                  The expanded form sits BESIDE the verbatim one and is
                  labelled as a reading, never as the thing that runs
                  (nocx-4h0m7.5). Substituting it into the submission was
                  considered and refused: a rewritten command can behave
                  differently through our own fault — re-quoting a value
                  that contains quotes or newlines, or a command that meant
                  to be re-evaluated later — so what is sent is byte-for-byte
                  the block above.
                */}
                <Show when={expandedCommand()}>
                  {(expanded) => (
                    <>
                      <p>
                        {t(
                          'approval.expanded.lead',
                          'With its variables as the shell reads them now. This is what the command means, not what is sent — the line above is what runs, exactly as written:',
                        )}
                      </p>
                      <CodeBlock
                        copy={{ ...codeBlockCopyWords(), write: props.copy! }}
                        ariaLabel={t(
                          'approval.commandNow.aria',
                          'The same command with its variables read as the shell reads them now',
                        )}
                      >
                        {expanded()}
                      </CodeBlock>
                    </>
                  )}
                </Show>
                <Show when={expansion()?.asked === false && (expansion()?.reason ?? '') !== ''}>
                  <p>{expansion()?.reason}</p>
                </Show>
              </>
            )}
          </Show>
        </Show>
        <Show when={targetLabel()}>
          {(target) => (
            <div data-approval-target="" data-target-tier={target().tier}>
              <Badge tone={targetTierBadgeTone(target().tier)}>{target().text}</Badge>
            </div>
          )}
        </Show>
        <FactList
          facts={facts()}
          ariaLabel={t('approval.facts.aria', 'What {tool} would do', { tool: ask().tool })}
        />
        {/*
          The arguments the fact list could not state, in the model's order,
          BESIDE the rows rather than inside them (nocx-m40iw). A body of
          instructions is the clearest case: it is the thing the person is
          actually being asked to adopt, and a fact value renders it as a
          caption on `name` and `description`. `label` is the argument's own
          key, the same vocabulary the rows use, and `copy` is passed because
          a body is precisely the thing somebody may want on their clipboard
          before deciding.
        */}
        <For each={partitionedArguments().blocks}>
          {(block) => (
            <CodeBlock
              copy={{ ...codeBlockCopyWords(), write: props.copy! }}
              label={block.name}
              ariaLabel={t('approval.blockArg.aria', 'The {name} argument of {tool}', {
                name: block.name,
                tool: ask().tool,
              })}
            >
              {block.value}
            </CodeBlock>
          )}
        </For>
        {/*
          The file the command NAMES, after the facts, because a person reads
          it once they have decided what the command IS (nocx-872jc.3). The
          lead is said ONCE above the whole set rather than on each file: it
          is one sentence about what these bytes are, and repeating it per
          file would turn a disclaimer into a lecture.

          Nothing is scanned here, so no `marks`: running a pattern scanner
          over an arbitrary shell script would be a new advisory surface on
          every command approval, and an empty findings affordance would read
          as an all-clear nobody gave.
        */}
        <Show when={scripts().length > 0}>
          <p>
            {t(
              'approval.scripts.lead',
              'And what those files hold right now. This is a reading, not what is sent — the command above is what runs, exactly as written, and a file can change between this question and the moment it runs.',
            )}
          </p>
          <For each={scripts()}>
            {(reading) => (
              <FileReadout
                // The path is the one the COMMAND wrote, which is the one
                // on the line above; `verb` says what the command does with
                // it, which is not the same act for `bash` and for `source`.
                // Mono keys, like every other row in this window.
                facts={[
                  { name: 'path', value: reading.path },
                  { name: 'verb', value: SCRIPT_VERB_WORDS[reading.verb] },
                ]}
                ariaLabel={t('approval.script.aria', 'What {path} holds right now', {
                  path: reading.path,
                })}
                outcome={scriptOutcome(reading)}
                labels={fileReadoutLabels()}
              />
            )}
          </For>
        </Show>
        <Show when={(ask().findings?.length ?? 0) > 0}>
          <Stack gap="loose">
            <p>
              {t(
                'approval.findings.lead',
                'What was found, and where — never the material itself:',
              )}
            </p>
            <For each={ask().findings}>
              {(f) => (
                <p>
                  <Badge tone={f.source === 'known' ? 'warning' : 'info'}>
                    {f.source === 'known'
                      ? t('approval.finding.known', 'Known vault material')
                      : t('approval.finding.heuristic', 'Heuristic match')}
                  </Badge>{' '}
                  {f.source === 'known' ? f.secretName : f.kind}
                  {' — bytes '}
                  {f.start}–{f.end}
                </p>
              )}
            </For>
          </Stack>
        </Show>
        {/*
          WHAT THE ANSWER COVERS, in the requester's own terms (ALX-3501 round
          4). The assistant's wording — "this response", "earlier in this
          batch" — describes a model's turn; copied onto a Server Panel
          question it describes something that has no batches and no response,
          and the person is left reading about a mechanism that is not asking.
        */}
        <p>
          {ask().operationId
            ? t(
                'approval.covers.serverPanel',
                'Approving covers this one operation of Server Panel: it has not run yet, and nothing that follows in this tab is covered by it.',
              )
            : t(
                'approval.covers.body',
                'Approving covers this call: it has not run, and no call after it in this response will. It does not promise the terminal is untouched — a permitted call earlier in this batch may already have run.',
              )}
        </p>
        {/*
          THE PRINCIPALS ARE SEPARATE, and the question says so (design
          interface-rules, server-panel-ux §4.1): a person who has just
          granted a panel operation must not walk away believing the
          assistant now has the same permission — or the reverse.
        */}
        <Show when={ask().operationId}>
          <p>
            {t(
              'approval.isolation.serverPanel',
              'Rules saved here never give the assistant (pi) anything, and the assistant’s own rules never authorise Server Panel.',
            )}
          </p>
        </Show>
        <Show when={wideningRefused() !== ''}>
          {/*
            A bound was hit and no answer here can move it. The sentence sits
            with the answers rather than among the facts because it is about
            what this window can and cannot do — a person who reads the row
            and then finds no widening answer must be told which bounds are
            immovable from here, or they will read the absence as an omission.
          */}
          <p>{wideningRefused()}</p>
        </Show>
        <Show when={ask().reason === 'policy' && ask().standing.available && !ask().operationId}>
          <p>
            {t(
              'approval.standing.lead',
              'An answer in this session lasts until this terminal session ends; restarting the shell starts a new one and the question comes back. An answer of always is a standing answer for {rule}, in every session, from now on, which you can change on the Assistant permissions page.',
              { rule: ask().standing.rule || effectLabel() },
            )}
          </p>
        </Show>
      </Stack>
    </Prompt>
  )
}
