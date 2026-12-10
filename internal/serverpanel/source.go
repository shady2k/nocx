// Package serverpanel launches the real davish panel for one frame and answers
// the one question that panel asks over its own socket.
//
// THE DOCUMENT IN THE FRAME BELONGS TO DAVISH (ADR-5pfm5ste). nocx does not draw
// the panel's applet and does not own its RPC: davish writes one bootstrap URL
// to its private stdout, the frame loads that URL, and the page talks to davish
// over a Unix socket with a one-shot token. An applet of our own beside that
// would be two surfaces owning one input — which is what the milestone excludes
// in one sentence, "we do not rewrite davish's applets".
//
// The launcher is in launcher.go, the socket protocol in bridge.go. This file is
// the small surface the transport sees, and the reasons a person reads when
// there is no panel to frame.

package serverpanel

import "context"

// The reasons the panel gives instead of an empty frame. The spike's rule is
// the product rule: a panel that cannot show anything says WHICH thing is
// missing, because an empty tab reads as "there are no services", which is a
// different and wrong answer.
const (
	// ReasonDavishNotInstalled: this machine has no runnable davish, so there is
	// no document to frame and no bridge to answer it.
	ReasonDavishNotInstalled = "davish not installed"
	// ReasonDavishIncompatible: the child offered a different panel protocol.
	ReasonDavishIncompatible = "davish incompatible"
	// ReasonHelperRequired: no helper is reachable on the session's connection,
	// so the bridge has no way to read the host it is asked about.
	ReasonHelperRequired = "helper required"
	// ReasonToolMissing: the host has no service manager for the module to
	// read. It belongs to the applet for a host the applet can reach, and to
	// THIS package for the local machine, whose PATH is this process's own —
	// see ADR-6qyx64et and HostTools. Either way it is the contract's own
	// reason, drawn as a card that names the module and the host.
	ReasonToolMissing = "tool missing"
	// ReasonComponentRefused: this machine HAS the component and its copy no
	// longer passes the checks it passed when it was activated. That is a
	// different sentence from "not installed", because the answer is a download
	// that replaces a copy which is already there.
	ReasonComponentRefused = "davish failed verification"
	// ReasonComponentOutdated: this machine HAS a verified copy, and it is OLDER
	// than the component behaviour this build needs (MinimumComponent). The
	// protocol alone cannot answer this: a component bugfix keeps the bridge
	// protocol it speaks, so a cache that only checked `componentProtocol ==
	// davish-panel-v3` kept launching the broken copy for ever — the defect
	// ALX-3419 was still showing after the fixed component had been published
	// (ALX-3470). The answer is the same signed download the panel already
	// offers, which replaces the copy in the cache and rewrites `current`.
	ReasonComponentOutdated = "davish outdated"
)

// Sandbox is the attribute the frame element carries. The measurement behind it
// does not move with the document's owner: without `allow-same-origin` the
// framed page's own storage and fetches are refused, and on WKWebView its script
// never runs at all; with no sandbox at all the dev-server shape lets the frame
// navigate the top window away. davish serves the page and the policy with it
// (ADR-5pfm5ste); these tokens are what the renderer must put on the frame, and
// the launcher sends them so no surface has to spell them twice.
const Sandbox = sandboxAttr

// Source is the launcher as the transport sees it: one method that answers what
// to frame for a pane, and a Close that ends every child the launcher started.
type Source struct {
	launcher *Launcher
}

// New builds the launcher from its configuration. An empty Binary is a valid
// configuration: this machine has no davish, and Bootstrap says so rather than
// framing nothing. A missing Bridge is a wiring defect the launcher refuses,
// because a child with no bridge is a panel that can never answer.
func New(cfg Config) (*Source, error) {
	launcher, err := NewLauncher(cfg)
	if err != nil {
		return nil, err
	}
	return &Source{launcher: launcher}, nil
}

// Bootstrap answers what the frame should load for one pane.
//
// A LAUNCHER, NOT A PAGE. It returns the URL the child wrote to its stdout and
// the sandbox tokens the frame element must carry — never both a URL and a
// reason, and never neither: an empty document is the failure mode this method
// exists to prevent.
func (s *Source) Bootstrap(ctx context.Context, req Request) (url string, reason string, err error) {
	if s.launcher == nil {
		return "", ReasonDavishNotInstalled, nil
	}
	return s.launcher.Bootstrap(ctx, req)
}

// Install fetches, verifies and activates the component a panel with nothing
// to launch offers to download. It is the ONE install surface: the transport
// calls it, and the launcher's Executable answers differently a moment later
// because it is asked at every bootstrap.
//
// The context is the request's: closing the tab cancels the download, and a
// cancelled install leaves the cache exactly as it was.
func (s *Source) Install(ctx context.Context, progress func(InstallProgress)) (string, error) {
	if s == nil || s.launcher == nil {
		return "", ErrNoInstaller
	}
	return s.launcher.cfg.Install.Install(ctx, progress)
}

// UnavailableReason is the reason NOTHING can be framed on this machine, or ""
// when a frame is possible. It exists for the case where the transport already
// knows the frame cannot start for its own reason (no session, no helper
// connection): "this machine has no davish" is the more actionable of the two
// answers, and it is a fact about the build, not about the session.
func (s *Source) UnavailableReason() string {
	if s == nil || s.launcher == nil {
		return ReasonDavishNotInstalled
	}
	// The reason a frame cannot start at all, asked the same way a launch asks
	// it: a component installed since the window opened is not a "no davish"
	// machine any more.
	if path, reason := s.launcher.executable(); path == "" {
		return reason
	}
	return ""
}

// CloseFrame ends a single frame the window has disposed.
func (s *Source) CloseFrame(owner uint64, url string) {
	if s.launcher != nil {
		s.launcher.CloseFrame(owner, url)
	}
}

// CloseSession ends the frames of one session; CloseOwner ends the frames one
// window asked for. They are the two facts the transport knows and the launcher
// cannot: a session is over, or a window is gone.
func (s *Source) CloseSession(sessionID string) {
	if s.launcher != nil {
		s.launcher.CloseSession(sessionID)
	}
}

// CloseOwner ends the frames of one window.
func (s *Source) CloseOwner(owner uint64) {
	if s.launcher != nil {
		s.launcher.CloseOwner(owner)
	}
}

// Close stops the launcher: every child, every socket, every directory.
func (s *Source) Close() error {
	if s.launcher == nil {
		return nil
	}
	return s.launcher.Close()
}
