package serverpanel

import (
	"context"
	"encoding/json"
	"io/fs"
	"testing"

	"github.com/shady2k/nocx/internal/filesystem"
)

type fileSearchFixture struct {
	FileReader
	list func(string) (filesystem.Listing, error)
	read func(string) (filesystem.Content, error)
}

func (f fileSearchFixture) Canonical(_ context.Context, name string) (string, error) {
	return name, nil
}

func (f fileSearchFixture) List(_ context.Context, name string, _ filesystem.Page) (filesystem.Listing, error) {
	return f.list(name)
}

func (f fileSearchFixture) Read(_ context.Context, name string, _ int64) (filesystem.Content, error) {
	return f.read(name)
}

func searchResult(t *testing.T, reader fileSearchFixture, query, mode string) fileSearchResult {
	t.Helper()
	raw, err := json.Marshal(fileSearchArgs{Dir: "/", Query: query, Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	value, failure := runFileSearch(t.Context(), reader, raw)
	result, ok := value.(fileSearchResult)
	if !ok || failure != "" {
		t.Fatalf("search = %+v, %s", value, failure)
	}
	return result
}

func TestPanelFilesNameSearchPrunesVirtualDirectoriesAndMatchesLiteralBracket(t *testing.T) {
	reader := fileSearchFixture{list: func(name string) (filesystem.Listing, error) {
		switch name {
		case "/":
			return filesystem.Listing{Canonical: "/", Entries: []filesystem.Entry{
				{Name: "proc", Path: "/proc", Kind: filesystem.KindDir},
				{Name: "sys", Path: "/sys", Kind: filesystem.KindDir},
				{Name: "dev", Path: "/dev", Kind: filesystem.KindDir},
				{Name: "run", Path: "/run", Kind: filesystem.KindDir},
				{Name: "closed", Path: "/closed", Kind: filesystem.KindDir},
				{Name: "notes", Path: "/notes", Kind: filesystem.KindDir},
			}}, nil
		case "/closed":
			return filesystem.Listing{}, fs.ErrPermission
		case "/notes":
			return filesystem.Listing{Canonical: name, Entries: []filesystem.Entry{
				{Name: "receipt [2026.txt", Path: "/notes/receipt [2026.txt", Kind: filesystem.KindRegular},
			}}, nil
		default:
			t.Fatalf("unexpected listing %s", name)
			return filesystem.Listing{}, fs.ErrNotExist
		}
	}}
	result := searchResult(t, reader, "[2026", "name")
	if len(result.Hits) != 1 || result.Hits[0].Path != "/notes/receipt [2026.txt" || result.Denied != 1 || result.Truncated {
		t.Fatalf("name search = %+v", result)
	}
}

func TestPanelFilesContentSearchKeepsMatchesAfterUnreadableAndChangedEntries(t *testing.T) {
	reader := fileSearchFixture{
		list: func(name string) (filesystem.Listing, error) {
			return filesystem.Listing{Canonical: name, Entries: []filesystem.Entry{
				{Path: "/denied", Kind: filesystem.KindRegular},
				{Path: "/missing", Kind: filesystem.KindRegular},
				{Path: "/changed", Kind: filesystem.KindRegular},
				{Path: "/note", Kind: filesystem.KindRegular},
			}}, nil
		},
		read: func(name string) (filesystem.Content, error) {
			switch name {
			case "/denied":
				return filesystem.Content{}, fs.ErrPermission
			case "/missing":
				return filesystem.Content{}, fs.ErrNotExist
			case "/changed":
				return filesystem.Content{}, &filesystem.ErrNotRegular{Path: name}
			case "/note":
				return filesystem.Content{Canonical: name, Text: "needle\n"}, nil
			default:
				t.Fatalf("unexpected read %s", name)
				return filesystem.Content{}, fs.ErrNotExist
			}
		},
	}
	result := searchResult(t, reader, "needle", "content")
	if len(result.Hits) != 1 || result.Hits[0].Path != "/note" || result.Denied != 1 || result.Truncated {
		t.Fatalf("content search = %+v", result)
	}
}

func TestPanelFilesSearchKeepsMatchesWhenHelperTimesOut(t *testing.T) {
	reader := fileSearchFixture{list: func(name string) (filesystem.Listing, error) {
		if name == "/" {
			return filesystem.Listing{Canonical: "/", Entries: []filesystem.Entry{
				{Name: "note", Path: "/note", Kind: filesystem.KindRegular},
				{Name: "slow", Path: "/slow", Kind: filesystem.KindDir},
			}}, nil
		}
		return filesystem.Listing{}, &filesystem.ErrTimedOut{}
	}}
	result := searchResult(t, reader, "note", "name")
	if len(result.Hits) != 1 || result.Hits[0].Path != "/note" || !result.TimedOut {
		t.Fatalf("timed-out search = %+v", result)
	}
}
