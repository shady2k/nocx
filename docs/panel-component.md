# The Server Panel component: separate artifact, separate licence

The Server Panel is drawn by `davish`, a separate program. It has its own release, its own
licence and its own public source repository, and **it is not part of nocx**: nothing of it
is compiled, embedded or bundled into the nocx package.

## Two artifacts, two licences

|                        | nocx                                         | the panel component                                       |
| ---------------------- | -------------------------------------------- | --------------------------------------------------------- |
| what it is             | the terminal, its coordinator and its helper | `davish`, a thin fork of it for the panel's documents     |
| licence                | MIT ([`LICENSE`](../LICENSE))                | GPL-3.0                                                   |
| where it comes from    | the release archive of `shady2k/nocx`        | GitHub Releases of `shady2k/davish`, downloaded on demand |
| the other one's binary | —                                            | not in it                                                 |

The split is a decision, not an accident of packaging: the panel's document belongs to
`davish` and nocx launches it ([ADR-5pfm5ste](decisions/5pfm5ste-the-panels-document-belongs-to-davish-and-nocx-launches-it.md)),
and `docs/milestones/v0-10.md` says the fork is "a separate `GPL-3.0` release with its own
name, logo and corresponding sources; its binary is not part of the `MIT` package".

So the nocx archive is MIT from top to bottom. A person who never opens the panel never
receives the component and owes nothing to its licence.

## How the component arrives

On first opening the panel nocx offers **Download and open**, shows the download, and names
the reason when it refuses — the terminal keeps working throughout. The address is the
moving channel of the fork's component releases,
`https://github.com/shady2k/davish/releases/download/panel-latest/`, which serves the signed
manifest; that manifest names each binary under the release tag of its version.

The tag is a version's name, not a lock: GitHub lets an asset of a published release be
replaced and a tag be moved. What makes the bytes trustworthy is the `SHA-256` the signed
manifest carries — checked before activation and again before every launch — so a replaced
binary is refused rather than run, and the copy already installed keeps working. The
channel moving between versions is the point of it. The verified copy is kept
in the profile's data directory under `panel/`, opens again with the download server
unreachable, and is re-checked before every launch; a copy that no longer matches is moved
aside and the panel offers the download again.

Nothing runs before it is checked: the component's signed manifest is verified against the
key compiled into the build, then the version's compatibility with this build's bridge, then
the declared `SHA-256` of the binary, and only then is the whole directory renamed into the
cache ([`internal/update/install.go`](../internal/update/install.go)). The signature is
**ML-DSA-65** (FIPS 204, `crypto/mldsa`, owner's decision of 2026-12-08); the algorithm comes
from the compiled key and is never read out of the signed bytes. A build compiled without a
key and a channel offers nothing to download and says exactly that, rather than guessing a
source.

The launcher's answer to "which davish do I run" — the developer's explicit path, the
verified cache, then `PATH` — is documented in
[`internal/serverpanel/component.go`](../internal/serverpanel/component.go), which is the one
owner of that question.

## What GPL-3.0 asks of us, and where it is met

`davish` is distributed under GPL-3.0. nocx does not relicense it, and the obligations that
follow from using it are met at the component's own release, not inside this package:

- **Corresponding source is published.** The fork's repository `shady2k/davish` is public,
  and each release is built from a tag in it. Shipping the binary without that source would
  be a licence violation of the component's channel — which is why the source stays public
  and is part of what a release means there.
- **The licence travels with the binary.** The component's release carries its own `LICENSE`
  and notices. nocx neither strips nor replaces them, because it never repackages the
  component: it downloads the published artifact and stores it unmodified.
- **No linking, so no derived work.** nocx starts the component as a separate process and
  speaks to it over its own Unix socket, with the panel's document served by the component
  ([ADR-5pfm5ste](decisions/5pfm5ste-the-panels-document-belongs-to-davish-and-nocx-launches-it.md),
  [`internal/serverpanel/launcher.go`](../internal/serverpanel/launcher.go)). No GPL-3.0 code
  is linked into nocx, so nocx's own MIT terms are unchanged.
- **No additional restrictions.** nocx adds no term of its own to the component's use; what a
  person may do with it is what GPL-3.0 allows.

The release side of those obligations — the public sources, the notices, the naming and
logo of the fork — belongs to `shady2k/davish`. This document says where nocx's side of the
boundary is; it does not restate the component's licence.

## What a person sees

The panel is a component, and the interface says so instead of presenting it as part of the
application:

- The offer is titled **Install Server Panel component** and names the terms in one sentence:
  a separate signed GPL-3.0 component, downloaded once, verified by signature and `SHA-256`,
  working offline from the cache afterwards, with SSH secrets staying in nocx.
- A refusal names the component and the step that failed (no delivery channel, a download
  already running, a download that could not be fetched, a component that failed its checks)
  and states that nothing was started and the terminal is unaffected.
- Nothing in Settings, About or the uninstall path treats the component as part of nocx: it
  is the panel's dependency, not the application's file.

## The packaging check

"No component in the package" is a check, not a promise. The one owner of "what rides in the
published artifact" is `scripts/verify-built-artifact.py`, run by `release-build.yml` on the
macOS `.zip` and the Linux `.AppImage` before upload
([`scripts/verify-built-artifact.md`](../scripts/verify-built-artifact.md)).

It extracts the archive and **refuses publication** when the tree carries:

- a file named `davish` (or `davish.exe`) anywhere in it, whatever directory a build put it
  in; or
- a cache directory in the component cache's own layout — named `panel` and holding the
  `current` marker, a `staging-*`/`rejected-*` sibling, or a version directory with a
  `manifest.json` in it ([`internal/update/component_cache.go`](../internal/update/component_cache.go)).

The refusal names the offending path inside the archive and points here, so the fix is
"stop copying it in", not "rename it". `scripts/verify_built_artifact_test.py` puts a
`davish` binary and a cache directory into fixture archives and asserts the gate turns red;
it runs locally and in `ci-frontend.sh`, so the check can be exercised without a release.
