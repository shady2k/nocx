/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/operation.row.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * The operation.row JSON-RPC notification: one background operation's row, as the Operations list draws it. The backend starts some work by itself — the helper install below a connection is the first — and the work outlives the tab or the panel that made it likely, so the ROW is a fact of the backend and not of a surface. Three events and only three: `started` and `progress` carry the whole row (identity, the catalogue's sentence, the machine, the stage and the counters), and `ended` names the attempt whose row must go. operationId is opaque and names ONE attempt, never reused; revision is monotonic within the attempt, so a receiver can refuse a progress frame that a newer one has already overtaken. The row is REPLAYED as `started` with its current state when a socket registers, which is what makes a reconnect during an install show the row again without a progress frame. No path, no secret and no raw error crosses the wire: the only things here are the display name of the machine, the stage's own word and the counters. There is no Cancel and no finished entry — the work belongs to the connection, so stopping it means changing the host's mode or the machine's consent, not pressing a row (ADR-tyekqwf3).
 */
export type OperationRow =
  | {
      event: 'started'
      /**
       * Which attempt this row is about. Opaque, never reused, and one attempt only: a second install on the same connection is a second id, so a late frame from the first can never be applied to the second.
       */
      operationId: string
      /**
       * Monotonic within the attempt. A progress frame whose revision is not newer than the one already applied is stale and is dropped rather than drawn.
       */
      revision: number
      /**
       * What kind of work the row is. `install` is the background helper installation; the set grows only with a producer.
       */
      kind: 'install'
      /**
       * The catalogue's waiting sentence for the work, verbatim — `internal.helper.install` is the one owner of this wording and the row does not paraphrase it.
       */
      title: string
      /**
       * The machine the work is on, as a person names it: `user@host`, or the bare host when no account is known. It is a display name and never a path, a credential or a raw destination — the row is read minutes later, out of the context of the tab that started the work.
       */
      machine: string
      /**
       * What the work is doing, in the deploy package's own two words. `copying` moves counted bytes; `checking` is the verification read that counts nothing.
       */
      stage: 'copying' | 'checking'
      /**
       * How much of the stage has been confirmed. It can legitimately still be zero on the row's first frame: the stage is named before its first byte moves.
       */
      done: number
      /**
       * The stage's declared size. Zero means the stage's progress is not measurable — the shape a verification read has — and never an empty file's size, because an empty file is not something this row describes.
       */
      total: number
    }
  | {
      event: 'progress'
      /**
       * Which attempt this row is about, the value its `started` carried.
       */
      operationId: string
      /**
       * Monotonic within the attempt, greater than the revision of the frame it succeeds. A receiver applies it only when it is newer than the one it holds.
       */
      revision: number
      /**
       * What kind of work the row is; it does not change during an attempt.
       */
      kind: 'install'
      /**
       * The catalogue's waiting sentence, repeated so one frame can draw a whole row.
       */
      title: string
      /**
       * The machine the work is on, as a person names it.
       */
      machine: string
      /**
       * What the work is doing now.
       */
      stage: 'copying' | 'checking'
      /**
       * How much of the stage has been confirmed.
       */
      done: number
      /**
       * The stage's declared size; zero means not measurable.
       */
      total: number
    }
  | {
      event: 'ended'
      /**
       * The attempt whose row ends — the value its `started` carried.
       */
      operationId: string
    }
