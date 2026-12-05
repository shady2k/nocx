import { createEffect, createMemo, createSignal, onCleanup, Show } from 'solid-js'
import type { ToolResult } from './restore-client'
import type { StepInspection } from './scrollback/step-inspection'
import { resultLossLabel, stepStatus } from './scrollback/step-inspection'
import { copyToClipboard } from './scrollback/blocks'
import { formatDateTime, t } from './i18n/locale-model'
import { codeBlockCopyWords, elapsedLabels } from './i18n/kit-labels'
import { Button } from './ui/button'
import { CodeBlock } from './ui/code-block'
import { FactList } from './ui/fact-list'
import { formatElapsed } from './ui/format-time'
import { IconButton } from './ui/icon-button'
import { CloseIcon } from './ui/icons'
import { SidebarView } from './ui/sidebar-view'
import { Spinner } from './ui/spinner'

export function StepInspector(props: { step: StepInspection; close: () => void }) {
  const [revision, redraw] = createSignal(0)
  const [outputRevision, redrawOutput] = createSignal(0)
  const [saved, setSaved] = createSignal<ToolResult | null>(null)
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
    const { outcome, startedAt, durationMs, exitCode } = facts()
    return [
      ...(outcome
        ? [{ name: t('stepInspector.status', 'Status'), value: stepStatus[outcome]() }]
        : []),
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
  const body = () => {
    outputRevision()
    const result = saved()
    return result?.kind === 'text' ? result.body : (facts().body ?? props.step.output?.read())
  }
  const notice = (): string | undefined => {
    const result = saved()
    if (result?.kind === 'unreadable') return t('stepInspector.unreadable', 'Could not read result')
    if (result?.truncated) return resultLossLabel[result.truncated]()
    if (result?.kind === 'unavailable')
      return t('stepInspector.unavailable', 'Result not available')
    if (result?.kind === 'text' && result.body === '')
      return t('stepInspector.empty', 'No saved text')
    return facts().notice
  }
  const resultLabel = () =>
    props.step.kind === 'thinking'
      ? t('scrollback.disclosure.reasoning', 'Thinking')
      : t('stepInspector.result', 'Result')

  return (
    <SidebarView
      title={props.step.title()}
      actions={
        <IconButton ariaLabel={t('stepInspector.close', 'Close inspector')} onClick={props.close}>
          <CloseIcon />
        </IconButton>
      }
    >
      <FactList facts={displayedFacts()} />
      <Show when={facts().payload !== undefined}>
        <CodeBlock label={t('stepInspector.payload', 'Payload')} copy={copy()}>
          {facts().payload}
        </CodeBlock>
      </Show>
      <Show when={props.step.read && saved() === null}>
        <Spinner label={t('stepInspector.loading', 'Reading result')} size="sm" />
      </Show>
      <Show when={notice()}>{(message) => <p role="status">{message()}</p>}</Show>
      <Show when={saved()?.kind === 'unreadable'}>
        <Button onClick={load}>{t('stepInspector.retry', 'Retry')}</Button>
      </Show>
      <Show when={body()}>
        {(text) => (
          <CodeBlock label={resultLabel()} copy={copy()} variant="dump">
            {text()}
          </CodeBlock>
        )}
      </Show>
    </SidebarView>
  )
}
