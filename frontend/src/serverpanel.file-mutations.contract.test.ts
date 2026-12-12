import { expectTypeOf, it } from 'vitest'
import type {
  AbsolutePath,
  FilePathArgument,
  PanelFileMkdirReply,
  PanelFileMkdirRequest,
  PanelFileMutationFrame,
  PanelFileRenameReply,
  PanelFileRenameRequest,
  RequestID,
} from './generated/serverpanel.file-mutations'

it('types the v5 folder creation and rename frames', () => {
  expectTypeOf<AbsolutePath>().toEqualTypeOf<string>()
  expectTypeOf<RequestID>().toEqualTypeOf<number>()
  expectTypeOf<FilePathArgument>().toEqualTypeOf<{ path: string }>()
  expectTypeOf<PanelFileMkdirRequest>().toEqualTypeOf<{
    op: 'file.mkdir'
    id: number
    args: { path: string }
  }>()
  expectTypeOf<PanelFileRenameRequest>().toEqualTypeOf<{
    op: 'file.rename'
    id: number
    args: { from: string; to: string }
  }>()
  expectTypeOf<PanelFileMkdirReply>().toEqualTypeOf<{
    op: 'file.mkdir'
    id: number
    value: true
  }>()
  expectTypeOf<PanelFileRenameReply>().toEqualTypeOf<{
    op: 'file.rename'
    id: number
    value: true
  }>()
  expectTypeOf<PanelFileMutationFrame>().toEqualTypeOf<
    PanelFileMkdirRequest | PanelFileMkdirReply | PanelFileRenameRequest | PanelFileRenameReply
  >()
})
