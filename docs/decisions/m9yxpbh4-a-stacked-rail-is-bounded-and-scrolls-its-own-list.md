# ADR-m9yxpbh4 — A stacked rail is a bounded column that scrolls its own list

- **Status:** Accepted (Development Coordinator decision, 2026-12-12, `ALX-3738`;
  the requirement was delegated without a prescribed CSS — "either the rail scrolls in its
  own area and the content really opens, or the rail collapses, but neither part displaces
  the other")
- **Date:** 2026-12-12
- **Refines:** §6.2 of
  [the UI shell kit design spec](../../.internal/specs/2026-07-27-ui-shell-kit-and-theming-design.md)
  — it replaces the clause "at the narrow breakpoint the rail stacks above the content and
  does not scroll independently". The two-owners rule itself is untouched: the rail and the
  content scroller are still the only two scroll owners, and there is still no third.
- **Related:** `nocx-vuhkm` (the defect), `nocx-dgsp` (the compact stacked rail this
  replaces the height strategy of), `nocx-82l9.2` (the content chain under it), `ALX-3642`
  (the visual acceptance that reproduced it on `v0.10.0-nightly.202612112315`).

## Context and problem

`Page` puts an optional rail beside a content scroller. At `@media (max-width: 640px)` the
body becomes a column and the rail stacks above the content. The narrow rule declared the
rail `overflow-y: visible`, and §6.2 said the stacked rail "does not scroll independently" —
a sentence written when a rail was three short words and shorter than the pane.

Nothing enforced that. A flex item's automatic minimum size is its own content, so the rail's
list was its floor: once the catalogue grew past the pane, the rail took the whole body and
the content below it opened at 0px. Measured on the shipped nightly at the app's own minimum
window (640×844, `uistate.MinWindowWidth`): the Settings rail's 21 section rows measure
~780px with search and filter, `.ui-page__contained` and `.ui-page__scroll` are pushed off
the bottom edge, and clicking any section shows nothing — every section of every Settings
page, on both themes. The earlier occurrence (`nocx-dgsp`) had been "fixed" by trimming the
rail's chrome and shrinking its type, which bought two rows of slack and re-armed the same
wall at section twelve.

The three in-place answers each collide with a rule that has its own test, which is why this
is a decision rather than a patch: letting the rail paint over the content, making
`.ui-page__body` the scroll owner (a third scroll container, forbidden by name), and trimming
chrome (the failed answer above).

## Decision

**The stacked rail is the same thing the side-by-side rail is: a bounded column that may
scroll its own list.** Only its axis changes.

- `base.css`'s narrow block declares the rail `flex: 0 0 auto`, `min-height: 0`,
  `max-height: 45%` and `overflow-y: auto`.
- 45% is a share of the **page body**, not of the window, so whatever chrome sits above the
  body (a header, a tab strip, a status bar) cannot turn the bound into the whole pane. The
  content keeps at least 55% of the body at every window size the app allows.
- `min-height: 0` is explicit, not decorative. Without it the automatic minimum size is the
  list's height and the bound above is advisory — that is exactly the defect.
- A surface may still size the rail's **width**, and only in the wide layout: in a column the
  rail's main axis is the block axis, so a `flex` basis written for a width silently becomes
  a height and re-creates the defect from the other side. `settings.css` therefore carries its
  `flex: 0 0 clamp(200px, 18vw, 260px)` inside `@media (min-width: 641px)`.
- The stacked rail still trims its chrome (`nocx-dgsp`): a shorter list is less to scroll,
  and compacting is a rail property, not a surface's.

**What is deliberately not done.** The rail does not collapse into a menu, a select or a
disclosure. `Page` is generic — `leading` is arbitrary JSX a surface hands it — so a collapse
would have to be a second representation of every rail's contents, and the kit cannot invent
one without knowing what it holds. A bounded scroller is the answer that works for any rail.

## Why this rather than the alternatives

**Let the rail scroll without a bound.** Half a fix: the rail still takes the pane when its
list is long enough, and the content is still 0px. The bound is the part that makes the
contract hold at any catalogue size.

**Make the body the scroll owner at the narrow breakpoint.** It is the smallest CSS, and it
was rejected deliberately: a page would have three scroll owners (rail, content scroller,
body) whose interaction depends on which one the gesture started in, and §6.2 forbids a third
by name. It also scrolls the rail away from the section it navigates.

**Collapse the rail.** See above: the kit does not know what the rail holds. A collapse that
works for Settings' grouped nav works for nothing else, and the next surface with a rail
would need its own.

**Keep trimming chrome.** Measured, not argued: the last round of trimming (`nocx-dgsp`) gave
the narrow layout about 30px of slack, and the next eleven rows consumed it. A height
strategy that is a race against the catalogue is not a bound.

## Consequences

- At the narrow breakpoint the rail always occupies at most 45% of the page body and scrolls
  inside that. A Settings rail at 640×844 is ~350px tall with 21 sections inside it; the
  content below is ~430px and every section opens with visible content.
- A keyboard or pointer user reaches the rail's later items by scrolling the rail, and the
  content by scrolling the content — two scrollers, both self-contained, neither moving the
  other. The rail's scrollbar appears only when the list does not fit.
- §6.2's narrow clause and `frontend/src/ui/README.md`'s `PageRail` row say this now. Code
  comments, the internal spec and the kit test are one statement of the contract, because the
  previous clause was true only while nobody counted the rows.
- `e2e/scroll-ownership.spec.ts` and `e2e/proof-matrix.spec.ts` asserted the old clause by
  name ("the rail is NOT scrollable at ≤640px"). Both are amended here to assert the new one:
  the rail is bounded and scrolls, the content scroller still owns the content, and the
  content has real height below the rail — not 0px, and not padding around an empty box.
- The next person inherits one trap to keep in mind: **a `flex` basis is an axis, and the
  axis changes with the layout.** Any surface rule that sizes the rail by `flex` belongs in
  the wide layout.
- `frontend/src/ui/page-rail-narrow.test.ts` is the structural guard. It reads `base.css`
  from disk, isolates the narrow block, and refuses a stacked rail that is unbounded,
  non-scrolling, or allowed to grow its automatic minimum from its list — plus a surface rule
  that resizes the rail outside a wide-layout query. jsdom computes no layout, so a real
  browser still owns the proof that the resolved chain scrolls; `e2e/settings-scroll.spec.ts`
  is where that lives.
