/* The self-made banner, hidden in a child component of an otherwise honest
   pane: the child's own file is the application surface the header rule
   addresses. */
export function GateBannerChild(): JSX.Element {
  return (
    <header class="gate-child-banner">
      <span>hidden banner</span>
    </header>
  )
}
