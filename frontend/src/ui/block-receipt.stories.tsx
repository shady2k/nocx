import { createEffect, onCleanup } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { BlockReceipt } from './block-receipt'

function ReceiptPreview(props: { count: number; maskedValue: string }) {
  let host: HTMLDivElement | undefined
  createEffect(() => {
    if (!host) return
    const maskedValue = props.maskedValue
    const captures = Array.from({ length: props.count }, (_, i) => ({
      captureId: String(i),
      kindLabel: 'Token',
      maskedValue,
      suggestedName: `token-${i + 1}`,
    }))
    const receipt = new BlockReceipt(
      captures,
      {
        onSaveAll: () => {},
        onDismiss: (id) => {
          receipt.removeRow(id)
        },
        onHover: () => {},
        onExitReview: () => {},
      },
      {
        aria: 'Save detected secrets',
        nameFor: (kind) => `Name for ${kind}`,
        dismiss: 'Dismiss',
        dismissAria: (kind) => `Dismiss ${kind}`,
        save: (count) => (count === 1 ? 'Save' : `Save ${count}`),
      },
    )
    host.replaceChildren()
    receipt.mount(host)
    onCleanup(() => receipt.destroy())
  })
  onCleanup(() => host?.replaceChildren())
  return (
    <div class="nocx-story-terminal">
      <div ref={host} />
    </div>
  )
}
const meta = {
  title: 'UI/BlockReceipt',
  component: ReceiptPreview,
  args: { count: 1, maskedValue: '••••1234' },
  argTypes: {
    count: { control: { type: 'number', min: 1, max: 5 } },
    maskedValue: { control: 'text' },
  },
} satisfies Meta<typeof ReceiptPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Single: Story = {}
export const Multiple: Story = { args: { count: 3 } }
