//go:build ignore

// Run from the repository root with WebKitGTK development headers,
// xdotool, Xvfb and dbus-run-session installed.
//
//	workspace=$(scripts/wails-native-drop/prepare.sh)
//	probe_dir=$(mktemp -d)
//	GOWORK="$workspace" go build -tags gtk3 -o "$probe_dir/clipboard-probe" scripts/wails-native-drop/clipboard-probe.go
//	GDK_BACKEND=x11 xvfb-run -a dbus-run-session -- timeout 45 "$probe_dir/clipboard-probe"
//	rm -r "$probe_dir"
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const title = "nocx clipboard probe"

const page = `<!doctype html>
<div style="position:fixed;left:20px;top:10px;font:20px/24px monospace">terminal output</div>
<script type="module">
import { Clipboard, Events } from '/wails/runtime.js'

const selection = () => window.getSelection().toString()
const output = 'terminal output'
const passed = () => Events.Emit('probe:result', '')
const failed = message => Events.Emit('probe:result', message)
let copied = ''
let clicking = false

document.addEventListener('selectionchange', () => {
  if (!copied && selection() === output) {
    Events.Emit('probe:held')
  } else if (copied && !clicking && selection() !== copied) {
    failed('WebKitGTK lost the selected text after mouse release')
  }
})

document.addEventListener('mousedown', () => {
  if (copied) {
    clicking = true
  } else {
    Events.Emit('probe:pressed')
  }
})

document.addEventListener('mouseup', async () => {
  try {
    if (clicking) {
      await new Promise(requestAnimationFrame)
      if (selection() || await Clipboard.Text() !== copied) {
        failed('an ordinary click must clear the highlight and leave the clipboard intact')
      } else {
        passed()
      }
      return
    }
    copied = selection()
    if (copied !== output) return failed('drag selected: ' + JSON.stringify(copied))
    await Clipboard.SetText(copied)
    if (await Clipboard.Text() !== copied) return failed('clipboard did not receive the selected text')
    if (selection() !== copied) return failed('WebKitGTK lost the selected text after mouse release')
    Events.Emit('probe:copied')
  } catch (error) {
    failed(String(error))
  }
})

requestAnimationFrame(() => requestAnimationFrame(() => Events.Emit('probe:ready')))
</script>`

func main() {
	app := application.New(application.Options{
		Name: title,
		Assets: application.AssetOptions{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprint(w, page)
		})},
	})
	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: title, Width: 400, Height: 200, Frameless: true,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ready := make(chan struct{}, 1)
	pressed := make(chan struct{}, 1)
	held := make(chan struct{}, 1)
	copied := make(chan struct{}, 1)
	result := make(chan string, 1)
	var report sync.Once
	app.Event.On("probe:ready", func(_ *application.CustomEvent) { ready <- struct{}{} })
	app.Event.On("probe:pressed", func(_ *application.CustomEvent) { pressed <- struct{}{} })
	app.Event.On("probe:held", func(_ *application.CustomEvent) { held <- struct{}{} })
	app.Event.On("probe:copied", func(_ *application.CustomEvent) { copied <- struct{}{} })
	app.Event.On("probe:result", func(event *application.CustomEvent) {
		report.Do(func() { result <- fmt.Sprint(event.Data) })
	})

	finished := make(chan error, 1)
	go func() {
		finished <- probe(ctx, ready, pressed, held, copied, result)
		app.Quit()
	}()
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
	if err := <-finished; err != nil {
		log.Fatal(err)
	}
}

func probe(ctx context.Context, ready, pressed, held, copied <-chan struct{}, result <-chan string) error {
	select {
	case <-ready:
	case <-ctx.Done():
		return fmt.Errorf("wait for the native clipboard page: %w", ctx.Err())
	}
	id, err := pointer(ctx, "search", "--sync", "--onlyvisible", "--pid", strconv.Itoa(os.Getpid()))
	if err != nil {
		return err
	}
	window := strings.TrimSpace(id)
	_, err = pointer(ctx, "windowfocus", "--sync", window, "mousemove", "--sync", "--window", window,
		"22", "22", "mousedown", "1")
	if err != nil {
		return err
	}
	select {
	case <-pressed:
	case <-ctx.Done():
		return fmt.Errorf("wait for the mouse press: %w", ctx.Err())
	}
	if _, err = pointer(ctx, "mousemove", "--sync", "--window", window, "197", "22"); err != nil {
		return err
	}
	select {
	case <-held:
	case <-ctx.Done():
		return fmt.Errorf("wait for the selected text during mouse drag: %w", ctx.Err())
	}
	if _, err = pointer(ctx, "mouseup", "1"); err != nil {
		return err
	}
	select {
	case <-copied:
	case message := <-result:
		return fmt.Errorf("mouse drag: %s", message)
	case <-ctx.Done():
		return fmt.Errorf("wait for copy-on-select: %w", ctx.Err())
	}
	_, err = pointer(ctx, "mousemove", "--window", window, "70", "22", "click", "1")
	if err != nil {
		return err
	}
	select {
	case message := <-result:
		if message != "" {
			return errors.New(message)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for the ordinary click: %w", ctx.Err())
	}
}

func pointer(ctx context.Context, args ...string) (string, error) {
	output, err := exec.CommandContext(ctx, "xdotool", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("xdotool %v: %w: %s", args, err, output)
	}
	return string(output), nil
}
