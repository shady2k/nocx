# ADR-xb6w0sjt — A nightly with no future release publishes nothing rather than failing

Date: 2026-12-07

Status: Accepted (team-lead decision, 2026-12-07, `ALX-3080`, `nocx-267w4`; proposed by DevOPS
while releasing `v0.9.6`, accepted after one independent review round — `ALX-3082` — which
corrected the no-op to read the whole reachable tag list and to hold the channel floor over it)

- **Supersedes in part:** [ADR-4wzkra75](4wzkra75-a-nightlys-version-comes-from-the-open-milestone.md)'s
  first refusal — an absent `currentMilestone` now answers "nothing to build" instead of failing
  the plan — and [ADR-b9thqpb8](b9thqpb8-a-patch-milestone-names-its-target-patch.md)'s refusal of
  a tag _at_ the target, which is now the same administrative no-op. Every other refusal in those
  records stands: an unreadable or unregistered label, a tag that cannot be classified, a release
  strictly newer than the open line, and a channel that would move backwards (including one
  reached through a no-op) all still fail the plan.

A nightly's version comes from the open milestone
([ADR-b9thqpb8](b9thqpb8-a-patch-milestone-names-its-target-patch.md),
[ADR-0097](0097-trunk-based-releases-with-a-nightly-channel.md)). A patch milestone names its own
release, so once that release is published the milestone names no future version — and it
stays open until somebody decides what comes next. `prepare` refused that state in two
spellings, and both failed the whole scheduled Nightly: `release tag v0.9.6 shows patch
milestone v0-9-6 is already released` with the milestone still open, and `no milestone is
no version` once it is closed and no successor is open yet.

Measured on 2026-12-07, on `main` at `8410ce7bd`, the tree `v0.9.6` was promoted from:
both states made the plan step throw, so the 03:17 UTC Nightly had nothing to build and
would have gone red. The window is created by the release process itself — a promotion and
the opening of the next milestone are two acts, often hours apart, and the second can wait
on the owner's choice of what to work on next.

A red job that has nothing to do with the product is the red that teaches people to ignore
red, which is the failure this repository spends the most effort preventing. So the two
administrative states now answer `moved: false` with a `reason` in the plan log, and the
Nightly stays green while publishing nothing.

The window is read from the whole reachable tag list, not from the first tag that matches it:
a release anywhere above the milestone is the misconfiguration below, not the window. And the
channel floor holds over the version the milestone names, so a no-op that would publish below
the last nightly is refused as the rolled-back milestone it is. Everything else the version
rule refuses still throws: an unreadable label, a label the gate does not register, a release
newer than the open line, a tag the rule cannot classify, and a version that would move the
channel backwards.

The alternatives were worse. Keeping the failure turns a normal state into a daily red
until a person acts. Treating any failure of the plan step as "skip" would hide exactly the
defects this rule exists to catch. Making the promotion open the next milestone is not
available: which milestone comes next is the owner's or the coordinator's decision, and the
promotion would then be deciding scope.

The cost is stated plainly: a `currentMilestone` deleted by mistake no longer reddens a CI
job. What replaces it is the plan's own log line, which names the reason the build
published nothing, and the milestone's absence from the update channel: nightlies stop
moving, which a release task notices the moment it needs a candidate. The record of the
state is the plan output, not a red run.

`prepare` is tested for both states, for a newer release behind the milestone's own tag, and
for the channel floor over a no-op, in `scripts/publish-nightly.test.mjs`: "the window between
a release and the next milestone is a no-op, not a red job", "a newer release behind the
milestone own tag is not masked by it", and "a no-op that would move the channel backwards
fails, it does not publish nothing".
