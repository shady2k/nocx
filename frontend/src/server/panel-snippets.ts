import type { SnippetsClient } from '../snippets/snippets-client'

type Library = Pick<SnippetsClient, 'list' | 'update'>

// Keep the parent as the only owner of the library API. The bound Snippets
// frame can read and edit Saved commands through these two typed messages.
export async function answerPanelSnippets(
  event: MessageEvent,
  frame: HTMLIFrameElement,
  origin: string,
  library: Library,
  isCurrent: () => boolean,
): Promise<void> {
  const child = frame.contentWindow
  if (!child || event.source !== child || event.origin !== origin) return
  const message: unknown = event.data
  if (
    typeof message !== 'object' ||
    message === null ||
    !('type' in message) ||
    !('request' in message) ||
    typeof message.request !== 'number' ||
    !Number.isSafeInteger(message.request) ||
    message.request < 1
  )
    return
  const reply = { type: 'davish.panel.snippets-result', request: message.request }
  let value: Awaited<ReturnType<Library['list'] | Library['update']>>
  try {
    if (message.type === 'davish.panel.snippets-list' && Object.keys(message).length === 2) {
      value = await library.list()
    } else if (
      message.type === 'davish.panel.snippets-update' &&
      Object.keys(message).length === 5 &&
      'id' in message &&
      typeof message.id === 'string' &&
      'title' in message &&
      typeof message.title === 'string' &&
      'body' in message &&
      typeof message.body === 'string'
    ) {
      value = await library.update(message.id, message.title, message.body)
    } else {
      return
    }
  } catch {
    if (isCurrent() && frame.contentWindow === child)
      child.postMessage({ ...reply, failed: true }, origin)
    return
  }
  if (isCurrent() && frame.contentWindow === child) child.postMessage({ ...reply, value }, origin)
}
