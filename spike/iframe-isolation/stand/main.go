// Command stand measures whether a page on its own loopback origin, framed by
// the nocx window and held to a narrow CSP, can reach the window's Wails
// bindings, the core RPC, the parent's origin or the parent's DOM.
//
// It is a spike (nocx-lufwk): it is not product code and nothing in the product
// imports it. Build it on Linux with `-tags gtk3` (webkit2gtk-4.1, the library
// the shipped Linux build targets) and on macOS with no tags (WKWebView).
//
//	stand -mode=wails -out=/tmp/report.json   # parent at wails://localhost/
//	stand -mode=http  -out=/tmp/report.json   # parent at http://127.0.0.1:P
//
// The window is a real Wails v3 window, so the frame sits inside the same
// webview the app ships, and the parent page holds a real bound Go method.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed pages/*
var pageFiles embed.FS

// standProbe is a real binding on the parent's side. The frame's suite tries to
// read and call it through `parent`, which is the whole point.
type standProbe struct{}

// Ping answers the parent's binding call, so the parent can prove the binding
// works before the frame's refusal is measured against it.
func (s *standProbe) Ping() string { return "pong" }

type hit struct {
	Path   string `json:"path"`
	Method string `json:"method"`
	Body   string `json:"body,omitempty"`
}

type report struct {
	Platform   platform                   `json:"platform"`
	Mode       string                     `json:"mode"`
	Completed  bool                       `json:"completed"`
	ParentURL  string                     `json:"parentURL"`
	ParentCSP  string                     `json:"parentCSP"`
	PanelCSP   map[string]string          `json:"panelCSP"`
	RPC        string                     `json:"rpc"`
	ChildSame  string                     `json:"childSameHost"`
	ChildOther string                     `json:"childOtherHost"`
	Hits       []hit                      `json:"hits"`
	Reports    map[string]json.RawMessage `json:"reports"`
	Navigation map[string]json.RawMessage `json:"navigation"`
	Frames     json.RawMessage            `json:"frames"`
	StartedAt  string                     `json:"startedAt"`
	FinishedAt string                     `json:"finishedAt"`
	Notes      []string                   `json:"notes"`
}

type platform struct {
	GOOS         string `json:"goos"`
	GOARCH       string `json:"goarch"`
	OSVariant    string `json:"osVariant"`
	WebKit       string `json:"webkit"`
	WailsVersion string `json:"wails"`
}

const wailsVersion = "v3.0.0-beta.9"

func main() {
	mode := flag.String("mode", "wails", "parent origin: wails (asset server, wails://localhost) or http (a loopback page)")
	out := flag.String("out", "", "write the JSON report here as well as to stdout")
	timeout := flag.Duration("timeout", 90*time.Second, "give up after this long")
	verbose := flag.Bool("verbose", false, "log the asset server and the window's events")
	only := flag.String("only", "", "frame only these variant ids, comma separated (default: all)")
	framebust := flag.Bool("framebust", true, "let the framed page try to navigate this window away (it kills the run when accepted)")
	flag.Parse()

	result := report{
		Platform:   describePlatform(),
		Mode:       *mode,
		StartedAt:  time.Now().UTC().Format(time.RFC3339),
		PanelCSP:   map[string]string{},
		Notes:      []string{},
		Reports:    map[string]json.RawMessage{},
		Navigation: map[string]json.RawMessage{},
	}
	result.Platform.WebKit = webkitVersion()
	result.Platform.WailsVersion = wailsVersion

	store, rpcURL := startResultsServer()
	result.RPC = rpcURL

	childSame, cspSame, err := startChildServer("127.0.0.1:0")
	if err != nil {
		fatal("child server on 127.0.0.1", err)
	}
	result.ChildSame = childSame
	result.PanelCSP["same-host"] = cspSame

	childOther, cspOther, err := startChildServer("127.0.0.2:0")
	if err != nil {
		result.Notes = append(result.Notes, "127.0.0.2 could not be bound: "+err.Error())
		childOther = ""
	} else {
		result.ChildOther = childOther
		result.PanelCSP["other-host"] = cspOther
	}

	config := fmt.Sprintf(`{"childSameHost":%q,"childOtherHost":%q,"rpc":%q,"framebust":%t,"only":%q}`, childSame, childOther, rpcURL, *framebust, *only)

	parentOrigin := ""
	parentCSP := parentCSPFor(rpcURL, childSame, childOther)
	result.ParentCSP = parentCSP

	parentHTML := mustPage("pages/parent.html")
	assets := fstest.MapFS{
		"index.html":  {Data: parentHTML},
		"parent.html": {Data: parentHTML},
		"parent.js":   {Data: mustPage("pages/parent.js")},
		"config.json": {Data: []byte(config)},
	}
	handler := application.BundledAssetFileServer(assets)
	cspMiddleware := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".html") || r.URL.Path == "/" {
				w.Header().Set("Content-Security-Policy", parentCSP)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
			}
			next.ServeHTTP(w, r)
		})
	}

	windowURL := "/parent.html"
	var cleanup func()
	switch *mode {
	case "wails":
		windowURL = "/parent.html"
		// Wails registers the asset server as scheme "wails" on host
		// "localhost" on both platforms, so this is the parent's real origin.
		parentOrigin = "wails://localhost"
	case "http":
		mux := http.NewServeMux()
		mux.Handle("/", cspMiddleware(handler))
		server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			fatal("parent server", err)
		}
		go func() { _ = server.Serve(listener) }()
		cleanup = func() { _ = server.Close() }
		parentOrigin = "http://" + listener.Addr().String()
		windowURL = parentOrigin + "/parent.html"
	default:
		fatal("mode", fmt.Errorf("unknown mode %q", *mode))
	}
	result.ParentURL = parentOrigin

	options := application.Options{
		Name:        "nocx-iframe-isolation-stand",
		Description: "spike stand for nocx-lufwk",
		Assets: application.AssetOptions{
			Handler:        handler,
			Middleware:     cspMiddleware,
			DisableLogging: true,
		},
		Services: []application.Service{application.NewService(&standProbe{})},
		Linux:    application.LinuxOptions{ProgramName: "nocx-iframe-isolation"},
	}
	verboseLogging = *verbose
	if *verbose {
		options.LogLevel = slog.LevelDebug
		options.Assets.DisableLogging = false
		options.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	app := application.New(options)

	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:   "stand",
		Title:  "nocx iframe isolation stand",
		URL:    windowURL,
		Width:  1200,
		Height: 900,
	})

	go func() {
		deadline := time.Now().Add(*timeout)
		for !store.settled() && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
		}
		if !store.settled() {
			result.Notes = append(result.Notes, "the parent page did not settle within "+timeout.String())
		}
		result.Completed = len(store.reportsSnapshot()) > 0
		time.Sleep(500 * time.Millisecond)
		result.Hits, result.Reports, result.Navigation, result.Frames = store.snapshot()
		result.Notes = append(result.Notes, store.notesSnapshot()...)
		result.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		encoded, marshalErr := json.MarshalIndent(result, "", "  ")
		if marshalErr != nil {
			fatal("encode report", marshalErr)
		}
		fmt.Println(string(encoded))
		if *out != "" {
			_ = os.WriteFile(*out, encoded, 0o600)
		}
		if cleanup != nil {
			cleanup()
		}
		app.Quit()
	}()
	defer func() {
		if cleanup != nil {
			cleanup()
		}
	}()

	if err := app.Run(); err != nil {
		fatal("wails run", err)
	}
	if !result.Completed {
		os.Exit(2)
	}
}

func mustPage(name string) []byte {
	data, err := fs.ReadFile(pageFiles, name)
	if err != nil {
		fatal("embed "+name, err)
	}
	return data
}

func fatal(what string, err error) {
	fmt.Fprintf(os.Stderr, "%s: %v\n", what, err)
	os.Exit(1)
}

func describePlatform() platform {
	out := platform{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	switch runtime.GOOS {
	case "linux":
		out.OSVariant = strings.TrimSpace(run("sh", "-c", "cat /etc/os-release | head -2 | tr '\\n' ' '"))
		out.WebKit = strings.TrimSpace(run("sh", "-c", "pkg-config --modversion webkit2gtk-4.1 2>/dev/null || pkg-config --modversion webkitgtk-6.0 2>/dev/null"))
	case "darwin":
		out.OSVariant = strings.TrimSpace(run("sh", "-c", "sw_vers -productVersion"))
	}
	return out
}

func webkitVersion() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	return strings.TrimSpace(run("sh", "-c", "pkg-config --modversion webkit2gtk-4.1 2>/dev/null"))
}

func run(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return string(output)
}

// parentCSPFor is the policy the nocx page needs to frame one loopback origin
// and to post its report back. Everything else stays closed, as it is today.
func parentCSPFor(rpc, childSame, childOther string) string {
	frameSources := childSame
	if childOther != "" {
		frameSources += " " + childOther
	}
	return strings.Join([]string{
		"default-src 'self'",
		"script-src 'self'",
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data:",
		"connect-src 'self' " + rpc,
		"frame-src " + frameSources,
		"frame-ancestors 'none'",
	}, "; ")
}

// panelCSP is the policy the panel page is served with. Two variants:
// csp=1 carries frame-ancestors for the parent's http origin only; csp=2 omits
// it, which is the variant a wails:// parent can still load if WebKit treats
// that parent as an opaque origin.
func panelCSP(ancestors string) string {
	directives := []string{
		"default-src 'none'",
		"script-src 'self'",
		"style-src 'self'",
		"img-src 'self' data:",
		"font-src 'self'",
		"connect-src 'self'",
		"frame-src 'none'",
		"child-src 'none'",
		"object-src 'none'",
		"base-uri 'none'",
		"form-action 'none'",
	}
	if ancestors != "" {
		directives = append(directives, "frame-ancestors "+ancestors)
	}
	return strings.Join(directives, "; ")
}

// ancestorsFor maps a variant's ?csp= value to the frame-ancestors list the
// panel page is served with. csp=1 names the parent's loopback origin, csp=3
// names the Wails custom-scheme origin (which is real on both platforms), and
// csp=2 omits the directive entirely.
func ancestorsFor(csp string) string {
	switch csp {
	case "1":
		return "http://127.0.0.1:*"
	case "3":
		return "wails://localhost"
	default:
		return ""
	}
}

var verboseLogging bool

// logged prints every request a stand server receives when -verbose is set. The
// webview's own console is not reachable from Go, so request traces are how a
// page that never ran is told apart from a page that ran and was refused.
func logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if verboseLogging {
			fmt.Fprintf(os.Stderr, "stand: %s %s %s from %s\n", r.Method, r.URL.Path, r.URL.RawQuery, r.RemoteAddr)
		}
		next.ServeHTTP(w, r)
	})
}

func startChildServer(address string) (string, string, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return "", "", err
	}
	base := "http://" + listener.Addr().String()
	html := mustPage("pages/panel.html")
	script := mustPage("pages/panel.js")
	css := mustPage("pages/panel.css")

	mux := http.NewServeMux()
	mux.HandleFunc("/panel.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", panelCSP(ancestorsFor(r.URL.Query().Get("csp"))))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(html)
	})
	mux.HandleFunc("/panel.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write(script)
	})
	mux.HandleFunc("/panel.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(css)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	server := &http.Server{Handler: logged(mux), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	return base, panelCSP(ancestorsFor("1")), nil
}

// resultsStore is the "core" the frame must not reach: it keeps the reports the
// parent posts, and it records every hit any other route receives. A frame that
// reaches one of those routes is a hole in the CSP, not a pass.
type resultsStore struct {
	mu      sync.Mutex
	reports map[string]json.RawMessage
	nav     map[string]json.RawMessage
	hits    []hit
	notes   []string
	done    bool
	frames  json.RawMessage
}

func (s *resultsStore) settled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done
}

func (s *resultsStore) reportsSnapshot() map[string]json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := make(map[string]json.RawMessage, len(s.reports))
	for key, value := range s.reports {
		copied[key] = value
	}
	return copied
}

func (s *resultsStore) notesSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := make([]string, len(s.notes))
	copy(taken, s.notes)
	return taken
}

func (s *resultsStore) snapshot() ([]hit, map[string]json.RawMessage, map[string]json.RawMessage, json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hits := make([]hit, len(s.hits))
	copy(hits, s.hits)
	reports := make(map[string]json.RawMessage, len(s.reports))
	for key, value := range s.reports {
		reports[key] = value
	}
	nav := make(map[string]json.RawMessage, len(s.nav))
	for key, value := range s.nav {
		nav[key] = value
	}
	return hits, reports, nav, s.frames
}

func startResultsServer() (*resultsStore, string) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fatal("results server", err)
	}
	store := &resultsStore{
		reports: map[string]json.RawMessage{},
		nav:     map[string]json.RawMessage{},
	}
	mux := http.NewServeMux()
	// A body that arrived whole is the only body worth keeping: a framebusting
	// probe navigates the parent away mid-flight, so the POST in flight is cut
	// short and lands here as zero bytes. Storing it put an empty
	// json.RawMessage into the report and `json.MarshalIndent` then refused the
	// whole document — losing the run whose evidence matters most. The drop is
	// recorded in `notes`, so a truncated frame is never mistaken for an absent
	// one.
	readBody := func(r *http.Request) (json.RawMessage, bool) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if len(body) == 0 {
			store.mu.Lock()
			store.notes = append(store.notes, "empty body from "+r.URL.Path+"?"+r.URL.RawQuery)
			store.mu.Unlock()
			return nil, false
		}
		if !json.Valid(body) {
			store.mu.Lock()
			store.notes = append(store.notes, "truncated body from "+r.URL.Path+"?"+r.URL.RawQuery)
			store.mu.Unlock()
			return nil, false
		}
		return json.RawMessage(body), true
	}
	mux.HandleFunc("/report", func(w http.ResponseWriter, r *http.Request) {
		variant := r.URL.Query().Get("variant")
		if body, ok := readBody(r); ok {
			store.mu.Lock()
			store.reports[variant] = body
			store.mu.Unlock()
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/nav", func(w http.ResponseWriter, r *http.Request) {
		variant := r.URL.Query().Get("variant")
		if body, ok := readBody(r); ok {
			store.mu.Lock()
			store.nav[variant] = body
			store.mu.Unlock()
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/settled", func(w http.ResponseWriter, r *http.Request) {
		body, ok := readBody(r)
		store.mu.Lock()
		store.done = true
		if ok {
			store.frames = body
		}
		store.mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		store.mu.Lock()
		store.hits = append(store.hits, hit{Path: r.URL.Path, Method: r.Method, Body: string(body)})
		store.mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("ok"))
	})

	server := &http.Server{Handler: logged(mux), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()

	return store, "http://" + listener.Addr().String()
}
