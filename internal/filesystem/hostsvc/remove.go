package hostsvc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/shady2k/nocx/internal/filesystem"
	"github.com/shady2k/nocx/internal/helper/proto"
)

type removalEntry struct {
	name string
	info fs.FileInfo
}

func (s *Service) removeEntry(ctx context.Context, op string, raw json.RawMessage) (any, error) {
	var params proto.FSRemoveParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	name := filepath.Base(params.Path)
	if name == "." || name == ".." || name == string(filepath.Separator) ||
		!filepath.IsAbs(params.Path) || filepath.Clean(params.Path) != params.Path {
		return nil, &badParams{reason: "expected an absolute directory entry"}
	}
	parent, err := s.provider.Canonical(ctx, filepath.Dir(params.Path))
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	plan, entries, err := inspectRemoval(ctx, root, name)
	if err != nil {
		if op == proto.OpRemove && errors.Is(err, fs.ErrNotExist) {
			return nil, &changedSinceRead{params.Path, "entry disappeared after planning"}
		}
		return nil, err
	}
	if op == proto.OpPlanRemove {
		return plan, nil
	}
	if plan.Version != params.Version {
		return nil, &changedSinceRead{params.Path, "entry changed after planning"}
	}
	// Work from the approved leaves upward. Remove refuses non-empty dirs, so
	// entries created after the inspection never become new deletion targets.
	parents := make(map[string]fs.FileInfo)
	for _, entry := range entries {
		if entry.info.IsDir() {
			parents[entry.name] = entry.info
		}
	}
	for _, entry := range slices.Backward(entries) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := removeApprovedEntry(root, entry, parents[filepath.Dir(entry.name)]); err != nil {
			return nil, err
		}
	}
	return true, nil
}

func removeApprovedEntry(root *os.Root, entry removalEntry, parent fs.FileInfo) error {
	// Open a directory handle for the actual unlink. An ancestor changed
	// into a symlink cannot redirect removal to another directory.
	if parent != nil {
		dir, err := root.OpenRoot(filepath.Dir(entry.name))
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		info, err := dir.Stat(".")
		if err != nil {
			return err
		}
		if !os.SameFile(info, parent) {
			return &changedSinceRead{entry.name, "parent changed during removal"}
		}
		root = dir
	}
	name := filepath.Base(entry.name)
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !os.SameFile(info, entry.info) || (!info.IsDir() && entryVersion(info) != entryVersion(entry.info)) {
		return &changedSinceRead{entry.name, "entry changed during removal"}
	}
	return root.Remove(name)
}

func inspectRemoval(ctx context.Context, root *os.Root, name string) (proto.FSRemovePlan, []removalEntry, error) {
	plan := proto.FSRemovePlan{}
	var entries []removalEntry
	hash := sha256.New()
	parent, err := root.Stat(".")
	if err != nil {
		return plan, nil, err
	}
	_, _ = fmt.Fprintf(hash, "%q %s\n", root.Name(), fileIdentity(parent))
	parentDevice, _, _ := strings.Cut(fileIdentity(parent), ":")
	pending := []string{name}
	var pathBytes int
	for len(pending) != 0 {
		if err := ctx.Err(); err != nil {
			return plan, nil, err
		}
		name := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		absolute := filepath.Join(root.Name(), name)
		pathBytes += len(absolute)
		if pathBytes > 128<<10 {
			return plan, nil, &filesystem.ErrTooLargeSize{ObservedBytes: int64(pathBytes), Limit: 128 << 10}
		}
		info, err := root.Lstat(name)
		if err != nil {
			return plan, nil, err
		}
		device, _, _ := strings.Cut(fileIdentity(info), ":")
		if device == "" || device != parentDevice {
			return plan, nil, fs.ErrPermission
		}
		if len(entries) == 0 {
			plan.Mode = uint32(info.Mode())
		}
		plan.Paths = append(plan.Paths, absolute)
		entries = append(entries, removalEntry{name, info})
		_, _ = fmt.Fprintf(hash, "%q %s\n", name, entryVersion(info))
		if info.IsDir() {
			maxEntries := 1024 - len(entries) - len(pending)
			children, err := removalChildren(root, name, info, maxEntries)
			if err != nil {
				return plan, nil, err
			}
			for _, child := range children {
				pending = append(pending, filepath.Join(name, child))
			}
		}
	}
	plan.Version = hex.EncodeToString(hash.Sum(nil))
	return plan, entries, nil
}

func removalChildren(root *os.Root, name string, before fs.FileInfo, maxEntries int) ([]string, error) {
	dir, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	info, err := dir.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, info) || entryVersion(before) != entryVersion(info) {
		return nil, &changedSinceRead{name, "directory changed while planning"}
	}
	children, err := dir.Readdirnames(maxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(children) > maxEntries {
		return nil, &tooLarge{observed: 1025, limit: 1024}
	}
	after, err := dir.Stat()
	if err != nil {
		return nil, err
	}
	if entryVersion(info) != entryVersion(after) {
		return nil, &changedSinceRead{name, "directory changed while planning"}
	}
	sort.Strings(children)
	return children, nil
}

func entryVersion(info fs.FileInfo) string {
	return fmt.Sprintf("%s %d %d %d %d", fileIdentity(info), info.Mode(), info.Size(), info.ModTime().UnixNano(), entryChangeTime(info))
}
