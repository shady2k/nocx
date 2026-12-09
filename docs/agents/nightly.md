# Nightly publication and the artifact refusal gate

`nocx-1ebrs.66.1.4` owns nightly publication and this manifest contract.
`nocx-ngw57` owns the packaged-artifact inspection. Promotion (`nocx-1ebrs.35.3`)
and the one stable cask consume these bytes, not a second build — there is no nightly cask: the channel is the app's own
setting, decided in [ADR-2syp2fpx](../decisions/2syp2fpx-one-cask-and-the-channel-setting-not-two-casks.md).

## Rehearse, then publish

1. Dispatch `nightly.yml` on the working branch with `dry-run=true` and
   `linux-only=true` (both defaults). It builds that branch's Linux artifact,
   runs the foreign-distro verification and the packaged-artifact check, and
   publishes nothing. No macOS secrets are needed for this iteration.
2. After Linux is green, dispatch with `dry-run=true`, `linux-only=false` once.
   This builds both platforms, checks the project-certificate signature and
   designated requirement on macOS, inspects the actual zip and AppImage,
   and signs/verifies the manifest and provenance. It still publishes nothing.
3. After the nightly and promotion PRs are merged, dispatch `nightly.yml` on
   **main** with `dry-run=false`, `linux-only=false`. It publishes if product
   changes exist since the last successful signed nightly, or if this commit
   brings the release notes of the version it would publish — a promotion reads
   the README status line and `docs/release-notes/v<version>.md` at the
   candidate's own commit, so the nightly that carries them is the one that can
   be promoted ([ADR-fn39pxmz](../decisions/fn39pxmz-a-nightly-publishes-the-release-notes-of-its-version.md)).
   The daily schedule does the same. A branch publication or Linux-only
   publication is refused by `authorize()` before building. Use the resulting
   immutable dated tag for promotion; do not run the transitional tag-based
   release path.

No notarization is performed: ADR-0003/0052 deliberately use the project's
certificate, not an Apple Developer ID. The checks verify the code signature,
committed designated requirement and bundle seal, not Apple notarization.

`release-build.yml` also admits direct branch dispatch for Linux-first build
rehearsal. It has no publish job. Its `dry-run` input documents that boundary;
changing it cannot authorize publication.

Each release's notes say what changed for a person using nocx. The publisher
resolves the first-parent commits since the previous nightly to their pull
requests and lists the `## What changes for you` bullets from each body, one to
three a reader understands, each linked to its pull request.
`.github/pull_request_template.md` asks every author for that section; a pull
request without it, and a commit with no pull request, appears under a
collapsed "Technical changes" group by its title. A range with no user-facing
bullets says the build has only technical changes. The title is
`nocx <version> nightly · build <build number>`, and the dated tag is
`v<version>-nightly.<build number>`. The dated tag is computed by
`release-build.yml`'s `validate` job from the instant it stamps into the
binaries, never by hand, and `decide()` refuses a tag whose number is not the
signed `build.builtAt`. Nothing is marked latest: both the dated copy and the
moving alias are prereleases with `--latest=false`.

A failed publication is recovered by a **fresh dispatch**, not "rerun failed
jobs". The run attempt and immutable dated tag are part of signed provenance.
The script restores the old signed alias after a failed replacement. If GitHub
also rejects restoration, the job fails loudly; recover from the immutable dated
release and its signed provenance. GitHub cannot atomically swap release assets,
so the moving endpoint can be briefly unavailable during replacement.

A nightly that never reached publication because GitHub assigned no hosted runner
is re-dispatched by the run itself (`retry-runner-shortage` in `nightly.yml`,
[ADR-cj0nt45h](../decisions/cj0nt45h-a-nightly-is-retried-by-a-fresh-dispatch-when-github-assigned-no-runner.md)).
The predicate is GitHub's own check-run annotation "The job was not acquired by
Runner of type hosted even after multiple attempts", read off the run's cancelled
jobs; a job that ran and failed, a run a person cancelled, and a rehearsal, a
Linux-only iteration or `proof-only` are all left alone; so is a run in which any
cancellation names no missing runner (a person can stop one independent leg while GitHub
drops another), and a run whose `publish` job already succeeded — the lost leg there is a
proof, not a publication. The re-dispatch carries
`retry-depth` (three retries at most) and a dispatched Nightly without a positive
depth never re-dispatches itself, which is what bounds the chain. It is a fresh
dispatch rather than a rerun for the reason above: `validate` already stamped a
build instant in the lost run, so re-running only the lost legs would publish
bytes under a `build.builtAt` at which they were not built. When the budget is
spent the run fails saying the runner was never assigned — no build failed, and
nothing was masked.

## Manifest and cask contract

The cask here is the **stable** one (`Casks/nocx.rb`). `nocx-1ebrs.35.4`'s nightly cask and `nocx-1ebrs.66.1.7`'s
install-time channel preset are cancelled by [ADR-2syp2fpx](../decisions/2syp2fpx-one-cask-and-the-channel-setting-not-two-casks.md):
one app, one cask, and `update.channel` decides which line an install follows.

The version is **not** stored in a file on main. A nightly reads the open
milestone label from `.githooks/backlog-gate/config.json` (`currentMilestone`,
where `v0-9` is `0.9`) and the stable tags its commit can reach (`git tag --list
--merged HEAD`). The milestone owns MAJOR.MINOR and the same config's
`milestoneLabels` owns which labels are milestones at all; the tags own the
patch, which is the next one after the highest stable tag on that same line —
`0` while the line has no stable release, which is not an error. So a `v0-9`
nightly after `v0.8.1` stamps `0.9.0`, and after `v0.9.0` is promoted it stamps
`0.9.1`. A label with a third part is a **patch milestone** and names its patch
outright: `v0-9-1` is `0.9.1` for every nightly of the milestone, and there the
tags are a guard rather than a source, with two answers that are not the same
state. A reachable stable release **exactly at** the named patch (`v0.9.1` while
`v0-9-1` is open) means the milestone has already shipped, and its number can
never be promoted again. A reachable stable release **strictly newer** than it
(`v0.9.2`, `v0.10.0`, `v1.0.0` while `v0-9-1` is open) is a label the channel
has already passed — a rolled-back or stale `currentMilestone` — and fails the
plan closed, exactly as a newer minor line does.
Nightly tags are excluded and `git describe` is not used. Two states mean there
is no future release to name and make the plan publish nothing (`moved: false`,
with the reason in the plan log) rather than fail the schedule: no open
milestone at all, and an open patch milestone whose own release is already
published. A promotion and the opening of the next milestone are two acts, so
the window between them belongs to the release process, not to a broken tree
([ADR-xb6w0sjt](../decisions/xb6w0sjt-a-nightly-with-no-future-release-publishes-nothing.md)).
The no-op is still refused when it would move the channel backwards: a
`currentMilestone` rolled back onto an already-released patch milestone names
that release, and publishing below the last nightly is the same defect there as
in the version branch.
Absent is the only shape of "no open milestone": a `currentMilestone` that is
present but not a string is a broken config, not an absent milestone.
The nightly still fails rather than guessing when the open milestone is
unreadable or not registered in `milestoneLabels`; when a reachable tag is
neither a dated nightly nor a stable `vX.Y.Z`; when a reachable stable release
is newer than the open milestone (or, for a patch milestone, strictly above its
target); or when a version number is too large for a double to represent exactly.
The plan also reads the
last published nightly's `version` from its
signed `nightly.json` and refuses a build below it, so moving `currentMilestone`
back after a release cannot publish the channel backwards. One function owns the
rule (`nextVersion` in `scripts/publish-nightly.mjs`); the workflow passes it the
label, the label registry and the tag list and never derives a version itself
([ADR-4wzkra75](../decisions/4wzkra75-a-nightlys-version-comes-from-the-open-milestone.md),
extended by
[ADR-b9thqpb8](../decisions/b9thqpb8-a-patch-milestone-names-its-target-patch.md)).
A version that moved is a publishable build even when the diff carries no
product file: the nightlies that open a milestone touch documentation and config
only. The stable tag a promotion creates is therefore the next nightly's input
on the same line, with no version PR between them. A nightly stamps that
version into both executables and both plist version fields. Nightly identity is
the channel/tag, not a prerelease version suffix.

`manifest.json` retains the updater's existing strict schema:

- `version`: the next stable MAJOR.MINOR.PATCH.
- `released`: UTC RFC3339 timestamp.
- `notesUrl`: `https://github.com/shady2k/nocx/releases/tag/<dated-tag>`.
- `artifacts`: `os`, `arch`, `format`, `url`, `sha256`, `size` for each platform.
  Darwin: `darwin`, `universal`, `zip`, `nocx-<version>-darwin-universal.zip`.
  Linux: `linux`, `amd64`, `AppImage`, `nocx-<version>-linux-amd64.AppImage`.
- `helpers`: `os`, `arch`, `url`, `sha256`, `size` for linux/amd64,
  linux/arm64, darwin/amd64 and darwin/arm64. Names are
  `nocx-helper-<version>-<os>-<arch>`.

There are **no channel or tag fields** in the updater manifest: adding them would
change its strict wire schema. Channel is the signed document's serving URL
(`/releases/download/nightly/manifest.json`); all artifact and helper URLs use
`/releases/download/v<version>-nightly.<build>/<name>`, the immutable dated tag,
where `<build>` is the signed build instant's UTC minute (`202610270317` for
`2026-10-27T03:17:00Z`) — the same number `internal/version.Build` stamps into
the binary, macOS `CFBundleVersion` carries, and the update notice shows. The
releases list therefore reads `nocx 0.8.1 nightly · build 202610270317` instead
of a run id. The moving tag and dated tag carry the same manifest bytes.

The cask generator receives the Darwin zip entry's **sha256** verbatim. This is
the SHA-256 of the actual signed, packaged zip; not the DMG hash, not the
manifest hash, not a rebuilt zip. Its URL is that entry's immutable URL.

`nightly.json` is separate signed provenance:
`{schema:1, sha, version, tag, runId, runAttempt, artifacts:[{name,sha256,size}]}`.
It binds every public asset except itself and its signature: the two updater
payloads, Darwin DMG, four helper binaries, `manifest.json`, `manifest.json.sig`,
`verified-darwin.json`, and `verified-linux.json`. Promotion must independently
verify the successful outer `nightly.yml` run at that SHA/runId/attempt and the
dated tag's SHA; provenance does not claim a run is successful before it ends.
The newest three dated releases are kept — this build, the one the update proof
updates FROM, and one spare — plus the moving alias. Every older dated copy is
deleted with its tag after a successful publish, in either spelling, so the
first run under the current tag scheme also retires the `nightly-YYYYMMDD-RUNID`
copies. A stable release and the moving alias are never candidates for pruning:
`datedNightlyTags` in `scripts/publish-nightly.mjs` is the one rule that decides
what a dated nightly is.

Both signatures are detached Ed25519 over the **exact JSON bytes**: raw 64-byte
signature, standard base64 plus optional trailing newline, in `<name>.sig`.
`RELEASE_SIGNING_KEY` is the seed secret; the public keys are the compiled
`internal/update/keyring.go` keyring. No signing key is committed.

## Acceptance still needed on GitHub

The pod tests execute decision logic, signed fixtures, deliberate field mutations,
rollback failures and the real desktop updater's production signed-manifest fetch.
They do not establish GitHub permissions, artifact transport, macOS certificate
import/signature preservation, the foreign-distro container on a hosted runner,
secret/keyring pairing, or release/tag mutation in the real repository.

The owner must see the Linux-first rehearsal, then the full rehearsal, then one
main publication succeed. Inspect `verified-*.json`, signatures, both prereleases,
the matching SHA and immutable URLs. An unchanged-main run must skip build/publish.
Then promote that exact dated copy. In-app previous-nightly update proof remains
with `.35.5`/`.35.6`; the owner's Mac pass remains required. Live agent-token
propagation is not covered by the metadata diagnostic, so `nocx-ngw57`'s broad
six-regression falsification criterion remains pending that seam's acceptance.
