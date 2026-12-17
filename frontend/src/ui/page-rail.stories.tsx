import { onCleanup } from 'solid-js'
import { render } from 'solid-js/web'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Page } from './page'

function RailPreview(props: { width: number; content: string }) {
  let frame!: HTMLIFrameElement
  let cleanup = () => {}
  onCleanup(() => cleanup())

  function mount() {
    cleanup()
    const doc = frame.contentDocument
    if (!doc) return
    const syncTheme = () => {
      doc.documentElement.setAttribute(
        'data-theme',
        document.documentElement.getAttribute('data-theme') ?? 'tokyo-night',
      )
    }
    for (const style of document.querySelectorAll('style, link[rel="stylesheet"]')) {
      doc.head.append(style.cloneNode(true))
    }
    syncTheme()
    const observer = new MutationObserver(syncTheme)
    observer.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ['data-theme'],
    })
    const dispose = render(
      () => (
        <div style={{ height: '300px' }}>
          <Page
            title="Page rail"
            leading={
              <>
                <div>{props.content}</div>
                <div>Details</div>
              </>
            }
          >
            Page content
          </Page>
        </div>
      ),
      doc.body,
    )
    cleanup = () => {
      observer.disconnect()
      dispose()
    }
  }

  return (
    <iframe
      ref={frame}
      title="Page rail preview"
      style={{ width: `${props.width}px`, height: '320px', border: '0' }}
      onLoad={mount}
      srcdoc="<!doctype html><html><head></head><body></body></html>"
    />
  )
}
const meta = {
  title: 'UI/PageRail',
  component: RailPreview,
  args: { width: 900, content: 'Navigation' },
  argTypes: {
    width: { control: { type: 'range', min: 280, max: 1200 } },
    content: { control: 'text' },
  },
} satisfies Meta<typeof RailPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Wide: Story = {
  render: (args) => (
    <div style={{ height: '300px' }}>
      <Page
        title="Page rail"
        leading={
          <>
            <div>{args.content}</div>
            <div>Details</div>
          </>
        }
      >
        Page content
      </Page>
    </div>
  ),
  argTypes: { width: { control: false } },
}
export const Narrow: Story = { args: { width: 480 } }
