// The window owns local download destinations and file-manager effects (AD-3).
// The coordinator still authorizes transfers and serves their bytes (ADR-0037).
//
// THE TWO DOWNLOAD BINDINGS ANSWER IN OUTCOMES, NOT IN ERRORS. A save that
// failed — the name is taken, the body stopped, the person cancelled — is not
// a broken call: it is the answer, and the renderer has to draw it. Handing it
// back as a Go error would make the renderer read a sentence to learn which
// case it is, and a sentence is not a contract. So each binding returns the
// closed set of outcomes below, with catalogue CODES and never prose: the
// wording lives in the renderer's catalogue, which is the only place that can
// speak both languages.
package main

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/shady2k/nocx/internal/desktopdialog"
	"github.com/shady2k/nocx/internal/downloadsave"
	"github.com/shady2k/nocx/internal/reveal"
)

// A save's outcome, as the window knows it. The outcome is the whole point of
// the binding: the coordinator can only say whether it sent the bytes
// (files.downloadDone), and after this call the file either is on the disk at
// Path or is not there at all.
const (
	downloadOutcomeSaved     = "saved"
	downloadOutcomeCancelled = "cancelled"
	downloadOutcomeFailed    = "failed"
)

// DownloadDestination is the window's answer to "where does this one go": the
// id of a prepared destination, which is emptied by its first use, or the
// catalogue code naming why there is none. Both empty is a dismissed dialog —
// a decision, not a failure.
type DownloadDestination struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// DownloadSaved is the window's answer to "did it land". Path is the absolute
// file the person chose; Reason is a catalogue code when the outcome is
// failed; Warning is a catalogue code for a save that happened but whose
// durability could not be confirmed — still a success, and deliberately not
// reported as a failure the person should retry.
type DownloadSaved struct {
	Outcome string `json:"outcome"`
	Path    string `json:"path"`
	Reason  string `json:"reason"`
	Warning string `json:"warning"`
}

// HostChooseDownloadDestination asks the person where one download goes and
// prepares the place BEFORE any ticket is minted: a ticket lives sixty
// seconds, and a dialog a person is thinking about must not spend it. A
// dismissed dialog mints nothing at all.
func (w *WailsApp) HostChooseDownloadDestination(name string) DownloadDestination {
	app := application.Get()
	if app == nil {
		return DownloadDestination{Reason: downloadsave.CodeDestination}
	}
	suggested, err := downloadsave.FileName(name)
	if err != nil {
		return DownloadDestination{Reason: downloadsave.CodeDestination}
	}
	w.saveDialogMu.Lock()
	defer w.saveDialogMu.Unlock()
	backend := w.downloadBackend()
	dialog := app.Dialog.SaveFile().SetFilename(suggested)
	if dir := downloadsDir(); dir != "" {
		dialog = dialog.SetDirectory(dir)
	}
	if w.window != nil {
		dialog = dialog.AttachToWindow(w.window)
	}
	target, err := desktopdialog.PromptSaveFile(dialog.PromptForSingleSelection)
	if err != nil {
		return DownloadDestination{Reason: downloadsave.CodeDestination}
	}
	if target == "" {
		// The dialog was closed. That is a decision, not a failure: no
		// ticket is minted and nothing is said, which is the whole reason
		// the destination is chosen before the mint.
		return DownloadDestination{}
	}
	if w.downloadBackend() != backend {
		return DownloadDestination{Reason: downloadsave.CodeCoordinator}
	}
	id, err := w.downloads.Prepare(target, backend)
	if err != nil {
		return DownloadDestination{Reason: downloadsave.ReasonOf(err)}
	}
	return DownloadDestination{ID: id}
}

// HostSaveDownload streams one authorized ticket into the prepared
// destination and answers what became of it. It never returns an error for a
// save's own outcome; see this file's header.
func (w *WailsApp) HostSaveDownload(destinationID, transferID, ticket string) DownloadSaved {
	saved, err := w.downloads.Save(w.downloadBackend(), destinationID, transferID, ticket)
	if err != nil {
		if errors.Is(err, downloadsave.ErrCancelled) {
			return DownloadSaved{Outcome: downloadOutcomeCancelled}
		}
		return DownloadSaved{Outcome: downloadOutcomeFailed, Reason: downloadsave.ReasonOf(err)}
	}
	return DownloadSaved{
		Outcome: downloadOutcomeSaved,
		Path:    saved.Path,
		Warning: saved.Warning,
	}
}

// HostCancelDownloadSave stops this transfer's local stream and install. The
// server's transfer is the renderer's own to cancel (files.downloadCancel);
// this is only the half the coordinator cannot reach.
func (w *WailsApp) HostCancelDownloadSave(transferID string) {
	w.downloads.Cancel(transferID)
}

// HostDropDownloadDestination revokes a destination nobody will use — the mint
// was refused, or the dialog's place turned out to be unusable. A destination
// is one-use either way, so this is a cleanup rather than a security boundary.
func (w *WailsApp) HostDropDownloadDestination(destinationID string) {
	w.downloads.Drop(destinationID)
}

func (w *WailsApp) downloadBackend() downloadsave.Backend {
	w.launchMu.Lock()
	defer w.launchMu.Unlock()
	return downloadsave.Backend{Address: w.backendHello.WSAddress}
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
