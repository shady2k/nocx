import type { Component } from 'solid-js'

/**
 * ScrollText — Lucide `scroll-text` under ISC.
 * A document with lines of text: the Logs module's rail entry in the server
 * rail (nocx-e6kmg.9), where the module reads a host's log output. `TextQuoteIcon`
 * is a saved phrase (snippets), not the stream a machine writes.
 */
const ScrollTextIcon: Component = () => (
  <svg
    xmlns="http://www.w3.org/2000/svg"
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    stroke-width="2"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
  >
    <path d="M15 12h-5" />
    <path d="M15 8h-5" />
    <path d="M19 17V5a2 2 0 0 0-2-2H4" />
    <path d="M8 21h12a2 2 0 0 0 2-2v-1a1 1 0 0 0-1-1H11a1 1 0 0 0-1 1v1a2 2 0 1 1-4 0V5a2 2 0 1 0-4 0v2a1 1 0 0 0 1 1h3" />
  </svg>
)

export default ScrollTextIcon
