// Package downloadsave writes one download to a path a person chose in the
// platform's own save dialog (nocx-9le.8.4, ALX-2710).
//
// # Why the window saves it and the coordinator does not
//
// The bytes of a download are served by the coordinator's
// `GET /download/{ticket}` (ADR-0037), and the renderer is handed that URL. In
// a browser the URL is the whole of the save: the browser streams it to disk
// and never holds the file in the page. The desktop window has no such
// behaviour — a click on an `<a download>` in WKWebView saves nothing the
// person can find — and the renderer must not fetch the body itself, because
// `fetch(...).blob()` puts a 4 GB file in the webview's heap.
//
// So the process that owns the platform does the platform's job: the window
// asks for a destination with the native save dialog (the same dialog seam
// the file pickers already use, so no second vocabulary for "a person chose a
// path") and streams the response body there. The renderer never names a
// destination and never touches the bytes; it learns only the path to show.
//
// # What it refuses, and why each refusal is here rather than in the caller
//
// The URL is a renderer-supplied string, so only http(s) with a host is
// fetched — `file:` would turn a download into a read of a local file nobody
// chose. The suggested name is reduced to a base name: a path is not a name,
// and "." or ".." names a directory. The destination is never written
// in place: the body goes to a hidden temporary beside it and is renamed over
// the name only when every byte arrived, so a refused transfer, a stopped
// body or a failed sync leaves nothing that looks like a finished file. A
// symlink at the chosen name is refused, because rename would replace the
// link's target — a write to a path nobody chose.
//
// The ticket is a credential (ADR-0037) and appears in no message this package
// returns: the HTTP client's own error carries the request URL verbatim, so
// the error is folded down to its operation and cause before it leaves here.
package downloadsave

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Save streams the response body at rawURL into target.
//
// It returns only when the file is whole: every byte copied, synced to disk
// and renamed into place. Nothing is written under target on any failure.
func Save(ctx context.Context, client *http.Client, rawURL, target string) error {
	u, err := parseFetchURL(rawURL)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return errors.New("download: the save request could not be built")
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", withoutURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		// The status, never the body: a refusal's body is the transport's
		// words about a ticket, and the person needs neither.
		return fmt.Errorf("download: the backend answered %s", resp.Status)
	}

	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".nocx-download-*")
	if err != nil {
		return fmt.Errorf("download: no temporary file beside %s: %w", target, err)
	}
	tmpName := tmp.Name()
	// Removed on every path, before the rename: a copy that failed leaves
	// the bytes it did get in this temporary and nowhere else.
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := io.Copy(tmp, resp.Body); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("download: %w", withoutURL(err))
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("download: the file could not be synced: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("download: the file could not be closed: %w", err)
	}

	if fi, err := os.Lstat(target); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("download: refusing to replace the symlink at %s", target)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("download: could not inspect %s: %w", target, err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("download: could not put the file at %s: %w", target, err)
	}
	// The rename is what makes the file visible; the directory entry is
	// what is left to persist. Without it a crash right after the save can
	// lose a file the person was told they have.
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("download: could not sync %s: %w", dir, err)
	}
	return nil
}

// FileName reduces the backend's name to the base name the save dialog opens
// with. It refuses a name that names no file at all rather than opening the
// dialog with "." or an empty field.
func FileName(name string) (string, error) {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "", errors.New("download: the backend named no file to save")
	}
	return base, nil
}

// parseFetchURL is the one gate on what may be fetched: the backend's own
// HTTP surface, and nothing else.
func parseFetchURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		// The value is deliberately not quoted: this URL carries a ticket.
		return nil, errors.New("download: the save URL is not an http(s) URL")
	}
	return u, nil
}

// withoutURL folds a request error down to its operation and cause, dropping
// the URL the client attached. The ticket travels in that URL and must not
// reach a message a person reads or a log that keeps it.
func withoutURL(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return fmt.Errorf("%s: %w", uerr.Op, uerr.Err)
	}
	return err
}

// syncDir persists the directory entry the rename created.
func syncDir(dir string) error {
	f, err := os.Open(dir) //nolint:gosec // the directory the person chose in the save dialog
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}
