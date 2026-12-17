import { createEffect, createSignal, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { mountConnectionOverlay, type ConnectionOverlayState } from './connection-overlay'

function OverlayPreview(props: {
  kind: 'connecting' | 'waiting' | 'blocked' | 'online'
  message: string
  remedy: string
  autoExit: boolean
}) {
  let host: HTMLDivElement | undefined
  const [state, setState] = createSignal<ConnectionOverlayState>({ kind: 'connecting' })
  createEffect(() => {
    const kind = props.kind
    setState(
      kind === 'waiting'
        ? { kind, nextAttemptInMs: 30000 }
        : kind === 'blocked'
          ? { kind, message: props.message, remedy: props.remedy }
          : { kind },
    )
    if (props.autoExit && kind !== 'online') {
      const timer = setTimeout(() => setState({ kind: 'online' }), 1500)
      onCleanup(() => clearTimeout(timer))
    }
  })
  createEffect(() => {
    if (!host) return
    const overlay = mountConnectionOverlay(host, {
      state,
      onRetry: () => {},
      minimumVisibleMs: 0,
      labels: { status: 'Connection status', actions: 'Connection actions', retry: 'Retry' },
    })
    onCleanup(() => overlay.destroy())
  })
  return <div style={{ position: 'relative', height: '300px' }} ref={host} />
}
const meta = {
  title: 'UI/ConnectionOverlay',
  component: OverlayPreview,
  args: { kind: 'connecting', message: 'Connection failed', remedy: 'Try again', autoExit: false },
  argTypes: {
    kind: { control: 'select', options: ['connecting', 'waiting', 'blocked', 'online'] },
    message: { control: 'text' },
    remedy: { control: 'text' },
    autoExit: { control: 'boolean' },
  },
} satisfies Meta<typeof OverlayPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Connecting: Story = {}
export const Waiting: Story = { args: { kind: 'waiting' } }
export const Blocked: Story = { args: { kind: 'blocked' } }
export const Online: Story = { args: { kind: 'online' } }
export const Exit: Story = { args: { autoExit: true } }
