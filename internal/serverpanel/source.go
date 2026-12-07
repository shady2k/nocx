// Package serverpanel is the server panel's launcher: it will start the real
// davish process for one frame and serve that frame from it.
//
// THE DOCUMENT IN THE FRAME BELONGS TO DAVISH (ADR-5pfm5ste). nocx does not
// draw the panel's applet and does not own its RPC: davish writes one bootstrap
// URL to its private stdout, the frame loads that URL, and the page talks to
// davish over a Unix socket with a one-shot token. An applet of our own beside
// that would be two surfaces owning one input — which is exactly what the
// milestone excludes in one sentence, "we do not rewrite davish's applets".
//
// # What this package answers until the launcher lands
//
// The launcher, its socket and its bridge are the next commit of the same
// slice. Until they exist, `Bootstrap` answers with the reason a person can act
// on — davish is not installed — rather than a URL that opens on nothing: an
// empty frame reads as "there are no services", which is a different and wrong
// answer.
//
// # What the launcher will be, and why the shape is fixed
//
// One child process per frame, in a directory of mode 0700, with a Unix socket
// at mode 0600 and a 32-byte one-shot token. The child's stdout carries ONE
// line — the bootstrap URL — and nothing else, because a deploy of somebody
// else's host is not a place to parse logs. Closing the frame closes the
// socket; the child notices and exits.
//
// The bridge behind that socket executes two FIXED `systemctl list-units`
// commands through the far helper that already holds the session's connection
// (ADR-727g63tr). A command line, a credential, a host selector or a sudo
// request never crosses that socket: what davish sends is a request for a
// listing, and what it gets back is the process's exit status and its output.
package serverpanel

// The reasons the panel gives instead of an empty frame. The spike's rule is
// the product rule: a panel that cannot show anything says WHICH thing is
// missing, because an empty tab reads as "there are no services", which is a
// different and wrong answer.
const (
	// ReasonDavishNotInstalled: this machine has no runnable davish, so there is
	// no document to frame and no bridge to answer it.
	ReasonDavishNotInstalled = "davish not installed"
	// ReasonHelperRequired: no helper is reachable on the session's connection,
	// so the bridge has no way to read the host it is asked about.
	ReasonHelperRequired = "helper required"
	// ReasonToolMissing: the helper answered and the host's service manager was
	// not found there.
	ReasonToolMissing = "tool missing"
)

// Sandbox is the attribute the frame element carries. The measurement behind
// it does not move with the document's owner: without `allow-same-origin` the
// framed page's own storage and fetches are refused, and on WKWebView its
// script never runs at all; with no sandbox at all the dev-server shape lets
// the frame navigate the top window away. davish serves the page and the policy
// with it (ADR-5pfm5ste); these tokens are what the renderer must put on the
// frame, and the launcher sends them so no surface has to spell them twice.
const Sandbox = "allow-scripts allow-same-origin allow-forms"

// Source is the panel's launcher. It is deliberately empty until the child,
// the socket and the bridge land: a field nobody reads is a promise the code
// does not keep.
type Source struct{}

// New builds the launcher. It takes nothing yet because nothing is launched
// yet; the arguments it will need (the davish binary, the session the frame
// stands for) arrive with the process it starts.
func New() (*Source, error) {
	return &Source{}, nil
}

// Bootstrap answers what the frame should load for one pane.
//
// A LAUNCHER, NOT A PAGE. When the child exists this returns the URL davish
// wrote to its stdout and the sandbox tokens the frame element must carry. Until
// then it returns the reason, and never both: an empty document is the failure
// mode this method exists to prevent.
func (s *Source) Bootstrap(paneID string) (url string, reason string, err error) {
	if paneID == "" {
		// A panel with no pane is a panel with no host to ask.
		return "", ReasonHelperRequired, nil
	}
	return "", ReasonDavishNotInstalled, nil
}

// Close stops the launcher. It is a no-op today and will end the child, close
// the socket and remove the directory when there is one.
func (s *Source) Close() error { return nil }
