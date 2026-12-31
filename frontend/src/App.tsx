import type { Component } from 'solid-js'
import { ToastHost } from './ui/toast'
import { toastHostLabels } from './i18n/kit-labels'

/**
 * App — single Solid root that owns the shell layout and provides empty hosts
 * for every part of the imperative chrome:
 *
 *   #tabbar             — TabStripBase mounts its Solid fragment here (horizontal)
 *   #panes              — PaneManager appends tab panes here (Solid MUST never
 *                         render children beneath, key, or remount this element)
 *   #sidebar            — inspector sidebar panel, managed by mountSidebar
 *
 * #tabbar stays present in both placements as the Wails drag region.
 * #body is a flex row and lists those four in that order, leading edge to
 * trailing edge.
 *
 * Per-tab surfaces (settings, connections, export) keep their own Solid roots
 * mounted into panes by the PaneContent seam — converting those is not this
 * bead's scope.
 *
 * No reactive state: the shell skeleton is static. All lifecycle and wiring
 * lives in the imperative bootstrap in main.ts.
 */
interface AppProps {
  openUrl?: (url: string) => Promise<void>
  onOpenUrlError?: (error: unknown) => void
}

const App: Component<AppProps> = (props) => {
  return (
    <>
      <div id="tabbar" class="tabbar" />
      <div id="workspace">
        <div id="body">
          <div id="catalog-sidebar" />
          <div id="center-workspace">
            <div id="context-bar" />
            <div id="panes" />
          </div>
          <div id="sidebar" />
        </div>
      </div>
      {/* The notification area. Mounted here, once, because a toast raised by a
          per-tab surface has to render above the whole window rather than inside
          the pane that raised it — and because two hosts would show every toast
          twice. It is fixed and empty until something is raised, so it costs no
          layout. */}
      <ToastHost
        labels={toastHostLabels()}
        openUrl={props.openUrl}
        onOpenUrlError={props.onOpenUrlError}
      />
    </>
  )
}

export default App
