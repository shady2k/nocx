import { createEffect, onCleanup, untrack } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { ToastHost, clearToasts, showToast, type ToastLevel } from './toast'

function ToastPreview(props: { message: string; level: ToastLevel }) {
  createEffect(() => {
    const message = props.message
    const level = props.level
    untrack(() => {
      showToast({
        message,
        level,
        duration: 0,
        key: 'storybook-toast',
      })
    })
  })
  onCleanup(clearToasts)
  return (
    <ToastHost
      labels={{
        dismiss: 'Dismiss notification',
        browserOpenFailed: 'Could not open link',
      }}
    />
  )
}

const meta = {
  title: 'UI/Toast',
  component: ToastPreview,
  parameters: {
    docs: {
      description: {
        component: 'Transient notification host driven by the module toast queue.',
      },
    },
  },
  argTypes: {
    message: { control: 'text' },
    level: { control: 'select', options: ['info', 'success', 'warning', 'danger'] },
  },
  args: {
    message: 'Connection saved.',
    level: 'success',
  },
} satisfies Meta<typeof ToastPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Danger: Story = {
  args: { level: 'danger', message: 'Could not save the connection.' },
}

export const Info: Story = {
  args: { level: 'info', message: 'Update available.' },
}
