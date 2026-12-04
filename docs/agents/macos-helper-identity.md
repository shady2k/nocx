# The local helper's macOS code identity

The local Darwin helpers are signed with the app's certificate and fixed
`dev.nocx.helper` identifier in `sign-local-helpers` in
`.github/workflows/release-build.yml` (PR #695). The job checks the unsigned
input hash, signs, verifies identity and republishes hashes of signed bytes.
Both app builds embed those exact artifacts. Remote helpers are unchanged.

Signing alone did not fix inherited responsible code: on 2026-11-12 the owner
measured a surviving helper with its own responsible PID but the app executable
as responsible path. Reparenting to launchd does not change that attribution.

[ADR-qy0pf1va](../decisions/qy0pf1va-the-darwin-helper-owns-its-responsible-code-from-spawn.md)
replaces this page's former no-disclaim instruction. The existing endpoint
start disclaims responsibility **once, for the helper**, not for pane shells.
The bare helper embeds a Local Network usage description before signing.
The app bundle's plist and grant do not transfer to it. It is not sandboxed,
so no network-client sandbox entitlement is needed or added.

The first gated LAN operation may prompt for `nocx-helper`; allow it, or enable
it in System Settings > Privacy & Security > Local Network if previously denied.
Exact presentation and grant persistence require the owner's Mac, not CI.

Acceptance needs two fixed nightlies. Open a pane in the first, update to the
second, then run Homebrew ssh to the same LAN host in both the old and a new
pane. Record shell continuity, helper generation, signature and responsible
path before and after. Apple ssh is an exemption control, not the pass probe.
Helpers already launched by pre-fix builds cannot acquire this new spawn
attribute retroactively; keep that bootstrap separate from acceptance.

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
