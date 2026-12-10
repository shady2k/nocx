# The panel's colour scheme (`ALX-3496`)

The embedded `davish` panel is a **separate document** ([ADR-5pfm5ste](../../decisions/5pfm5ste-the-panels-document-belongs-to-davish-and-nocx-launches-it.md)):
`nocx` never injects CSS into it, never repaints its components, and never reads
its storage. The one thing `nocx` does own is what colour the shell is in, so the
theme crosses the boundary as a **launch parameter plus one message**, and the
panel's document decides what to do with it.

This file is the contract's `nocx` half and the reference for the fork half
(`ALX-3499`, item 8). It is not an ADR: no boundary in the ADs moves, and the
scheme is a presentation fact rather than a decision about ownership.

## The vocabulary

Two values, and they are a **scheme**, not a theme id:

| scheme  | nocx themes                                                   |
| ------- | ------------------------------------------------------------- |
| `dark`  | `graphite` (default), `tokyo-night`, `ayu-dark`, and the rest |
| `light` | `light`, `catppuccin-latte`, `solarized-light`                |

`nocx` has thirteen themes, each a CSS file; the panel's document has
`dark` and `light`, because `davish`'s `tokens.css` declares two. The pairing is
a property of a theme, so it is declared once, in the renderer that owns the
catalogue: `THEME_SCHEMES` in
[`frontend/src/renderers/theme-bootstrap.ts`](../../../frontend/src/renderers/theme-bootstrap.ts).
A theme added without a row fails `theme-catalogue.test.ts`.

## 1. Launch: the scheme travels with the frame's parameters

```
renderer                transport                launcher              child
THEME_SCHEMES[applied] ─▶ serverpanel.bootstrap ─▶ DAVISH_PANEL_THEME ─▶ ./api/panel
    'dark' | 'light'        {theme}                  'dark' | 'light'     dataset.theme
```

- The renderer reads the theme it has **applied** (`currentColorScheme()`) and
  sends it as `theme` on `serverpanel.bootstrap`.
- The transport accepts only `dark` or `light` and refuses anything else: a
  theme id is the renderer's vocabulary and the frame has no third colour.
- The launcher puts `DAVISH_PANEL_THEME=<scheme>` in the child's environment.
  **An environment variable, not a flag**, for a measured reason: `davish`
  parses `panel`'s flags strictly (`flag.Parse`), so a `--theme` it does not know
  ends the child with a usage error. An older component never reads the
  variable and is therefore unaffected.
- The child passes it to its page (today: as part of `./api/panel`), which sets
  `document.documentElement.dataset.theme` before the applet mounts, so the
  first frame is already in `nocx`'s colour.

## 2. A switch: one message to the open frame

```js
frame.contentWindow.postMessage({ type: 'davish.panel.theme', theme: 'light' }, origin)
```

- Sent by the panel tab (`PANEL_THEME_MESSAGE` in
  [`frontend/src/server/server-panel.tsx`](../../../frontend/src/server/server-panel.tsx))
  whenever the derived scheme changes, and once more after the frame fires `load`.
- `origin` is the frame's own loopback origin, taken from the URL the element
  carries — never `*`.
- The panel's document listens, checks that the sender is its parent, and applies
  the value to the same `dataset.theme`. Nothing reloads: the bootstrap URL is
  good for one page load, and a reload would spend it and restart the child.
- Two dark themes in a row send nothing at all: the palette moved, the colour the
  panel paints in did not.

The message type carries `davish`'s own name, not `nocx`'s: the fork's build
carries no `nocx` name, branding or tracker id.

## 3. An older component

A component built before this contract

- ignores `DAVISH_PANEL_THEME` (an unread environment variable is nothing), and
- has no `message` listener (an event nobody reads).

So it keeps framing and paints in its own default scheme, in both directions and
on both moments. There is no fallback path to keep in step, because there is no
second code path: the same two inputs are simply not observed.

## Out of scope

`nocx` does not inject CSS or a `<style>` into the frame, does not set
`dataset.theme` on the frame's document from outside, does not read or write the
panel's storage, and does not repaint the panel's components. The fork's half —
reading the variable, publishing it in its page, listening for the message — is
`ALX-3499`; the signed component that carries it is `ALX-3502`.
