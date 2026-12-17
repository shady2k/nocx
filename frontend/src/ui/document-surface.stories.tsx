import { Show } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { DocumentSurface, type DocumentSurfaceHandle } from './document-surface'

function DocumentPreview(props: {
  text: string
  preview: boolean
  readOnly: boolean
  search: boolean
  wrap: boolean
  lineNumbers: boolean
  height: 'fill' | 'field' | 'readout'
}) {
  let handle: DocumentSurfaceHandle | null = null
  return (
    <div style={{ height: '300px' }}>
      <Show
        when={props.preview}
        fallback={
          <Show
            when={props.readOnly || props.height === 'readout'}
            fallback={
              <DocumentSurface
                text={props.text}
                documentKey={`${props.search}-${props.wrap}-${props.lineNumbers}`}
                ariaLabel="Document"
                search={props.search ? 'enabled' : 'disabled'}
                height={props.height === 'fill' ? 'fill' : 'field'}
                readOnly={false}
                onChange={() => {}}
                language="markdown"
                presentation={{
                  kind: 'source',
                  source: { wrap: props.wrap ? 'soft' : 'none', lineNumbers: props.lineNumbers },
                }}
              />
            }
          >
            <>
              <Show when={props.search}>
                <Button onClick={() => handle?.openSearch()}>Search document</Button>
              </Show>
              <DocumentSurface
                text={props.text}
                documentKey={`${props.search}-${props.wrap}-${props.lineNumbers}`}
                ariaLabel="Document"
                search={props.search ? 'enabled' : 'disabled'}
                height={props.height}
                readOnly={true}
                onHandle={(next) => (handle = next)}
                language="markdown"
                presentation={{
                  kind: 'source',
                  source: { wrap: props.wrap ? 'soft' : 'none', lineNumbers: props.lineNumbers },
                }}
              />
            </>
          </Show>
        }
      >
        <DocumentSurface
          text={props.text}
          documentKey={`${props.search}-${props.wrap}-${props.lineNumbers}`}
          ariaLabel="Document"
          search={props.search ? 'enabled' : 'disabled'}
          height={props.height}
          readOnly={true}
          language="markdown"
          presentation={{ kind: 'preview' }}
        />
      </Show>
    </div>
  )
}
const meta = {
  title: 'UI/DocumentSurface',
  component: DocumentPreview,
  args: {
    text: '# Document\n\nSome **text**.',
    preview: false,
    readOnly: true,
    search: true,
    wrap: true,
    lineNumbers: true,
    height: 'field',
  },
  argTypes: {
    text: { control: 'text' },
    preview: { control: 'boolean' },
    readOnly: { control: 'boolean' },
    search: { control: 'boolean' },
    wrap: { control: 'boolean' },
    lineNumbers: { control: 'boolean' },
    height: { control: 'select', options: ['fill', 'field', 'readout'] },
  },
} satisfies Meta<typeof DocumentPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Source: Story = {}
export const Preview: Story = { args: { preview: true } }
export const Empty: Story = { args: { text: '' } }
export const Fill: Story = { args: { height: 'fill' } }
export const Readout: Story = { args: { height: 'readout' } }
