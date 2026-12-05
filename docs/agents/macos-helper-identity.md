# The Darwin helper's macOS code identity

**Every Darwin helper a release carries is signed** with the app's certificate
and the fixed `dev.nocx.helper` identifier: the two the app embeds for this
machine (`bin/local/*.gz`) and the two it publishes for remote hosts as
`nocx-helper-<version>-darwin-amd64/arm64`. `sign-darwin-helpers` in
`.github/workflows/release-build.yml` does it in one job, for both directories:
it checks each binary against the `helpers` job's own unsigned hash, signs or
restores a matching signed binary,
verifies the signature and embedded `Info.plist` through
`cmd/check-helper-signature`, and republishes the signed bytes
plus their hashes. Both build jobs embed those, `sign` holds their embeddings
against the signed hashes, and `publish` uploads the same bytes.

The signature check requires the expected leaf certificate, signing authority
and identifier.
In each Mach-O slice, the bound `Info.plist` must include
`CFBundleIdentifier=dev.nocx.helper` and a nonempty
`NSLocalNetworkUsageDescription`.

[ADR-8rqfq7r7](../decisions/8rqfq7r7-every-darwin-helper-a-release-ships-is-signed.md)
records the shared signing policy and explains why helpers with the same
signing identity can still have different generation hashes.

Until 2026-12-05 only the local pair was signed and the published pair left the
workflow ad-hoc (`Signature=adhoc`, `Identifier=a.out`, `Info.plist=not
bound`); two generations still serving panes on mac-mini were exactly those
published bytes, so a pane can be served by helper code whose Local Network
identity macOS has nowhere to keep. There is no longer such an artifact on a
release's asset list, and `scripts/workflow-wiring.test.mjs` fails if the job
that stages the published helpers stops being the job that signs.

**The helper's build omits the checkout's VCS metadata.** `make helpers` and
`make helper-local` use `-buildvcs=false`. In the 2026-12-05 audit of
`v0.9.3-nightly.202612042130` and `.202612050245`, the VCS stamp changed the
pre-signing bytes despite identical `__text`. The signed builds also had
different CMS signing times. `TestHelperArtifactsCarryNoPerCommitVcsStamp`
checks build metadata and `TestMakeHelpersIsIdempotent` compares SHA-256 of
the decompressed binaries before signing. Both run in the release's `helpers` job.

Go toolchain and build input changes can change the pre-signing binary. Fresh
signing can also change the full SHA-256 even when the designated requirement
and unsigned SHA-256 match. The full SHA-256 names the generation. See
[Apple TN3161](https://developer.apple.com/documentation/technotes/tn3161-inside-code-signing-certificates/).

For each of the four helpers, a successful Nightly run on `main` leaves a GitHub
Actions artifact with the signed bytes and their provenance. The lookup uses
the verified unsigned SHA-256, variant, Darwin platform and the imported
certificate fingerprint. The signing job accepts sources only from completed,
successful Nightly runs on this repository's `main`. It verifies the archive
digest, the provenance, the signed SHA-256, the Mach-O architecture, and the
signature and plist before using an exact hit. A corrupt matching archive fails
the job. A key without a retained source is signed with the current certificate.
The reuse artifacts are refreshed by successful Nightly builds, with a 30-day
retention window. After expiry, an identical input can be signed afresh. These
records stay in Actions. The published manifest still carries the signed
deployable hashes.

To prove reuse, run two sequential Nightly dry runs from the same `main` SHA
with both platforms enabled. Let the first succeed before dispatching the
second. In the second signing job, check for four `reused` lines. Download the
two provenance records and compare all four full signed SHA-256 values:

```bash
gh run download "$first_run" -n helper-signed-hashes -D first
gh run download "$second_run" -n helper-signed-hashes -D second
node scripts/darwin-helper-reuse.mjs compare \
  first/darwin-helper-provenance.json second/darwin-helper-provenance.json
```

The comparison rejects a missing variant or architecture, different unsigned
bytes or certificate, and any change in the signed hash.

Signing alone did not fix inherited responsible code: on 2026-11-12 the owner
measured a surviving helper with its own responsible PID but the app executable
as responsible path. Reparenting to launchd does not change that attribution.

[ADR-qy0pf1va](../decisions/qy0pf1va-the-darwin-helper-owns-its-responsible-code-from-spawn.md)
replaces this page's former no-disclaim instruction. The existing endpoint
start disclaims responsibility **once, for the helper**, not for pane shells.
The bare helper embeds a Local Network usage description before signing.
The app bundle's plist and grant do not transfer to it. It is not sandboxed,
so no network-client sandbox entitlement is needed or added.

The first gated LAN operation may prompt for `nocx-helper`. Allow it, or enable
it in System Settings > Privacy & Security > Local Network if previously denied.
Prompt presentation and grant persistence require observation on macOS with a
GUI session and a reachable LAN host.

To measure grant persistence, open a pane in the first of two fixed nightlies,
update to the second, then run Homebrew ssh to the same LAN host in both the
old and a new pane. Record shell continuity, helper generation, signature and
responsible path before and after. Use Apple ssh as an exemption control.
Helpers launched by pre-fix builds retain the spawn attributes they started with.

## Compare the processes that macOS attributes the two dials to

Use two identified signed nightly artifacts on the same macOS version and user
account. Record each app build and commit, the local helper generation and PID
serving the newly restored tab, and the app's architecture. Open nocx from
Finder as in ordinary use. Save a LAN SSH tab using an ordinary DNS name that
resolves to a host on the same Ethernet or Wi-Fi network.

For each build, capture the helper that performs the dial while it is still
running. Use the helper startup or open diagnostic to select its PID when
multiple generations are running. Capture `launchctl procinfo` for that PID
and record both its executable path and the responsible path. Use those
actual paths for signing and UUID inspection. Record the helper itself and,
if responsibility points elsewhere, inspect that executable separately.

```sh
ps -p "$helper_pid" -o pid=,comm=
sudo launchctl procinfo "$helper_pid"
codesign --display --verbose=4 --requirements - "$responsible_executable" 2>&1
dwarfdump --uuid "$responsible_executable"
```

Repeat the last two commands with the helper's executable if the responsible
path differs. Keep the designated requirement, CDHash for the running
architecture, Mach-O UUID, and the exact path from each build together.
Record the displayed Local Network entry and its state before the update,
immediately after the first restored dial, and after answering the prompt if
one appears. Time the restored tab from its waiting card to successful login
after **Allow**. Check that Cancel leaves the tab with Retry and that an
expired wait points to **System Settings → Privacy & Security → Local Network**.
[ADR-rmmkybsg](../decisions/rmmkybsg-a-restored-ssh-tab-waits-on-a-direct-lan-dial.md)
assigns that restored-tab recovery to the renderer, which retries the same
`open` while the helper answers each dial under AD-4.
Use a separate test account or a clean macOS VM snapshot to repeat a first
prompt without changing the daily-use account's recorded permission.

Apple documents signature-based program identity and use of the executable UUID
in [TN3179](https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy#Build-time-considerations).
It recommends an Apple-issued signing identity for reliable tracking.
[TN3178](https://developer.apple.com/documentation/technotes/tn3178-checking-for-and-resolving-build-uuid-problems)
describes how UUIDs may be derived from the built code. A stable designated
requirement alongside a different CDHash or UUID is an observation to correlate
with the prompt. The exact reset trigger for nocx's self-signed artifacts
remains open. The two-artifact result is needed before
attributing a repeated prompt to a particular field or proposing a signing change.
