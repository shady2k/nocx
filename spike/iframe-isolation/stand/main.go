package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing/fstest"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	root     = "/test-panel-nonce/"
	ticket   = root + "api/bindings/FilesDownload/single-use-ticket"
	filename = "alx3802-webview-attachment.bin"
)

func main() {
	mode := flag.String("mode", "wails", "parent mode")
	framebust := flag.Bool("framebust", false, "frame policy probe mode")
	flag.String("only", "", "frame policy probe variants")
	bound := flag.Duration("timeout", 15*time.Second, "maximum run time")
	out := flag.String("out", "", "JSON output file")
	flag.Parse()
	if *mode != "wails" || *framebust {
		fmt.Println("Download probe uses the packaged-origin cell with framebusting disabled.")
		return
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	self := "http://" + listener.Addr().String()
	payload := bytes.Repeat([]byte("ALX-3802 synthetic file\n"), 65536)
	downloadDir := os.Getenv("ALX3802_OUTPUT")
	if downloadDir == "" {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			log.Fatal(homeErr)
		}
		downloadDir = filepath.Join(home, "Downloads")
	}
	if err := os.MkdirAll(downloadDir, 0o700); err != nil {
		log.Fatal(err)
	}
	dest := filepath.Join(downloadDir, filename)
	if _, statErr := os.Stat(dest); !errors.Is(statErr, os.ErrNotExist) {
		log.Fatalf("probe destination must not exist: %v", statErr)
	}
	var opened, minted, requested, served atomic.Bool
	go func() {
		server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "same-origin")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; media-src 'self'; connect-src 'self'; frame-ancestors wails://localhost; base-uri 'none'; form-action 'none'")
			if r.Host != listener.Addr().String() {
				http.NotFound(w, r)
				return
			}

			switch {
			case r.Method == "GET" && r.URL.Path == root && opened.CompareAndSwap(false, true):
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = fmt.Fprint(w, `<!doctype html><button id="save">Download fixture</button><script src="assets/probe.js"></script>`)
			case r.Method == "GET" && opened.Load() && r.URL.Path == root+"assets/probe.js":
				w.Header().Set("Content-Type", "text/javascript")
				_, _ = fmt.Fprint(w, `document.querySelector("#save").onclick = async () => {
					const response = await fetch("api/bindings/FilesDownload", {method:"POST"});
					if (!response.ok) throw new Error("ticket: " + response.status);
					const a = document.createElement("a");
					a.href = await response.text();
					document.body.append(a);
					a.click();
				};`)
				if *out != "" {
					_, _ = fmt.Fprint(w, `document.querySelector("#save").click();`)
				}
			case r.Method == "POST" && opened.Load() && r.URL.Path == root+"api/bindings/FilesDownload" && r.Header.Get("Origin") == self && minted.CompareAndSwap(false, true):
				_, _ = fmt.Fprint(w, ticket)
			case r.Method == "GET" && r.URL.Path == ticket && minted.Load() && (r.Referer() == self || strings.HasPrefix(r.Referer(), self+"/")) && requested.CompareAndSwap(false, true):
				log.Print("one-use attachment GET accepted")
				w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
				n, err := w.Write(payload)
				served.Store(n == len(payload) && err == nil)
				log.Printf("attachment write: %d of %d bytes; err=%v", n, len(payload), err)
			default:
				http.NotFound(w, r)
			}
		})}
		err := server.Serve(listener)
		if !errors.Is(err, net.ErrClosed) {
			log.Print(err)
		}
	}()
	sandbox := "allow-scripts allow-same-origin allow-forms"
	if os.Getenv("ALX3802_ALLOW_DOWNLOADS") != "0" {
		sandbox += " allow-downloads"
	}
	assets := fstest.MapFS{"index.html": {Data: []byte(fmt.Sprintf(`<!doctype html><meta http-equiv="Content-Security-Policy" content="default-src 'self'; frame-src http://127.0.0.1:*; form-action 'none'; base-uri 'none'; object-src 'none'"><iframe width="500" height="250" sandbox="%s" referrerpolicy="no-referrer" src="%s%s"></iframe>`, sandbox, self, root))}}
	app := application.New(application.Options{Name: "ALX3802Probe", Assets: application.AssetOptions{Handler: application.BundledAssetFileServer(assets)}})
	app.Window.NewWithOptions(application.WebviewWindowOptions{Title: "ALX3802 Download Probe", Width: 600, Height: 400})
	var success atomic.Bool
	go func() {
		for deadline := time.Now().Add(min(15*time.Second, *bound)); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			got, _ := os.ReadFile(dest) //nolint:gosec // Reads only the fixture in the probe download directory.
			if bytes.Equal(got, payload) {
				log.Print("verified fixture in download directory")
				success.Store(true)
				break
			}
		}
		result := map[string]any{
			"sandbox":                sandbox,
			"opened":                 opened.Load(),
			"minted":                 minted.Load(),
			"attachmentRequested":    requested.Load(),
			"attachmentFullyWritten": served.Load(),
			"savedAndVerified":       success.Load(),
			"bytes":                  len(payload),
			"expectedSHA256":         fmt.Sprintf("%x", sha256.Sum256(payload)),
		}
		report, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(string(report))
		if *out != "" {
			if err := os.WriteFile(*out, report, 0o600); err != nil {
				log.Fatal(err)
			} //nolint:gosec // Output path supplied by the isolated probe's caller.
		}
		app.Quit()
	}()
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
	if !success.Load() {
		os.Exit(1)
	}
}
