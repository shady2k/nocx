/** The three numbers a scroll container reports about itself. */
export interface ScrollBox {
  scrollTop: number
  clientHeight: number
  scrollHeight: number
}

/**
 * Which edges of a scroll container are cut — content hidden above the top,
 * below the bottom, or both.
 *
 * The one-pixel tolerance is not slack: a scroll container's numbers are
 * fractional under a non-integer device pixel ratio, and a half-pixel
 * remainder is not "there is more to read". Announcing one would be exactly
 * the lie the fade exists to avoid.
 */
export function overflowEdges(box: ScrollBox): { start: boolean; end: boolean } {
  return {
    start: box.scrollTop > 1,
    end: box.scrollTop + box.clientHeight < box.scrollHeight - 1,
  }
}

/**
 * Keep the fade in step with scrolling, viewport resizes and content changes.
 * A capped scroll container can gain content without changing its own size.
 */
export function observeVerticalOverflow(element: HTMLElement): () => void {
  const update = () => {
    const { start, end } = overflowEdges(element)
    element.toggleAttribute('data-overflow-start', start)
    element.toggleAttribute('data-overflow-end', end)
  }

  update()
  element.addEventListener('scroll', update, { passive: true })
  const box = new ResizeObserver(update)
  box.observe(element)
  const content = new MutationObserver(update)
  content.observe(element, { childList: true, subtree: true, characterData: true })
  return () => {
    element.removeEventListener('scroll', update)
    box.disconnect()
    content.disconnect()
  }
}
