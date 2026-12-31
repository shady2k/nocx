package completion

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/shady2k/nocx/internal/proc"
	"github.com/shady2k/nocx/internal/remoteprobe"
)

// localCompletionDeadline bounds the whole local completion process group.
// It is a group deadline, not a read deadline: internal/proc terminates and
// reaps everything the shell spawned, so a slow completion function cannot
// outlive the answer the user already replaced.
const localCompletionDeadline = 2 * time.Second

// maxConcurrentLocalProbes bounds the native completion shell processes that
// may run at once. It mirrors the remote slot bound: a keystroke burst or a
// slow completion function must not spawn an unbounded number of shells.
const maxConcurrentLocalProbes = 2

// LocalCompleter resolves completion locally, against the backend's own
// filesystem and — when the target session's shell is known — through a
// separate native shell outside the interactive PTY. It is the local
// implementation of Completer; on a remote session the SSHCompleter answers
// instead, so a local path is never offered inside an SSH tab.
type LocalCompleter struct {
	lookupShell  func(string) (string, error)
	runJob       func(context.Context, proc.Job) (proc.Output, error)
	generateRand func() (string, error)
	supervisor   proc.Supervisor
	slots        chan struct{}
}

func NewLocal() *LocalCompleter {
	return &LocalCompleter{
		lookupShell:  exec.LookPath,
		generateRand: defaultGenerateRand,
		slots:        make(chan struct{}, maxConcurrentLocalProbes),
	}
}

// Complete implements Completer for the local filesystem.
//
// A Request with a known Shell runs that shell's completion machinery in its
// own process group, using the same fixed script and framed output the remote
// tier uses. A missing shell or an unsupported family keeps the filesystem
// fallback rather than inventing an error: a pane whose shell binary went away
// is still a terminal.
func (c *LocalCompleter) Complete(ctx context.Context, req Request) (*Response, error) {
	if ctx.Err() != nil {
		return emptyResponse(localContextReason(ctx.Err())), nil
	}

	if family := shellFamily(req.Shell); family != "" {
		if resp, ok := c.completeNative(ctx, req, family); ok {
			return resp, nil
		}
	}
	return c.completeLegacy(ctx, req)
}

func (c *LocalCompleter) completeLegacy(ctx context.Context, req Request) (*Response, error) {
	if ctx.Err() != nil {
		return emptyResponse(localContextReason(ctx.Err())), nil
	}

	text := tokenAt(req.Line, req.Pos)
	if text == "" {
		return emptyResponse(""), nil
	}

	limit := clampCompletionLimit(req.Limit)

	candidates, completed := completeLocalPathContext(ctx, text, req.Cwd, limit)
	if !completed {
		return emptyResponse("cancelled"), nil
	}
	return &Response{Candidates: candidates}, nil
}

func (c *LocalCompleter) completeNative(ctx context.Context, req Request, family string) (*Response, bool) {
	lookup := c.lookupShell
	if lookup == nil {
		lookup = exec.LookPath
	}
	if _, err := lookup(family); err != nil {
		return nil, false
	}
	shPath, err := lookup("sh")
	if err != nil {
		return nil, false
	}
	if c.slots != nil {
		select {
		case c.slots <- struct{}{}:
			defer func() { <-c.slots }()
		case <-ctx.Done():
			return emptyResponse(localContextReason(ctx.Err())), true
		}
	}
	nonceFn := c.generateRand
	if nonceFn == nil {
		nonceFn = defaultGenerateRand
	}
	nonce, err := nonceFn()
	if err != nil {
		return emptyResponse("completion unavailable"), true
	}
	limit := clampCompletionLimit(req.Limit)
	command := remoteprobe.CompletionCommandForShell(req.Cwd, req.Line, req.Pos, limit, nonce, family)
	run := c.runJob
	if run == nil {
		sup := c.supervisor
		run = func(ctx context.Context, job proc.Job) (proc.Output, error) {
			return sup.Run(ctx, job)
		}
	}
	out, runErr := run(ctx, proc.Job{
		Argv:     []string{shPath, "-c", command},
		Env:      localProbeEnv(),
		Deadline: localCompletionDeadline,
		MaxBytes: remoteprobe.MaxOutputBytes,
	})
	if runErr != nil {
		switch {
		case errors.Is(runErr, context.Canceled), errors.Is(ctx.Err(), context.Canceled):
			return emptyResponse("cancelled"), true
		case errors.Is(runErr, proc.ErrDeadline), errors.Is(runErr, context.DeadlineExceeded), errors.Is(ctx.Err(), context.DeadlineExceeded):
			return emptyResponse("timed out"), true
		case errors.Is(runErr, proc.ErrOutputBound):
			return &Response{Candidates: []Candidate{}, Truncated: true, Reason: "completion output too large"}, true
		}
		// A non-zero exit from the shell script may still have printed a
		// complete frame; only a complete frame is allowed to become rows.
		if resp := parseCompletionOutput(out.Stdout, nonce, limit); len(resp.Candidates) > 0 || resp.Truncated {
			return resp, true
		}
		return emptyResponse("completion unavailable"), true
	}
	return parseCompletionOutput(out.Stdout, nonce, limit), true
}

// localProbeEnv is the bounded environment a local completion probe runs
// with. It deliberately carries no startup hooks (BASH_ENV, ENV, ZDOTDIR),
// no exported bash functions (BASH_FUNC_*) and no shell-control variables
// (IFS, CDPATH, GLOBIGNORE) that could turn the fixed script into the user's
// shell; the target shell's own completion machinery still gets HOME and
// PATH, which is what completion functions actually need.
func localProbeEnv() []string {
	allowed := map[string]bool{
		"PATH":     true,
		"HOME":     true,
		"USER":     true,
		"LOGNAME":  true,
		"SHELL":    true,
		"TMPDIR":   true,
		"LANG":     true,
		"LC_ALL":   true,
		"LC_CTYPE": true,
		"TERM":     true,
	}
	var env []string
	for _, kv := range os.Environ() {
		name, _, ok := strings.Cut(kv, "=")
		if ok && allowed[name] {
			env = append(env, kv)
		}
	}
	return env
}

func clampCompletionLimit(limit int) int {
	if limit < 1 {
		return 50
	}
	if limit > 200 {
		return 200
	}
	return limit
}

// shellFamily maps a target shell's recorded name or path to the family the
// fixed completion dispatcher can run. Unknown shells return "" so callers
// keep the standard fallback instead of guessing.
func shellFamily(shell string) string {
	name := strings.TrimPrefix(filepath.Base(strings.TrimSpace(shell)), "-")
	switch name {
	case "bash", "zsh", "fish":
		return name
	default:
		return ""
	}
}

// tokenAt extracts the word at pos in the line. Whitespace and shell control
// characters delimit the word. Returns "" when pos is at a boundary.
func tokenAt(line string, pos int) string {
	if pos < 0 || pos > len(line) {
		return ""
	}
	// Walk back from pos to find word start.
	from := pos
	for from > 0 && !isTokenBoundary(line[from-1]) {
		from--
	}
	// Walk forward from pos to find word end.
	to := pos
	for to < len(line) && !isTokenBoundary(line[to]) {
		to++
	}
	return line[from:to]
}

func isTokenBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '|', '&', ';', '(', ')', '<', '>', '"', '\'', '`':
		return true
	}
	return false
}

func emptyResponse(reason string) *Response {
	return &Response{Candidates: []Candidate{}, Reason: reason}
}

// localContextReason names a done context on the completion response: a
// deadline is a timeout, anything else is a withdrawal.
func localContextReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	return "cancelled"
}

// ── local path completion (mirrors ws_fs_complete.go) ────────────────────

// completeLocalPathContext walks the directory the text points into and stops
// the moment ctx is done: a renderer that supersedes a keystroke withdraws the
// request (rpc.cancel), and the walk must not outlive it. The bool is false
// exactly when the walk was abandoned, so a cancelled call is never mistaken
// for a directory with nothing in it.
func completeLocalPathContext(ctx context.Context, text, cwd string, limit int) ([]Candidate, bool) {
	if err := ctx.Err(); err != nil {
		return []Candidate{}, false
	}
	if text == "" {
		return []Candidate{}, true
	}

	base, rest, ok := resolvePathBase(text, cwd)
	if !ok {
		return []Candidate{}, true
	}

	dir, prefix := splitDirPrefix(rest)
	if prefix == "." || prefix == ".." {
		dir = filepath.Join(dir, prefix)
		prefix = ""
	}

	entries, err := os.ReadDir(filepath.Join(base, dir))
	if err != nil {
		return []Candidate{}, true
	}
	if err := ctx.Err(); err != nil {
		return []Candidate{}, false
	}

	showHidden := strings.HasPrefix(prefix, ".")
	out := make([]Candidate, 0, minInt(limit, len(entries)))
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return []Candidate{}, false
		}
		name := e.Name()
		if prefix != "" && !strings.HasPrefix(name, prefix) {
			continue
		}
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			if target, err := os.Stat(filepath.Join(base, dir, name)); err == nil {
				isDir = target.IsDir()
			}
		}
		out = append(out, Candidate{
			Name:   name,
			Path:   filepath.Join(base, dir, name),
			Source: "path",
			IsDir:  isDir,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, true
}

func resolvePathBase(text, cwd string) (base, rest string, ok bool) {
	if strings.HasPrefix(text, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", false
		}
		if text == "~" {
			return home, "", true
		}
		if !strings.HasPrefix(text, "~/") {
			return "", "", false
		}
		return home, text[2:], true
	}
	if strings.HasPrefix(text, "/") {
		return "/", strings.TrimPrefix(text, "/"), true
	}
	if cwd == "" {
		return "", "", false
	}
	return cwd, text, true
}

func splitDirPrefix(rest string) (dir, prefix string) {
	if rest == "" {
		return "", ""
	}
	if i := strings.LastIndex(rest, "/"); i >= 0 {
		return rest[:i], rest[i+1:]
	}
	return "", rest
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
