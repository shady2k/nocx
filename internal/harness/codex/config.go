package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/shady2k/nocx/internal/log"
)

const managedConfig = `# Managed by nocx. The user's Codex config is never copied here.
project_doc_max_bytes = 0
web_search = "disabled"
approval_policy = "never"
sandbox_mode = "read-only"

[skills]
include_instructions = false

[mcp_servers]
`

func userCodexHome(env []string) string {
	var home, codexHome string
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || value == "" {
			continue
		}
		switch key {
		case "HOME":
			home = value
		case "CODEX_HOME":
			codexHome = value
		}
	}
	if codexHome != "" {
		return codexHome
	}
	if home != "" {
		return filepath.Join(home, ".codex")
	}
	return ""
}

func (c *Connector) prepareManagedHome(env []string) (string, error) {
	managed, err := managedHomeFor(c.dataDir)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(managed, 0o700); err != nil {
		return "", err
	}
	configPath := filepath.Join(managed, "config.toml")
	if _, statErr := os.Stat(configPath); errors.Is(statErr, os.ErrNotExist) {
		if writeErr := os.WriteFile(configPath, []byte(managedConfig), 0o600); writeErr != nil {
			return "", writeErr
		}
	}
	authLink := filepath.Join(managed, "auth.json")
	userHome := userCodexHome(env)
	var target string
	if userHome != "" {
		candidate := filepath.Join(userHome, "auth.json")
		if info, statErr := os.Stat(candidate); statErr == nil && info.Mode().IsRegular() {
			target = candidate
		}
	}
	current, readErr := os.Readlink(authLink)
	isLink := readErr == nil
	if !isLink {
		if _, statErr := os.Lstat(authLink); statErr == nil {
			// A managed regular file is left alone; we never create or remove one.
			return managed, nil
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", statErr
		}
	}
	if target == "" {
		if isLink {
			if removeErr := os.Remove(authLink); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				return "", removeErr
			}
		}
		return managed, nil
	}
	if isLink {
		if current == target {
			return managed, nil
		}
		if removeErr := os.Remove(authLink); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return "", removeErr
		}
	}
	if linkErr := os.Symlink(target, authLink); linkErr != nil {
		return "", linkErr
	}
	return managed, nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func writeBridgeWrapper(path string, command []string, env []string) error {
	if len(command) == 0 {
		return errors.New("codex bridge command is empty")
	}
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !envNamePattern.MatchString(key) {
			return fmt.Errorf("codex bridge environment entry is invalid: %q", entry)
		}
		script.WriteString("export " + key + "=" + shellQuote(value) + "\n")
	}
	script.WriteString("exec")
	for _, arg := range command {
		script.WriteString(" " + shellQuote(arg))
	}
	script.WriteString(" \"$@\"\n")
	return os.WriteFile(path, []byte(script.String()), 0o700) //nolint:gosec // private executable wrapper
}

func writeRunner(path, executable string) error {
	script := `#!/bin/sh
parent=$PPID
exec 3<&0
` + shellQuote(executable) + ` "$@" <&3 &
child=$!
while kill -0 "$child" 2>/dev/null; do
	if ! kill -0 "$parent" 2>/dev/null; then
		kill -s KILL -- -$$ 2>/dev/null
		exit 1
	fi
	sleep 0.2
done
wait "$child"
exit $?
`
	return os.WriteFile(path, []byte(script), 0o700) //nolint:gosec // executable supervisor script requires owner execute
}

func sessionConfigPattern() string {
	return fmt.Sprintf("session-%d-*.json", os.Getpid())
}

// Sweep only launch directories whose backend owner PID is proven dead; live
// owners may still be starting a Codex child.
func sweepOrphanConfigs(ctx context.Context, dataDir string) {
	dir := filepath.Join(dataDir, "codex", "configs")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		log.From(ctx).Warn("codex orphan config scan failed", "error", err)
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			var ok bool
			name, ok = strings.CutSuffix(name, ".d")
			if !ok {
				continue
			}
			configPath := filepath.Join(dir, name)
			if _, statErr := os.Stat(configPath); statErr == nil {
				continue
			}
		}
		trimmed, ok := strings.CutPrefix(name, "session-")
		if !ok || !strings.HasSuffix(trimmed, ".json") {
			if entry.IsDir() {
				metaName := strings.TrimSuffix(name, ".d")
				trimmed, ok = strings.CutPrefix(metaName, "session-")
				if !ok || !strings.HasSuffix(trimmed, ".json") {
					continue
				}
			} else {
				continue
			}
		}
		owner, _, ok := strings.Cut(strings.TrimSuffix(trimmed, ".json"), "-")
		pid, err := strconv.Atoi(owner)
		if !ok || err != nil || pid <= 0 {
			continue
		}
		if !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			continue
		}
		path := filepath.Join(dir, strings.TrimSuffix(name, ".d"))
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.From(ctx).Warn("codex orphan launch removal failed", "error", err)
		}
		if err := os.RemoveAll(path + ".d"); err != nil {
			log.From(ctx).Warn("codex orphan private directory removal failed", "error", err)
		}
	}
}
