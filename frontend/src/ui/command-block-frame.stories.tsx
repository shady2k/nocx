import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import {
  createCommandBlockFrame,
  createCommandSuccess,
  setCommandBlockFrameVariant,
  setHeaderInProgress,
} from './command-block-frame'
import { createButton } from './button-element'
import { createSpinner } from './spinner-element'
import { createPromptContext } from './prompt-context'
import { AlertCircleIcon, iconElement } from './icons'

type FrameState = 'success' | 'error' | 'running' | 'collapsed'

function CommandBlockFramePreview(props: {
  state: FrameState
  command: string
  path: string
  branch: string
  elapsed: string
}) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    const running = props.state === 'running'
    const frame = createCommandBlockFrame({ variant: running ? 'running' : undefined })
    setCommandBlockFrameVariant(frame.header, running ? 'running' : undefined)
    setHeaderInProgress(frame.header, running)
    frame.metaRow.append(
      createPromptContext({
        path: props.path,
        branch: props.branch.length > 0 ? props.branch : undefined,
      }),
    )
    const command = document.createElement('div')
    command.className = 'cmd-header-text'
    command.textContent = props.command
    frame.header.append(command)

    if (props.state === 'success') {
      const elapsed = document.createElement('span')
      elapsed.className = 'cmd-duration'
      elapsed.textContent = props.elapsed
      frame.status.append(createCommandSuccess(), elapsed)
    } else if (props.state === 'error') {
      const mark = iconElement(AlertCircleIcon)
      mark.style.color = 'var(--color-danger)'
      const elapsed = document.createElement('span')
      elapsed.className = 'cmd-duration'
      elapsed.textContent = props.elapsed
      frame.status.append(mark, elapsed)
    } else if (props.state === 'running') {
      frame.status.append(createSpinner({ label: 'Running', size: 'sm' }))
    } else {
      const toggle = createButton({
        label: 'Expand output',
        variant: 'ghost',
        size: 'sm',
        onClick: () => undefined,
      })
      toggle.setAttribute('aria-expanded', 'false')
      toggle.dataset.blockControl = ''
      frame.status.append(toggle)
    }

    host.replaceChildren(frame.header)
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <div ref={host} />
    </div>
  )
}

const meta = {
  title: 'UI/CommandBlockFrame',
  component: CommandBlockFramePreview,
  parameters: {
    docs: {
      description: {
        component:
          'Vanilla-emitted command block header frame in success, error, running and collapsed states.',
      },
    },
  },
  argTypes: {
    state: { control: 'select', options: ['success', 'error', 'running', 'collapsed'] },
    command: { control: 'text' },
    path: { control: 'text' },
    branch: { control: 'text' },
    elapsed: { control: 'text' },
  },
  args: {
    state: 'success',
    command: 'git status --short',
    path: '~/repos/nocx',
    branch: 'main',
    elapsed: '0.4 s',
  },
} satisfies Meta<typeof CommandBlockFramePreview>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const ErrorState: Story = {
  args: { state: 'error', command: 'npm run build', elapsed: '2.1 s' },
}

export const Running: Story = {
  args: { state: 'running', command: 'npm run test', elapsed: '' },
}

export const Collapsed: Story = {
  args: { state: 'collapsed', command: 'npm run test', elapsed: '' },
}
