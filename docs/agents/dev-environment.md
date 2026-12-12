# Your machine is not the product's

The dev stand, the e2e boundary, and where the heavy suites run.

## Your machine is not the product's

**Your dev profile is not the installed app's.** Anything you build or run from this repo —
`make dev`, `make dev-web`, `make build`, and the Playwright suite, which launches a backend
of its own — resolves `nocx-dev` rather than `nocx`, because the directory is chosen by the
build tag and only `-tags release` picks the shipped one
(`internal/storage/appdir.go`). So a dev stand starts with no profiles and no vault, and
that is correct: before it, an e2e run wrote the developer's real settings and reset their
theme on every pass. If you want your real SSH profiles in the dev stand, copy them across
by hand — nothing migrates them for you, and nothing should.

**A dev build logs everything, and that includes what you typed.** The default level is
the BUILD's (`internal/log`'s `DefaultLevel`, split on the `release` tag), so a dev stand
writes debug from its first line without being asked — the owner's decision of 2026-09-10,
because a debug line nobody can reach without a restart is a debug line nobody writes.
The data plane's arrival log (`internal/transport/ws.go`) is one of those lines, and that
plane carries exactly what the person at the keyboard pressed: every password typed into a
running `ssh` for a host nocx holds no credentials for. `log.Sensitive` still redacts it in
a shipped build, chosen by the build tag and not by the level, so nothing a user runs is
affected. What is affected is `~/.local/share/nocx-dev/nocx.log` on YOUR machine:
**it is not a file to paste into an issue, a bead or a pull request.** Quote the lines you
need.

**The e2e suite gets a disposable `$HOME`.** There is one stand and Playwright owns it
(`e2e/stand.ts`), so the boundary is applied to every backend the suite starts — the shared
one and the ones individual specs raise — by `e2e/home-isolation.ts`, which RAISES rather
than warns if a caller tries to opt out. There is no second path to remember:
`e2e/preflight.ts` refuses a run with `NOCX_WS_PORT` set, because nothing reads it any more
and a run that thinks it is driving a backend of its own is measuring the wrong process.
The boundary is what keeps a run off your settings, your vault documents and your shell rc
files.

**`$HOME` moves directories and cannot move a per-user OS service** — the keychain, the
Secret Service, a launchd agent, D-Bus. `go-keyring` talks to the Keychain service, not to
a directory, and a probe of the system vault provider is a real keychain **write**: under a
disposable `$HOME` with no keychain in it, a read fails silently while a write raises, once
per backend start.

The fix is therefore not isolation but DECLARATION (design D10): the keystore stance is
stated before anything is built, never discovered by writing to one. A Go test that has not
said whether it may reach the OS keystore is refused by `app.New`; a backend binary takes
the stance from its BUILD, so `cmd/nocx-server` compiled without `-tags nocx_login_session`
has no OS keystore to reach and the e2e suite has nothing to remember to switch off. Expect
the next per-user service to arrive the same way.

**Run e2e in the container — it is CI's environment and it is far faster** than a cold
desktop build per spec, because it runs the headless path (`cmd/nocx-server` plus vite).

```bash
e2e/run-in-container.sh                        # whole suite, both browsers
PW_PROJECTS=chromium e2e/run-in-container.sh e2e/sidebar.spec.ts
```

**Its failure set is not CI's, and CI is the source of truth.** The container runs Linux
WebKit at a container-default viewport; the shipped app is macOS WKWebView. Layout-sensitive
specs fail there and pass in CI. Use it to iterate, confirm in CI, and never "fix" a test
that is only red in the container without working out which one is lying.

**A failing e2e test prints its own context, at the moment it fails** (nocx-n14oo.11): the
backend log lines its own connection caused (matched by a `trace_id` the harness mints per
test and the renderer sends as `traceparent`), the browser console, the control-plane's
JSON-RPC frames, and the accessibility snapshot — all in the reporter output, with no
artifact download needed. Read that block before forming a hypothesis; it is usually the
whole answer, and guessing from the DOM or re-running locally to reproduce what the block
already said is the failure mode this exists to end.

**On macOS a temporary directory is reached through a symlink, and git answers the
RESOLVED spelling.** So a test that compares two paths puts the directory behind a symlink,
or it agrees with the product on a machine where both spellings are the same and disagrees
only on the platform we ship. Measured 2026-09-19/20 (`nocx-xn63t.1`, PR #208): six sites
compared paths — the record's own boundary, the removal, the sweep, the close, the store's
SQL keys and the tests' own expectations — and every one was green on Linux and wrong on
macOS, where the removal refused every checkout as "not ours", the close answered "could
not read this checkout" instead of "it holds uncommitted work", the sweep could remove a
checkout a live pane was standing in, and a removal could answer removed while removing
nothing. Four of that stage's five CI rounds were this one defect. The code half is settled
— one canonical owner for the spelling, per the [existing-answer
rule](engineering.md#look-for-the-existing-answer-before-you-write-a-second-one) — and the
half no assertion can carry is the test: **put the directory behind a symlink, and the
Linux run fails too.**

## Where heavy suites run

**Where heavy suites run is the developer's choice.** The containerized runners are the
project's default — `./scripts/ci-*.sh` and `e2e/run-in-container.sh` — because they mirror
CI. If `AGENTS.local.md` exists at the checkout root, read it — it holds this machine's own
setup and is never committed.
