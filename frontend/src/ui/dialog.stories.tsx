import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Dialog } from './dialog'
import { Button } from './button'

const meta = {
  title: 'UI/Dialog',
  component: Dialog,
  parameters: {
    docs: {
      description: {
        component: 'Native modal dialog with focus policy, header close control and action footer.',
      },
    },
  },
  argTypes: {
    title: { control: 'text' },
    size: { control: 'select', options: ['md', 'lg', 'full'] },
    dismissible: { control: 'boolean' },
    closeAria: { control: 'text' },
    closeTitle: { control: 'text' },
    open: { control: { disable: true }, table: { disable: true } },
  },
  args: {
    open: true,
    title: 'Delete connection?',
    size: 'md',
    dismissible: true,
    closeAria: 'Close dialog',
    closeTitle: 'Close',
    children: undefined,
    onClose: () => undefined,
  },
  render: (args) => (
    <div class="nocx-story-terminal">
      <Dialog
        open={true}
        onClose={() => undefined}
        closeAria={typeof args.closeAria === 'string' ? args.closeAria : 'Close dialog'}
        closeTitle={typeof args.closeTitle === 'string' ? args.closeTitle : 'Close'}
        title={typeof args.title === 'string' ? args.title : undefined}
        size={args.size === 'lg' || args.size === 'full' ? args.size : 'md'}
        dismissible={args.dismissible !== false}
        footerStart={
          <Button variant="danger" onClick={() => undefined}>
            Delete
          </Button>
        }
        footer={
          <>
            <Button variant="default" onClick={() => undefined}>
              Cancel
            </Button>
            <Button variant="primary" onClick={() => undefined}>
              Save
            </Button>
          </>
        }
      >
        <p>This action removes the saved connection from this device.</p>
      </Dialog>
    </div>
  ),
} satisfies Meta<typeof Dialog>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Large: Story = {
  args: { size: 'lg', title: 'SSH connection' },
}

export const NonDismissible: Story = {
  args: { dismissible: false, title: 'Session locked' },
}
