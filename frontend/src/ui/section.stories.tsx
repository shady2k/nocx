import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Section } from './section'
import { Button } from './button'

const meta = {
  title: 'UI/Section',
  component: Section,
  parameters: {
    docs: {
      description: {
        component: 'Titled grouping of controls with default, dense and collapsible variants.',
      },
    },
  },
  argTypes: {
    title: { control: 'text' },
    divided: { control: 'boolean' },
    dense: { control: 'boolean' },
  },
  args: {
    title: 'Connection',
    divided: false,
    dense: false,
    children: undefined,
  },
  render: (args) => (
    <Section
      title={typeof args.title === 'string' ? args.title : 'Connection'}
      divided={args.divided === true}
      dense={args.dense === true}
    >
      <Button variant="primary" onClick={() => undefined}>
        Open folder
      </Button>
      <Button variant="default" onClick={() => undefined}>
        Copy path
      </Button>
    </Section>
  ),
} satisfies Meta<typeof Section>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Divided: Story = {
  args: { divided: true },
}

export const Collapsible: Story = {
  render: () => (
    <Section title="Advanced" collapsible open={true} onToggle={() => undefined}>
      <Button variant="default" onClick={() => undefined}>
        Clear cache
      </Button>
    </Section>
  ),
}
