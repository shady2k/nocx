/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/files.download.params.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Params for files.download.
 */
export interface FilesDownloadParams {
  bindingId: string
  path: string
  /**
   * Reporting hint, not authorization: native means the window reports whether the file was installed; browser keeps the coordinator's transfer notification.
   */
  save?: 'native' | 'browser'
}
