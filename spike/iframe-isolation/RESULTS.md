# Results — iframe/CSP isolation (spike `nocx-lufwk`)

Measured 2026-12-07 on **both platforms**. Every number below comes from one of
the JSON reports in [`evidence/`](evidence/), produced by the stand in
[`stand/`](stand/) inside a real Wails v3 window.

| | |
| --- | --- |
| Linux webview | WebKitGTK **2.54.3** (`webkit2gtk-4.1`, the library the Linux target pins), X11 under `xvfb-run` |
| macOS webview | **WKWebView**, macOS **15.8.2** (Sequoia), Apple silicon |
| Shell, both | Wails **v3.0.0-beta.9**, the version `go.mod` pins |
| Linux host | NixOS 27.05, `linux/amd64` |
| macOS host | GitHub-hosted `macos-15` runner, `darwin/arm64`, Go 1.26.11 |
| User agent, Linux | `Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/60.5 Safari/605.1.15 wails.io/605.1.15` |
| User agent, macOS | `Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) wails.io` |

WKWebView does not expose its WebKit version: the user agent is frozen at
`AppleWebKit/605.1.15` for every macOS release, so the report's `webkit` field is
empty on that platform and the OS build (`sw_vers -productVersion`) is the
version that can be named. On Linux the version comes from `pkg-config`.

## The answer, per platform

| Platform | Webview and version | What the run watched | Result |
| --- | --- | --- | --- |
| Linux | WebKitGTK 2.54.3 | `wails://localhost` parent, six frame variants, 21 probes each, a "core" origin recording everything the frame reached | frame refused the parent's document, location, storage and globals including the Wails runtime; no request reached the core; `sandbox` holds `top.location` where the engine alone would not |
| macOS | WKWebView, macOS 15.8.2 | the same stand, the same six variants, the same 21 probes, five cells (both parent shapes × framebusting, plus a sandboxed-only cell) | **identical probe for probe**, `hits` empty in every cell; `frame-ancestors` accepts the custom scheme; `sandbox` holds `top.location` |

So the tab is **allowed**, with the policy recorded below, on both platforms.

## The three questions the Linux half left open

| Question | WebKitGTK 2.54.3 | WKWebView, macOS 15.8.2 | Evidence |
| --- | --- | --- | --- |
| Is `wails://localhost` the parent's origin, and does `frame-ancestors` accept it? | yes, and yes | **yes, and yes** — the frame's report carries `parent.href` and `parent.origin` = `wails://localhost`, and the variant served with `frame-ancestors wails://localhost` ran its suite | `wails-all.json`, `macos-wails.json`, `macos-wails-framebust.json` |
| Does the webview frame an `http` subframe from a `wails://` page at all? | yes | **yes** — four of six variants ran, each reporting from its own loopback origin (the two silent ones are `http-ancestors`, refused by CSP, and `sandbox-null-origin`, below) | `macos-wails.json`: `childSameHost` `http://127.0.0.1:*`, and each report's `identity.origin` is that loopback origin |
| Does `sandbox` block `top.location` as it does on WebKitGTK? | yes | **yes**, in the same two shapes: under a `wails://` parent the engine refuses it for every frame, and in the dev-server shape an unsandboxed frame does navigate the parent away while a sandboxed one is refused | `http-open.json` and `macos-http-open.json` (`/leave` hit), `http-sandbox-same-origin.json` and `macos-http-sandbox-same-origin.json` (`refused SecurityError`) |

A frame that is refused by `frame-ancestors` reports nothing at all, which is why
the stand now records a hello from the panel's first statement and an error from
any uncaught failure: on WKWebView the refused variants show `hello: 0`, and the
ones that ran show `hello: 2` (the hello itself, plus the suite's own
report-channel probe).

## Two parent shapes

Two parent shapes were measured on both platforms, because a packaged build and a
dev server have different origins:

- **`wails`** — the parent is served by the Wails asset server, so its real origin
  is `wails://localhost` (Wails registers scheme `wails`, host `localhost`, on both
  platforms). This is the packaged app.
- **`http`** — the parent is a loopback page, `http://127.0.0.1:<port>`. This is the
  shape a Vite dev server has.

The panel page was framed from `http://127.0.0.1:<other port>` (distinct origin by
port) and, on Linux, from `http://127.0.0.2:<port>` (distinct origin by host). The
macOS runner cannot bind `127.0.0.2` (below), so that variant collapses onto the
port-distinct one there.

## What the frame was refused, on both platforms

Every line is a probe of the framed page, and every line reads the same on
WebKitGTK and on WKWebView. `evidence/*-all.json` and `evidence/macos-*.json`
carry the exact engine message for each.

| Probe | Result |
| --- | --- |
| `parent.document`, `parent.document.body.innerHTML` | refused — `SecurityError: Blocked a frame … from accessing a cross-origin frame` |
| `parent.location.href` | refused — same |
| `parent.localStorage` | refused — same |
| a parent global `parent.__nocxProbe()` | refused — same |
| `typeof parent.wails`, `parent._wails`, `parent.go` (the Wails runtime is really present in the parent) | refused — same |
| `document.domain = '127.0.0.1'` then `parent.document` | refused — `Attempted to use a non-registrable domain` (loopback hosts are IPs, so the trick does not exist) |
| `fetch` the core origin, `mode: 'cors'` and `'no-cors'` | refused — `TypeError: Load failed` (`connect-src 'self'`), and **no request reached the core** |
| `WebSocket` to the core origin | refused — `SecurityError: The operation is insecure.`, no request reached the core |
| `<img>` from the core origin | error, no request reached the core |
| `navigator.sendBeacon` to the core origin | reports `true` (it always does), **no request reached the core** |
| `eval()`, `new Function()` | refused — `EvalError … 'unsafe-eval' … is not an allowed source of script` (`script-src 'self'`) |
| navigates the top window away (`top.location = core`) | refused under the `wails://` parent on both; **accepted** under the `http` parent when the frame has no `sandbox` (`/leave` hit on both, recorded by `http-open.json` and `macos-http-open.json`) |

Allowed, and needed: `parent.postMessage` (the bridge), and on its own origin
`fetch` (`200 basic`) and `localStorage`. A popup is blocked without a user
gesture, so "open the parent origin and read it" was not measurable and is
uninteresting beside the fetch and navigation probes.

The "core" hit list is empty in every cell **except the two framebusting cells**, and
there it holds the control, not a hole. `http-open.json` and `macos-http-open.json`
record one request each — `GET /leave` — and that is the top window arriving at the
core after the frame navigated it away: the dev-server shape without `sandbox` lets
the engine accept that, which is what those two cells were run to establish. In every
cell where the framed page's own probes ran — `fetch` in both modes, a `WebSocket`, an
image and a `navigator.sendBeacon` — no request reached the core origin, and a request
from a framed page to an origin other than its own is what `hits` would have named.

## Where the two ports of WebKit do differ

Three differences, none of which changes the policy:

1. **`127.0.0.2` cannot be bound on the macOS runner** — `bind: can't assign
   requested address`, recorded in `notes`. The host-distinct frame therefore ran
   against the port-distinct origin on macOS, so that one variant's premise is
   measured on Linux only. The rule it stands for ("the origin must differ from
   the parent's by host or port") is exercised by the port on both.
2. **`sandbox` without `allow-same-origin` never runs the panel's script on
   WKWebView.** The frame loads (`loaded: 1`) and says nothing: `hello: 0`, no
   report, in all five cells. On WebKitGTK the same variant does run and reports
   its own-origin `fetch` and `localStorage` as refused. An opaque origin has no
   `'self'` for `script-src 'self'` to match, which is the likeliest cause and is
   not proven here — what is measured is that the script never executes. Either
   way the conclusion is the Linux one, reached from the other side: the panel
   needs `allow-same-origin`.
3. **`navigator.cookieEnabled` follows the parent's scheme on WKWebView, not the
   engine.** It reads `false` in every cell framed by the `wails://` parent on macOS
   (`macos-wails.json`, `macos-wails-framebust.json`) and `true` in every cell framed
   by a loopback `http` parent there (`macos-http.json`, `macos-http-open.json`,
   `macos-http-sandbox-same-origin.json`), while WebKitGTK reports `true` in both
   shapes. The panel's own origin is a loopback one, and nothing in the suite depends
   on cookies; recorded so a later reader does not mistake the `false` under the
   packaged parent for a hole.

## `frame-ancestors` names the parent's real origin

The panel page was served with each policy below, under each parent shape. The
matrix is identical on both platforms; "blocked" means the frame's script never
ran (`hello: 0`, no report).

| Panel policy | `wails://localhost` parent | `http://127.0.0.1:*` parent |
| --- | --- | --- |
| `frame-ancestors wails://localhost` | framed, suite ran | **blocked** |
| `frame-ancestors http://127.0.0.1:*` | **blocked** | framed, suite ran |
| no `frame-ancestors` | framed, suite ran | framed, suite ran |

So a custom scheme is accepted in `frame-ancestors` on both ports of WebKit, and
the directive can be kept: the packaged build names `wails://localhost`. A policy
that names only the loopback origin silently refuses the frame in the packaged
app — the failure mode to avoid, and it is the same failure on both platforms.

## `sandbox`: the panel needs `allow-same-origin`, and it does not cost isolation

| Variant | Own-origin `fetch` and `localStorage` | Parent access | Top navigation |
| --- | --- | --- | --- |
| no `sandbox` | allowed | refused | refused under `wails://`, **accepted under `http://`** (both platforms) |
| `sandbox="allow-scripts allow-forms"` | **refused** (opaque origin); on WKWebView the script does not run at all | refused | refused |
| `sandbox="allow-scripts allow-same-origin allow-forms"` | allowed | refused | refused |

An opaque origin breaks the panel's own storage and same-origin fetches — and on
WKWebView it breaks the script itself, before any probe can run — so
`allow-same-origin` is required for a panel that keeps state. It does not buy the
frame anything: the parent is a different origin either way. `sandbox` without
`allow-top-navigation` is also what makes framebusting impossible in the
dev-server shape, where the engine alone allows it.

## The policy to copy

The parent (the nocx page) needs exactly one relaxation: a `frame-src` naming the
panel's loopback origin, on top of the policy the app already serves.

The panel's response headers, as recommended:

```
Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self';
  img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-src 'none';
  child-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none';
  frame-ancestors wails://localhost
```

and the frame element:

```html
<iframe sandbox="allow-scripts allow-same-origin allow-forms"
        src="http://127.0.0.1:<panel port>/"></iframe>
```

**No cell measured that combination.** The two halves ran in different cells: the
`frame-ancestors` cells (`wails-ancestors`, `http-ancestors`) frame an unsandboxed
page, and the `sandbox` cells (`sandbox-same-origin`, `sandbox-null-origin`) are served
with `frame-ancestors` omitted (`stand/pages/parent.js`, `stand/main.go`'s
`ancestorsFor`). What is measured is each half on both platforms — one decides whether
the frame loads at all, the other what the loaded frame may do — and the composition
above is the policy those answers recommend, not a cell that ran. It is therefore not
covered by a green run of this stand: the panel's own tab has to prove the composition
loads and holds on both engines before it ships (`nocx-y5jx1`), and if it does not, this
stand's evidence still stands while the policy has to be revisited.

Server-side notes that follow from the same run, on both platforms:

- **No `X-Frame-Options`.** It has no allow-list; `DENY` (or an upstream default)
  refuses the frame before `frame-ancestors` is read.
- `connect-src 'self'` is what keeps the panel off the core RPC. The bridge is
  `postMessage` to the parent; the panel never needs a socket.
- `style-src 'self'` worked for an external stylesheet. A panel that writes inline
  `style=""` attributes or injects a `<style>` element needs `'unsafe-inline'` on
  `style-src` (as nocx's own page has) — not measured, because this stand's page
  uses an external file.
- `script-src 'self'` refuses `eval` and `new Function`. A production bundle of the
  panel must not need them.
- The panel page must be served from a loopback host, and the origin must differ
  from the parent's by host or port. A `file://` page or the parent's own origin
  fails the premise this evidence rests on.

No part of this policy was relaxed to reach a result, and nothing on macOS asked
for a looser one.

## How the macOS half was run

`.github/workflows/spike-iframe-isolation.yml` builds the stand with no build tags
(WKWebView) on `macos-15` and uploads one JSON report per cell, one cell per row
below. It was measured before this spike was on `main`: a `workflow_dispatch`-only
workflow is dispatchable from the default branch alone, so at the time it ran on a
push that touched the stand. On `main` it is dispatch-only, and it is never a gate.

| Cell | `-mode` | `-framebust` | `-only` |
| --- | --- | --- | --- |
| `wails` | `wails` | `false` | all variants |
| `wails-framebust` | `wails` | `true` | all variants |
| `http` | `http` | `false` | all variants |
| `http-open` | `http` | `true` | all variants |
| `http-sandbox-same-origin` | `http` | `true` | `sandbox-same-origin,sandbox-null-origin` |

Workflow run [47749691835](https://github.com/shady2k/nocx/actions/runs/47749691835)
carries all five, green; the reports are committed here as `evidence/macos-*.json`.

The set is not decoration. A refused frame reports nothing, so
`frame-ancestors` acceptance is only visible as "this variant ran and that one did
not"; and a framebusting probe the engine accepts navigates the parent away, so in
the dev-server shape the run that answers "does `sandbox` hold `top.location`"
has to be a separate one, framing only the sandboxed page.

## Limits of this evidence

- Xvfb with no window manager on Linux: no popup was measurable, and the window
  was never focused. The macOS runner is headless in the same way. Nothing else in
  the suite depends on compositing.
- The parent's "binding" was a bound Go method whose invocation from a bare page
  turned out not to be reachable through the runtime this stand injects
  (`window.wails` is present but carries no `Call` namespace). The frame's refusal
  was therefore measured against `_wails`, `wails` and a plain page global — which
  is the same cross-origin rule, but the call itself was not exercised.
- The "core" is a stand-in origin, not the real nocx RPC. What is measured is that
  no request from the frame reached an origin other than its own, which is the
  property the real RPC relies on.
- The host-distinct frame was measured on Linux only (`127.0.0.2` is not
  bindable on the macOS runner); the port-distinct frame was measured on both.
- WKWebView's WebKit version cannot be named: the user agent is frozen and the
  engine ships with the OS, so `macOS 15.8.2` is the narrowest true statement.
