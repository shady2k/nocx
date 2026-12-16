import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { BlockNotice } from './block-notice'
import { AlertCircleIcon, CheckCircleIcon, iconElement } from './icons'

function BlockNoticePreview(props: {
  text: string
  tone: 'saved' | 'warning' | 'danger'
  title: string
  showAction: boolean
}) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    const notice = new BlockNotice({
      text: props.text,
      tone: props.tone,
      title: props.title.length > 0 ? props.title : undefined,
      icon: iconElement(props.tone === 'saved' ? CheckCircleIcon : AlertCircleIcon),
      actions: props.showAction
        ? [{ label: 'Retry', onActivate: () => undefined, variant: 'primary' as const }]
        : [],
    })
    host.replaceChildren(notice.root)
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <div ref={host} />
    </div>
  )
}

const meta = {
  title: 'UI/BlockNotice',
  component: BlockNoticePreview,
  parameters: {
    docs: {
      description: {
        component: 'Vanilla-emitted inline notice for a saved fact, a degrade or a failed turn.',
      },
    },
  },
  argTypes: {
    text: { control: 'text' },
    tone: { control: 'select', options: ['saved', 'warning', 'danger'] },
    title: { control: 'text' },
    showAction: { control: 'boolean' },
  },
  args: {
    text: 'The connection was saved and is ready to use.',
    tone: 'saved',
    title: '',
    showAction: false,
  },
} satisfies Meta<typeof BlockNoticePreview>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Warning: Story = {
  args: {
    tone: 'warning',
    text: 'Native file watching is unavailable; the list refreshes by polling.',
    showAction: true,
  },
}

export const Danger: Story = {
  args: {
    tone: 'danger',
    title: 'The turn failed',
    text: 'The assistant stopped before producing an answer.',
    showAction: true,
  },
}
