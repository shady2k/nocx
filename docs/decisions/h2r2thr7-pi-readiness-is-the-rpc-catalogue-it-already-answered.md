# ADR-h2r2thr7 — pi's readiness is the RPC catalogue it already answered, never a standalone auth check

- **Status:** Accepted (ALX-2605, 2026-12-03; architect review on the parent issue, implemented under `nocx-js5iq`)
- **Related:** [ADR-anntnxdj](anntnxdj-the-assistant-runs-an-external-agent-and-nocx-has-no-agent-loop-of-its-own.md)
  (the harness contract), [ADR-96sxxacd](96sxxacd-the-ask-composer-can-start-a-new-chat.md) (the
  composer's model choice and the model pin), `nocx-sv2jb` (the earlier half of this fix, which
  only excused `provider_not_found`), `nocx-fefj5` (readiness off the ask path).

## Context and problem

`internal/harness/pi` asked two different pi processes whether the assistant could answer.
`pi --mode rpc` answered `get_available_models`, and a separate `pi auth check --model …`
decided whether the chosen model was usable. The second was treated as the authority: the
connector accepted only `err == nil || reason == "provider_not_found"`.

Those two are not the same registry. `auth check` builds a fresh one, and it does not load
extensions. So a provider an extension registers — or a built-in provider an extension
redirects with its own key — is a provider the RUNNING pi authenticates in-process and the
standalone command cannot:

    $ pi auth check --model shady2k-gateway/deepseek-v4.1-flash --no-refresh --json
    {"status":"invalid","provider":"shady2k-gateway/deepseek-v4.1-flash","reason":"invalid_state"}
    $ pi auth check --provider shady2k-gateway --no-refresh --json
    {"status":"not_ready","provider":"shady2k-gateway","reason":"credentials_not_configured"}

while the same pi answered requests on that model and listed all of `shady2k-gateway/*` in
`get_available_models`. Measured on the owner's macOS (pi 1.7.0, ALX-2605) and reproduced on
this repository's pi 1.7.0 with an extension that registers a provider: the assistant was
refused with "Configure credentials for the selected provider in pi, then check again." and
the model switch in the composer was replaced by that sentence, so the person could not even
choose another model from the place the error was shown.

`nocx-sv2jb` fixed the same class for extension-only provider NAMES by excusing
`provider_not_found`. It could not help a provider whose name the standalone registry knows
while its key it cannot resolve — which is exactly the gateway case, and it answered
`credentials_not_configured` instead.

## Decision

**One authority, and it is the process that will run the turn.** A model is ready when the
RPC session itself offers that exact `provider/model` in `get_available_models`: that session
resolved the provider's credentials to list it, loaded the extensions, and is the one the
answer will be asked of. The connector no longer runs `pi auth check` at all.

The accepted trade-off, stated so it is not rediscovered as a bug: pi lists extension
providers' models without credential filtering, so a model can be listed and still fail. Its
validity is confirmed by the request itself, and a real request failure stays visible in the
Ask answer (`TurnFailed` retires the snapshot on an authentication failure, so the next
readiness read re-asks pi). A model pi does NOT offer stays unavailable, and an explicit
selection of one is still reported as not offered, so the surface can offer another model
instead of calling the person's pi broken.

**The catalogue is also not hidden behind a verdict.** `CatalogueService` asks each connector
for its models independently of its readiness, and caches the answer; a row that is not ready
keeps its models. Hiding them left Settings and the popover with nothing to choose exactly
when a person needed another model. An agent that is not installed is not asked.

**Freshness is the person's gesture, not a timer.** Settings and the model popover ask for a
fresh catalogue when they open, and a pass already in flight is joined rather than started
again: one catalogue per refresh, never one agent run per model. No watcher and no TTL was
added, because a patch does not need a background reader to answer a question only two
surfaces ask.

## Consequences

- The false refusal of a working pi is gone, with a Go test that fails if `auth check` is
  ever launched again, and a real-pi test with an extension-registered provider.
- `pi`'s own "credentials are invalid / expired" wording no longer reaches readiness: a
  model pi does not offer reads as "not in pi's catalogue", and an expired key surfaces as
  the request's own error. The repair is the same either way — configure pi, or choose
  another model — and the sentence that appears is the one that can be acted on.
- `auth check` remains a documented pi command for a terminal; it is simply not a second
  opinion this product takes.
