package serverpanel

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/shady2k/nocx/internal/filesystem"
)

type fileSearchArgs struct {
	Dir       string `json:"dir"`
	Query     string `json:"query"`
	Mode      string `json:"mode"`
	MatchCase bool   `json:"matchCase"`
}

type fileSearchHit struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	Text string `json:"text,omitempty"`
}

type fileSearchResult struct {
	Hits      []fileSearchHit `json:"hits"`
	Truncated bool            `json:"truncated"`
	TimedOut  bool            `json:"timedOut"`
	Denied    int             `json:"denied"`
}

func runFileSearch(ctx context.Context, files FileReader, raw json.RawMessage) (any, Failure) {
	var args fileSearchArgs
	if !decodeFrame(raw, &args, "dir", "query", "mode", "matchCase") ||
		!validPanelPath(args.Dir) || len(args.Query) > 4096 || strings.ContainsAny(args.Query, "\x00\r\n") {
		return nil, FailureUnsupported
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return nil, FailureUnsupported
	}
	reader, ok := files.(filesystem.TreeReader)
	if !ok {
		return nil, FailureHelperUnavailable
	}
	result := fileSearchResult{Hits: []fileSearchHit{}}
	var bytes int
	add := func(hit fileSearchHit) error {
		row, err := json.Marshal(hit)
		if err != nil {
			return err
		}
		bytes += len(row) + 1
		if len(result.Hits) == 500 || bytes > 512<<10 {
			result.Truncated = true
			return filesystem.ErrStopWalk
		}
		result.Hits = append(result.Hits, hit)
		return nil
	}
	options := filesystem.TreeWalkOptions{
		SkipDir: panelSearchSkipsDir,
		SkipError: func(err error) bool {
			if errors.Is(err, fs.ErrPermission) {
				result.Denied++
				return true
			}
			_, notRegular := errors.AsType[*filesystem.ErrNotRegular](err)
			_, notDir := errors.AsType[*filesystem.ErrNotDir](err)
			return errors.Is(err, fs.ErrNotExist) || notRegular || notDir
		},
	}
	var err error
	switch args.Mode {
	case "name":
		if !args.MatchCase {
			query = strings.ToLower(query)
		}
		_, patternErr := path.Match(query, "")
		glob := patternErr == nil && strings.ContainsAny(query, "*?[")
		_, err = filesystem.WalkTree(ctx, reader, args.Dir, options, func(entry filesystem.Entry) error {
			name := entry.Name
			if !args.MatchCase {
				name = strings.ToLower(name)
			}
			match := strings.Contains(name, query)
			if glob {
				match, _ = path.Match(query, name)
			}
			if match {
				return add(fileSearchHit{Path: entry.Path})
			}
			return nil
		})
	case "content":
		query = regexp.QuoteMeta(query)
		if !args.MatchCase {
			query = "(?i)" + query
		}
		_, err = filesystem.SearchTree(ctx, reader, args.Dir, regexp.MustCompile(query), options, func(match filesystem.Match) error {
			return add(fileSearchHit{Path: match.Path, Line: match.Line, Text: match.Text})
		})
	default:
		return nil, FailureUnsupported
	}
	_, helperTimedOut := errors.AsType[*filesystem.ErrTimedOut](err)
	if !errors.Is(ctx.Err(), context.Canceled) && (errors.Is(err, context.DeadlineExceeded) || helperTimedOut) {
		result.TimedOut = true
		err = nil
	}
	return fileValue(result, err)
}

func panelSearchSkipsDir(name string) bool {
	switch strings.SplitN(strings.TrimPrefix(path.Clean(name), "/"), "/", 2)[0] {
	case "proc", "sys", "dev", "run":
		return true
	default:
		return false
	}
}
