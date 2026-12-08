import type { Component } from 'solid-js'

/** Activity — Lucide `activity` under ISC; the glyph the Services module
 *  wears on the rail. A pulse line says "what is running on this host",
 *  which is the whole of what the module opens (nocx-y5jx1). `Layers` stays
 *  the workspace chip's — two surfaces wearing one glyph is how a rail
 *  button becomes ambiguous. */
const ActivityIcon: Component = () => (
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
    <path d="M22 12h-2.48a2 2 0 0 0-1.93 1.46l-2.35 8.36a.25.25 0 0 1-.48 0L9.24 2.18a.25.25 0 0 0-.48 0l-2.35 8.36A2 2 0 0 1 4.49 12H2" />
  </svg>
)

export default ActivityIcon
