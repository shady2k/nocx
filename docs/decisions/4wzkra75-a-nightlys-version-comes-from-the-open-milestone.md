# ADR-4wzkra75 — A nightly's version comes from the open milestone

- **Status:** Accepted (owner decision, recorded in the `v0-9` charter on 2026-11-12/13:
  "A nightly's version comes from the open milestone: this milestone's nightlies read 0.9.x.
  The milestone keeps its outcome name, and its label carries the version")
- **Date:** 2026-12-01
- **Supersedes:** [ADR-79b6cy61](79b6cy61-nightly-version-from-the-last-stable-tag.md)'s
  version source and nothing else: the sentence "A nightly's version is the next patch after
  the highest stable tag reachable from its commit". The rest of ADR-79b6cy61 — no `VERSION`
  file, no bump pull request, the tag is the next nightly's input, the stable tag promotion
  creates — stands unchanged, and so does ADR-0097 as that record left it.
- **Related:** [ADR-1q13mmgw](1q13mmgw-a-nightly-tag-carries-its-build-number.md) (the tag's
  build number), task `nocx-as4ky.1`, milestone [`v0-9`](../milestones/v0-9.md) outcome O5

## Context

ADR-79b6cy61 answered the right question — a nightly must carry the next version the promotion
will publish, with no file and no bump PR in between — and answered it with one rule: take the
highest stable tag any revision can reach and add one to its patch.

That rule reads the whole tag history as one line. Every milestone of nocx is its own minor:
`0.7`, `0.8`, `0.9`. The consequence was measured on `v0-9`: after `v0.8.1`, every nightly
built from `main` stamped `0.8.2` — the next patch of the _previous_ milestone's line — while
the owner was trying the SSH and assistant work of `0.9`. The version in About, the update
notice and the release list named a release that was never going to exist, and nothing on
`main` could say which milestone's work a nightly carried. Reading "which release is newest"
is not the same question as "which milestone is this build part of", and the tags answer only
the first.

## Decision

**A nightly's `MAJOR.MINOR` comes from the open milestone, and its patch from the stable tags
of that same line.** The milestone label in the backlog gate's config carries the version:
`currentMilestone: "v0-9"` is `0.9`. The patch is the next one after the highest stable tag on
that line, and `0` while the line has no stable release, so the first nightly of a milestone is
publishable before that milestone has a release at all.

`nextVersion(tags, milestone)` in `scripts/publish-nightly.mjs` remains the one owner of the
rule; `nightly.yml` passes it the label and the reachable tags it already collects. The rule
fails the nightly closed in four cases, each of which is a state a person must fix rather than
one a publisher may guess about:

- **no open milestone, or a label that is not `v<minor>-<minor>`** — `undefined`, `null`, `''`,
  `busy-terminal`, `v0-8-3`, `0.9`, `v0.9`, `v0-09`;
- **a tag that is neither a dated nightly nor a stable `vX.Y.Z`**, exactly as before;
- **a reachable stable release newer than the open milestone** — `v0.10.0` or `v1.0.0` while
  `v0-9` is open — because a nightly that answered `0.9.x` there would move the version
  backwards;
- **`tags` that is not an array**, exactly as before.

The nightly's dated tag and its title are unchanged: they still number the build's own signed
instant, and promotion still publishes the version the authenticated nightly carries, byte for
byte. So `v0-9`'s first nightly is `v0.9.0-nightly.<build>` and promotes to `v0.9.0`; the
nightlies after that release read `0.9.1`.

## Consequences

- A milestone's nightlies are recognisable from the version alone, which is what O5's success
  signal asks for: the version in About matches the milestone the owner is trying.
- Promotion keeps working with no change: it reads the version from the signed nightly, and it
  already refuses a candidate no newer than the last stable.
- The milestone label becomes a release input. Closing a milestone and opening the next is the
  same act as moving the nightly line, so the two cannot drift apart: there is one field, not a
  file to bump and a label to keep in step.
- A nightly built on a branch whose tree carries the wrong `currentMilestone` publishes under
  that milestone's line, which the promotion then refuses as "not newer". The failure is at the
  promotion, where a released version is decided, and the plan step's log carries the version it
  derived.
