package filedrop

import "errors"

const (
	// MaxFiles is also the capacity of the source-ticket store.
	MaxFiles = 256
	// MaxPathBytes bounds a path before JSON encoding, including Linux paths
	// whose maximum is larger than macOS's.
	MaxPathBytes = 4096

	SessionAttr = "data-session-id"
	TargetAttr  = "data-file-drop-target"
	// UploadRequest identifies a native picker reply, never a DOM attribute.
	UploadRequest = "uploadRequest"

	// MaxFrameBytes includes the fixed request fields, separators and the
	// worst-case JSON escaping of each path byte.
	MaxFrameBytes = 4096 + MaxFiles*(6*MaxPathBytes+3)
)

// ErrPartial means the renderer received the files the store could open.
var ErrPartial = errors.New("some dropped files could not be read")
