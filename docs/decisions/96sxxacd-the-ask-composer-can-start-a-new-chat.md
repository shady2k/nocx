# ADR-96sxxacd — The Ask composer can start a new chat

- **Status:** Accepted
- **Date:** 2026-12-02
- **Amends:** ADR-4khgzeyp §7 and ADR-anntnxdj decision 8
- **Tasks:** nocx-hgywu, nocx-p5jg9

## Context

A model can fail before answering the first question. An admission-time pin
makes a role change ineffective in the pane that encountered the failure.
People also need to change models during a conversation while keeping their
terminal and its transcript.

## Decision

A model pin is written before the first answer text is published. A turn
that fails before producing answer text leaves a new conversation unpinned.
Existing durable pins are preserved, including pins written by earlier
versions. The person can leave those conversations through **New chat**.

The backend stores the active assistant conversation for an attached pane.
Starting a chat generates a new identity for the agent session and keeps
the pane as the ledger anchor for its visible transcript. An explicit model
choice or **Agent default** starts a chat with that selection. **New chat**
uses the current Answering role. Changing one pane's choice leaves the role
and other panes' chats intact.

A pane can move to a different terminal session. Its new attachment resolves
the same assistant conversation from the content store. Before a pane has
an explicit chat, its existing anchor remains its conversation identity so
upgrades preserve its history.
