// The two native effects a saved download needs from this window
// (nocx-9le.8.4, ALX-2710): the platform's save dialog, and the file manager
// showing where the file went.
//
// THEY ARE BINDINGS AND NOT COORDINATOR METHODS, and the line is AD-3's. The
// coordinator answers where the bytes come from and whether a transfer may
// start; it has no dialog and no file manager, and the save is a fact about
// the machine the window is running on. The same split as the window geometry
// relay (ADR-0098): the shell performs an effect only a shell has, and every
// decision about it was made before the call. What is decided HERE is only
// what the platform itself enforces — which URL may be fetched, which name
// the dialog opens with, and that a partial file never lands under the
// person's name (all of it in internal/downloadsave, where it is tested).
//
// The renderer learns one thing from the save: the path, so it can say where
// the file went and offer to show it. It never handed in a path, and it never
// touches the bytes.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/shady2k/nocx/internal/downloadsave"
	"github.com/shady2k/nocx/internal/reveal"
)

// HostSaveDownload saves one download to a destination the person picks, and
// returns that absolute path — or "" when they cancel the dialog.
//
// The URL is the one `files.download` answered with, resolved against the
// coordinator's own HTTP origin; the name is the base name the backend
// measured on the file handle it opened. Both arrive from the renderer, so
// neither is trusted: the scheme and the name are refused or reduced by
// internal/downloadsave before anything is fetched or written.
//
// The bytes do not pass through the webview: the body is streamed from the
// coordinator's HTTP route straight to disk, which is the whole reason this
// is not the browser's anchor click. The transfer's progress still reaches
// the person the way it always did — files.downloadProgress over the control
// plane — because it is the same transfer, fetched by a different client.
func (w *WailsApp) HostSaveDownload(rawURL, name string) (string, error) {
	app := application.Get()
	if app == nil {
		return "", errors.New("no Wails application in this process")
	}
	suggested, err := downloadsave.FileName(name)
	if err != nil {
		return "", err
	}
	dialog := app.Dialog.SaveFile().SetFilename(suggested)
	// The folder a person expects a download in, when it exists. A machine
	// with no ~/Downloads keeps the panel's own default rather than being
	// sent somewhere invented.
	if dir := downloadsDir(); dir != "" {
		dialog = dialog.SetDirectory(dir)
	}
	if w.window != nil {
		dialog = dialog.AttachToWindow(w.window)
	}
	// The dialog is held under the window's capacity-one gate; the stream is
	// not, because a transfer's length is the file's, not a person's
	// hesitation.
	target, err := func() (string, error) {
		w.saveDialogMu.Lock()
		defer w.saveDialogMu.Unlock()
		return dialog.PromptForSingleSelection()
	}()
	if err != nil {
		// The platform's own words. A dismissed dialog is not this error:
		// it answers with an empty path below.
		return "", err
	}
	if target == "" {
		return "", nil
	}
	if err := downloadsave.Save(context.Background(), http.DefaultClient, rawURL, target); err != nil {
		return "", err
	}
	return target, nil
}

// HostRevealPath shows a saved file in the platform's file manager — Finder's
// "Show in Finder", xdg-open's containing directory. It reuses the revealer
// files.reveal already uses, so the desktop window and the backend answer one
// question with one behaviour per platform rather than two.
//
// Revealing is not opening: nothing is executed, and the path is the one this
// window just saved. A renderer that named another path could ask the file
// manager to highlight a file the person can already see in it.
func (w *WailsApp) HostRevealPath(path string) error {
	if path == "" {
		return errors.New("no path to show")
	}
	revealer, err := reveal.New()
	if err != nil {
		return err
	}
	return revealer.Reveal(path)
}

// downloadsDir is the folder the save dialog opens in: the platform's
// conventional download folder when this machine has one, "" otherwise.
func downloadsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	dir := filepath.Join(home, "Downloads")
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir
	}
	return ""
}
