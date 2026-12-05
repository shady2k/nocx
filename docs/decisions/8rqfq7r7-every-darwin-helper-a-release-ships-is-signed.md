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
own `NSLocalNetworkUsageDescription` in `__TEXT,__info_plist`. Those two
deployed builds had an unbound plist and a hash-based signing requirement.

Go's VCS stamp caused helper generation churn. `make helpers` included the
commit, its time and the dirty flag in the binary, so the same helper source
built from two commits was two binaries with two CDHashes. Measured between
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

The two helper variants share their identifier, signing certificate and Local
Network usage description. macOS decides whether either process has access.

**Helper builds omit the checkout's VCS metadata.** Both helper targets build
with `-buildvcs=false`. The helper reports its version from
`internal/version`'s linker flags, so nothing reads the stamp that was removed.
`TestHelperArtifactsCarryNoPerCommitVcsStamp` refuses a helper that carries one,
and `TestMakeHelpersIsIdempotent` now compares decompressed SHA-256 rather than
size, because a binary that changed inside a fixed length is exactly the case a
size comparison calls reproducible.

The rebuild test compares pre-signing binaries with the same inputs and
toolchain. A toolchain or build input change can change the pre-signing SHA-256
and Mach-O UUID. Signing can change the full SHA-256 even for identical
pre-signing bytes. The
2026-12-05 audit found different CMS signing times alongside the same designated
requirement in the two released local helper variants it compared. Generation
paths still use the full signed-file SHA-256. The signing job reads the
cumulative index bound to the newest dated Nightly's signed inventory on
`main`. When the unsigned SHA-256, helper variant, platform and certificate
match, it restores the exact bytes from a content-addressed service prerelease
outside Nightly cleanup. The same verifier checks fresh and restored helpers.
A previously unseen key signs with the current certificate. A known key
without its verified bytes stops packaging. Nightly publication alone appends
to the store. See [initialization, recovery and the retention proof](../agents/macos-helper-identity.md).

## Consequences and proof

- Both routes ship a verified signature with the same identifier, signing
  authority and bound usage description.
- A matching designated requirement and a matching generation are independent
  observations. Compare the full signed SHA-256 to establish generation reuse.
- The gate is a build, not a claim: `scripts/workflow-wiring.test.mjs` fails if
  the job that stages `helper-binaries` stops being the job that signs, if the
  signing loop stops covering both directories, or if a build job goes back to
  the unsigned artifact. The signature itself is asserted on the signed binary
  by `cmd/check-helper-signature` in that job.
- Grant persistence across two nightlies remains an open macOS observation
  (ADR-qy0pf1va).
