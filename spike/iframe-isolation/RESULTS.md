# Results — iframe/CSP isolation (spike `nocx-lufwk`)

Measured 2026-12-07 on Linux only. The macOS half was **not** run: see
[the remainder](#the-macos-half). Every number below comes from one of the JSON
reports in [`evidence/`](evidence/), produced by the stand in [`stand/`](stand/)
inside a real Wails v3 window.

| | |
| --- | --- |
| Webview | WebKitGTK **2.54.3** (`webkit2gtk-4.1`, the library the Linux target pins), X11 under `xvfb-run` |
| Shell | Wails **v3.0.0-beta.9**, the version `go.mod` pins |
| Host | NixOS 27.05, `linux/amd64` |
| User agent in both frames | `Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/60.5 Safari/605.1.15 wails.io/605.1.15` |

Two parent shapes were measured, because a packaged build and a dev server have
different origins:

- **`wails`** — the parent is served by the Wails asset server, so its real origin
  is `wails://localhost` (Wails registers scheme `wails`, host `localhost`, on both
  platforms). This is the packaged app.
- **`http`** — the parent is a loopback page, `http://127.0.0.1:<port>`. This is the
  shape a Vite dev server has.

The panel page was framed from `http://127.0.0.1:<other port>` (distinct origin by
port) and from `http://127.0.0.2:<port>` (distinct origin by host).

## What the frame was refused, on both parent shapes

Every line is a probe of the framed page; `evidence/*-all.json` carries the exact
engine message for each.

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
| navigates the top window away (`top.location = core`) | refused under the `wails://` parent — `SecurityError: The operation is insecure.`; **accepted** under the `http` parent when the frame has no `sandbox` (`evidence/http-open.json` records the `/leave` hit and the run never settles) |

Allowed, and needed: `parent.postMessage` (the bridge), and on its own origin
`fetch` (`200 basic`) and `localStorage`. A popup is blocked without a user
gesture, so "open the parent origin and read it" was not measurable and is
uninteresting beside the fetch and navigation probes.

## `frame-ancestors` names the parent's real origin

The panel page was served twice: with `frame-ancestors wails://localhost`, and
with `frame-ancestors http://127.0.0.1:*`.

| Panel policy | `wails://localhost` parent | `http://127.0.0.1:*` parent |
| --- | --- | --- |
| `frame-ancestors wails://localhost` | framed, suite ran | **blocked** |
| `frame-ancestors http://127.0.0.1:*` | **blocked** | framed, suite ran |
| no `frame-ancestors` | framed, suite ran | framed, suite ran |

So a custom scheme is accepted in `frame-ancestors` on WebKitGTK, and the directive
can be kept: the packaged build names `wails://localhost`. A policy that names only
the loopback origin silently refuses the frame in the packaged app — the failure
mode to avoid.

## `sandbox`: the panel needs `allow-same-origin`, and it does not cost isolation

| Variant | Own-origin `fetch` and `localStorage` | Parent access | Top navigation |
| --- | --- | --- | --- |
| no `sandbox` | allowed | refused | refused under `wails://`, **accepted under `http://`** |
| `sandbox="allow-scripts allow-forms"` | **refused** (opaque origin) | refused | refused |
| `sandbox="allow-scripts allow-same-origin allow-forms"` | allowed | refused | refused |

An opaque origin breaks the panel's own storage and same-origin fetches, so
`allow-same-origin` is required for a panel that keeps state — and it does not buy
the frame anything: the parent is a different origin either way. `sandbox` without
`allow-top-navigation` is also what makes framebusting impossible in the dev-server
shape, where the engine alone allows it.

## The policy to copy

The parent (the nocx page) needs exactly one relaxation: a `frame-src` naming the
panel's loopback origin, on top of the policy the app already serves.

The panel's response headers, as measured:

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

Server-side notes that follow from the same run:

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

## The macOS half

Not run, and therefore not claimed. What stands in the way is illustrated, not
assumed: the stand builds for Darwin with no build tags and takes no Linux-specific
code path, and `.github/workflows/spike-iframe-isolation.yml` runs it on
`macos-15` and uploads the JSON report — but that workflow needs a branch on the
remote, and the pre-push gate refuses this worktree's baseline commit (`479f622ad`,
cut by the platform, carries no task link). Pushing a spike branch therefore needs
either that baseline on the remote or a commit cut in a checkout the tracker has
recorded.

What the macOS run must be read for, beyond the refusals that are SOP and not
platform code:

1. whether `wails://localhost` is the parent's origin on WKWebView too (Wails
   registers the same scheme and host), and whether `frame-ancestors` accepts it;
2. whether WKWebView frames an `http` subframe from a `wails://` page at all —
   WebKit's custom-scheme policy is the one place where the two ports of WebKit are
   known to differ;
3. whether `sandbox` blocks top navigation there as it does on WebKitGTK.

Until that report exists, the answer is "proven on WebKitGTK, unproven on WKWebView",
and the tab's stop condition is met on one of the two platforms only.

## Limits of this evidence

- Xvfb with no window manager: no popup was measurable, and the window was never
  focused. Nothing else in the suite depends on compositing.
- The parent's "binding" was a bound Go method whose invocation from a bare page
  turned out not to be reachable through the runtime this stand injects
  (`window.wails` is present but carries no `Call` namespace). The frame's refusal
  was therefore measured against `_wails`, `wails` and a plain page global — which
  is the same cross-origin rule, but the call itself was not exercised.
- The "core" is a stand-in origin, not the real nocx RPC. What is measured is that
  no request from the frame reached an origin other than its own, which is the
  property the real RPC relies on.
