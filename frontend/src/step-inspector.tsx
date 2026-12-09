import { createEffect, createMemo, createSignal, onCleanup, Show } from 'solid-js'
import type { JSX } from 'solid-js'
import type { ToolResult } from './restore-client'
import {
  resultLossLabel,
  stepKindBadge,
  stepStatus,
  type StepInspection,
} from './scrollback/step-inspection'
import { copyToClipboard } from './scrollback/blocks'
import { formatDateTime, t } from './i18n/locale-model'
import { codeBlockCopyWords, elapsedLabels } from './i18n/kit-labels'
import { Badge, type BadgeTone } from './ui/badge'
import { Button } from './ui/button'
import { CodeBlock } from './ui/code-block'
import { FactList } from './ui/fact-list'
import { formatElapsed } from './ui/format-time'
import { IconButton } from './ui/icon-button'
import { CloseIcon } from './ui/icons'
import { SidebarView } from './ui/sidebar-view'
import { Spinner } from './ui/spinner'
import { StatusCard, type StatusCardTone } from './ui/status-card'
import { Tabs, type TabItem } from './ui/tabs'

/**
 * StepInspector — one step of an agent turn, in the right panel (ADR-0040).
 *
 * THE PANEL IS A VIEW OF ONE STEP, NOT A DUMP OF IT (nocx-gqsk9). It used to
 * be a flat column: facts, the arguments payload, a spinner, a bare
 * `<p role="status">` and the result — and the reason a result was withheld,
 * truncated or unreadable was one sentence in the middle of that column with
 * no more weight than the timestamps above it. The spec splits it into the
 * sections a person actually came for: `Summary` (what happened, and WHY when
 * it did not), `Result` (the output), `Raw` (the call's arguments, the one
 * place nothing is filtered). A command has output rather than a result, and a
 * thought has neither — it is read as prose, in the UI face, with no tabs at
 * all.
 *
 * THE HEADER SAYS WHICH STEP AND WHAT HAPPENED. The kind's badge leads the
 * title, the title is a sentence rather than a panel name (so it is cased
 * naturally and ellipsises instead of pushing the close button off the edge),
 * and the full sentence is on the title's tooltip: the row in the turn is that
 * tooltip's source of truth (tool-call-title.ts) and this component does not
 * restate it.
 *
 * THE TABS ARE KEYED BY KIND, and the `<Tabs>` for a kind is mounted once per
 * step: the kit's `<Index>` fixes the set per instance, and the inspector is
 * re-created when the selected step changes (`<Show keyed>` in sidebar.tsx).
 */
export function StepInspector(props: { step: StepInspection; close: () => void }) {
  const [revision, redraw] = createSignal(0)
  const [outputRevision, redrawOutput] = createSignal(0)
  const [saved, setSaved] = createSignal<ToolResult | null>(null)
  const [tab, setTab] = createSignal('summary')
  const facts = createMemo(() => {
    revision()
    return props.step.facts()
  })
  createEffect(() => {
    const observer = new MutationObserver(() => redraw((value) => value + 1))
    observer.observe(props.step.owner, {
      childList: true,
      characterData: true,
      attributes: true,
      attributeFilter: ['data-tool-outcome', 'data-outcome', 'hidden'],
      subtree: true,
    })
    onCleanup(() => observer.disconnect())
  })
  createEffect(() => {
    const unsubscribe = props.step.output?.subscribe(() => redrawOutput((value) => value + 1))
    if (unsubscribe) onCleanup(unsubscribe)
  })

  let inFlight: Promise<ToolResult> | undefined
  let request = 0
  let loadedWhileRunning = false
  onCleanup(() => request++)
  const load = (): void => {
    const read = props.step.read
    if (!read) return
    const current = ++request
    const previous = inFlight
    setSaved(null)
    inFlight = (previous ?? Promise.resolve()).then(() => read())
    void inFlight.then((result) => {
      if (current !== request) return
      inFlight = undefined
      setSaved(result)
    })
  }

  createEffect(() => {
    if (!props.step.read) return
    const running = facts().outcome === 'running'
    const refresh = loadedWhileRunning && !running
    loadedWhileRunning = running
    if (refresh || (!inFlight && request === 0)) load()
  })

  const displayedFacts = createMemo(() => {
    const { outcome, startedAt, durationMs, exitCode, tool } = facts()
    return [
      ...(outcome
        ? [{ name: t('stepInspector.status', 'Status'), value: stepStatus[outcome]() }]
        : []),
      ...(tool ? [{ name: t('stepInspector.tool', 'Tool'), value: tool }] : []),
      ...(startedAt != null
        ? [
            {
              name: t('stepInspector.started', 'Started'),
              value: formatDateTime(startedAt, { dateStyle: 'medium', timeStyle: 'medium' }),
            },
          ]
        : []),
      ...(durationMs != null
        ? [
            {
              name: t('stepInspector.duration', 'Duration'),
              value: formatElapsed(durationMs, elapsedLabels()),
            },
          ]
        : []),
      ...(exitCode != null
        ? [{ name: t('stepInspector.exitCode', 'Exit code'), value: String(exitCode) }]
        : []),
    ]
  })

  const copy = () => ({ ...codeBlockCopyWords(), write: copyToClipboard })
  const body = (): string | undefined => {
    outputRevision()
    const result = saved()
    return result?.kind === 'text' ? result.body : (facts().body ?? props.step.output?.read())
  }

  /** Why the result is what it is — a compact card, never a bare sentence.
   *  The first true answer wins: the read's own verdict, then the store's
   *  bound, then the outcome. */
  const reason = createMemo(
    (): { title: string; tone: StatusCardTone; description?: string } | null => {
      const result = saved()
      if (result?.kind === 'unreadable') {
        return { title: t('stepInspector.unreadable', 'Could not read result'), tone: 'warning' }
      }
      if (result?.kind === 'unavailable') {
        return { title: t('stepInspector.unavailable', 'Result not available'), tone: 'warning' }
      }
      if (result?.truncated) {
        return { title: resultLossLabel[result.truncated](), tone: 'warning' }
      }
      if (result?.kind === 'text' && result.body === '') {
        return { title: t('stepInspector.empty', 'No saved text'), tone: 'neutral' }
      }
      const notice = facts().notice
      if (notice !== undefined) return { title: notice, tone: 'warning' }
      if (facts().outcome === 'failure') {
        return { title: stepStatus.failure(), tone: 'danger' }
      }
      return null
    },
  )

  const badgeTone = (): BadgeTone => {
    const outcome = facts().outcome
    if (outcome === 'failure') return 'danger'
    if (outcome === 'running') return 'info'
    return props.step.kind === 'tool' ? 'info' : 'neutral'
  }

  const statusCard = (): JSX.Element => (
    <Show when={reason()}>
      {(why) => (
        <StatusCard
          tone={why().tone}
          density="compact"
          title={why().title}
          description={why().description}
          action={
            saved()?.kind === 'unreadable' ? (
              <Button size="sm" onClick={load}>
                {t('stepInspector.retry', 'Retry')}
              </Button>
            ) : undefined
          }
        />
      )}
    </Show>
  )

  const summaryPanel = (): JSX.Element => (
    <>
      <FactList facts={displayedFacts()} />
      {statusCard()}
      {/* While the first read is in flight the panel says so rather than
          showing an empty Result: a card that silently waits reads as a
          result that is empty. */}
      <Show when={props.step.read && saved() === null}>
        <Spinner label={t('stepInspector.loading', 'Reading result')} size="sm" />
      </Show>
    </>
  )

  const resultPanel = (): JSX.Element => (
    <>
      {statusCard()}
      <Show when={body()}>
        {(text) => (
          <CodeBlock label={t('stepInspector.result', 'Result')} copy={copy()} variant="dump">
            {text()}
          </CodeBlock>
        )}
      </Show>
    </>
  )

  const rawPanel = (): JSX.Element => (
    <Show when={facts().payload !== undefined}>
      <CodeBlock label={t('stepInspector.arguments', 'Arguments (JSON)')} copy={copy()}>
        {facts().payload ?? ''}
      </CodeBlock>
    </Show>
  )

  /** A command's output is what it produced, and its facts are the summary. */
  const outputPanel = (): JSX.Element => (
    <>
      {statusCard()}
      <Show when={body()}>
        {(text) => (
          <CodeBlock label={t('stepInspector.output', 'Output')} copy={copy()} variant="dump">
            {text()}
          </CodeBlock>
        )}
      </Show>
    </>
  )

  const tabs = createMemo((): TabItem[] => {
    if (props.step.kind === 'tool') {
      return [
        { id: 'summary', label: t('stepInspector.summary', 'Summary'), content: summaryPanel },
        { id: 'result', label: t('stepInspector.result', 'Result'), content: resultPanel },
        { id: 'raw', label: t('stepInspector.raw', 'Raw'), content: rawPanel },
      ]
    }
    if (props.step.kind === 'command') {
      return [
        { id: 'summary', label: t('stepInspector.summary', 'Summary'), content: summaryPanel },
        { id: 'output', label: t('stepInspector.output', 'Output'), content: outputPanel },
      ]
    }
    return []
  })

  /** A thought is READ, not parsed: UI face, the model's own line breaks, no
   *  numbered lines and no mono dump. */
  const thought = (): JSX.Element => (
    <>
      {statusCard()}
      <Show when={body()}>{(text) => <p class="step-inspector-thought">{text()}</p>}</Show>
    </>
  )

  return (
    <SidebarView
      title={props.step.title()}
      titleCase="natural"
      titleTooltip={props.step.title()}
      leading={<Badge tone={badgeTone()}>{stepKindBadge(props.step.kind)}</Badge>}
      actions={
        <IconButton ariaLabel={t('stepInspector.close', 'Close inspector')} onClick={props.close}>
          <CloseIcon />
        </IconButton>
      }
    >
      <Show when={tabs().length > 0} fallback={thought()}>
        <Tabs
          items={tabs()}
          active={tab()}
          onChange={setTab}
          orientation="horizontal"
          ariaLabel={props.step.title()}
        />
      </Show>
    </SidebarView>
  )
}
