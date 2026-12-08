package update

// THE DOWNLOAD HAS NO TOTAL BOUND (nocx-vh2hr.1.15).
//
// `&http.Client{Timeout: 30 * time.Second}` bounds the WHOLE request, body
// included, so a 150 MB AppImage on an ordinary connection was cut off at thirty
// seconds — a nightly that could not update itself on the machine it was built
// for. What a download needs instead is a bound on each PHASE that can hang
// (connect, TLS, the server's first byte) and a STALL timer on the body, which
// says "no bytes for N seconds" rather than "too slow overall".
//
// The manifest fetch keeps its own small client: it is a few kilobytes, and a
// total bound there is the right rule.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// Phase timeouts. Each is a bound on a silence, never on the whole transfer.
const (
	downloadDialTimeout    = 30 * time.Second
	downloadTLSTimeout     = 15 * time.Second
	downloadHeaderTimeout  = 30 * time.Second
	downloadStallTimeout   = 60 * time.Second
	downloadStallGraceTick = 5 * time.Second
)

// ErrDownloadStalled is the named refusal of a body that stopped arriving.
// It is its own error so a caller (and a test) can tell a stall from a broken
// connection, and so the surface can name the step.
var ErrDownloadStalled = errors.New("download stalled: the server stopped sending bytes")

// DownloadClient is the client the artefact download uses: phase timeouts and
// no total one.
func DownloadClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   downloadDialTimeout,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   downloadTLSTimeout,
			ResponseHeaderTimeout: downloadHeaderTimeout,
			ExpectContinueTimeout: time.Second,
			// A resumed range and a fresh body are the same connection pool;
			// nothing here bounds the body itself.
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     90 * time.Second,
		},
	}
}

// stallReader fails a read that waits longer than the stall window for bytes.
//
// One goroutine per read, because net/http's body read has no deadline of its
// own; the read it may block in is abandoned when the timer fires, and the
// caller closes the body, which is what frees it. The timer is reset by BYTES,
// not by time: a slow server that keeps sending is never a stall.
type stallReader struct {
	body  io.Reader
	stall time.Duration
}

func (s *stallReader) Read(p []byte) (int, error) {
	type result struct {
		n   int
		err error
	}
	ch := make(chan result, 1)
	go func() {
		n, err := s.body.Read(p)
		ch <- result{n, err}
	}()
	timer := time.NewTimer(s.stall)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.n, r.err
	case <-timer.C:
		return 0, fmt.Errorf("%w: no bytes for %s", ErrDownloadStalled, s.stall)
	}
}

// DownloadFile fetches url into destPath, verifies the declared sha256 and
// size against the bytes on disk, and resumes a transfer that stops arriving.
//
// IT IS THE ONE RESUMING DOWNLOADER (AD-8). The updater and the panel's
// component install both call it: a second implementation would answer "what
// counts as a stall" and "what may be stitched together" twice, and the two
// answers would agree until the day they did not.
//
// A resume re-asks with a Range request and returns the server's own `ETag`
// with `If-Range`, so a file that changed under us is fetched whole rather
// than stitched into a corrupt one. The declared SHA-256 is the only
// acceptance: a resume that produced one wrong byte fails here.
//
// progress may be nil; when it is not, it is called with the running total and
// the declared size, starting at zero.
func DownloadFile(ctx context.Context, client *http.Client, url, sha256Hex string, size int64, destPath string, stall time.Duration, progress func(done, total int64)) error {
	if client == nil {
		return errors.New("download: no client")
	}
	if stall <= 0 {
		stall = downloadStallTimeout
	}
	if progress != nil {
		progress(0, size)
	}
	var lastErr error
	for attempt := 0; attempt < downloadAttempts; attempt++ {
		written, etag, err := downloadAttempt(ctx, client, url, size, destPath, stall, progress)
		if err == nil {
			if written != size {
				return fmt.Errorf("download size mismatch: declared %d bytes, got %d", size, written)
			}
			got, hashErr := hashFile(destPath)
			if hashErr != nil {
				return hashErr
			}
			if got != sha256Hex {
				return fmt.Errorf("download sha256 mismatch: declared %s, got %s", sha256Hex, got)
			}
			return nil
		}
		lastErr = err
		// A stall and a dropped body are the same thing to a resume: bytes on
		// disk, more to come. Anything else (a status, a write fault) is the
		// answer.
		if !errors.Is(err, ErrDownloadStalled) && !errors.Is(err, io.ErrUnexpectedEOF) && !isTruncated(err) {
			return err
		}
		if written == 0 || etag == "" {
			// Nothing to resume from, or nothing to validate a resume against:
			// the next attempt starts the body again.
			continue
		}
	}
	if lastErr == nil {
		lastErr = errors.New("download: no attempt was made")
	}
	return fmt.Errorf("download %s: %w", url, lastErr)
}

// downloadAttempt performs one GET (or one ranged continuation) and reports how
// many bytes sit on disk and the entity tag that describes them.
func downloadAttempt(ctx context.Context, client *http.Client, url string, size int64, destPath string, stall time.Duration, progress func(done, total int64)) (int64, string, error) {
	have, err := fileSize(destPath)
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "", fmt.Errorf("download request: %w", err)
	}
	etag := readETag(destPath)
	if have > 0 && etag != "" {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		req.Header.Set("If-Range", etag)
	}
	resp, err := client.Do(req)
	if err != nil {
		return have, etag, fmt.Errorf("download %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()

	resumed := resp.StatusCode == http.StatusPartialContent && have > 0
	if resp.StatusCode != http.StatusOK && !resumed {
		return have, "", fmt.Errorf("download %s: unexpected status %d", url, resp.StatusCode)
	}
	offset := int64(0)
	if resumed {
		offset = have
	}
	var flag int
	if resumed {
		flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	} else {
		flag = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(destPath, flag, 0o600) //nolint:gosec // destPath is inside the caller's staging directory
	if err != nil {
		return offset, "", fmt.Errorf("create download file %s: %w", destPath, err)
	}
	ok := false
	defer func() {
		_ = f.Close()
		if !ok && resumed {
			// Keep what arrived: the next attempt continues from it.
			return
		}
	}()

	limit := size - offset + 1<<20
	if limit < 0 {
		limit = size + 1<<20
	}
	body := &stallReader{body: io.LimitReader(resp.Body, limit), stall: stall}
	src := &progressReader{r: body, done: offset, total: size, report: progress}
	written, copyErr := io.Copy(f, src)
	ok = true
	if entity := resp.Header.Get("ETag"); entity != "" {
		writeETag(destPath, entity)
	}
	if copyErr != nil {
		return offset + written, etag, fmt.Errorf("download write: %w", copyErr)
	}
	return offset + written, etag, nil
}
