import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Popover } from './popover'
import { Button } from './button'

function PopoverPreview(props: { ariaLabel: string }) {
  let anchor: HTMLDivElement | undefined
  return (
    <div class="nocx-story-terminal">
      <div ref={anchor}>
        <Button variant="default" onClick={() => undefined}>
          Open panel
        </Button>
      </div>
      <Popover
        open={true}
        anchor={() => anchor ?? null}
        onClose={() => undefined}
        ariaLabel={props.ariaLabel}
        header={<span>Server modules</span>}
        footer={
          <Button variant="primary" onClick={() => undefined}>
            Manage modules
          </Button>
        }
      >
        <p>Choose which modules appear in the activity rail.</p>
      </Popover>
    </div>
  )
}

const meta = {
  title: 'UI/Popover',
  component: Popover,
  parameters: {
    docs: {
      description: {
        component: 'Non-modal anchored panel with focus return, placement and dismissal.',
      },
    },
  },
  argTypes: {
    ariaLabel: { control: 'text' },
    open: { control: { disable: true }, table: { disable: true } },
  },
  args: {
    ariaLabel: 'Server modules',
    open: true,
    anchor: () => null,
    onClose: () => undefined,
    children: undefined,
  },
  render: (args) => (
    <PopoverPreview ariaLabel={typeof args.ariaLabel === 'string' ? args.ariaLabel : 'Panel'} />
  ),
} satisfies Meta<typeof Popover>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
