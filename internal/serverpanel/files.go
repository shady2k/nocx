package serverpanel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shady2k/nocx/internal/filesystem"
	"github.com/shady2k/nocx/internal/helper/proto"
)

// FileReader is the filesystem capability of the frame's admitted generation.
type FileReader interface {
	Root(context.Context) (filesystem.Root, error)
	List(context.Context, string, filesystem.Page) (filesystem.Listing, error)
	Metadata(context.Context, string) (proto.FSStatResult, error)
	ReadFile(context.Context, string, int64, int64, bool) (proto.FSReadResult, error)
}

// FileReaderSource exposes the frame's fixed filesystem capability.
type FileReaderSource interface {
	Files() FileReader
}

// FileMutator routes directory-entry changes through the frame's effect owner.
type FileMutator interface {
	Mkdir(ctx context.Context, id uint32, name string) error
	Rename(ctx context.Context, id uint32, from, to string) error
}

type mkdirArgs struct {
	Path string `json:"path"`
}

type renameArgs struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// FileWriteRequest is a whole-file replacement authorized against the bytes
// returned by file.read, or a creation that requires the name to be free.
type FileWriteRequest struct {
	RequestID     uint32
	Path          string
	Data          []byte
	ContentSHA256 string
	Expect        filesystem.Expect
	Backup        bool
}

// FileWriteResult carries the version installed by the host.
type FileWriteResult struct {
	Metadata proto.FSStatResult
	Version  filesystem.Version
	Backup   string
}

// FileWriter routes a write through the effect owner of the frame.
type FileWriter interface {
	WriteFile(context.Context, FileWriteRequest) (FileWriteResult, error)
}

type fileSavedReply struct {
	File    fileMetadata `json:"file"`
	Version string       `json:"version"`
	Backup  string       `json:"backup"`
}

const panelFileLimit = 1 << 20

type fileCall struct {
	Op   string          `json:"op"`
	ID   uint32          `json:"id"`
	Args json.RawMessage `json:"args"`
}

type fileReply struct {
	Op    string  `json:"op"`
	ID    uint32  `json:"id"`
	Value any     `json:"value,omitempty"`
	Error Failure `json:"error,omitempty"`
}

type fileMetadata struct {
	Path    string `json:"path"`
	Mode    uint32 `json:"mode"`
	UID     uint32 `json:"uid"`
	GID     uint32 `json:"gid"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"modTime"`
}

type fileListEntry struct {
	fileMetadata
	LinkTarget  string `json:"linkTarget"`
	TargetIsDir bool   `json:"targetIsDir"`
}

type fileReadReply struct {
	File    fileMetadata `json:"file"`
	Version string       `json:"version"`
	Data    []byte       `json:"data"`
}

func decodeFileRequest(raw []byte, f *frame) (string, uint32, func(context.Context) any, bool) {
	var req fileCall
	if !decodeFrame(raw, &req, "op", "id", "args") || !isFileOperation(req.Op) {
		return "", 0, nil, false
	}
	return req.Op, req.ID, func(ctx context.Context) any {
		reply := fileReply{Op: req.Op, ID: req.ID}
		// Mutations can wait for approval before the provider timeout starts.
		switch req.Op {
		case "file.write", "file.mkdir", "file.rename", "file.remove":
		default:
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, bridgeFileTimeout)
			defer cancel()
		}
		reply.Value, reply.Error = runFileCall(ctx, f, req)
		return reply
	}, true
}

func isFileOperation(op string) bool {
	switch op {
	case "file.home", "file.list", "file.stat", "file.lstat", "file.readlink",
		"file.access", "file.mkdir", "file.rename", "file.read", "file.write",
		"file.search", "file.planRemove", "file.remove":
		return true
	}
	return false
}

func validPanelPath(name string) bool {
	return strings.HasPrefix(name, "/") && utf8.RuneCountInString(name) <= 4096 && !strings.ContainsRune(name, 0)
}

func runFileCall(ctx context.Context, f *frame, req fileCall) (any, Failure) {
	readers, ok := f.bridge.(FileReaderSource)
	if !ok {
		return nil, FailureHelperUnavailable
	}
	reader := readers.Files()
	if reader == nil {
		return nil, FailureHelperUnavailable
	}
	switch req.Op {
	case "file.search":
		return runFileSearch(ctx, reader, req.Args)
	case "file.planRemove", "file.remove":
		return runFileRemoval(ctx, f.bridge, req)
	case "file.home":
		var args struct{}
		if decodeFrame(req.Args, &args) {
			root, err := reader.Root(ctx)
			return fileValue(root.Path, err)
		}
	case "file.access":
		var args struct {
			Path string `json:"path"`
		}
		if !decodeFrame(req.Args, &args, "path") || !validPanelPath(args.Path) {
			break
		}
		info, err := reader.Metadata(ctx, args.Path)
		return fileValue(info.ReadWrite, err)
	case "file.list", "file.stat", "file.lstat", "file.readlink":
		var args struct {
			Path string `json:"path"`
		}
		if !decodeFrame(req.Args, &args, "path") || !validPanelPath(args.Path) {
			break
		}
		if req.Op == "file.list" {
			entries, err := panelList(ctx, reader, args.Path)
			return fileValue(entries, err)
		}
		if req.Op == "file.readlink" || (req.Op == "file.lstat" && path.Clean(args.Path) != "/") {
			entry, err := panelEntry(ctx, reader, args.Path)
			if err != nil {
				return fileValue(nil, err)
			}
			if req.Op == "file.readlink" {
				if entry.Mode&0o170000 != 0o120000 {
					return nil, FailureUnsupported
				}
				return entry.LinkTarget, ""
			}
			return entry.fileMetadata, ""
		}
		info, err := reader.Metadata(ctx, args.Path)
		return fileValue(panelMetadata(args.Path, info.Mode, info.UID, info.GID, info.Size, info.MtimeNs), err)
	case "file.read":
		var args struct {
			Path   string `json:"path"`
			Offset int64  `json:"offset"`
			Length int64  `json:"length"`
		}
		if !decodeFrame(req.Args, &args, "path", "offset", "length") ||
			!validPanelPath(args.Path) || args.Offset < 0 || args.Length < 0 || args.Length > panelFileLimit {
			break
		}
		return panelRead(ctx, reader, args.Path, args.Offset, args.Length)
	case "file.write":
		request, valid := decodeFileWrite(req.Args)
		if !valid {
			return nil, FailureUnsupported
		}
		writer, ok := f.bridge.(FileWriter)
		if !ok {
			return nil, FailureDenied
		}
		request.RequestID = req.ID
		result, err := writer.WriteFile(ctx, request)
		meta := result.Metadata
		return fileValue(fileSavedReply{
			File:    panelMetadata(request.Path, meta.Mode, meta.UID, meta.GID, result.Version.Size, result.Version.MtimeNs),
			Version: contentVersion(result.Version),
			Backup:  result.Backup,
		}, err)
	case "file.mkdir":
		var args mkdirArgs
		if !decodeFrame(req.Args, &args, "path") || !validPanelPath(args.Path) {
			break
		}
		mutator, ok := f.bridge.(FileMutator)
		if !ok {
			return nil, FailureDenied
		}
		return fileValue(true, mutator.Mkdir(ctx, req.ID, args.Path))
	case "file.rename":
		var args renameArgs
		if !decodeFrame(req.Args, &args, "from", "to") || !validPanelPath(args.From) || !validPanelPath(args.To) {
			break
		}
		mutator, ok := f.bridge.(FileMutator)
		if !ok {
			return nil, FailureDenied
		}
		return fileValue(true, mutator.Rename(ctx, req.ID, args.From, args.To))
	}
	return nil, FailureUnsupported
}

func decodeFileWrite(raw json.RawMessage) (FileWriteRequest, bool) {
	var args struct {
		Path   string `json:"path"`
		Data   []byte `json:"data"`
		Expect string `json:"expect"`
		Backup bool   `json:"backup"`
	}
	if !decodeFrame(raw, &args, "path", "data", "expect", "backup") ||
		!validPanelPath(args.Path) || len(args.Data) > panelFileLimit {
		return FileWriteRequest{}, false
	}
	expect, ok := writeExpectation(args.Expect)
	return FileWriteRequest{Path: args.Path, Data: args.Data, Expect: expect, Backup: args.Backup}, ok
}

func writeExpectation(token string) (filesystem.Expect, bool) {
	if token == "" {
		return filesystem.Expect{Absent: true}, true
	}
	// Range hashes cannot authorize a whole-file replacement.
	sizeText, tail, ok := strings.Cut(token, ":")
	if !ok {
		return filesystem.Expect{}, false
	}
	mtimeText, hash, ok := strings.Cut(tail, ":")
	if !ok || len(hash) != sha256.Size*2 || strings.ToLower(hash) != hash {
		return filesystem.Expect{}, false
	}
	size, sizeErr := strconv.ParseInt(sizeText, 10, 64)
	mtime, mtimeErr := strconv.ParseInt(mtimeText, 10, 64)
	_, hashErr := hex.DecodeString(hash)
	version := filesystem.Version{Size: size, MtimeNs: mtime, SHA256: hash}
	if sizeErr != nil || mtimeErr != nil || hashErr != nil || size < 0 || contentVersion(version) != token {
		return filesystem.Expect{}, false
	}
	return filesystem.Expect{Version: &version}, true
}

func contentVersion(version filesystem.Version) string {
	return fmt.Sprintf("%d:%d:%s", version.Size, version.MtimeNs, version.SHA256)
}

// The helper's directory rows carry lstat metadata and raw link targets.
func panelEntry(ctx context.Context, reader FileReader, name string) (fileListEntry, error) {
	name = path.Clean(name)
	entries, err := panelList(ctx, reader, path.Dir(name))
	if err != nil {
		return fileListEntry{}, err
	}
	for _, entry := range entries {
		if path.Base(entry.Path) == path.Base(name) {
			entry.Path = name
			return entry, nil
		}
	}
	return fileListEntry{}, fs.ErrNotExist
}

func panelList(ctx context.Context, reader FileReader, name string) ([]fileListEntry, error) {
	entries := make([]fileListEntry, 0)
	var revision string
	for offset := 0; ; {
		page, err := reader.List(ctx, name, filesystem.Page{Offset: offset, Limit: 512})
		if err != nil {
			return nil, err
		}
		if offset == 0 {
			revision = page.Rev
		} else if page.Rev != revision {
			return nil, &filesystem.ErrChangedDuringRead{Path: name}
		}
		for _, entry := range page.Entries {
			if entry.Kind == filesystem.KindUnreadable {
				return nil, &filesystem.ErrPermission{Path: entry.Path, Err: fs.ErrPermission}
			}
			entries = append(entries, fileListEntry{
				fileMetadata: panelMetadata(entry.Path, entry.Mode, entry.UID, entry.GID, entry.Size, entry.ModTime.UnixNano()),
				LinkTarget:   entry.LinkTarget, TargetIsDir: entry.LinkKind == filesystem.KindDir,
			})
		}
		offset += len(page.Entries)
		if !page.HasMore {
			return entries, nil
		}
		if len(page.Entries) == 0 || offset >= 16384 {
			return nil, &filesystem.ErrTooLarge{ObservedCount: page.Total, Limit: 16384}
		}
	}
}

func panelRead(ctx context.Context, reader FileReader, name string, offset, length int64) (any, Failure) {
	if length == 0 {
		info, err := reader.Metadata(ctx, name)
		meta := panelMetadata(name, info.Mode, info.UID, info.GID, info.Size, info.MtimeNs)
		return fileValue(fileReadReply{File: meta, Version: rangeVersion(meta, offset, nil), Data: []byte{}}, err)
	}
	result, err := reader.ReadFile(ctx, name, offset, length, offset == 0)
	if _, tooLarge := errors.AsType[*filesystem.ErrByteLimit](err); tooLarge && offset == 0 {
		result, err = reader.ReadFile(ctx, name, offset, length, false)
	}
	if err != nil {
		return fileValue(nil, err)
	}
	meta := panelMetadata(name, result.Mode, result.UID, result.GID, result.FileSize, result.MtimeNs)
	var version string
	if result.Version != nil {
		version = contentVersion(filesystem.Version(*result.Version))
	} else {
		version = rangeVersion(meta, offset, result.Data)
	}
	return fileReadReply{File: meta, Version: version, Data: append([]byte{}, result.Data...)}, ""
}

// A range identifies only the bytes returned. It cannot be parsed as a
// whole-file expectation and must never authorize replacement of the file.
func rangeVersion(meta fileMetadata, offset int64, data []byte) string {
	return fmt.Sprintf("range:%d:%d:%d:%x", meta.Size, meta.ModTime, offset, sha256.Sum256(data))
}

func panelMetadata(name string, raw, uid, gid uint32, size, mtime int64) fileMetadata {
	mode := fs.FileMode(raw)
	posixMode := uint32(mode.Perm())
	switch {
	case mode.IsRegular():
		posixMode |= 0o100000
	case mode.IsDir():
		posixMode |= 0o040000
	case mode&fs.ModeSymlink != 0:
		posixMode |= 0o120000
	}
	return fileMetadata{Path: name, Mode: posixMode, UID: uid, GID: gid, Size: max(size, 0), ModTime: time.Unix(0, mtime).Unix()}
}

func fileValue(value any, err error) (any, Failure) {
	var rejected Failure
	var changed *filesystem.ErrChangedSinceRead
	var unknown *filesystem.ErrUnknownWriteOutcome
	switch {
	case err == nil:
		return value, ""
	case errors.As(err, &rejected):
		return nil, rejected
	case errors.As(err, &unknown):
		return nil, FailureFailed
	case errors.As(err, &changed):
		return nil, FailureVersionConflict
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return nil, FailureCancelled
	case errors.Is(err, fs.ErrNotExist):
		return nil, "not_found"
	case errors.Is(err, fs.ErrPermission):
		return nil, "permission_denied"
	case errors.Is(err, fs.ErrExist):
		return nil, "already_exists"
	}
	if _, ok := errors.AsType[*filesystem.ErrUnavailable](err); ok {
		return nil, FailureHelperUnavailable
	}
	if _, ok := errors.AsType[*filesystem.ErrByteLimit](err); ok {
		return nil, "limit_exceeded"
	}
	if _, ok := errors.AsType[*filesystem.ErrTooLarge](err); ok {
		return nil, "limit_exceeded"
	}
	if _, ok := errors.AsType[*filesystem.ErrTooLargeSize](err); ok {
		return nil, "limit_exceeded"
	}
	return nil, FailureFailed
}
