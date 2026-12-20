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
	"strconv"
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
	var records []discardContentRecord
	var files []int
	record := func(code, path string, info fs.FileInfo) error {
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := ports.readlink(filepath.Join(worktree, path))
			if err != nil {
				return fmt.Errorf("read the link %s: %w", path, err)
			}
			records = append(records, discardContentRecord{code, path, "link", target})
		case info.Mode().IsRegular():
			files = append(files, len(records))
			records = append(records, discardContentRecord{code, path, "blob", ""})
		default:
			records = append(records, discardContentRecord{code, path, "special", info.Mode().Type().String()})
		}
		return nil
	}
	for _, entry := range entries {
		path := strings.TrimSuffix(entry.path, "/")
		info, err := os.Lstat(filepath.Join(worktree, path))
		if errors.Is(err, fs.ErrNotExist) {
			records = append(records, discardContentRecord{entry.code, path, "absent", ""})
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
		prefix := filepath.Clean(worktree) + string(filepath.Separator)
		walkErr := filepath.Walk(filepath.Join(worktree, path), func(full string, child fs.FileInfo, err error) error {
			if err != nil {
				return err
			}
			relative := filepath.ToSlash(strings.TrimPrefix(full, prefix))
			if child.IsDir() || retireSavedKnownLocalPath(relative) {
				return nil
			}
			return record(entry.code, relative, child)
		})
		if walkErr != nil {
			return "", fmt.Errorf("walk %s: %w", path, walkErr)
		}
	}
	for start := 0; start < len(files); start += discardHashChunk {
		chunk := files[start:min(len(files), start+discardHashChunk)]
		args := []string{"hash-object", "--no-filters", "--"}
		for _, index := range chunk {
			args = append(args, records[index].path)
		}
		output, err := ports.git(ctx, worktree, nil, args...)
		if err != nil {
			return "", fmt.Errorf("hash the dirty files: %w", err)
		}
		hashes := strings.Fields(output)
		if len(hashes) != len(chunk) {
			return "", fmt.Errorf("hashing %d dirty files returned %d identities", len(chunk), len(hashes))
		}
		for position, index := range chunk {
			records[index].identity = hashes[position]
		}
	}
	staged, err := ports.git(ctx, worktree, nil, "diff", "--cached", "--raw", "-z", "--no-abbrev", "--no-renames")
	if err != nil {
		return "", fmt.Errorf("read the staged changes: %w", err)
	}
	return discardEncodeContent(records, staged), nil
}

// discardContentRecord is one bound path: its status code, kind (blob,
// link, special or absent) and identity (blob hash, link target or mode).
type discardContentRecord struct {
	code, path, kind, identity string
}

// discardEncodeContent hashes the records sorted by path bytes, each field
// length-prefixed, so no byte inside a path or link target can move a field
// boundary, followed by the staged diff.
func discardEncodeContent(records []discardContentRecord, staged string) string {
	sort.Slice(records, func(i, j int) bool {
		if records[i].path != records[j].path {
			return records[i].path < records[j].path
		}
		return records[i].code < records[j].code
	})
	var encoded []byte
	field := func(value string) {
		encoded = append(strconv.AppendInt(encoded, int64(len(value)), 10), ':')
		encoded = append(append(encoded, value...), ',')
	}
	for _, record := range records {
		field(record.code)
		field(record.path)
		field(record.kind)
		field(record.identity)
	}
	field(staged)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// discardNestedRefusal refuses a checkout that holds another Git checkout or
// repository anywhere inside it, since a forced removal deletes it
// recursively: any `.git` entry below the checkout root, matched
// case-insensitively because a case-insensitive filesystem resolves `.GIT`
// to the same directory; any bare repository (a HEAD file beside objects/
// and refs/ directories); and any checkout the canonical clone registers
// under it.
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
		switch {
		case full == root:
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case strings.EqualFold(entry.Name(), ".git"):
			nested = filepath.Dir(full)
			return filepath.SkipAll
		case entry.IsDir() && full != worktree && discardBareRepository(full):
			nested = full
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("look for nested repositories in %s: %w", worktree, err)
	}
	if nested != "" {
		return fmt.Sprintf("%s is another Git checkout or repository inside the checkout; a forced removal would delete it", nested), nil
	}
	return "", nil
}

// discardBareRepository applies Git's repository layout test to a
// directory: a HEAD file beside objects/ and refs/ directories. HEAD may
// be a symlink (core.preferSymlinkRefs), so a link counts as a HEAD file.
func discardBareRepository(directory string) bool {
	head, err := os.Lstat(filepath.Join(directory, "HEAD"))
	if err != nil || (!head.Mode().IsRegular() && head.Mode()&os.ModeSymlink == 0) {
		return false
	}
	for _, name := range []string{"objects", "refs"} {
		if info, err := os.Lstat(filepath.Join(directory, name)); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}
