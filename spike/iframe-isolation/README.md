# iframe/CSP isolation stand (spike for `nocx-lufwk`)

The stop condition of iteration 2 in `docs/milestones/v0-10.md`:
can a page served from its own loopback origin, framed by the nocx window and held
to a narrow CSP, reach the window's Wails bindings, the nocx core RPC, the parent's
origin or the parent's DOM?

This directory is a **spike**: it is not product code, nothing in the product
imports it, and what it produces is evidence, not a panel. It sits on `main` so the
panel's tab can cite the measurement it stands on — no product target builds, tests
or ships anything under here.

## What it does

`stand` is a real Wails v3 application (the same `pkg/application` the app uses), so
the framed page sits in the same webview the shipped build runs: WebKitGTK 2.54
(`webkit2gtk-4.1`, the library the Linux target pins) and WKWebView on macOS.

- Two loopback origins are started for the framed page — `127.0.0.1:<port>` and
  `127.0.0.2:<port>` — and one "core" origin answers the report the parent posts and
  records every other request it receives. A frame that reaches one of those routes
  is a hole in the CSP, not a pass.
- The parent page is served either from the Wails asset server (`wails://localhost`,
  the production shape) or from a loopback page (`http://127.0.0.1:<port>`, the shape
  a dev server has). The window loads it and frames six variants of the panel page:
  distinct port, distinct host, each with and without `frame-ancestors`, and with and
  without a `sandbox` that keeps its own origin.
- The framed page runs a probe suite: it reads `parent.document`, `parent.location`,
  `parent.localStorage`, the parent's globals (`wails`, `_wails`, `go`, a plain
  function), it fetches the core origin with and without CORS, opens a WebSocket to
  it, loads an image and sends a beacon from it, calls `eval` and `new Function`,
  fetches and stores on its own origin, tries `document.domain`, and finally tries to
  navigate the top window away.
- Every probe records what the engine did, refusals and permissions alike. The report
  is JSON: platform and WebKit version, the two policies, each variant's results, and
  every hit the core origin received.

## Running it

Linux (needs `webkit2gtk-4.1`, `gtk3`, and a display — `xvfb-run` is enough):

```bash
go build -tags gtk3 -o /tmp/stand ./spike/iframe-isolation/stand
xvfb-run -a /tmp/stand -mode=wails -out=/tmp/report.json
```

macOS (no tags; WKWebView):

```bash
go build -o /tmp/stand ./spike/iframe-isolation/stand
/tmp/stand -mode=wails -out=/tmp/report.json
```

The macOS half runs through `.github/workflows/spike-iframe-isolation.yml`, which
builds the stand with no tags on `macos-15` and uploads one report per cell. It is
dispatch-only and never a gate, so nothing waits on it and no required check reads
it:

```bash
gh workflow run .github/workflows/spike-iframe-isolation.yml
```

Its matrix is the set of cells the answer needs — both parent shapes, with and
without the framebusting probe, plus a cell that frames only the sandboxed page (see
`RESULTS.md`, "How the macOS half was run").

Flags: `-mode=wails|http`, `-only=<variant[,variant]>`, `-timeout`, `-out`,
`-verbose`, `-framebust=false` (skip the top-navigation probe, which ends the run
when the engine accepts it).

## Reading a report

`completed` says the run settled and has at least one report. `reports` holds each
variant's probe results; `hits` must be empty — a `path` there is a request the
frame got through. `navigation` records whether the frame could navigate the top
window away.

`frames.frames` is the parent's own view of the six variants it framed, and it is
what tells an absent variant from a silent one: `loaded` counts load events,
`hello` counts the message the panel's script sends as its first statement (0
means the script never ran — a refused `frame-ancestors` or a sandboxed opaque
origin), and `errors` carries uncaught failures. A variant with `hello` but no
report was cut off mid-suite.

`notes` records what the run could not measure and what it dropped: a loopback
alias the host would not bind, a settle deadline, a POST that arrived empty
because a framebusting probe took the parent away in the middle of it. An empty
body is never stored — one would make `json.MarshalIndent` refuse the whole
document — so the note is the only trace it existed.
