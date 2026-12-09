# ADR-6qyx64et — a module the local host cannot run is answered, not framed

- **Status:** accepted (2026-12-09)
- **Date:** 2026-12-09
- **Taken from** `ALX-3419` / `nocx-e6kmg.4` — the owner's screenshot of a macOS nightly, where
  `Services · This machine` was a blank panel with one barely readable line. Supersedes the half of
  ADR-5pfm5ste §5 that gives `tool missing` to the applet for every host, and extends
  ADR-x3ky9s8b (the launcher and the bridge it speaks).

> **The screen in that screenshot has a cause of its own, measured afterwards.** The panel's
> document never mounted on any host, macOS or Linux, because davish's HTTP handler requires the
> nonce PATH in `Referer` and WebKit trims a third-party frame's referrer to the origin
> (`Referer: http://127.0.0.1:41395/`, no path) — the packaged window is `wails://localhost`, so the
> frame is always third-party. Reproduced off-Mac on 2026-12-09, same-site parent against
> cross-site parent, with the request davish received as the evidence; recorded in `AGENTS.md`. This
> record is NOT the fix for that: it is the local host's answer for a module whose manager the
> machine does not have, which `v0-10` requires whether or not the applet can be framed.

## Context

`Services` reads one operation on its host: `systemctl list-units` (ADR-5pfm5ste §3,
ADR-x3ky9s8b). The panel does not draw that list — davish does, inside the frame — and
ADR-5pfm5ste §5 therefore handed `tool missing` to the applet: "it reads `systemctl` itself once the
command runs, and reports exit 127 on its own page". The reasoning was about ownership of the
READ, and it holds. What it did not survive is the second half: that the applet's page is a page a
person can read on every host.

`docs/milestones/v0-10.md` says the opposite in one sentence — "where the required manager or
utility is absent, explain the unavailable operation" — and `ALX-3231` fixed the scope of it: no
macOS service manager is added, and the local host is supported exactly as an SSH host is
(`nocx-vdilh`). `nocx-y5jx1`'s own acceptance criterion is the same fact once more: "a host without
the required tool or helper shows the reason, not an empty successful panel".

On 2026-12-09 the owner ran a nightly on a Mac and opened `Services · This machine`. The tab's
header said `Connected · via nocx`, the frame loaded, and the body was empty apart from
`t.errors.INTERNAL` — "Something went wrong." — in the light-theme text colour on davish's
dark-mode wallpaper (`--wallpaper-base` `#161b27`, which the panel page takes from
`prefers-color-scheme` because no `data-theme` is set). Every part of that is measurable in the
screenshot: davish's stylesheet applied, no panel UI mounted, and the page's own startup `catch`
had written its one string into an empty `#app`. The statements inside davish that threw are not
visible from outside a cross-origin frame, so nocx cannot fix them, cannot detect them, and must
not depend on that page being an answer.

There is no `systemctl` on macOS at all. nocx started a child, held a bridge open and framed a
document for a module that could never work on that host — and the only thing standing between the
person and a blank panel was davish's page, which (for the separate reason above) did not render
an explanation either.

## Decision

1. **A module declares the program it needs from its host, beside its own name.**
   `moduleTool` in `internal/serverpanel` is that one place: `services` reads `systemctl`. It is the
   PROGRAM and nothing else — whether a manager resolves and whether it is RUNNING are different
   questions, and the second one stays the applet's, on the applet's page.
2. **A bridge whose host's tooling this process can answer for implements `HostTools`; the local
   bridge is the only one.** The local machine IS the machine this process runs on, so
   `exec.LookPath` there is the host's PATH and the answer is a fact, not a guess.
3. **A far host is not asked.** Nothing in nocx has ever learned a remote host's operating system —
   the connect path does not ask and the integration hello does not report it
   (`internal/transport/ws_agent.go` records the same limit where the assistant prompt needs the
   fact and must leave it out). A far bridge therefore does not implement `HostTools`, no answer is
   read as absence, and the applet's own page keeps answering for its host — which is what
   ADR-5pfm5ste §5 decided, unchanged.
4. **The launcher answers the contract's `tool missing` before it starts a child.** The reason is the
   one `contracts/serverpanel.bootstrap.schema.json` already carries, and the surface already draws
   it as a `StatusCard` naming the module and the host, so no new reason, no new card and no
   protocol change: a build that answered this reason frames nothing and says why.

## Consequences

- On macOS, `Services · This machine` renders the kit's card instead of a broken frame, and the
  same holds for any local machine without `systemctl` (a container, a WSL image).
- One child and one bridge fewer per attempt on such a host: the launcher no longer spawns a
  process whose only outcome was a blank panel.
- The gate is about the program being ABSENT, never about systemd's state. A host where `systemctl`
  exists but no manager is running still gets the applet's own answer — the one place that reads the
  command's exit status.
- A far host whose OS has no systemd keeps the applet's answer, and the applet's answer to a frame
  it cannot survive remains a defect of the component, filed in `shady2k/davish`, not a reason to
  guess the host's platform here.

## The rule this measurement bought (it belongs in `AGENTS.md`, not only here)

**A dev stand frames the panel SAME-SITE and the packaged app frames it CROSS-SITE, so no local
check can prove the frame works.** The e2e stand and `make dev-web` serve the renderer from
`http://127.0.0.1:<port>` and davish from another `127.0.0.1:<port>` — one site. The shipped window
is served from `wails://localhost`, so the panel's loopback document is a THIRD-PARTY frame there,
and WebKit trims its referrer to the origin: the same request arrives as
`Referer: http://127.0.0.1:41395/`, without the nonce path the stand always produced. Measured
2026-12-09: with the parent moved to `localhost` the panel's `GET /<nonce>/api/panel` reached
davish's handler with exactly that referrer, answered 404, and the page's startup `catch` wrote
`t.errors.INTERNAL` into an empty `#app` — the dark frame with one barely readable line the owner
saw, on a local host and an SSH host alike, on Linux and macOS alike, while every same-site test
passed. A `referrerpolicy` on the frame cannot rescue it: `unsafe-url` was measured to change
nothing, because the trimming is the engine's third-party rule and not the document's policy.

So a handler may never require the PATH in `Referer` (the nonce in the URL and the `Host` are the
boundary), and a check that frames the panel only same-site proves nothing about the product.

## Alternatives rejected

- **Probe the far host at bootstrap.** Running `systemctl list-units` before starting the child to
  learn whether it works costs the same command twice on every open, and it makes the launcher a
  second reader of the module's own operation — the second surface ADR-5pfm5ste removed.
- **Gate on `runtime.GOOS` instead of the program.** A table of operating systems is a claim about
  every host that a table cannot keep: a Linux container has the OS and not the manager. Asking the
  PATH answers the question that is actually being asked, on the machine that can answer it.
- **Teach the renderer the list of supported hosts.** The renderer does not know the host; the
  bridge that reaches it does, and a renderer-side rule would be a second answer to what the
  launcher already decides.
- **Frame davish anyway and let the applet explain.** That is the state this record was taken from:
  the page is a cross-origin document nocx cannot inspect, and on the platform we ship it did not
  render an explanation at all.
