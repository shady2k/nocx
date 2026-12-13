package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"time"

	"github.com/shady2k/nocx/internal/filesystem"
	"github.com/shady2k/nocx/internal/filesystem/helperfs"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/transfer"
)

func (b panelBridge) Downloader() transfer.Source {
	return helperfs.NewBoundFiles(b.client).Downloader()
}

func (b panelBridge) UploadFile(ctx context.Context, id uint32, path string, size int64, digest string, body io.Reader) error {
	if b.writeBindingEnded() {
		return serverpanel.FailureDisconnected
	}
	if b.effects == nil {
		return serverpanel.FailureDenied
	}
	callCtx, cancel := leaseContext(ctx, b.lifetime)
	defer cancel()
	files := helperfs.NewBoundFiles(b.client)
	expect, err := panelUploadExpect(callCtx, files, path)
	if err != nil {
		return err
	}
	request := serverpanel.FileWriteRequest{RequestID: id, Path: path, Expect: expect, ContentSHA256: digest}
	_, err = b.effects.WriteFile(callCtx, b.target, request, func(effectCtx context.Context) (serverpanel.FileWriteResult, error) {
		if b.writeBindingEnded() {
			return serverpanel.FileWriteResult{}, serverpanel.FailureDisconnected
		}
		ioCtx, stop := context.WithTimeout(effectCtx, 10*time.Minute)
		defer stop()
		version, commitErr := files.CommitReader(ioCtx, path, body, size, expect)
		return serverpanel.FileWriteResult{Version: version}, commitErr
	})
	if err != nil && b.writeBindingEnded() {
		return serverpanel.FailureDisconnected
	}
	return err
}

func panelUploadExpect(ctx context.Context, files *helperfs.BoundFiles, path string) (filesystem.Expect, error) {
	meta, err := files.Metadata(ctx, path)
	if errors.Is(err, fs.ErrNotExist) {
		return filesystem.Expect{Absent: true}, nil
	}
	if err != nil {
		return filesystem.Expect{}, err
	}
	if meta.Kind != filesystem.KindRegular || meta.Identity == "" {
		return filesystem.Expect{}, serverpanel.FailureUnsupported
	}
	const versionLimit = 1 << 30
	if meta.Size > versionLimit {
		return filesystem.Expect{}, serverpanel.FailureLimitExceeded
	}
	source := files.Downloader()
	opened, err := source.Open(path)
	if err != nil {
		return filesystem.Expect{}, err
	}
	defer func() { _ = opened.Close() }()
	if opened.Size != meta.Size {
		return filesystem.Expect{}, serverpanel.FailureVersionConflict
	}
	digest := sha256.New()
	if _, readErr := source.Get(ctx, opened, digest, nil); readErr != nil {
		return filesystem.Expect{}, readErr
	}
	after, err := files.Metadata(ctx, path)
	if err != nil || after.Identity != meta.Identity || after.Size != meta.Size || after.MtimeNs != meta.MtimeNs {
		return filesystem.Expect{}, serverpanel.FailureVersionConflict
	}
	return filesystem.Expect{Version: &filesystem.Version{
		Size: meta.Size, MtimeNs: meta.MtimeNs, SHA256: hex.EncodeToString(digest.Sum(nil)),
	}}, nil
}
