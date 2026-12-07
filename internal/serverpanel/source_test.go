package serverpanel_test

// THE REFUSALS ARE THE FEATURE (ALX-3108, spike nocx-lufwk).
//
// The happy path is one assertion: the page arrives under the policy the spike
// measured. Everything else here is a case that must NOT get the page or the
// RPC — a guessed nonce, a reused one, a foreign Origin, a foreign Host, a
// request to the core's own RPC path. A panel that serves its page to the wrong
// caller is a hole the policy cannot close, because the policy assumes the page
// is only ever framed by this window.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/serverpanel"
)

func newSource(t *testing.T, page string) *serverpanel.Source {
	t.Helper()
	src, err := serverpanel.New([]byte(page))
	if err != nil {
		t.Fatalf("the loopback source did not open: %v", err)
	}
	t.Cleanup(func() {
		if err := src.Close(); err != nil {
			t.Errorf("the source did not close: %v", err)
		}
	})
	return src
}

func bootstrap(t *testing.T, src *serverpanel.Source) string {
	t.Helper()
	panel, reason, err := src.Bootstrap("pane-1")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if reason != "" {
		t.Fatalf("the source has a page and answered with the reason %q", reason)
	}
	if !strings.HasPrefix(panel, src.Origin()+"/") {
		t.Fatalf("the bootstrap URL %q is not under the panel's origin %q", panel, src.Origin())
	}
	return panel
}

// get is the page request as the frame makes it: to the panel's own origin,
// with the Host the listener answers on.
func get(t *testing.T, rawURL string) *http.Response {
	t.Helper()
	//nolint:gosec // the URL is always this source's own loopback origin.
	resp, err := http.Get(rawURL)
	if err != nil {
		t.Fatalf("page request: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// rpc is the frame's call to its own panel, with an Origin it chooses.
func rpc(t *testing.T, rawURL, origin string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, rawURL+"rpc", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("rpc request: %v", err)
	}
	req.Header.Set("Origin", origin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("rpc: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestPageArrivesUnderTheMeasuredPolicy(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html><title>panel</title>")
	panel := bootstrap(t, src)

	resp := get(t, panel)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the page was refused: %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the page: %v", err)
	}
	if string(body) != "<!doctype html><title>panel</title>" {
		t.Fatalf("the frame got %q, not the applet page", body)
	}

	want := map[string]string{
		"Content-Security-Policy": serverpanel.Policy,
		"Cache-Control":           "no-store",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
	}
	for header, value := range want {
		if got := resp.Header.Get(header); got != value {
			t.Errorf("%s = %q, want %q", header, got, value)
		}
	}
}

func TestPolicyIsTheMeasuredStringExactly(t *testing.T) {
	t.Parallel()
	// THE LITERAL, not the constant. Comparing the header with serverpanel.Policy
	// compares a value with itself: it stays green while somebody loosens the
	// policy, which is the one change this test exists to catch. The string
	// below is the spike's recommendation, copied by hand
	// (spike/iframe-isolation/RESULTS.md, "The policy to copy").
	const measured = "default-src 'none'; script-src 'self'; style-src 'self'; " +
		"img-src 'self' data:; font-src 'self'; connect-src 'self'; " +
		"frame-src 'none'; child-src 'none'; object-src 'none'; base-uri 'none'; " +
		"form-action 'none'; frame-ancestors wails://localhost"
	if serverpanel.Policy != measured {
		t.Fatalf("the panel policy is not the measured one:\n got: %s\nwant: %s", serverpanel.Policy, measured)
	}
	// `allow-top-navigation` is the token that makes framebusting possible in
	// the dev-server shape; `allow-same-origin` is the one whose absence breaks
	// the panel's own storage and, on WKWebView, its script.
	if serverpanel.Sandbox != "allow-scripts allow-same-origin allow-forms" {
		t.Fatalf("the frame's sandbox is not the measured list: %s", serverpanel.Sandbox)
	}
}

func TestThePageIsNotFramedByTheCoresHeaders(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	resp := get(t, bootstrap(t, src))
	// X-Frame-Options is refused by the spike outright: the frame's permission
	// is `frame-ancestors`, and a second, narrower header here would deny the
	// parent the CSP already allows.
	if got := resp.Header.Get("X-Frame-Options"); got != "" {
		t.Fatalf("the page carries X-Frame-Options %q, which the spike refuses", got)
	}
}

func TestPolicyKeepsTheFrameAnchoredToTheWailsParent(t *testing.T) {
	t.Parallel()
	// The directive is the one the spike measured as load-bearing: a policy
	// naming the loopback origin instead of the packaged parent's refuses the
	// frame in the shipped app, on both webviews.
	for _, want := range []string{"frame-ancestors wails://localhost", "script-src 'self'", "connect-src 'self'"} {
		if !strings.Contains(serverpanel.Policy, want) {
			t.Errorf("the panel policy lost %q: %s", want, serverpanel.Policy)
		}
	}
	if !strings.Contains(serverpanel.Sandbox, "allow-scripts") || !strings.Contains(serverpanel.Sandbox, "allow-same-origin") {
		t.Errorf("the frame's sandbox attribute lost a token the spike requires: %s", serverpanel.Sandbox)
	}
}

func TestAHalfReadNonceDoesNotOpenTheSource(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	panel := bootstrap(t, src)

	// A nonce that is not the one this process minted — the case of somebody
	// who saw the port and guessed the path.
	forged := src.Origin() + "/" + strings.Repeat("0", 64) + "/"
	if resp := get(t, forged); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a forged nonce answered %d, want 404", resp.StatusCode)
	}

	// And the real one still works, so the refusal above was the guess and
	// not a broken source.
	if resp := get(t, panel); resp.StatusCode != http.StatusOK {
		t.Fatalf("the real bootstrap was refused after a forgery: %d", resp.StatusCode)
	}
}

func TestAFrameThatReloadsItselfIsRefused(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	panel := bootstrap(t, src)

	if resp := get(t, panel); resp.StatusCode != http.StatusOK {
		t.Fatalf("the first page load was refused: %d", resp.StatusCode)
	}
	// One nonce, one page load. A reload without a new bootstrap gets 404 —
	// which is also the answer to a stale tab that cached the URL.
	if resp := get(t, panel); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a second load of the same nonce answered %d, want 404", resp.StatusCode)
	}
}

func TestTwoPanelsLiveSideBySide(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	first := bootstrap(t, src)
	second := bootstrap(t, src)

	if first == second {
		t.Fatal("two bootstraps produced the same URL")
	}
	// A window opens a tab per (session, module) pair, so two live panels are
	// the ordinary case: the second bootstrap must not retire the first.
	if resp := get(t, first); resp.StatusCode != http.StatusOK {
		t.Fatalf("the first panel was refused after a second bootstrap: %d", resp.StatusCode)
	}
	if resp := get(t, second); resp.StatusCode != http.StatusOK {
		t.Fatalf("the second panel was refused: %d", resp.StatusCode)
	}
	// And each is still single-use, independently of the other.
	if resp := get(t, first); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a reload of the first panel answered %d, want 404", resp.StatusCode)
	}
}

func TestTheRPCRefusesAForeignOrigin(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	panel := bootstrap(t, src)
	if resp := get(t, panel); resp.StatusCode != http.StatusOK {
		t.Fatalf("the page load was refused: %d", resp.StatusCode)
	}

	for _, origin := range []string{"", "http://127.0.0.1:1", "https://example.com", "wails://localhost"} {
		if resp := rpc(t, panel, origin); resp.StatusCode != http.StatusForbidden {
			t.Errorf("the RPC answered %d for Origin %q, want 403", resp.StatusCode, origin)
		}
	}
}

func TestTheRPCAnswersOnlyToThePageThisSourceServed(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	panel := bootstrap(t, src)

	// Before the page load there is no panel to answer: the nonce alone is
	// not authority to call the RPC, and the answer is the same 404 any
	// unknown path on this origin gets.
	if resp := rpc(t, panel, src.Origin()); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("the RPC answered %d before the page was served, want 404", resp.StatusCode)
	}
	if resp := get(t, panel); resp.StatusCode != http.StatusOK {
		t.Fatalf("the page load was refused: %d", resp.StatusCode)
	}
	resp := rpc(t, panel, src.Origin())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the panel's own RPC was refused: %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the RPC answer: %v", err)
	}
	if !strings.Contains(string(body), serverpanel.ReasonHelperRequired) {
		t.Fatalf("the RPC answered %q, want the reason %q", body, serverpanel.ReasonHelperRequired)
	}
}

func TestARequestUnderAnotherHostNameGetsNothing(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	panel := bootstrap(t, src)

	// The nonce is bound to one origin. A name that resolves to the same port
	// is a different request, and this source is not there for it.
	u, err := url.Parse(panel)
	if err != nil {
		t.Fatalf("parse the bootstrap URL: %v", err)
	}
	req, err := http.NewRequest(http.MethodGet, src.Origin()+u.RequestURI(), nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	req.Host = "localhost:" + u.Port()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request under another host: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a request under another host answered %d, want 404", resp.StatusCode)
	}
}

func TestTheCoresRPCPathsAreNotProxiedHere(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	_ = bootstrap(t, src)

	// The frame must not be able to reach the core's control plane through
	// this origin. There is no proxy behind this handler, and these paths
	// answer like any other unknown path.
	for _, path := range []string{"/rpc", "/ws", "/jsonrpc", "/api/rpc"} {
		if resp := get(t, src.Origin()+path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s answered %d, want 404", path, resp.StatusCode)
		}
		// The verb is the other half: a method that answered 405 to a POST
		// would still be telling a frame that the path exists here.
		resp, err := http.Post(src.Origin()+path, "application/json", strings.NewReader(`{}`)) //nolint:gosec // this source's own origin.
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("POST %s answered %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestAClosedSourceServesNothing(t *testing.T) {
	t.Parallel()
	src, err := serverpanel.New([]byte("<!doctype html>"))
	if err != nil {
		t.Fatalf("the loopback source did not open: %v", err)
	}
	panel := bootstrap(t, src)
	if err := src.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// A panel closed with its window is not a panel with an open port: the
	// listener is gone and the page cannot be fetched at all.
	//nolint:gosec // the URL is this source's own loopback origin.
	if resp, err := http.Get(panel); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("a closed source still answered on %s", panel)
	}
}

func TestASourceWithNoPageAnswersWithTheReason(t *testing.T) {
	t.Parallel()
	src, err := serverpanel.New(nil)
	if err != nil {
		t.Fatalf("a source opened with no page: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	// No applet document means no frame to draw, and the answer is the reason
	// the panel would show — not a URL that opens on nothing, which reads as
	// "there are no services".
	url, reason, err := src.Bootstrap("pane-1")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if url != "" || reason != serverpanel.ReasonHelperRequired {
		t.Fatalf("bootstrap answered (%q, %q), want the reason %q and no URL", url, reason, serverpanel.ReasonHelperRequired)
	}
}

func TestHeadDoesNotSpendThePageLoad(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	panel := bootstrap(t, src)

	// A probe reads the headers; the tab is still owed its one page load.
	req, err := http.NewRequest(http.MethodHead, panel, nil) //nolint:gosec // this source's own origin.
	if err != nil {
		t.Fatalf("build the HEAD: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("HEAD: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD answered %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Security-Policy"); got != serverpanel.Policy {
		t.Fatalf("HEAD came back without the policy: %q", got)
	}
	if resp := get(t, panel); resp.StatusCode != http.StatusOK {
		t.Fatalf("the page was refused after a HEAD: %d — HEAD spent the load", resp.StatusCode)
	}
}

func TestTheSessionExpires(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	panel := bootstrap(t, src)

	// Thirty minutes is a bound on a leaked nonce, so it has to fire: a nonce
	// that outlives its session is an authorisation nothing retires.
	base := time.Now()
	serverpanel.SetClock(src, func() time.Time { return base.Add(31 * time.Minute) })
	if resp := get(t, panel); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an expired bootstrap answered %d, want 404", resp.StatusCode)
	}
}

func TestTheOldestPanelIsEvictedAtTheCap(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	first := bootstrap(t, src)
	var last string
	// maxSessions is a bound, not a policy: past it, the oldest authorisation
	// goes, because a set that only grows is a nonce nobody retires.
	for range 20 {
		last = bootstrap(t, src)
	}
	if resp := get(t, first); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("the oldest panel survived the cap: %d", resp.StatusCode)
	}
	if resp := get(t, last); resp.StatusCode != http.StatusOK {
		t.Fatalf("the newest panel was evicted instead of the oldest: %d", resp.StatusCode)
	}
}

func TestAForeignHostDoesNotSpendTheNonce(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	panel := bootstrap(t, src)

	u, err := url.Parse(panel)
	if err != nil {
		t.Fatalf("parse the bootstrap URL: %v", err)
	}
	// The same port, another name and another port: both are refusals, and
	// neither may teach the caller anything about the nonce.
	for _, host := range []string{"localhost:" + u.Port(), "127.0.0.1:1"} {
		req, err := http.NewRequest(http.MethodGet, src.Origin()+u.RequestURI(), nil) //nolint:gosec // this source's own origin.
		if err != nil {
			t.Fatalf("build the request: %v", err)
		}
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request under %s: %v", host, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("Host %s answered %d, want 404", host, resp.StatusCode)
		}
	}
	if resp := get(t, panel); resp.StatusCode != http.StatusOK {
		t.Fatalf("the real nonce was spent by a foreign host: %d", resp.StatusCode)
	}
}

func TestTheScriptIsServedForALivePanel(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	panel := bootstrap(t, src)
	if resp := get(t, panel); resp.StatusCode != http.StatusOK {
		t.Fatalf("the page load was refused: %d", resp.StatusCode)
	}

	// The document asks for its behaviour after the load, so the script must
	// still answer once the nonce is spent — and it must come back with the
	// type and policy a frame can run.
	resp := get(t, panel+"app.js")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the script was refused after the page load: %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "application/javascript") {
		t.Fatalf("the script came back as %q", got)
	}
	if got := resp.Header.Get("Content-Security-Policy"); got != serverpanel.Policy {
		t.Fatalf("the script came back without the policy: %q", got)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the script: %v", err)
	}
	if !strings.Contains(string(body), "rpc") {
		t.Fatalf("the script does not call the panel's RPC: %q", body)
	}
	// A second read is allowed: a webview may ask twice, and the file is not
	// the one-shot credential — the document is.
	if resp := get(t, panel+"app.js"); resp.StatusCode != http.StatusOK {
		t.Fatalf("a second script load was refused: %d", resp.StatusCode)
	}
}

func TestTheScriptIsNotServedWithoutASession(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	panel := bootstrap(t, src)
	if resp := get(t, panel+"app.js"); resp.StatusCode != http.StatusOK {
		// A live nonce is enough for the script: the document may not have been
		// fetched yet, and refusing here would make the page's first request
		// race its own load.
		t.Fatalf("the script was refused for a live nonce: %d", resp.StatusCode)
	}
	if resp := get(t, src.Origin()+"/"+strings.Repeat("0", 64)+"/app.js"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("the script answered for a forged nonce: %d", resp.StatusCode)
	}
}

func TestTheRPCAnswersWithServices(t *testing.T) {
	t.Parallel()
	src := newSource(t, "<!doctype html>")
	src.SetServices(func(context.Context, string) serverpanel.Snapshot {
		return serverpanel.Snapshot{Services: []serverpanel.Service{
			{Name: "sshd.service", Load: "loaded", Active: "active", Description: "OpenSSH server"},
		}}
	})
	panel := bootstrap(t, src)
	if resp := get(t, panel); resp.StatusCode != http.StatusOK {
		t.Fatalf("the page load was refused: %d", resp.StatusCode)
	}
	resp := rpc(t, panel, src.Origin())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the RPC answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the RPC answer: %v", err)
	}
	var got serverpanel.Snapshot
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("the RPC answer is not the documented shape: %v (%s)", err, body)
	}
	if len(got.Services) != 1 || got.Services[0].Name != "sshd.service" {
		t.Fatalf("the RPC answered %s, not the wired services", body)
	}
	if got.Reason != "" {
		t.Fatalf("a successful read also carried the reason %q", got.Reason)
	}
}

func TestThePageAndScriptAreNotInterchangeable(t *testing.T) {
	t.Parallel()
	src := newSource(t, string(serverpanel.Page()))
	panel := bootstrap(t, src)

	resp := get(t, panel)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the page: %v", err)
	}
	// The document names the script it needs, and the script exists: a page
	// pointing at a path the source does not serve is a panel that says
	// "Reading services…" forever.
	if !strings.Contains(string(body), `src="app.js"`) {
		t.Fatalf("the page does not ask for its script: %s", body)
	}
	if resp := get(t, panel+"app.js"); resp.StatusCode != http.StatusOK {
		t.Fatalf("the script the page asks for is not served: %d", resp.StatusCode)
	}
}
