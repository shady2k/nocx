# ADR-8rqfq7r7 — Every Darwin helper a release ships is signed

- **Status:** Proposed (ALX-2936; the release workflow's `sign-darwin-helpers`)
- **Date:** 2026-12-05
- **Related:** ADR-qy0pf1va (the helper owns its responsible code from spawn),
  ADR-0052 (a bare Mach-O takes its identifier from its file name),
  ADR-0104 (a version change keeps running helper sessions)

## Context

`nocx` ships two kinds of Darwin helper. The **local** one is embedded in the
app's second artifact directory (`bin/local/*.gz`), is what this machine's panes
are served by, and has been signed with the app's certificate and the fixed
`dev.nocx.helper` identifier since `nocx-vh2hr.1.7`. The **deployable** one is
published as `nocx-helper-<version>-darwin-amd64/arm64`, is installed on a host
`nocx` reaches over ssh, and left the release workflow untouched: the release
job's own comment said LNP "is not their question" because they run on hosts this
product does not own.

That sentence was true of the host and false of the product. Measured on
`mac-mini`, 2026-12-05: two `nocx-helper serve` generations still serving panes
were byte-identical to published deployable darwin helpers, and both carried
`Signature=adhoc`, `Identifier=a.out`, `Info.plist=not bound`. An ad-hoc
signature's designated requirement IS its code hash, and the helper embeds its
own `NSLocalNetworkUsageDescription` in `__TEXT,__info_plist`, which an ad-hoc
signature does not bind. So a pane served by that helper had no Local Network
identity macOS could keep across a nightly.

Two separate causes produced a new helper generation every night. The signature
above is one. The other is Go's VCS stamp: `make helpers` printed the commit,
its time and the dirty flag into the binary, so the same helper source built
from two commits was two binaries with two CDHashes — measured between
`v0.9.3-nightly.202612042130` and `.202612050245`, identical `__text`, different
SHA-256, CDHash and LC_UUID.

## Decision

**There is no unsigned Darwin helper in a release.** The deployable pair is
signed in the same job as the local pair (`sign-darwin-helpers`), with the same
certificate, the same `dev.nocx.helper` identifier and the same bound
`Info.plist`. Both the app's embed and the published assets are the signed bytes:
the two build jobs download `helper-artifacts-signed`, `sign` diffs their
embedding against the signed hashes, and `publish` uploads the `helper-binaries`
artifact that job staged. The identity rule — identifier, a bound `Info.plist`,
this authority, never ad-hoc — lives in `internal/helper/signing` and is applied
by `cmd/check-helper-signature` to every darwin helper before it is repackaged,
so the Windows/Linux helpers are unaffected and the rule has one owner.

The two helpers share one identifier deliberately. They are one program with one
Local Network usage description; a person who allowed `nocx-helper` has allowed
`nocx-helper`, whichever route installed the copy in front of them.

**The helper's bytes are a function of its source, not of the commit.** Both
helper targets build with `-buildvcs=false`. The helper reports its version from
`internal/version`'s linker flags, so nothing reads the stamp that was removed.
`TestHelperArtifactsCarryNoPerCommitVcsStamp` refuses a helper that carries one,
and `TestMakeHelpersIsIdempotent` now compares decompressed SHA-256 rather than
size, because a binary that changed inside a fixed length is exactly the case a
size comparison calls reproducible.

The obvious alternative — reuse a previously signed artifact when the unsigned
SHA-256 matches — was rejected for now. It needs a carrier for the unsigned hash
of a published nightly, and the only honest carriers are the manifest (a signed
schema every updater validates) or an extra release asset (the promotion's
inventory refuses what it does not know). Determinism makes the reuse
unnecessary for the case that was measured: if the source did not change, the
bytes did not either. It stays available if a toolchain update is ever found to
move a helper without a source change, which is the one remaining source of
drift and is not asserted away here.

## Consequences and proof

- A pane is served by code whose identity macOS can keep, in both routes.
- A nightly that changed no helper code republishes the same helper bytes; one
  that did says so by changing them.
- A local helper and a deployed helper are now the same identity to Local
  Network Privacy, so a person sees one entry and answers one prompt. This was
  not measured on the owner's Mac; the remediation is the same either way.
- The gate is a build, not a claim: `scripts/workflow-wiring.test.mjs` fails if
  the job that stages `helper-binaries` stops being the job that signs, if the
  signing loop stops covering both directories, or if a build job goes back to
  the unsigned artifact. The signature itself is asserted on the signed binary
  by `cmd/check-helper-signature` in that job.
- Not established by CI: that macOS keeps a grant across two nightlies. That
  needs two published nightlies and a person at a Mac, and is the observation
  ADR-qy0pf1va already names as open.
