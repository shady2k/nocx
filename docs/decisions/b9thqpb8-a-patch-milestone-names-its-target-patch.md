# ADR-b9thqpb8 — A patch milestone names its target patch

- **Status:** Accepted (owner decision, 2026-12-02: `v0-9-1`, Option 1 — a patch release
  `v0.9.1` from the owner's live feedback after updating to `v0.9.0`)
- **Date:** 2026-12-02
- **Supersedes:** [ADR-4wzkra75](4wzkra75-a-nightlys-version-comes-from-the-open-milestone.md)'s
  milestone-label shape and its rule for the patch, and nothing else: the sentence "A nightly's
  `MAJOR.MINOR` comes from the open milestone, and its patch from the stable tags of that same
  line", together with the closed cases that read that sentence. What ADR-4wzkra75 decided
  about the source of the version — the open milestone label in the backlog gate's config, one
  owner in `nextVersion`, no `VERSION` file, no bump pull request — stands unchanged, and so
  does ADR-79b6cy61 as ADR-4wzkra75 left it.
- **Related:** [ADR-1q13mmgw](1q13mmgw-a-nightly-tag-carries-its-build-number.md) (the tag's
  build number), task `nocx-ym4tv`, milestone [`v0-9-1`](../milestones/v0-9-1.md) outcome O1

## Context

ADR-4wzkra75 made a milestone's nightlies recognisable from the version alone, and it read the
patch from the tags of the milestone's own line: the next patch after the highest stable release,
`0` while the line has none. That is the right answer for a milestone that opens a minor — the
nightlies of `v0-9` had to start at `0.9.0` before `0.9.0` existed and move to `0.9.1` after it
shipped.

It is the wrong answer for a milestone opened to ship one named patch. `v0-9-1` exists because
`v0.9.0` shipped and the owner used it; its release is `0.9.1` and nothing else. Read through
the tag rule, the same label would answer `0.9.1` only while the newest reachable release is
`0.9.0`. Two things then go wrong at the edges of the milestone's life:

- **After `0.9.1` is promoted, the rule answers `0.9.2`.** The milestone still says `v0-9-1`,
  the next nightly is published as `0.9.2`, and a promotion of `0.9.1` afterwards is refused as
  "not newer" — a patch milestone silently turns into the next minor's planning.
- **A tag at or above the target does not name a publishable version at all.** With `v0.9.1`
  reachable, `nextVersion` would answer `0.9.2` from a label whose whole purpose was `0.9.1`;
  with `v0.10.0` reachable it would answer `0.9.2` and publish a build below the release the
  milestone must not go below.

Neither is a state a publisher may guess its way out of, and the milestone label is the one
place where the person opening the milestone says which release it is about.

## Decision

**A milestone label may carry a third part, and then it names the patch its nightlies stamp.**
`v<major>-<minor>` keeps ADR-4wzkra75's meaning — the patch is the next one after the highest
stable tag on that line. `v<major>-<minor>-<patch>` fixes the version outright: `v0-9-1` is
`0.9.1`, every nightly of the milestone carries `0.9.1` including the ones built after the
previous patch released, and the promotion publishes exactly that number.

The tags change role for such a milestone: they are a guard, not a source. `nextVersion` still
reads every reachable tag, still skips the nightly spellings by name and still refuses an
unreadable one, and it fails the plan closed when any reachable stable release is at or above
the target (`v0.9.1`, `v0.9.2`, `v0.10.0`, `v1.0.0` while `v0-9-1` is open) — the milestone has
already shipped, or is older than a release that did, and a nightly that stamped its number
again could never be promoted. Nothing else moves: the label is still `currentMilestone` in
`.githooks/backlog-gate/config.json`, still must appear in that config's `milestoneLabels`,
every part is still checked for exact double representation, `nextVersion` in
`scripts/publish-nightly.mjs` is still the one owner of the rule, the dated tag and the title
still number the build's own signed instant, and the last published nightly's version is still
the floor the plan may not go below.

Opening the next milestone is then the same act it always was — write the label the release
carries — whether the release is a minor's first (`v0-10`) or one named patch (`v0-9-1`).

## Consequences

- A patch milestone ends cleanly. With `v0.9.1` promoted and `v0-9-1` still open, the next
  nightly fails closed and names the release it found, where the old rule would have published
  `0.9.2` and lost the milestone's number.
- The two shapes have one meaning each: two parts derive the patch, three parts declare it.
  There is no fourth shape and no "derive unless the third part is zero".
- A milestone label is now also a claim about a release that may exist; the guard is what keeps
  that claim honest. An operator who reopens a shipped milestone gets a refusal, not a build.
- The failure lands in the plan step, before anything is built or signed, and the same rule
  reaches `prepare` — so the state is refused by the executed decision, not by a reader of the
  workflow noticing.
