import { createSignal } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { RecordRow } from './record-row'
import { Select } from './select'

const meta = {
  title: 'UI/RecordRow',
  component: RecordRow,
  parameters: {
    docs: {
      description: {
        component: 'A record with a title, context, optional detail and trailing controls.',
      },
    },
  },
  argTypes: {
    title: { control: 'text' },
    meta: { control: 'text' },
    density: { control: 'select', options: ['default', 'dense'] },
  },
  args: {
    title: 'May the assistant change workspace files?',
    meta: 'On this computer',
    density: 'default',
    actions: undefined,
  },
  render: (args) => {
    const [answer, setAnswer] = createSignal('ask')
    const [showDetails, setShowDetails] = createSignal(false)
    return (
      <div role="list" aria-label="Permission questions">
        <RecordRow
          title={args.title}
          meta={args.meta}
          density={args.density}
          detail={showDetails() ? 'Applies to edits made inside the open workspace.' : undefined}
          actions={
            <>
              <Select
                ariaLabel="Permission answer"
                value={answer()}
                options={[
                  { value: 'ask', label: 'Ask every time' },
                  { value: 'deny', label: 'Never allow' },
                ]}
                onChange={setAnswer}
              />
              <Button variant="ghost" size="sm" onClick={() => setShowDetails(!showDetails())}>
                {showDetails() ? 'Hide details' : 'Details'}
              </Button>
            </>
          }
        />
      </div>
    )
  },
} satisfies Meta<typeof RecordRow>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
