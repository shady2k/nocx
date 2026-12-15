import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { createPaneContext, type PaneContextFacts } from './pane-context'

type PaneContextKind = PaneContextFacts['kind']

function PaneContextPreview(props: {
  kind: PaneContextKind
  path: string
  branch: string
  host: string
  program: string
  keyboardTarget: string
  split: boolean
  active: boolean
}) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    const element = createPaneContext({
      kind: props.kind,
      path: props.path,
      branch: props.branch.length > 0 ? props.branch : undefined,
      host: props.host.length > 0 ? props.host : undefined,
      program: props.program.length > 0 ? props.program : undefined,
      keyboardTarget: props.keyboardTarget.length > 0 ? props.keyboardTarget : undefined,
      split: props.split,
      active: props.active,
    })
    host.replaceChildren(element)
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <div ref={host} />
    </div>
  )
}

const meta = {
  title: 'UI/PaneContext',
  component: PaneContextPreview,
  parameters: {
    docs: {
      description: {
        component:
          'Vanilla-emitted pane identity strip for local, remote and foreground-program panes.',
      },
    },
  },
  argTypes: {
    kind: { control: 'select', options: ['local', 'remote', 'program'] },
    path: { control: 'text' },
    branch: { control: 'text' },
    host: { control: 'text' },
    program: { control: 'text' },
    split: { control: 'boolean' },
    active: { control: 'boolean' },
  },
  args: {
    kind: 'local',
    path: '~/repos/nocx',
    branch: 'main',
    host: '',
    program: '',
    keyboardTarget: '',
    split: false,
    active: false,
  },
} satisfies Meta<typeof PaneContextPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Remote: Story = {
  args: { kind: 'remote', path: '/srv/app', branch: '', host: 'dev@staging.example.com' },
}

export const Program: Story = {
  args: { kind: 'program', path: '~/repos/nocx', branch: '', program: 'nvim' },
}
