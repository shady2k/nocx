// panelprobe reads the published application's local Monitor through the same
// coordinator and panel endpoints as the renderer.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/update"
)

func main() {
	version := flag.String("version", "", "installed nocx version")
	commit := flag.String("commit", "", "installed nocx commit")
	builtAt := flag.String("built-at", "", "installed nocx build timestamp")
	panelVersion := flag.String("panel-version", "", "expected installed Server Panel version")
	panelSHA := flag.String("panel-sha256", "", "expected SHA-256 of the installed Server Panel")
	flag.Parse()

	if *version == "" || *commit == "" || *builtAt == "" || *panelVersion == "" || *panelSHA == "" {
		flag.Usage()
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	build := coordinator.Build{Version: *version, Commit: *commit, BuiltAt: *builtAt}
	if err := run(ctx, build, *panelVersion, *panelSHA); err != nil {
		fmt.Fprintln(os.Stderr, "panel proof failed:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, build coordinator.Build, panelVersion, panelSHA string) error {
	paths, err := storage.NewAppPaths()
	if err != nil {
		return err
	}
	client, err := coordinator.NewClient(coordinator.ClientConfig{
		Socket: coordinator.SocketPathIn(coordinator.RuntimeDir(paths)),
		Self: coordinator.ClientIdentity{
			Version: build.Version, Commit: build.Commit, BuiltAt: build.BuiltAt,
			Protocol: coordinator.ProtocolVersion,
		},
		Dialer: coordinator.SystemDialer{},
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		return err
	}
	sighting, err := client.Hello(ctx)
	if err != nil {
		return err
	}
	hello := sighting.Hello
	if hello.Build != build || hello.Protocol != coordinator.ProtocolVersion {
		return fmt.Errorf("coordinator build or protocol differs from the installed bundle")
	}
	dialer := websocket.Dialer{Subprotocols: []string{"nocx.token." + hello.WSToken}}
	wsURL := url.URL{Scheme: "ws", Host: hello.WSAddress, Path: "/session"}
	socket, _, err := dialer.DialContext(ctx, wsURL.String(), nil)
	if err != nil {
		return fmt.Errorf("connect to the installed app's coordinator: %w", err)
	}
	defer func() { _ = socket.Close() }()
	deadline, _ := ctx.Deadline()
	if deadlineErr := socket.SetReadDeadline(deadline); deadlineErr != nil {
		return deadlineErr
	}
	if deadlineErr := socket.SetWriteDeadline(deadline); deadlineErr != nil {
		return deadlineErr
	}

	keys, err := update.ComponentKeyring()
	if err != nil {
		return err
	}
	cache := update.ComponentCache{
		Dir: filepath.Join(paths.DataDir(), "panel"), Keys: keys,
		Protocol: serverpanel.ComponentProtocol, Artifact: update.ComponentID(runtime.GOOS, runtime.GOARCH),
	}
	if current, cacheErr := cache.Current(); cacheErr != nil || current != "" {
		return fmt.Errorf("panel proof needs an empty profile cache (current %q, error %v)", current, cacheErr)
	}

	installID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	var install struct{ Status, Version, Reason string }
	if installErr := call(socket, 1, "serverpanel.install", map[string]any{"installId": installID.String()}, &install); installErr != nil {
		return installErr
	}
	if install.Status != "installed" || install.Version != panelVersion {
		return fmt.Errorf("serverpanel.install: status %q, version %q, reason %q", install.Status, install.Version, install.Reason)
	}
	binary, version, err := cache.ResolveCurrent()
	if err != nil {
		return fmt.Errorf("verify the activated cache: %w", err)
	}
	if version != panelVersion {
		return fmt.Errorf("active cache version %q differs from %q", version, panelVersion)
	}
	if digestErr := verifyDigest(binary, panelSHA); digestErr != nil {
		return digestErr
	}
	fmt.Printf("serverpanel.install installed %s; activated manifest and payload verified; sha256 %s\n", version, panelSHA)

	// Bootstrap belongs to the socket that opened the pane. Open a local
	// terminal through the ordinary control plane and use its returned session.
	paneID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	tabID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	var created struct{ FirstPane struct{ ID string } }
	if createErr := call(socket, 2, "tabs.create", map[string]any{
		"id": tabID.String(), "workspaceId": "workspace:default", "layout": "row",
		"firstPane": map[string]any{"id": paneID.String(), "kind": "local", "sizeShare": 1},
	}, &created); createErr != nil {
		return createErr
	}
	if created.FirstPane.ID != paneID.String() {
		return fmt.Errorf("coordinator created no local pane for the proof")
	}
	var opened struct{ SessionID string }
	if openErr := call(socket, 3, "open", map[string]any{
		"paneId": paneID.String(), "kind": "local", "cols": 80, "rows": 24,
	}, &opened); openErr != nil {
		return openErr
	}
	if opened.SessionID == "" {
		return fmt.Errorf("coordinator opened no local session")
	}
	var panel struct{ URL, Reason string }
	if bootstrapErr := call(socket, 4, "serverpanel.bootstrap", map[string]any{
		"sessionId": opened.SessionID, "module": "monitor",
	}, &panel); bootstrapErr != nil {
		return bootstrapErr
	}
	if panel.URL == "" {
		return fmt.Errorf("local Monitor bootstrap refused: %s", panel.Reason)
	}
	return monitor(ctx, panel.URL)
}

func call(socket *websocket.Conn, id int, method string, params map[string]any, result any) error {
	if err := socket.WriteJSON(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": method, "params": params,
	}); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	// The server refreshes its 30-second read window on client messages.
	// Keep a slow component download alive with the renderer's heartbeat.
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if err := socket.WriteJSON(map[string]any{
					"jsonrpc": "2.0", "id": -1, "method": "transport.ping", "params": map[string]string{},
				}); err != nil {
					_ = socket.Close()
					return
				}
			}
		}
	}()
	defer func() {
		close(stop)
		<-stopped
	}()
	for {
		kind, data, err := socket.ReadMessage()
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		if kind != websocket.TextMessage {
			continue
		}
		var reply struct {
			ID     int
			Result json.RawMessage
			Error  *struct {
				Code    int
				Message string
			}
		}
		if err := json.Unmarshal(data, &reply); err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		if reply.ID == id {
			if reply.Error != nil {
				return fmt.Errorf("%s: coordinator RPC error %d: %s", method, reply.Error.Code, reply.Error.Message)
			}
			return json.Unmarshal(reply.Result, result)
		}
	}
}

func verifyDigest(path, expected string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if actual := fmt.Sprintf("%x", hash.Sum(nil)); actual != expected {
		return fmt.Errorf("activated Server Panel SHA-256 is %s, expected %s", actual, expected)
	}
	return nil
}

func monitor(ctx context.Context, panelURL string) error {
	root, err := url.Parse(panelURL)
	if err != nil || root.Scheme != "http" || root.Hostname() != "127.0.0.1" || !strings.HasSuffix(root.Path, "/") {
		return fmt.Errorf("coordinator did not return a local panel URL")
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	page, err := panelRequest(ctx, client, root, http.MethodGet, "", "")
	if err != nil {
		return err
	}
	_ = page.Close()

	bootstrap, err := panelRequest(ctx, client, root, http.MethodGet, "api/panel", "")
	if err != nil {
		return err
	}
	defer func() { _ = bootstrap.Close() }()
	var target struct{ HostKind, Module, ServerID string }
	if decodeErr := json.NewDecoder(bootstrap).Decode(&target); decodeErr != nil {
		return fmt.Errorf("read Monitor target: %w", decodeErr)
	}
	if target.HostKind != "local" || target.Module != "monitor" || target.ServerID == "" {
		return fmt.Errorf("the published panel did not open Monitor on the local host")
	}
	args, err := json.Marshal([]string{target.ServerID})
	if err != nil {
		return err
	}
	stream, err := panelRequest(ctx, client, root, http.MethodPost, "api/bindings/MonitorWatch", string(args))
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()
	return readMetrics(stream, target.ServerID)
}

func panelRequest(ctx context.Context, client *http.Client, root *url.URL, method, path, args string) (io.ReadCloser, error) {
	endpoint := root.ResolveReference(&url.URL{Path: path})
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), strings.NewReader(args))
	if err != nil {
		return nil, fmt.Errorf("create panel request for %q", path)
	}
	req.Header.Set("Origin", root.Scheme+"://"+root.Host)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		// Client.Do wraps failures in a url.Error containing the capability URL.
		return nil, fmt.Errorf("panel request %q failed: %w", path, errors.Unwrap(err))
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("panel request %q returned HTTP %d", path, resp.StatusCode)
	}
	return resp.Body, nil
}

func readMetrics(stream io.Reader, serverID string) error {
	decoder := json.NewDecoder(stream)
	var firstUptime float64
	for {
		var event struct {
			Name  string `json:"event"`
			Value struct {
				ServerID, State, Message string
				CPU                      *float64
				MemTotal, MemUsed        uint64
				Uptime                   float64
			}
		}
		if err := decoder.Decode(&event); err != nil {
			return fmt.Errorf("Monitor did not emit two local samples: %w", err)
		}
		tick := event.Value
		if tick.ServerID != serverID {
			return fmt.Errorf("Monitor emitted metrics/status for a different host")
		}
		switch event.Name {
		case "sysmon:status":
			return fmt.Errorf("local Monitor status %q: %s", tick.State, tick.Message)
		case "sysmon:tick":
			if tick.Uptime <= firstUptime || tick.CPU == nil || *tick.CPU < 0 || *tick.CPU > 100 ||
				tick.MemUsed == 0 || tick.MemUsed > tick.MemTotal {
				return fmt.Errorf("local Monitor emitted invalid CPU, memory or uptime")
			}
			fmt.Printf("local Monitor sample: uptime %.2fs, CPU %.2f%%, memory %d/%d bytes\n",
				tick.Uptime, *tick.CPU, tick.MemUsed, tick.MemTotal)
			if firstUptime > 0 {
				return nil
			}
			firstUptime = tick.Uptime
		}
	}
}
