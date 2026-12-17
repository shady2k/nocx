/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/sessions.live.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Result of the sessions.live JSON-RPC method (nocx-oevq4, the nocx-server design D5 and §5): every session the backend is holding right now, each with the pane it is the pipe of and the offset a fresh client should attach at. It is the answer to the question a fresh window cannot answer for itself. frontend/src/ipc.ts keeps its sessions in a Map in RENDERER MEMORY, and the reconnect pass reattaches only what is in it, so a window that has just started reattaches nothing and the live PTYs are orphaned with no way to find them. This method replaces that memory with a server-owned list. WHAT IS DELIBERATELY NOT HERE is the point of the shape: no cwd, no kind, no endpoint, no tab. Those are PANE facts, and the pane is the renderer's durable identity — minted by the frontend, persisted by internal/uistate and the layout store, and read back with layout.read. The coordinator owns the live half (which session, which incarnation, where its bytes resume) and the renderer owns the durable half; a copy of the pane's own facts here would be the second owner AD-8 forbids, and the two would part company the first time a pane was renamed or moved. The association between the two halves is the paneId on each entry, and nothing else crosses.
 */
export interface SessionsLiveResult {
  /**
   * Startup helper-upgrade recovery by pane ID. Ended requires a confirmed close. Pending means the old session could still be running.
   */
  helperUpdateRecovery?: {
    [k: string]: {
      sessionId: string
      status: 'ended' | 'pending'
    }
  }
  /**
   * The live session bindings, in no defined order. A remote session whose bridge is being restored keeps its pane and claim identity and is listed as unattached until the coordinator commits a new bridge or confirms that the shell ended. An empty array is the ordinary answer on a backend that holds nothing — an array, never null, because the renderer maps over it.
   */
  sessions: LiveSession[]
}
export interface LiveSession {
  /**
   * The session's id, server-minted and server-authoritative (AD-7).
   */
  sessionId: string
  /**
   * The backend instance holding this session (nocx-3oupk), carried per entry rather than once for the whole list because the identity of a session is (instanceId, sessionId, sessionEpoch) and no part of this system names a session with less. It is the value a claim must carry back: a claim naming another instance is refused, which is how AD-7 keeps holding across a coordinator restart (D5).
   */
  instanceId: string
  /**
   * Which incarnation of this session id, within that instance. Minted from 1, so zero names no incarnation.
   */
  sessionEpoch: number
  /**
   * The pane this session actively presents, named by the durable identity the renderer minted and the backend recorded at open. Null means the session is parked or has no recorded pane. A fresh window uses this association to reclaim the active session.
   */
  paneId: string | null
  /**
   * The oldest byte offset the session's replay ring still holds. A fresh client attaches HERE and receives everything the ring retained, including output produced while nothing was attached; attaching below it answers reset instead, because those bytes are gone (AD-9, ring.go). A client that already knows a later offset of its own — a reconnect rather than a reclaim — attaches at that one instead.
   */
  replayFrom: number
  /**
   * Whether a client currently holds this session. One client owns a session at a time (D8), so true means a claim will TAKE it from whoever has it and that client will be told it lost it. It is a fact about now, not a lock: it can change between this answer and the claim.
   */
  attached: boolean
}
