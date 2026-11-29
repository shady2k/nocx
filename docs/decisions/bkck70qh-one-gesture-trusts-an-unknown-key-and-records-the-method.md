# ADR-bkck70qh — One gesture trusts an unknown key and records the method

- **Status:** Accepted
- **Date:** 2026-11-29
- **Supersedes:** the part of
  [ADR-0069](0069-the-connect-time-ask-chooses-a-method-and-the-connection-keeps-it.md)
  that makes "Trust host key" and the method choice two actions answering one connect: an
  unknown key and an unanswered method arriving together are now answered by one gesture.
  ADR-0069's decision that the ask chooses a method, that the answer belongs to the host
  (as [ADR-727g63tr](727g63tr-the-far-helper-is-a-fact-of-the-connection-and-panels-reach-the-host-only-through-it.md)
  moved it), that trusting the key alone is allowed, and that choosing `helper` records the
  machine's consent by fingerprint ([ADR-0034](0034-consent-belongs-to-the-machine-not-the-connection.md))
  all stand. ADR-0069 is not edited.
- **Taken from** the owner's decision recorded on `nocx-akyjc` (2026-11-05), carried into
  the stage as `nocx-oalo1.8.1`, and sitting behind the regression guard
  `nocx-oalo1.25` (PR #889, trust-only then reconnect asks the method).
- **Related:** beads `nocx-oalo1.8.1`, `nocx-akyjc`, `nocx-oalo1.25`. Files
  `frontend/src/host-key-dialog.tsx`, `frontend/src/integration-method-decision.ts`,
  `frontend/src/main.tsx`.

## Context

ADR-0069 put both questions in one dialog, and gave each its own action: `Trust host key`
trusts the key and settles the ask with no method, so the open that asked fails; the next
connect asks about the method alone. Choosing a method first had the mirror-image cost:
`Continue` records the method, the ask settles with it, the open is retried — and the retry
meets the still-untrusted key, which raises the host-key dialog a second time.

Both orders are correct and both are two rounds. On the first connect to a new machine that
means two dialogs and two remote authentication attempts, for one decision a person makes in
one sitting: "this is a machine I meant to reach, and this is how nocx should integrate with
it." The dialog already carries both halves of that decision on one screen; making the
person submit it twice is the dialog disagreeing with the screen it draws.

The changed key is the case that must not be fixed this way. `changed` means the offered key
differs from the one nocx recorded — a regenerated key, or an interception. Its acceptance
replaces a trusted key, so it is an explicit danger action, and it must not become an
incidental side effect of choosing an integration method.

## Decision

1. **An UNKNOWN key and an unanswered method are answered by one gesture.
   `Trust and connect` trusts the key the ask offered and records the chosen method, then
   the open that asked is retried once.** The action is disabled until a method is picked
   (ADR-0069's "no default is picked for the person" stands), and it is the dialog's one
   primary action in that state. After it, the retried open is the post-confirm auth round:
   no second dialog, no second attempt for the same question.

2. **`Trust host key only` stays, renamed for what it does.** Trusting the key without
   answering the method remains allowed, and remains its own action: the ask then settles
   with no method, the open fails, and the next connect asks the method alone —
   `nocx-oalo1.25`'s behaviour, which this record does not change.

3. **A CHANGED key never takes the combined path.** Its danger confirmation —
   `Trust the new key`, in the danger variant — is the only way to accept it, and it answers
   the key alone. The method question is not drawn beside it; the dialog says the method is
   asked on the next connect. A method choice can therefore never accept a mismatch,
   directly or by settling an ask whose other half was a changed key.

4. **The two questions alone keep their own actions.** A key-only ask shows the key action
   (`Trust host key`, or the danger action for a changed key). A method-only ask shows the
   method choice and `Continue`. Neither gains a combined action it has no other half for.

5. **The key is written before the method, and the busy state covers both writes.** The
   retry runs the moment the ask settles, so a retry between the writes would find one
   question still open. If trusting fails, nothing is recorded and the ask stays open on the
   same evidence — a method written over an untrusted key is an answer the next open asks
   again.

## Rationale

- **One decision, one gesture.** The two questions are one decision about one machine,
  presented on one screen. Splitting the submission means the surface is asking the person
  to say the same thing twice, which is the shape `nocx-akyjc` reports.
- **The combined action is the method's action.** Where a method is required, the primary
  action is the one that carries it; `Trust host key only` is the escape and reads as one.
  Naming it `Trust host key` and leaving it primary would make the key the decision and the
  method an afterthought — the reading ADR-0069 was written to end.
- **Danger is not a flavour of convenience.** A mismatch is answered alone because its
  consequence — replacing a trusted key — must be read, not bundled. The cost of the extra
  round is confined to the case where somebody should stop and look.
- **The order is the invariant, not the two calls.** Trusting first and recording second is
  what makes "one auth round" true; the alternative writes an answer the retry cannot use
  and is indistinguishable, in a green test of each half, from a working flow.

## Consequences

- The dialog gains an `onTrustAndConnect` callback, and the ask's answer path gains
  `trustAndDecideIntegrationMethod`: it trusts the key, then hands the method to the existing
  `decideIntegrationMethod`, so the host record, the machine's consent, the head's note and
  the settled promise keep one owner each.
- A changed key plus a method ask now needs two connects; the first connect is answered by
  the danger action only, and the method is asked after the key is trusted.
- New copy is catalogued (`connections.hostKey.trustAndConnect`,
  `connections.hostKey.trustOnly`, `connections.hostKey.connecting`,
  `connections.hostKey.changedAsksMethodNext`, `connections.helperAsk.trustFailed`); the
  Russian entries carry the English values until a round approves Russian wording, which is
  the catalogue's stated fallback.
- `nocx-oalo1.8.5`'s first-open regressions cover the gesture end to end: one confirmation,
  one auth round, and the changed key still stopped by its danger action.
