package main

import (
	"context"
	"errors"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/shady2k/nocx/internal/filedrop"
	"github.com/shady2k/nocx/internal/log"
)

const nativeDropRefusedEvent = "nocx:native-drop-refused"

// nativeDropWindow is supplied by the reviewed patch on GTK3 and AppKit.
// A stock or unsupported Wails build never enables its legacy file bridge.
type nativeDropWindow interface {
	SetNativeFileDrop(func(paths []string, target string, refused bool))
}

func nativeFileDropSupported() bool {
	var window any = (*application.WebviewWindow)(nil)
	_, ok := window.(nativeDropWindow)
	return ok
}

func (w *WailsApp) installNativeFileDrop(window *application.WebviewWindow) {
	native, ok := any(window).(nativeDropWindow)
	if !ok {
		return
	}
	report := func(partial bool) { window.EmitEvent(nativeDropRefusedEvent, partial) }
	native.SetNativeFileDrop(func(paths []string, target string, refused bool) {
		if refused {
			report(false)
			return
		}
		surface, sessionID, ok := strings.Cut(target, ":")
		if !ok || sessionID == "" {
			report(false)
			return
		}
		switch surface {
		case "terminal", "files", "api-import":
			w.droppedFiles(paths, map[string]string{
				filedrop.SessionAttr: sessionID,
				filedrop.TargetAttr:  surface,
			}, report)
		default:
			report(false)
		}
	})
}

// The drop travels over the same peer-credentialed discovery socket used
// at launch. Only the native window sends source paths.
func (w *WailsApp) droppedFiles(paths []string, attrs map[string]string, report func(partial bool)) {
	send := w.drop
	if send == nil {
		send = dropFunc(w.dropFilePaths)
	}
	ctx := log.WithLogger(context.Background(), log.NewSlogAdapter(w.logger))
	go func() {
		if err := send.Drop(ctx, paths, attrs); err != nil {
			log.From(ctx).Warn("dropped files were not offered for upload", "count", len(paths))
			report(errors.Is(err, filedrop.ErrPartial))
		}
	}()
}
