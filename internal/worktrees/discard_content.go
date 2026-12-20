package worktrees

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// discardHashChunk bounds the paths one `git hash-object` call names.
const discardHashChunk = 256

// discardStatusEntry is one `git status --porcelain=v1 -z` record: its XY
// code and path, a directory path ending in "/".
type discardStatusEntry struct {
	code string
	path string
}

// discardContentDigest binds every dirty and ignored path a removal would
// destroy, not only the names a dry run prints: each status record's code
// and path, every file inside an ignored or untracked directory walked file
// by file, each regular file's content identity from `git hash-object
// --no-filters` (no -w, so nothing is written and no clean filter runs), each
// symlink's target, and the staged blobs. Any read failure is an error.
func discardContentDigest(ctx context.Context, ports discardPorts, worktree string, entries []discardStatusEntry) (string, error) {
	var lines, files []string
	identity := map[string]string{}
	record := func(code, path string, info fs.FileInfo) error {
		switch {
		case info == nil:
			lines = append(lines, code+"\x1f"+path+"\x1fabsent")
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(filepath.Join(worktree, path))
			if err != nil {
				return fmt.Errorf("read the link %s: %w", path, err)
			}
			lines = append(lines, code+"\x1f"+path+"\x1flink:"+target)
		case info.Mode().IsRegular():
			lines = append(lines, code+"\x1f"+path+"\x1fblob:")
			files = append(files, path)
		default:
			lines = append(lines, code+"\x1f"+path+"\x1fspecial:"+info.Mode().Type().String())
		}
		return nil
	}
	for _, entry := range entries {
		path := strings.TrimSuffix(entry.path, "/")
		info, err := os.Lstat(filepath.Join(worktree, path))
		if errors.Is(err, fs.ErrNotExist) {
			if err := record(entry.code, path, nil); err != nil {
				return "", err
			}
			continue
		}
		if err != nil {
			return "", fmt.Errorf("inspect %s: %w", path, err)
		}
		if !info.IsDir() {
			if err := record(entry.code, path, info); err != nil {
				return "", err
			}
			continue
		}
		walkErr := filepath.WalkDir(filepath.Join(worktree, path), func(full string, child fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if child.IsDir() {
				return nil
			}
			relative, err := filepath.Rel(worktree, full)
			if err != nil {
				return err
			}
			relative = filepath.ToSlash(relative)
			if retireSavedKnownLocalPath(relative) {
				return nil
			}
			childInfo, err := child.Info()
			if err != nil {
				return err
			}
			return record(entry.code, relative, childInfo)
		})
		if walkErr != nil {
			return "", fmt.Errorf("walk %s: %w", path, walkErr)
		}
	}
	for start := 0; start < len(files); start += discardHashChunk {
		chunk := files[start:min(len(files), start+discardHashChunk)]
		output, err := ports.git(ctx, worktree, nil, append([]string{"hash-object", "--no-filters", "--"}, chunk...)...)
		if err != nil {
			return "", fmt.Errorf("hash the dirty files: %w", err)
		}
		hashes := strings.Fields(output)
		if len(hashes) != len(chunk) {
			return "", fmt.Errorf("hashing %d dirty files returned %d identities", len(chunk), len(hashes))
		}
		for index, path := range chunk {
			identity[path] = hashes[index]
		}
	}
	for index, line := range lines {
		if strings.HasSuffix(line, "\x1fblob:") {
			path := strings.SplitN(line, "\x1f", 3)[1]
			lines[index] = line + identity[path]
		}
	}
	staged, err := ports.git(ctx, worktree, nil, "diff", "--cached", "--raw", "-z", "--no-abbrev", "--no-renames")
	if err != nil {
		return "", fmt.Errorf("read the staged changes: %w", err)
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\x00" + staged))
	return hex.EncodeToString(sum[:]), nil
}

// discardNestedRefusal refuses a checkout that holds another Git checkout or
// repository anywhere inside it, since a forced removal deletes it
// recursively: any `.git` entry below the checkout root, and any checkout
// the canonical clone registers under it.
func discardNestedRefusal(worktree string, checkouts []discardCheckout) (string, error) {
	inside := filepath.Clean(worktree) + string(filepath.Separator)
	for _, checkout := range checkouts {
		if strings.HasPrefix(filepath.Clean(checkout.path)+string(filepath.Separator), inside) && !sameDiscardPath(checkout.path, worktree) {
			return fmt.Sprintf("another checkout, %s, is inside the checkout; a forced removal would delete it", checkout.path), nil
		}
	}
	root := filepath.Join(worktree, ".git")
	nested := ""
	err := filepath.WalkDir(worktree, func(full string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() != ".git" {
			return nil
		}
		if full == root {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		nested = full
		return filepath.SkipAll
	})
	if err != nil {
		return "", fmt.Errorf("look for nested repositories in %s: %w", worktree, err)
	}
	if nested != "" {
		return fmt.Sprintf("%s is another Git checkout or repository inside the checkout; a forced removal would delete it", filepath.Dir(nested)), nil
	}
	return "", nil
}
