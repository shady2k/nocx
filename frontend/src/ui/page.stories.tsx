import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Caption } from './caption'
import { FactList } from './fact-list'
import { Page } from './page'
import { PageSection } from './page-section'

const meta = {
  title: 'UI/Page',
  component: Page,
  parameters: {
    docs: {
      description: {
        component: 'Page shell with a header, a leading rail and a scrollable body.',
      },
    },
  },
  argTypes: {
    title: { control: 'text' },
    titleHidden: { control: 'boolean' },
    scrollMode: { control: 'select', options: ['page', 'contained'] },
  },
  args: {
    title: 'Settings',
    titleHidden: false,
    scrollMode: 'page',
    children: undefined,
  },
  render: (args) => (
    <Page
      title={args.title}
      titleHidden={args.titleHidden}
      scrollMode={args.scrollMode}
      leading={<Caption>Workspace</Caption>}
    >
      <PageSection title="Appearance" description="The workspace follows your system appearance.">
        <FactList facts={[{ name: 'Theme', value: 'System' }]} />
      </PageSection>
    </Page>
  ),
} satisfies Meta<typeof Page>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
