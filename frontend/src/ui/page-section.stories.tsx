import { createSignal } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Checkbox } from './checkbox'
import { PageSection } from './page-section'

const meta = {
  title: 'UI/PageSection',
  component: PageSection,
  parameters: {
    docs: {
      description: {
        component: 'A page section with a heading, shared description and optional row dividers.',
      },
    },
  },
  argTypes: {
    title: { control: 'text' },
    description: { control: 'text' },
    divided: { control: 'boolean' },
  },
  args: {
    title: 'Assistant notifications',
    description: 'Choose which assistant events to show in the workspace.',
    divided: true,
    children: undefined,
  },
  render: (args) => {
    const [approval, setApproval] = createSignal(true)
    const [completion, setCompletion] = createSignal(false)
    return (
      <PageSection title={args.title} description={args.description} divided={args.divided}>
        <Checkbox label="Approval requested" checked={approval()} onChange={setApproval} />
        <Checkbox label="Task completed" checked={completion()} onChange={setCompletion} />
      </PageSection>
    )
  },
} satisfies Meta<typeof PageSection>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
