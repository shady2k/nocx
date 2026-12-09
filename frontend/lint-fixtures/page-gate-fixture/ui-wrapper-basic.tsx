/* The positive wrapper, declared under src/ui/: it renders Page on every
   branch, which is what makes it official. */
import { Show, type JSX } from 'solid-js'
import { Page } from '../page'

export function GateWrapper(props: { children: JSX.Element }): JSX.Element {
  return (
    <Show when={true} fallback={<Page title="Gate empty">nothing yet</Page>}>
      <Page title="Gate">{props.children}</Page>
    </Show>
  )
}
