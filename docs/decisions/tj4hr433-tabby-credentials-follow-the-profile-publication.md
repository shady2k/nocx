# ADR-tj4hr433 — Tabby credentials follow the profile publication

- **Status:** Proposed
- **Date:** 2026-12-03
- **Related:** [ADR-0011](0011-persistence-storage-capabilities-and-secret-references.md), `nocx-o2ubr`, ALX-2490.

## Context

Tabby import can create passwords and standalone key passphrases as well as
profiles and groups. A request can stop after the provider writes a secret,
after the Vault catalogue is saved, or after the profile document is renamed.
A directory sync can fail after the renamed profiles are already visible.

## Decision

The existing Vault journal owns every ID in the batch from before the first
provider write until profile publication is durable or the unused value is
deleted. The profile store writes the batch identifier atomically with the
profiles and groups, including imports whose secrets are all standalone.
Normal profile edits preserve this marker. The next credential import can
replace it after Vault settles the preceding batch. Until publication is
confirmed, Vault excludes the batch from inventory, row resolution and secret
reads. A durably published batch becomes available immediately, including when
the journal retirement needs another attempt.

If profile publication fails before rename, Vault deletes the batch's values
and catalogue rows. If directory sync fails after rename, Vault retains the
batch. Recovery checks the profile owner's marker and confirms durability
before retiring a committed batch. It deletes unpublished batches, retaining
entries when a provider refuses deletion or the cleanup deadline expires.
Unlock retries cleanup for the sealed file provider. A configuration-only
import has no Vault admission or recovery dependency.

A confirmation contains the set of profile and group IDs shown as collisions.
The profile owner compares that set again while holding the document write
lock. A changed set requires a new preview.

The file provider writes one encrypted document for the batch and one for an
attempted rollback. Providers with individual write operations process items
under the existing operation and cleanup deadlines. The request size remains
bounded by the document ingress budget.
