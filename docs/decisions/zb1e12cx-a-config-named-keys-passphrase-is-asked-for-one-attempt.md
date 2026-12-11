# ADR-zb1e12cx — A config-named key's passphrase is asked for one attempt

- **Status:** Accepted (coordinator decision, 2026-12-11, `ALX-3590`; implementation
  `ALX-3591`, bead `nocx-9la6l`)
- **Date:** 2026-12-11
- **Supersedes:** nothing. It extends the surface ADR-0015 and ADR-0017 already own rather
  than replacing either.

## Context

A `~/.ssh/config` alias whose `IdentityFile` is an encrypted `id_rsa`, with a `ssh-agent`
that holds only an `sk-*` key the agent refuses to sign for, is the owner's reproduction of
`ALX-3564`:

```
sign_and_send_pubkey: signing failed for ED25519-SK "shady2k@gmail.com" from agent: agent refused operation
Enter passphrase for key '/Users/shady/.ssh/id_rsa':
```

`ALX-3566` (`PR #1077`) closed the first half: a refused signature no longer ends the whole
`publickey` method, and the configuration-named encrypted `IdentityFile` is offered through
the public half its `.pub` file carries instead of being silently skipped. What remains is
the second half of the same chain: the sign that follows reaches the coordinator, the
coordinator sees `ssh.ErrEncryptedKey`, and there is nowhere for the person to answer. The
tab stops at `the server rejected the sign-in`, which is a false statement — the server never
rejected a credential, nobody was asked for one.

The typed half of the machinery already exists and is not replaced here:
`ssh.ErrEncryptedKey` → `proto.ErrCodeNeedsInteractive` → probe outcome
`needs-interactive` → `waiting_person(passphrase)` is the state a pane lands in today. The
dialog exists too, for a key the Vault holds (`frontend/src/connections.tsx`'s
`askKeyPassphrase` → `KeyPassphrasePrompt` → `secrets.saveKeyPassphrase`). A key discovered
from `~/.ssh/config` has no profile key secret, so that branch cannot fire.

## Decision

**The answer is ephemeral: asked once for one connection attempt, kept in the coordinator's
memory for that attempt only, and never stored.** It is exactly OpenSSH's
`Enter passphrase for key '…'` — the person is asked each time the key is used, and a key
file that changes underneath leaves no stale binding behind. No Vault autosave, no profile
binding, no import of the discovered key into the Vault. A later "remember this" is an
additive change and is not decided here.

**The secret's route.** The passphrase is typed into the renderer, crosses
`connections.passwordResolved` to the coordinator, is used to parse the private key inside
the coordinator, and is zeroed when the attempt's sign returns. Neither the passphrase nor
the private key ever reaches the helper: the helper asks for a signature and receives a
signature. That is stronger than the Vault boundary this project already keeps — the helper
holds no secret at rest and, here, no secret in flight either.

**One surface, extended (AD-8).**

1. `proto.SignParams` gains the context of the concrete attempt — `connection`, `profileId`,
   `host`, `port`, `user` — and `interactive`, the helper's statement that this signature is
   being requested during a dial the coordinator launched for a person.
2. `connections.passwordRequest` gains `kind` (`password` | `passphrase`), `key` (the key
   file the passphrase belongs to, for display) and `keyFingerprint`.
3. `connections.passwordResolved` gains the same `kind` and `key`, so the answer states what
   it answers.
4. The renderer's single owner of that surface grows a mode: `KeyPassphrasePrompt` gets an
   ephemeral variant that reports its answer over `connections.passwordResolved` instead of
   calling `secrets.saveKeyPassphrase`. The Vault-key flow below it is unchanged. There is no
   second dialog and no second component.

**The permission to ask is the coordinator's, and it is bound to an attempt in flight.** The
helper's `interactive` flag is a request, never an authority: this coordinator keeps the
record of the dials it has started (the resolved key references and their connection), and
the sign handler asks only when **both** hold — the helper says a person is available, and
the coordinator finds that exact attempt among the ones it has in flight. A helper that
invented the flag, or a signature arriving after the dial it belonged to has ended, raises
no dialog. A background reconnect therefore never asks: the helper re-dials on its own, no
coordinator attempt is in flight, and the pane stays at `waiting_person(passphrase)` until a
person opens it explicitly. A probe (`connectionTest`) never asks either — it is registered
as an attempt that may not raise questions — and keeps answering `needs-interactive`.

**The bounds, stated as intervals rather than moments.** From the dial until authentication
ends, a key the agent cannot sign never removes a usable key from the attempt set, and a key
the server refused on its public-key query is never asked about. At most one ask per key per
dial, only when that key's turn to sign has come, never for an `ssh-agent` key (the agent
asked its own person when the key was added). A wrong passphrase is one typed refusal for
that key and no second ask. Cancel, tab close or a lost connection ends the ask and clears
the answer; parallel attempts never exchange answers. Nothing about the answer reaches a log,
a profile, a file or a helper message.

**The limitation is pinned, not hidden.** A configuration-named encrypted key with no `.pub`
beside it has no public half to offer, so it is not supported by this route. A test states
that limitation, so no later change can report a success it did not observe.

**Rejected, and why.**

- **Remembering the passphrase as a Vault secret bound to the profile** (the route a stored
  key takes, ADR-0017): a config alias is not a profile, the binding would outlive the key
  file it belongs to, and a changed `id_rsa` would then be unlocked with a stale phrase
  without anybody being asked. Remembering is additive later; forgetting is not.
- **Importing the discovered key into the Vault:** the key is the person's file, managed by
  them and by OpenSSH. A copy in nocx's store becomes a second owner of one secret and would
  silently shadow the file the configuration names.
- **A second dialog, or a second wire ask beside `connections.passwordRequest`:** that is the
  duplicate surface AD-8 exists to prevent, and the answer already has a place to travel.
- **Asking from the helper:** the helper cannot hold the passphrase and must not, so the
  question has to be asked where the key is parsed.

## Consequences

The owner's chain opens a session instead of reporting a rejection, and a second open asks
again — nothing was stored. The helper ABI moves for the widened `ssh.sign` request and the
widened notification contracts. It takes **49**: 48 is already ADR-amhn5ecr's
(`pane.opened`'s `newShell`/`replayFrom`, `ALX-3500`), so "the next free version" is one past
a number another card owns rather than the number itself.

The next person inherits a rule that is easy to generalise wrongly: **the coordinator asks
only for an attempt it can see in flight.** A new interactive question added to this path
belongs in the same registry, not beside it.
