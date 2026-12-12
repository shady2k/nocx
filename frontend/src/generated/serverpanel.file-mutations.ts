/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/serverpanel/bridge.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

export type PanelFileMutationFrame =
  PanelFileMkdirRequest | PanelFileMkdirReply | PanelFileRenameRequest | PanelFileRenameReply
export type RequestID = number
export type AbsolutePath = string

export interface PanelFileMkdirRequest {
  op: 'file.mkdir'
  id: RequestID
  args: FilePathArgument
}
export interface FilePathArgument {
  path: AbsolutePath
}
export interface PanelFileMkdirReply {
  op: 'file.mkdir'
  id: RequestID
  value: true
}
export interface PanelFileRenameRequest {
  op: 'file.rename'
  id: RequestID
  args: {
    from: AbsolutePath
    to: AbsolutePath
  }
}
export interface PanelFileRenameReply {
  op: 'file.rename'
  id: RequestID
  value: true
}
