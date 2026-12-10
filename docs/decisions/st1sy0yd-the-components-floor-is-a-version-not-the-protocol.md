# ADR-st1sy0yd — the component's floor is a version, not the protocol

- **Status:** accepted (2026-12-10)
- **Date:** 2026-12-10
- **Taken from** `ALX-3470` — the panel was still broken on a machine that had already
  received the nightly carrying the fix. Extends ADR-x3ky9s8b (the bridge and its versions) and
  ADR-5pfm5ste (the panel's document belongs to davish).

## Context

`internal/update.ComponentCache.ResolveCurrent` asked three questions of a copy on disk: is it
the one `current` names, does its signature verify, and does its `componentProtocol` equal the
bridge version this build serves. All three answers were yes for `1.16.0-panel.1`, so the
launcher ran it — after `1.16.0-panel.2` had been published, signed and announced, and after
the nightly that carried the announcement was installed.

The protocol names a WIRE SHAPE. A bugfix inside the component's own page — `1.16.0-panel.2`
stopped refusing its own subresources when WebKit trimmed a third-party frame's referrer —
changes no wire. So the answer to "may this copy run" was yes for a copy whose behaviour this
build had already replaced, and the person who reported the defect kept it for as long as they
did not delete the cache by hand. Measured on the owner's Mac on 2026-12-10: the tab still
showed `Something went wrong.` while `panel-latest` served the fixed version, and the helper log
recorded no systemd call, which is what a page that dies before its first request looks like.

The delivery chain had every other link: the channel names a version, the manifest is signed and
hashed, activation is atomic, and the launcher re-verifies before every start. The one question
nobody asked was whether the verified copy was **current enough** for the build that found it.

## Decision

1. **A build declares the oldest component version it can use**, as a constant beside the
   protocol it speaks (`serverpanel.MinimumComponent`). It is raised in the same commit that
   raises what the build needs, so the floor and the need cannot drift apart silently.
2. **The launcher compares the cache's version against that floor on every bootstrap**, and a
   copy below it is not launched. The answer is the contract's own reason `davish outdated`,
   which the panel draws as the download it already offers — the same signed install, replacing
   the copy in place and rewriting `current`.
3. **A cache that cannot name its version is outdated**, not acceptable: the floor is the
   build's, and a build that cannot compare cannot promise the behaviour it asks for. The
   download replaces it, which is the only safe repair.
4. **The comparison is segment-wise and deliberately small** (`componentAtLeast`): runs of
   digits compare as numbers, everything else as text, and a version that runs out first is the
   older one. No ranges, no operators — the only question asked is "is this copy older than what
   I need", and a version that compares wrongly either refuses a usable copy or launches an
   unusable one.

## Consequences

- A component fix that changes no wire now reaches a machine that already has an older copy: the
  next bootstrap of the panel offers the update and the download replaces it.
- A build compiled with no delivery channel keeps `MinimumComponent` empty and is unchanged: it
  cannot replace what it would refuse, and refusing would leave a working machine with a card it
  cannot act on.
- The floor is a promise each release has to keep: raising it makes older copies refuse to run,
  so a component release that shipped bytes a floor names must exist on the channel. The two are
  published together, and the channel is the address the build already pins.
- The protocol check stays exactly as it was. It answers a different question — may these two
  speak to each other at all — and a build that dropped it would start a child whose frames it
  cannot parse.

## Alternatives rejected

- **Bump `davish-panel-v3` for every component fix.** The protocol would stop naming a wire and
  start naming a release, and every bump refuses every older copy _and_ every older nocx: two
  products' release cycles locked together by a version string that is supposed to describe
  frames. The floor says what one build needs; the protocol says what two processes can say to
  each other.
- **Fetch the channel's manifest on every bootstrap.** A network round trip in front of every
  panel open, and an offline machine would have to decide whether a signed copy on its disk is
  still usable — which is the question the floor answers locally and exactly.
- **Delete the outdated copy when it is found.** It is a verified, signed artifact and the only
  copy a person has; removing it turns "one click to update" into "download from scratch with
  nothing on disk", and loses the bytes a failure report could be read against.
- **Trust whatever the cache names.** A marker that cannot be read as a version, or a version
  older than the build, is exactly the state this record exists to make visible.
