package serverpanel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"os"
	"path"
	"sync"
	"time"
)

const (
	panelUploadLimit = 1 << 30
	panelUploadIdle  = 45 * time.Second
)

type UploadBridge interface {
	UploadFile(ctx context.Context, id uint32, path string, size int64, digest string, body io.Reader) error
}

type uploadReply struct {
	Op       string  `json:"op"`
	ID       uint32  `json:"id"`
	Accepted *int64  `json:"accepted,omitempty"`
	Error    Failure `json:"error,omitempty"`
}

type uploads struct {
	sync.Mutex
	active *panelUpload
}

type panelUpload struct {
	id       uint32
	path     string
	size     int64
	accepted int64
	file     *os.File
	digest   hash.Hash
	cancel   context.CancelFunc
	ctx      context.Context
	idle     *time.Timer
	ending   bool
}

func (u *uploads) open(ctx context.Context, id uint32, name string, size int64) Failure {
	u.Lock()
	defer u.Unlock()
	if ctx.Err() != nil {
		return FailureCancelled
	}
	if u.active != nil {
		return FailureLimitExceeded
	}
	file, err := os.CreateTemp("", "nocx-panel-upload-*")
	if err != nil {
		return FailureFailed
	}
	// The descriptor is private and needs no pathname recovery.
	if err := os.Remove(file.Name()); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return FailureFailed
	}
	lifetime, cancel := context.WithCancel(ctx)
	pending := &panelUpload{
		id: id, path: name, size: size, file: file,
		digest: sha256.New(), ctx: lifetime, cancel: cancel,
	}
	pending.idle = time.AfterFunc(panelUploadIdle, func() { u.stop(id) })
	u.active = pending
	return ""
}

func (u *uploads) stop(id uint32) {
	u.Lock()
	defer u.Unlock()
	if item := u.active; item != nil && (id == 0 || item.id == id) {
		item.cancel()
		if !item.ending {
			u.release(item)
		}
	}
}

func (u *uploads) release(item *panelUpload) {
	item.idle.Stop()
	item.cancel()
	_ = item.file.Close()
	u.active = nil
}

func (u *uploads) write(id uint32, data []byte) (int64, Failure) {
	u.Lock()
	defer u.Unlock()
	item := u.active
	if item == nil || item.id != id || item.ending || item.ctx.Err() != nil {
		return 0, FailureCancelled
	}
	if len(data) == 0 || len(data) > streamChunkMax || item.accepted+int64(len(data)) > item.size {
		u.release(item)
		return 0, FailureLimitExceeded
	}
	n, err := item.file.Write(data)
	if err != nil || n != len(data) {
		u.release(item)
		return 0, FailureFailed
	}
	_, _ = item.digest.Write(data)
	item.accepted += int64(n)
	item.idle.Reset(panelUploadIdle)
	return item.accepted, ""
}

func (u *uploads) finish(ctx context.Context, writer UploadBridge, requestID, id uint32) (int64, Failure) {
	u.Lock()
	item := u.active
	if item == nil || item.id != id || item.ending || item.ctx.Err() != nil {
		u.Unlock()
		return 0, FailureCancelled
	}
	if item.accepted != item.size {
		u.release(item)
		u.Unlock()
		return 0, FailureFailed
	}
	item.ending = true
	item.idle.Stop()
	u.Unlock()
	defer func() {
		u.Lock()
		defer u.Unlock()
		u.release(item)
	}()
	stop := context.AfterFunc(ctx, item.cancel)
	defer stop()

	if _, err := item.file.Seek(0, io.SeekStart); err != nil {
		return 0, FailureFailed
	}
	digest := hex.EncodeToString(item.digest.Sum(nil))
	_, failure := fileValue(nil, writer.UploadFile(item.ctx, requestID, item.path, item.size, digest, item.file))
	return item.size, failure
}

func uploadResult(op string, id uint32, accepted int64, failure Failure) uploadReply {
	reply := uploadReply{Op: op, ID: id, Error: failure}
	if failure == "" {
		reply.Accepted = &accepted
	}
	return reply
}

func (f *frame) openUpload(ctx context.Context, req streamOpen) any {
	var args struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	failure := FailureUnsupported
	if _, ok := f.bridge.(UploadBridge); ok && f.module == "files" &&
		decodeFrame(req.Args, &args, "path", "size") && validPanelPath(args.Path) &&
		args.Path != "/" && path.Clean(args.Path) == args.Path {
		if args.Size < 0 || args.Size > panelUploadLimit {
			failure = FailureLimitExceeded
		} else {
			failure = f.uploads.open(f.ctx, req.ID, args.Path, args.Size)
			if failure == "" && ctx.Err() != nil {
				f.uploads.stop(req.ID)
				failure = FailureCancelled
			}
		}
	}
	return uploadResult(req.Op, req.ID, 0, failure)
}

func (f *frame) uploadRequest(ctx context.Context, req fileCall) any {
	var args struct {
		Stream uint32 `json:"stream"`
		Data   []byte `json:"data"`
	}
	var accepted int64
	failure := FailureUnsupported
	if writer, ok := f.bridge.(UploadBridge); ok && f.module == "files" {
		switch {
		case req.Op == "stream.write" && decodeFrame(req.Args, &args, "stream", "data"):
			accepted, failure = f.uploads.write(args.Stream, args.Data)
		case req.Op == "stream.finish" && decodeFrame(req.Args, &args, "stream") && args.Data == nil:
			accepted, failure = f.uploads.finish(ctx, writer, req.ID, args.Stream)
		}
	}
	return uploadResult(req.Op, req.ID, accepted, failure)
}
