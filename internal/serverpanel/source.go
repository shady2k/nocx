// Package serverpanel serves the server panel's page from its own loopback
// origin, under the policy spike nocx-lufwk measured on both webviews.
//
// THE FRAME IS A SEPARATE ORIGIN ON PURPOSE. The panel page is framed by the
// nocx window (which the packaged build serves from `wails://localhost`), and
// the isolation the spike proved comes from the page being a *different*
// origin: the frame cannot read the parent's document, storage, globals or the
// Wails runtime, and a request it makes to any origin but its own is refused
// before it leaves the engine. `spike/iframe-isolation/RESULTS.md` carries the
// measurement; this package carries it into the product unchanged.
//
// THE PATH IS THE CREDENTIAL. The source binds 127.0.0.1 on an ephemeral port,
// and nothing is served under any path but the one nonce this process minted
// for this page load. The nonce is 32 random bytes, it is good for ONE page
// load, and the RPC it authorises lives for its session and no longer. A case
// that fails to guess it gets a 404 and no page — which is also what makes
// "reload the frame without asking for a new bootstrap" a refusal rather than
// a second chance.
package serverpanel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/log"
)

// Policy is the panel's response policy, byte for byte what the spike
// recommends for the panel's own responses. `frame-ancestors` names the
// packaged parent's real origin: naming the loopback origin instead silently
// refuses the frame in the shipped app, which the spike measured on both
// platforms. Nothing here is a preference — a cell backed each line.
const Policy = "default-src 'none'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; " +
	"frame-src 'none'; child-src 'none'; object-src 'none'; base-uri 'none'; " +
	"form-action 'none'; frame-ancestors wails://localhost"

// Sandbox is the attribute the frame element carries, and the reason both
// tokens are here is measured: without `allow-same-origin` the page's own
// storage and same-origin fetches are refused, and on WKWebView its script
// never runs at all. `allow-forms` is in the spike's recommendation; without
// any of the three the panel is either broken or framebustable in the
// dev-server shape, where the engine alone accepts `top.location`.
const Sandbox = "allow-scripts allow-same-origin allow-forms"

// sessionTTL is how long an authorised panel may keep talking. It is a bound
// on a leaked nonce, not a page lifetime: the page is served once, and this
// only limits how long its RPC stays answerable after a reload that was
// refused.
const sessionTTL = 30 * time.Minute

// maxSessions bounds how many panels one window can hold open. The window
// opens a tab per (session, module) pair, so several is normal; the cap exists
// because every live nonce is an authorisation, and an unbounded set of them
// is an authorisation nobody retires.
const maxSessions = 16

// The reasons the panel gives instead of an empty frame. The spike's rule is
// the product rule: a panel that cannot show anything says WHICH thing is
// missing, because an empty tab reads as "there are no services", which is a
// different and wrong answer.
const (
	// ReasonHelperRequired: no helper is reachable on the connection, so the
	// panel has no way to ask the host anything.
	ReasonHelperRequired = "helper required"
	// ReasonToolMissing: the helper answered, and the tool the panel reads was
	// not found on the host.
	ReasonToolMissing = "tool missing"
)

// Source is the loopback origin: one page, one nonce per page load, and a
// listener on 127.0.0.1 that nothing outside this machine can reach.
type Source struct {
	page   []byte
	ln     net.Listener
	server *http.Server

	mu       sync.Mutex
	sessions map[string]*session
	now      func() time.Time
	read     func(context.Context, string) Snapshot
}

type session struct {
	// pane is the pane this panel stands for. The panel is a view of ONE pane's
	// connection — the same tab whose terminal is open beside it — so the nonce
	// carries that identity rather than inventing a second one.
	pane      string
	servedAt  time.Time
	expiresAt time.Time
}

// New binds 127.0.0.1 on an ephemeral port and starts serving. `page` is the
// applet document handed to the frame; it is bytes rather than a path because
// the panel's page is part of the build, not something the file system is
// allowed to change under a running process.
func New(page []byte) (*Source, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, errors.New("serverpanel: the loopback listener did not open: " + err.Error())
	}
	s := &Source{
		page:     page,
		ln:       ln,
		sessions: make(map[string]*session),
		now:      time.Now,
		// Until something is wired, the honest answer is the reason: a panel
		// that has no way to ask the host says so instead of drawing an empty
		// list, which a person would read as "there are no services".
		read: func(context.Context, string) Snapshot {
			return Snapshot{Reason: ReasonHelperRequired}
		},
	}
	s.server = &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if serveErr := s.server.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			// No request context exists for a listener dying on its own; the
			// line names the only fact it has.
			log.From(context.Background()).Error("server panel: the loopback source stopped",
				"error", serveErr.Error())
		}
	}()
	return s, nil
}

// Origin is the panel's own origin, `http://127.0.0.1:<port>`. The renderer
// names it in the parent's `frame-src`, and the RPC refuses any request whose
// `Origin` is not this exact string.
func (s *Source) Origin() string {
	return "http://" + s.ln.Addr().String()
}

// Bootstrap mints a nonce for one page load and returns the URL to frame.
//
// ONE NONCE PER PANEL, NOT ONE PANEL PER WINDOW. Each tab frames its own page
// from its own nonce, so a second bootstrap joins the first rather than
// retiring it — a window with two SERVER_PANEL tabs frames two pages, and a
// model that kept only the newest would silently 404 the older tab on its next
// load. What keeps the set from growing is the session bound: a nonce expires,
// and the cap evicts the oldest when it is reached.
//
// A SOURCE WITH NO PAGE ANSWERS WITH THE REASON, not with a URL to frame: the
// applet's document arrives with the tab that draws it, and until then the
// honest answer is the one the panel would show anyway — an empty frame reads
// as "there are no services", which is a different and wrong answer. So
// Bootstrap returns a URL when there is a page to serve and a reason when
// there is not, never both and never neither.
func (s *Source) Bootstrap(paneID string) (string, string, error) {
	if paneID == "" {
		// A panel with no pane is a panel with no host to ask: the renderer
		// always has the pane whose tab it is drawing, and an empty id here is
		// a caller bug this answers instead of serving a page that cannot read.
		return "", ReasonHelperRequired, nil
	}
	if len(s.page) == 0 {
		return "", ReasonHelperRequired, nil
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", errors.New("serverpanel: the bootstrap nonce could not be drawn: " + err.Error())
	}
	nonce := hex.EncodeToString(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for live, sess := range s.sessions {
		if now.After(sess.expiresAt) {
			delete(s.sessions, live)
		}
	}
	if len(s.sessions) >= maxSessions {
		oldest, oldestAt := "", now
		for live, sess := range s.sessions {
			if oldest == "" || sess.expiresAt.Before(oldestAt) {
				oldest, oldestAt = live, sess.expiresAt
			}
		}
		delete(s.sessions, oldest)
	}
	s.sessions[nonce] = &session{pane: paneID, expiresAt: now.Add(sessionTTL)}
	return s.Origin() + "/" + nonce + "/", "", nil
}

// Snapshot is what the panel draws: the host's services, or the reason it
// cannot read them. The two are exclusive by construction — a read that failed
// fills Reason and leaves Services empty — so a page never has to decide what
// an empty list means.
type Snapshot struct {
	Services []Service `json:"services,omitempty"`
	Reason   string    `json:"reason,omitempty"`
}

// Service is one unit the panel lists. The fields are the ones a person reads
// and the ones a table can sort by; nothing here is a guess about systemd's
// whole vocabulary.
type Service struct {
	Name        string `json:"name"`
	Load        string `json:"load,omitempty"`
	Active      string `json:"active,omitempty"`
	Description string `json:"description,omitempty"`
}

// serveScript hands the frame its behaviour. It is NOT the page load: the
// nonce is already spent by the document that asked for this file, and the
// session must still be live. It spends nothing, so a webview that re-reads a
// script from cache or re-requests it after a reload that was refused still
// gets the file for the session it holds.
func (s *Source) serveScript(w http.ResponseWriter, r *http.Request, nonce string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the panel script is read with GET", http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	sess, live := s.sessions[nonce]
	ok := live && s.now().Before(sess.expiresAt)
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/javascript; charset=utf-8")
	h.Set("Content-Security-Policy", Policy)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, pageScript); err != nil {
		log.From(r.Context()).Warn("server panel: the script did not reach the frame", "error", err.Error())
	}
}

// SetServices replaces what the panel reads. The transport wires it once the
// helper probe and the services operation exist; until then the default is the
// honest reason, not an empty list.
func (s *Source) SetServices(read func(context.Context, string) Snapshot) {
	if read == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = read
}

// Close stops the listener. http.Server.Close is idempotent, so a second call
// answers nil and closes nothing twice — the shutdown path can call it without
// remembering whether an earlier return already did.
func (s *Source) Close() error {
	return s.server.Close()
}

// ServeHTTP is the whole public surface: `/` under a live nonce, its RPC, and
// 404 for everything else — including every path the core answers, because a
// frame that asks this origin for the core's RPC must not find a proxy here.
func (s *Source) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A request whose Host is not this listener's address did not arrive for
	// this panel: the nonce is bound to one origin, and a DNS-rebinding style
	// case that reaches the port under another name gets nothing. It is
	// checked before the nonce is looked at, so a wrong host cannot even test
	// whether a nonce exists.
	if r.Host != s.ln.Addr().String() {
		http.NotFound(w, r)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/")
	nonce, rest, found := strings.Cut(path, "/")
	if !found || rest != "" && rest != "rpc" && rest != "app.js" {
		http.NotFound(w, r)
		return
	}
	switch rest {
	case "rpc":
		s.serveRPC(w, r, nonce)
	case "app.js":
		s.serveScript(w, r, nonce)
	default:
		s.servePage(w, r, nonce)
	}
}

func (s *Source) servePage(w http.ResponseWriter, r *http.Request, nonce string) {
	// The panel is decided FIRST, like the RPC: a POST to an unknown path must
	// read as 404 and not as "this route exists, try GET".
	s.mu.Lock()
	sess, live := s.sessions[nonce]
	refused := !live || s.now().After(sess.expiresAt) || !sess.servedAt.IsZero()
	consumed := false
	if !refused && r.Method == http.MethodGet {
		// GET is the page load, and it spends the nonce. HEAD reads the same
		// headers without being the page: it must not spend the one load the
		// tab is owed, or a probe would leave the frame nothing to frame.
		sess.servedAt = s.now()
		consumed = true
	}
	s.mu.Unlock()
	if refused {
		// Indistinguishable from a path that never existed, on purpose: a
		// refusal that says "already used" tells a case the nonce was real.
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the panel page is read with GET", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", Policy)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	if !consumed {
		return
	}
	if _, err := w.Write(s.page); err != nil {
		log.From(r.Context()).Warn("server panel: the page did not reach the frame", "error", err.Error())
	}
}

// serveRPC is the narrow lane the page uses. It refuses anything that is not
// this panel's own page (no page served, no RPC), anything past its session,
// and any `Origin` but its own. A frame cannot broaden it: there is no method
// here that reaches the core.
func (s *Source) serveRPC(w http.ResponseWriter, r *http.Request, nonce string) {
	// The panel is decided FIRST, so an unknown path never learns which verbs
	// this handler supports: `/api/rpc` on the core is not a route that exists
	// here, and it must read exactly like `/nothing`.
	s.mu.Lock()
	sess, live := s.sessions[nonce]
	ok := live && s.now().Before(sess.expiresAt) && !sess.servedAt.IsZero()
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Origin") != s.Origin() {
		// Reachable only with a live nonce, so this answer tells a wrong
		// caller its nonce was real — acceptably: the alternative is a panel
		// whose own page cannot tell a refusal from a missing method.
		http.Error(w, "refused", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "the panel RPC is called with POST", http.StatusMethodNotAllowed)
		return
	}
	// The panel asks one question and this origin answers it: the services of
	// the host this tab stands for, or the reason it cannot read them. There is
	// deliberately no generic executor behind this path and nothing that
	// reaches the core's RPC.
	s.mu.Lock()
	read := s.read
	pane := sess.pane
	s.mu.Unlock()
	answer := read(r.Context(), pane)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		log.From(r.Context()).Warn("server panel: the RPC answer did not reach the frame", "error", err.Error())
	}
}
