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
  payload?: string
  body?: string
  notice?: string
}

export interface StepInspection {
  readonly kind: 'thinking' | 'tool' | 'command'
  readonly title: string
  /** Observed only while selected. For a command this survives card freeze. */
  readonly owner: HTMLElement
  readonly trigger: HTMLButtonElement
  facts(): StepFacts
  read?: () => Promise<ToolResult>
  holdReaderPlace?: (mutate: () => void) => void
}

const labels = {
  thinking: () => t('scrollback.step.thinking', 'Thinking'),
  tool: () => t('scrollback.step.tool', 'Tool'),
  command: () => t('scrollback.step.command', 'Cmd'),
}

export function stepTrigger(
  spec: Omit<StepInspection, 'trigger'>,
  inspect: (step: StepInspection) => void,
  label = spec.title,
): HTMLButtonElement {
  const kind = labels[spec.kind]()
  const trigger = createButton({
    variant: 'ghost',
    size: 'sm',
    label,
    truncate: true,
    ariaLabel: kind + ' · ' + spec.title,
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
  trigger.prepend(
    createBadge({
      text: kind.toLocaleUpperCase(),
      tone: spec.kind === 'tool' ? 'info' : 'neutral',
    }),
  )
  return trigger
}
