# ADR-fn39pxmz — A nightly publishes the release notes of the version it carries

- **Status:** Accepted (team-lead decision, 2026-12-06, `ALX-3022`: proposed by DevOPS while
  releasing `v0.9.4`, accepted because it narrows ADR-0097's "product code moved" rule to one
  named file rather than widening what a release contains)
- **Date:** 2026-12-06
- **Supersedes in part:** [ADR-0097](0097-trunk-based-releases-with-a-nightly-channel.md)'s
  definition of when a nightly builds — "moved means product code moved" now also means
  "or the release notes of the version this build would publish arrived". Nothing else in
  that record changes: the daily build, the byte-identical promotion, the channel, the
  version source and the proofs stand as they are.
- **Related:** [ADR-gvnw2nv8](gvnw2nv8-a-stable-promotion-trusts-the-owners-trial.md)
  (the promotion reads the README status line and `docs/release-notes/v<version>.md` at
  the candidate commit), [ADR-4wzkra75](4wzkra75-a-nightlys-version-comes-from-the-open-milestone.md)
  (where the version comes from), task `nocx-nr71z`, runs 47645989969 and 47648378620

## Context

Two accepted records ask for two things that a patch release can make impossible at once.

- ADR-0097: a nightly builds when **product code** moved. `.md` files, `docs/` and
  `.githooks/backlog-gate/` are excluded from "product" by `scripts/product-change.mjs`,
  so a commit that only writes documentation does not start a build. Measured 2026-12-06:
  two Nightly runs on such commits finished green with `{"moved":false}` and skipped
  `build`, `publish`, `prove-linux` and `prove-macos` — 47645989969 on `2ab3f6547` and
  47648378620 on `5712fa6d7`.
- ADR-gvnw2nv8: a stable promotion reads the README status line and
  `docs/release-notes/v<version>.md` **at the candidate commit** and refuses the candidate
  without them.

The release notes for a version are written when its work is done, which is after its last
product change — that is the natural order and the one `v0.9.4` took: the release itself is
`df4eebd6f` (PR #973), its notes and README merged six commits later in `5712fa6d7`, and
the diff between the two commits is documentation only. So:

- the candidate at `df4eebd6f` cannot be promoted (no notes, README still says `v0.9.3`);
- no candidate at `5712fa6d7` can be built (documentation did not move the product);
- and the only way out of the contradiction would be to land a product change nobody asked
  for, which is exactly the kind of fabrication the release path exists to prevent.

The same shape will recur for every patch release whose notes are merged last, which is the
normal way to write them. Two prior releases escaped it by luck rather than by design: the
promoted nightly of `v0.9.2` (`b65ebd24f`) and of `v0.9.3` (`77d9c4878`) were documentation
merges too, but each sat on top of product work merged after the previous nightly, so the
product predicate answered `moved:true` for them.

## Decision

**The release notes of the version a nightly would publish are a publishable change.** In
`prepare`, a diff that adds `docs/release-notes/v<version>.md` for the version the plan
names starts a build and a proof, in the same way a version bump or a product change does.

Three limits keep the rule narrow:

- only the notes file of **this** version counts — another version's notes stay service
  files, so a release's own correction does not rebuild every earlier one;
- the README status line alone does not count; it travels with the notes and is read by
  the promotion, not by the build;
- the version still comes from the open milestone and the stable tags, so the notes cannot
  name a version the channel was not already going to publish (ADR-4wzkra75).

The alternative — reading the README and the notes from `main`'s head instead of the
candidate, or tagging the stable release on a different commit than the nightly it
promotes — was rejected: it buys exactly one release, then leaves a stable tag whose own
tree does not carry the release text that describes it, and weakens ADR-gvnw2nv8's
statement to a promise instead of a check.

## Consequences

- A patch release whose notes are merged last is promotable again, and the nightly that
  makes it promotable costs one build and one pair of proofs — the same cost the release
  plan already budgeted for a final rebuild.
- A nightly may now publish bytes identical to the previous one, differing only in the
  documentation its commit carries. The update notice compares artefact bytes, so a person
  on the nightly channel is offered the build only when the bytes really changed; the notes
  a promotion publishes are read from the commit the stable tag lands on, which is now the
  nightly's own commit.
- A green Nightly that published nothing is still indistinguishable from a build in the
  workflow's conclusion. The `prepare` job's log line (`{"moved":false,…}`) stays the only
  signal, and the promotion's refusal names the missing notes — worth a follow-up, not
  decided here.
