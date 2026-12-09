// A reference to one step's presentation and readers. The sidebar asks the
// selected step for its current facts. It never owns the turn or its output.
import type { AgentToolSummary } from '../generated/agent.toolSummary'
import type { ToolResult } from '../restore-client'
import { t } from '../i18n/locale-model'
import { createButton } from '../ui/button-element'
import { createBadge } from '../ui/badge-element'

export type StepOutcome = AgentToolSummary['outcome'] | 'running' | 'parked' | 'cancelled'

export const stepStatus: Record<StepOutcome, () => string> = {
  running: () => t('scrollback.chrome.running', 'Running'),
  success: () => t('scrollback.tool.succeeded', 'Succeeded'),
  failure: () => t('scrollback.tool.failed', 'Failed'),
  interrupted: () => t('scrollback.tool.interrupted', 'Interrupted'),
  unknown: () => t('scrollback.tool.unknown', 'Outcome unknown'),
  parked: () => t('scrollback.step.parked', 'Waiting'),
  cancelled: () => t('scrollback.step.stopped', 'Stopped'),
}

export const resultLossLabel = {
  cap: () => t('stepInspector.capped', 'Result was truncated'),
  gap: () => t('stepInspector.gap', 'Result has missing ranges'),
  suppressed: () => t('stepInspector.suppressed', 'Result capture was suppressed'),
}

interface StepFacts {
  outcome?: StepOutcome
  startedAt?: number | null
  durationMs?: number | null
  exitCode?: number | null
  /** The declared tool name (`session.read`) — the builder's own name for
   *  what happened, shown in the inspector's facts beside the sentence the
   *  row reads. Never re-derived from the title. */
  tool?: string
  payload?: string
  body?: string
  notice?: string
}

export interface StepInspection {
  readonly kind: 'thinking' | 'tool' | 'command'
  title(): string
  /** Observed only while selected. For a command this survives card freeze. */
  readonly owner: HTMLElement
  readonly trigger: HTMLButtonElement
  facts(): StepFacts
  output?: {
    read(): string | undefined
    subscribe(changed: () => void): () => void
  }
  read?: () => Promise<ToolResult>
  holdReaderPlace?: (mutate: () => void) => void
}

const labels = {
  thinking: () => t('scrollback.step.thinking', 'Thinking'),
  tool: () => t('scrollback.step.tool', 'Tool'),
  command: () => t('scrollback.step.command', 'Cmd'),
}

const relabelStep = new WeakMap<HTMLButtonElement, () => void>()

/** What a KIND is called — `Thinking`, `Tool`, `Cmd`. One owner, because the
 *  step's row badge and the inspector's leading badge must not drift apart
 *  when one of them is translated (nocx-gqsk9). */
function stepKindLabel(kind: StepInspection['kind']): string {
  return labels[kind]()
}

/** The badge's spelling of that name: the row's chip is upper case in every
 *  language, and it is what a person scans down the column. */
export function stepKindBadge(kind: StepInspection['kind']): string {
  return stepKindLabel(kind).toLocaleUpperCase()
}

export function refreshStepLabels(root: HTMLElement, liveTrigger?: HTMLButtonElement): void {
  for (const trigger of root.querySelectorAll<HTMLButtonElement>('button.cmd-step-trigger')) {
    relabelStep.get(trigger)?.()
  }
  if (liveTrigger && !root.contains(liveTrigger)) relabelStep.get(liveTrigger)?.()
}

export function stepTrigger(
  spec: Omit<StepInspection, 'trigger'>,
  inspect: (step: StepInspection) => void,
  label = spec.title(),
): HTMLButtonElement {
  const trigger = createButton({
    variant: 'ghost',
    size: 'sm',
    label,
    truncate: true,
    onClick: (event) => {
      event.preventDefault()
      event.stopPropagation()
      inspect({ ...spec, trigger })
    },
  })
  trigger.classList.add('cmd-step-trigger')
  trigger.dataset.blockControl = ''
  trigger.setAttribute('aria-controls', 'sidebar')
  trigger.setAttribute('aria-expanded', 'false')
  const badge = createBadge({ text: '', tone: spec.kind === 'tool' ? 'info' : 'neutral' })
  trigger.prepend(badge)
  const refresh = (): void => {
    const kind = stepKindLabel(spec.kind)
    badge.textContent = stepKindBadge(spec.kind)
    trigger.setAttribute('aria-label', kind + ' · ' + spec.title())
  }
  relabelStep.set(trigger, refresh)
  refresh()
  return trigger
}
