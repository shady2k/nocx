# Testing: five rules, each bought by a green suite over a broken product

The five testing rules with the failures that bought them.

**1. A test asserts what a user can do, not what the code currently does.** Exercise the
feature through the seam a person actually reaches — the button exists, it is enabled from
the state a user starts in, activating it reaches the client method, and the result appears
afterwards. A test written by reading the implementation cannot report a missing feature; it
can only confirm that what was written does what it was written to do.

> The connection manager once shipped with no way to create a group, behind a fully green
> frontend suite in which every test mounted the component and asserted what it rendered.
> Every unit was correct and the user's task was impossible.

**2. Every epic that is not a chore proves its happy path.** Name in one sentence what a
user can do that they could not before, and close the epic only when one automated check
has watched them do it end to end. Write that check when the epic is created — by the end
you know what the code does, and that is the knowledge that makes you write the test the
implementation passes. `cmd/nocx-server` runs the real backend headless — the shipped
coordinator, not a harness beside it — so there is no excuse about the harness.

**`deadcode` and coverage are floors, never criteria. Neither can report a feature that is
missing — only that written code is used.**

> An epic called "your commands survive a restart" shipped an encrypted store, a key
> lifecycle, a retention policy, a query method with a schema and a page of Settings
> controls. Its `Add` had no caller outside its own tests: no command was ever recorded. The
> acceptance criterion was "`deadcode` is empty", and it was — a reachable read path hid an
> unreachable write path in the same package. A worker had reported "production wiring is
> blocked"; the next round said "deadcode empty" and it was read as "history works".
> **A reported blocker becomes a bead with a dependency edge in the same minute, or it
> evaporates between rounds.**
>
> Same epic, second way: the key package had a test for every failure path and none
> asserting the key is obtainable on an ordinary machine — where it never was. **For every
> "returns an error when…" there is a paired "and on a normal machine it succeeds".**

**Ask `deadcode -whylive <symbol>`, not `deadcode -filter <package>`.** `deadcode`'s RTA
marks every method reached through an interface as reflection-reachable, so on the packages
we most want to check the filter form has always printed nothing and cannot be made to
print anything. A criterion written on it is not merely satisfiable while the write path is
dead — it is unfalsifiable. `-whylive` answers the question actually being asked, and the
contrast is what makes it evidence:

```
deadcode -tags gtk3 -whylive '…/internal/content.sqliteContent.Submit' ./...
  → main → App.Run → … → sqliteContent.Submit        # wired
deadcode -tags gtk3 -whylive '…/internal/content.sqliteContent.AddEdge' ./...
  → "reachable only through reflection"              # not wired
```

Note `-tags gtk3`, without which cgo fails on Linux before `deadcode` reaches our code.

**The blind spot is RTA's, so the ratchet has it too.** Measured with three probes in one
run: a plain unwired function **is** reported; the same shape wired from one call site is
not; and a dead **method on a type reached only through an interface** is **not reported
either**. That third case is most of this codebase, since AD-8 puts every module behind an
interface.

**Therefore: `deadcode` can tell you a symbol is dead. It can never tell you a feature is
wired.** For that, name the seam and ask `-whylive` for it, or write the test that watches a
user do the thing. On an interface-first codebase, rule 2 is not a supplement to the
ratchet; it is the only check that works.

**3. Test the failure paths, and state invariants as intervals.** For every external call
your code makes, there is a test where that call fails — mechanical, cheap, and the single
highest-yield check we have. For a procedure touching several stores, enumerate the partial
failures: a middle step fails — what is now true on disk, in the keychain and in memory,
and how does the next start recover? And write invariants with **both ends**: not "`Create`
writes `PhasePrepared` before calling the provider" (a moment) but "the record exists from
before the write until metadata references the secret" (a span). If you cannot name the
closing event, you do not yet understand the invariant.

> `internal/vault` was clean under `go vet`, `golangci-lint` and `-race`, with a full suite
> behind it. An adversarial read then found ten defects, two release-blocking — a `Setup`
> that returned while holding its mutex, deadlocking everything after it, and a `Create`
> that deleted the journal record it had just written. No test made a dependency fail, and
> every deadlocking return had zero coverage. A criterion that named only the start of the
> interval bought a test that guarded only the start.

**4. Do not let the author of the code be the only author of its tests.** A test written by
the implementer in the same pass encodes the implementer's model, including the parts that
are wrong — the code and the test agree, and are wrong together. Cheapest fix, almost always
worth it: **write acceptance criteria as assertions rather than prose**, in the bead itself.
Expensive and reserved for code where a defect is costly (the vault, the updater, the
transport): have someone who did not write the implementation write the tests from the spec.
That second reading found most of the vault defects above, for one round trip.

**5. The wire is a party to the contract.** Every JSON-RPC result shape is declared once, as
a JSON Schema in `contracts/`. The renderer's types are **generated** from it (committed,
never hand-edited); the Go side is **validated** against it. `additionalProperties: false`
plus an explicit `required` is what makes it exact — a schema without both is theatre. Three
checks, and the third is the point:

- `npm run contracts:check` (pre-commit) — the committed generated file matches the schema.
- `…_DTOConformsToContract` — the Go struct marshals to something the schema accepts.
- `…_OverTheWireConformsToContract` — **the real result, off the real socket**. A test that
  validates a payload the test itself built proves the struct is well-formed, not that the
  server sends it.

`contracts/` is filled in **as methods are touched** — a method you add or change gets its
schema in the same commit. See `contracts/README.md`.

> `vault.status` had never sent `defaultProvider`. The renderer's type declared it, the
> Vault page read it every render, and the setter wrote a value nobody could read back. Both
> suites were green: Go tests decode into anonymous structs naming the fields that test is
> about, with no assertion for "and nothing else", and the frontend's hand-written fixtures
> were written _from the interface_, so they contained the field because the renderer wanted
> it.

**A soft degrade must be visible in the product, not only in a log.** A store failing to
open is a `slog.Warn` while Settings goes on offering a toggle, a retention age and a budget
that govern nothing. A silent degrade the UI contradicts is how a feature that does not
exist survives a release.
