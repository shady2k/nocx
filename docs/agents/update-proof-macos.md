# A published nightly replaces the installed macOS app

`nocx-1ebrs.35.5` owns this acceptance harness; `nocx-vh2hr.1.6` is the defect
it exists to name. It installs the previous published nightly's `.app`, lets
**that bundle's own updater** reach the newest published nightly, relaunches the
installed app, and asserts the four things the Linux proof asserts — verify,
swap, relaunch, healthy — through macOS's own platform code.

Where the Linux proof clicks: the window's own updater, driven by the bundle's
packaged diagnostic (`--apply-release-update`, `release_diagnostics.go`). A
hosted macOS runner grants no scripted Accessibility permission, and no TCC
entry can be added without a person at the machine, so the trigger a person uses
(Install in Settings) cannot be clicked by a driver. The diagnostic calls the
same `Check`/`Apply` the window's binding calls, from inside the installed
bundle: same placement, same compiled keyring, same transaction. Nothing is
mocked. The **relaunch** is the real one — the driver starts the installed app
afterwards, its renderer reports healthy, and finalisation certifies the pair
(`internal/update/pair.go`) exactly as after a person's restart.

## What it asserts, and what each assertion reads

1. **Install.** The previous nightly's signed zip, extracted with `ditto -x -k
--noqtn` (the product's own extraction), `codesign --verify --deep --strict`
   and `lipo -archs` (both slices) — the proof-side stand-ins for the two checks
   `internal/update/platform_darwin.go`'s `VerifyExtracted` makes, which reads
   the integrity seal with `codesign` and the slices with `debug/macho`, never
   with `lipo` (an Xcode shim an ordinary Mac need not have) — then
   `--version` agreeing with the signed manifest.
2. **Verify.** The installed app's `--apply-release-update --channel nightly`
   fetches and verifies the candidate manifest with the bundle's own compiled
   keyring. An unsigned or wrong-key manifest fails here.
3. **Swap.** After the diagnostic returns, a complete exchange has happened
   and nothing has finalised it: `Contents/MacOS/nocx` in the installed bundle
   hashes to the candidate zip's binary, `.nocx-swap.app` holds the **previous**
   nightly's bytes — it is the rollback peer `reconcileLocked` exchanges back in
   when the installed build cannot certify its pair (§7.5) — no
   `.nocx-backup.app` exists yet, and the journal names the candidate. A backup
   at this point would mean the app that applied the update had finalised its
   own update, which is exactly what `certifyPair` exists to refuse
   (nocx-vh2hr.1.22).
4. **Relaunch and healthy.** The driver starts the installed bundle. The app's
   renderer reports healthy, the transaction's pair check certifies the window
   against the coordinator that answered it, and finalisation renames the peer
   to `.nocx-backup.app` and only then removes the journal. The driver waits for
   the journal's disappearance — the observable finalisation produces, never a
   duration — and then asserts the backup holds the previous nightly's bytes and
   the peer is gone.

## When it fails

The driver prints `FAILED STEP: <step>` and the updater's own log lines, and the
job uploads `macos.json` (the evidence), `app.log` (the relaunch), the
application's `nocx.log` at `<HOME>/Library/Application Support/nocx/nocx.log`
— the file `internal/app` opens, which is the only path this product writes on
macOS — and the window's own `nocx-window.log` beside it: the update and the
pair check run in the window process, so that is where their lines are
(nocx-vh2hr.1.12). The steps are named from the updater's vocabulary in
`internal/update` and in the diagnostic that enters it:

start the updater · download the release manifest · signature verification
(manifest) · artifact selection · preflight (Applications not writable) ·
journal · download · extraction (ditto) · bundle seal (codesign/macho slices) · bundle
swap (renameatx_np) · pair check (mixed pair / probe / version) · pair check.

The driver is a capability of the **installed** build, not of this checkout:
`--apply-release-update` must already exist in the nightly being updated. A
build packaged before the driver existed treats the flag as unknown and starts
its window, which on a headless runner never exits. The driver therefore reads
the flag's usage line out of the binary and refuses such a build by name
(`start (the installed build has no update diagnostic)`) before starting it,
and a run that says nothing within its startup deadline is killed and named
rather than waited out.

`scripts/update-proof/test_macos.py` holds that table against
`internal/update`'s own messages, so a reworded log line breaks a test instead
of quietly turning a named failure back into "the update failed".

## How it runs, and how it is triggered after merge

The job is `prove-macos` in `.github/workflows/nightly.yml`, after `publish`,
beside `prove-linux`. It never builds anything a promotion route needs: it is
the nightly workflow only, and `scripts/release`'s tests pin that promotion
builds nothing.

After merge, two ways to run it:

- **automatically**, on the next scheduled nightly that publishes (03:17 UTC)
  — it proves the pair that run published against the one before it;
- **on demand**, `workflow_dispatch` on the Nightly workflow with
  `proof-only: true`, which skips prepare/build/publish and proves the two
  newest published nightlies right now (the same input `prove-linux` uses).

`linux-only: true` (the dispatch default for iteration) skips the macOS build,
so it also skips this job — a nightly that never built the bundle cannot prove
one.

## What this cannot prove

A hosted runner is not the owner's Mac. It proves the packaged bundle, the
signed channel, and every step of the transaction on the shipping platform
(arm64 macOS), but not Gatekeeper's first-run treatment of a downloaded app and
not a person's own login session. Those stay with `nocx-1ebrs.4`'s real-use
pass, and `nocx-vh2hr.1.6`'s "the owner sees an installed nightly update itself"
is its own acceptance, not this job's.
