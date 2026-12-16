import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { CodeBlock, type CodeBlockCopy } from './code-block'

const COPY: CodeBlockCopy = {
  write: () => Promise.resolve(),
  label: 'Copy code',
  copiedLabel: 'Copied',
  copiedToast: 'Code copied',
  failedToast: 'Could not copy code',
}

const meta = {
  title: 'UI/CodeBlock',
  component: CodeBlock,
  parameters: {
    docs: {
      description: {
        component: 'Read-only code block with header label and optional injected copy affordance.',
      },
    },
  },
  argTypes: {
    label: { control: 'text' },
    ariaLabel: { control: 'text' },
    variant: { control: 'select', options: ['answer', 'dump', 'fill'] },
    wrap: { control: 'boolean' },
  },
  args: {
    label: 'Shell',
    ariaLabel: 'Build command',
    variant: 'answer',
    wrap: true,
    children: undefined,
  },
  render: (args) => (
    <CodeBlock
      label={typeof args.label === 'string' ? args.label : 'Shell'}
      ariaLabel={typeof args.ariaLabel === 'string' ? args.ariaLabel : undefined}
      variant={args.variant === 'dump' || args.variant === 'fill' ? args.variant : 'answer'}
      wrap={args.wrap !== false}
      copy={COPY}
    >
      {'npm run build\nnpm run typecheck'}
    </CodeBlock>
  ),
} satisfies Meta<typeof CodeBlock>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const NoWrap: Story = {
  args: { wrap: false, variant: 'dump', label: 'Output' },
}
