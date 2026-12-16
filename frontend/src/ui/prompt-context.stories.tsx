import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { createPromptContext } from './prompt-context'

function PromptContextPreview(props: { name: string; path: string; branch: string; host: string }) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    const element = createPromptContext({
      name: props.name.length > 0 ? props.name : undefined,
      path: props.path,
      branch: props.branch.length > 0 ? props.branch : undefined,
      host: props.host.length > 0 ? props.host : undefined,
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
  title: 'UI/PromptContext',
  component: PromptContextPreview,
  parameters: {
    docs: {
      description: {
        component: 'Vanilla-emitted where-line: saved name, path, optional host and branch.',
      },
    },
  },
  argTypes: {
    name: { control: 'text' },
    path: { control: 'text' },
    branch: { control: 'text' },
    host: { control: 'text' },
  },
  args: {
    name: '',
    path: '~/repos/nocx',
    branch: 'main',
    host: '',
  },
} satisfies Meta<typeof PromptContextPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Remote: Story = {
  args: { path: '/srv/app', branch: '', host: 'dev@staging.example.com' },
}

export const Named: Story = {
  args: { name: 'Staging', path: '/srv/app', branch: 'release', host: 'dev@staging.example.com' },
}
