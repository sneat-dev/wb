package worktrees

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

// RepairMissingRegistrationOptions selects exactly one absent detached checkout.
// This is registration repair, never checkout, branch, ref, or Work Log cleanup.
type RepairMissingRegistrationOptions struct {
	ProjectsRoot  string
	Repository    string
	Worktree      string
	Apply         bool
	ports         missingRegistrationIO
	beforeRecheck func() // deterministic native race fixture; nil in production
}

// MissingRegistrationRepair is the private recovery receipt and dry-run proof.
type MissingRegistrationRepair struct {
	SchemaVersion  int               `json:"schema_version"`
	ObservedAt     time.Time         `json:"observed_at"`
	Actor          AgentIdentity     `json:"actor"`
	Initiator      string            `json:"initiator,omitempty"`
	CommonIdentity [2]uint64         `json:"common_device_inode"`
	AdminIdentity  [2]uint64         `json:"admin_device_inode"`
	Repository     string            `json:"repository"`
	Worktree       string            `json:"worktree"`
	Admin          string            `json:"admin"`
	Head           string            `json:"head"`
	Target         string            `json:"target"`
	TargetHead     string            `json:"target_head"`
	HistoryHeads   []string          `json:"history_heads"`
	Metadata       map[string]string `json:"metadata_sha256"`
	Applied        bool              `json:"applied"`
	Archive        string            `json:"archive,omitempty"`
	Recovery       string            `json:"recovery,omitempty"`
}

type missingRegistrationSnapshot struct {
	files      map[string][]byte
	identities map[string]os.FileInfo
}

// RepairMissingRegistration quarantines one exact Git registration only after
// fresh ancestry, cached-index, claim and descriptor proofs. Unrecognized admin
// content is refused. Historical working/untracked bytes are unknown; this verb
// does not assert that a vanished physical checkout was clean or recover it.
func RepairMissingRegistration(ctx context.Context, options RepairMissingRegistrationOptions) (MissingRegistrationRepair, error) {
	var result MissingRegistrationRepair
	ports := options.ports.defaults()
	// A caller-selected alternate index/common object store would make Git's
	// cached-entry proof refer to different metadata. Refuse rather than infer.
	for _, name := range []string{"GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE"} {
		if _, present := os.LookupEnv(name); present {
			return result, fmt.Errorf("registration repair refuses alternate Git routing: %s", name)
		}
	}
	if !filepath.IsAbs(options.Repository) || !filepath.IsAbs(options.Worktree) || filepath.Clean(options.Repository) != options.Repository || filepath.Clean(options.Worktree) != options.Worktree {
		return result, fmt.Errorf("repository and registered path must be exact clean absolute paths")
	}
	canonical, err := openCanonicalRepository(options.Repository)
	if err != nil {
		return result, err
	}
	defer canonical.close()
	lock, err := acquireRepositoryRegistrationLock(canonical, time.Now, time.Sleep)
	if err != nil {
		return result, err
	}
	defer func() { _ = lock.release() }()
	resolution, err := ports.resolve(options.ProjectsRoot)
	if err != nil {
		return result, err
	}
	if err := missingRegistrationAbsent(options.Worktree); err != nil {
		return result, err
	}
	missingParent, err := ports.openParent(filepath.Dir(options.Worktree), false)
	if err != nil {
		return result, err
	}
	defer func() { _ = missingParent.Close() }()
	registry, err := gitCanonical(ctx, canonical, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return result, err
	}
	entries, err := parseSourceRegistry(registry)
	if err != nil {
		return result, err
	}
	var selected *sourceRegistration
	for i := range entries {
		if entries[i].path == options.Worktree {
			selected = &entries[i]
		}
	}
	if selected == nil || !selected.detached || selected.branch != "" {
		return result, fmt.Errorf("selected path is not a registered detached worktree")
	}
	registrations, err := ports.openDirectory(int(canonical.common.Fd()), "worktrees", "wb-repair-registrations", "open Git registrations")
	if err != nil {
		return result, err
	}
	defer func() { _ = registrations.Close() }()
	names, err := ports.readNames(registrations)
	if err != nil {
		return result, err
	}
	var admin *os.File
	var adminName string
	for _, name := range names {
		if !validSafeSegment(name) {
			return result, fmt.Errorf("unsafe Git registration name")
		}
		candidate, openErr := ports.openDirectory(int(registrations.Fd()), name, "wb-repair-registration", "open Git registration")
		if openErr != nil {
			return result, openErr
		}
		pointer, readErr := ports.readPointer(candidate, "gitdir")
		if readErr != nil {
			_ = candidate.Close()
			return result, readErr
		}
		if strings.TrimSpace(string(pointer)) == filepath.Join(options.Worktree, ".git") {
			if admin != nil {
				_ = candidate.Close()
				_ = admin.Close()
				return result, fmt.Errorf("ambiguous Git admin pointer")
			}
			admin, adminName = candidate, name
		} else {
			_ = candidate.Close()
		}
	}
	if admin == nil {
		return result, fmt.Errorf("selected Git admin registration unavailable")
	}
	defer func() { _ = admin.Close() }()
	commonID, err := ports.identity(int(canonical.root.Fd()), ".git")
	if err != nil {
		return result, err
	}
	adminID, err := ports.identity(int(registrations.Fd()), adminName)
	if err != nil {
		return result, err
	}
	result = MissingRegistrationRepair{SchemaVersion: 1, ObservedAt: time.Now().UTC(), Actor: CurrentIdentity(), Initiator: MutationInitiator(), CommonIdentity: [2]uint64{commonID.Device(), commonID.Inode()}, AdminIdentity: [2]uint64{adminID.Device(), adminID.Inode()}, Repository: options.Repository, Worktree: options.Worktree, Admin: filepath.Join(options.Repository, ".git", "worktrees", adminName), Target: "origin/main"}
	snapshot, err := ports.snapshot(admin)
	if err != nil {
		return result, err
	}
	head := strings.TrimSpace(string(snapshot.files["HEAD"]))
	if head != selected.head {
		return result, fmt.Errorf("detached HEAD is unavailable or contradicts Git registry")
	}
	if strings.TrimSpace(string(snapshot.files["commondir"])) != "../.." {
		return result, fmt.Errorf("Git common directory identity is unsupported")
	}
	if strings.TrimSpace(string(snapshot.files["gitdir"])) != filepath.Join(options.Worktree, ".git") {
		return result, fmt.Errorf("Git admin pointer changed")
	}
	result.Head = head
	result.Metadata = map[string]string{}
	for name, content := range snapshot.files {
		hash := sha256.Sum256(content)
		result.Metadata[name] = hex.EncodeToString(hash[:])
	}
	// An explicit refspec and fetch failure propagation prevent cached refs or
	// absorbed content from authorizing repair. No branch or target checkout moves.
	if _, err := gitCanonical(ctx, canonical, "fetch", "--no-tags", "--no-write-fetch-head", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return result, err
	}
	result.TargetHead, err = gitCanonicalRawHistory(ctx, canonical, "rev-parse", "--verify", "refs/remotes/origin/main^{commit}")
	if err != nil {
		return result, err
	}
	result.TargetHead = strings.TrimSpace(result.TargetHead)
	result.HistoryHeads, err = missingRegistrationHistoryHeads(snapshot, head)
	if err != nil {
		return result, err
	}
	for _, historyHead := range result.HistoryHeads {
		if _, err := gitCanonicalRawHistory(ctx, canonical, "merge-base", "--is-ancestor", historyHead, result.TargetHead); err != nil {
			return result, fmt.Errorf("retained registration history is not proved raw-contained in fresh origin/main: %w", err)
		}
	}
	recheck := func() error {
		if err := canonical.validate(); err != nil {
			return err
		}
		if !directoryEntryStillMatches(canonical.common, "worktrees", registrations) || !directoryEntryStillMatches(registrations, adminName, admin) {
			return fmt.Errorf("Git registration identity moved")
		}
		if !directoryStillMatches(filepath.Dir(options.Worktree), missingParent) {
			return fmt.Errorf("registered path parent identity moved")
		}
		if err := missingRegistrationAbsent(options.Worktree); err != nil {
			return err
		}
		if absent, err := ports.absentAt(int(missingParent.Fd()), filepath.Base(options.Worktree)); err != nil || !absent {
			return fmt.Errorf("registered checkout reappeared: %v", err)
		}
		for _, layout := range resolution.Read {
			claim, err := activeWorkLogClaimAtPathForRepair(layout.Home, options.Worktree)
			if err != nil {
				return fmt.Errorf("cannot prove absent active claim: %w", err)
			}
			if claim != nil {
				return fmt.Errorf("selected path retains an active Work Log claim; preserve and recover it")
			}
		}
		current, err := ports.snapshot(admin)
		if err != nil {
			return err
		}
		if !sameMissingRegistrationSnapshot(snapshot, current) {
			return fmt.Errorf("Git registration metadata changed")
		}
		target, err := gitCanonicalRawHistory(ctx, canonical, "rev-parse", "--verify", "refs/remotes/origin/main^{commit}")
		if err != nil || strings.TrimSpace(target) != result.TargetHead {
			return fmt.Errorf("fresh target identity changed: %v", err)
		}
		// Read only: Git uses the selected retained admin index, not the canonical
		// index. Revalidate exact metadata afterwards; no optional index locks/writes.
		if _, err := ports.indexGit(ctx, canonical.path, "--no-optional-locks", "--git-dir="+result.Admin, "--work-tree="+options.Worktree, "diff-index", "--cached", "--quiet", head, "--"); err != nil {
			return fmt.Errorf("selected cached index is dirty or unavailable: %w", err)
		}
		staged, err := ports.indexGit(ctx, canonical.path, "--no-optional-locks", "--git-dir="+result.Admin, "ls-files", "--stage", "-z")
		if err != nil {
			return fmt.Errorf("selected index entries unavailable: %w", err)
		}
		tree, err := gitCanonicalRawHistory(ctx, canonical, "ls-tree", "--full-tree", "-r", "-z", head)
		if err != nil {
			return err
		}
		if !missingRegistrationIndexMatchesTree(staged, tree) {
			return fmt.Errorf("selected cached index entries do not equal detached HEAD")
		}

		current, err = ports.snapshot(admin)
		if err != nil {
			return err
		}
		if !sameMissingRegistrationSnapshot(snapshot, current) {
			return fmt.Errorf("Git metadata changed during index proof")
		}
		return nil
	}
	if err := recheck(); err != nil {
		return result, err
	}
	if !options.Apply {
		return result, nil
	}
	// Archive is on the common directory's filesystem, outside its worktrees
	// namespace, so no-replace rename preserves every original metadata byte.
	archiveRoot, err := ports.privateChild(canonical.common, "wb-missing-registration-recovery", true)
	if err != nil {
		return result, err
	}
	defer func() { _ = archiveRoot.Close() }()
	archiveName := adminName + "-" + time.Now().UTC().Format("20060102T150405.000000000Z")
	archive, err := ports.privateChild(archiveRoot, archiveName, true)
	if err != nil {
		return result, err
	}
	defer func() { _ = archive.Close() }()
	result.Archive = filepath.Join(options.Repository, ".git", "wb-missing-registration-recovery", archiveName, "registration")
	result.Recovery = "Preserved registration metadata; historical checkout bytes unknown. Inspect receipt and restore registration only after validating absent original slot and path. No refs or Work Logs were removed."
	if err := writeJSONImmutableAt(archive, "before.json", result, false); err != nil {
		return result, err
	}

	// Independent pre-mutation content copy leaves recovery evidence even if a
	// failed move or changed registration must be investigated without retrying.
	for name, content := range snapshot.files {
		if err := writeBytesImmutableAt(archive, strings.ReplaceAll(name, "/", "-"), content, 0600, false); err != nil {
			return result, err
		}
	}
	if err := ports.sync(archive); err != nil {
		return result, err
	}
	if err := ports.sync(archiveRoot); err != nil {
		return result, err
	}
	if err := ports.sync(canonical.common); err != nil {
		return result, err
	}
	if options.beforeRecheck != nil {
		options.beforeRecheck()
	}
	authorize := func() error {
		if !directoryEntryStillMatches(canonical.common, "wb-missing-registration-recovery", archiveRoot) || !directoryEntryStillMatches(archiveRoot, archiveName, archive) {
			return fmt.Errorf("recovery archive identity changed")
		}
		return recheck()
	}
	moved, err := ports.move(registrations, adminName, archive, "registration", admin, authorize)
	if err != nil {
		if moved != nil {
			_ = moved.Close()
		}
		return result, fmt.Errorf("registration repair refused; recovery evidence %s: %w", result.Archive, err)
	}
	defer func() { _ = moved.Close() }()
	after, readErr := ports.snapshot(moved)
	if readErr != nil || !sameMissingRegistrationSnapshot(snapshot, after) {
		restored, restoreErr := ports.move(archive, "registration", registrations, adminName, moved, nil)
		if restored != nil {
			_ = restored.Close()
		}
		return result, fmt.Errorf("metadata changed at move; registration restore result %v; recovery %s: %v", restoreErr, result.Archive, readErr)
	}
	result.Applied = true
	if err := writeJSONImmutableAt(archive, "applied.json", result, false); err != nil {
		return result, fmt.Errorf("registration retained at %s; final receipt failed: %w", result.Archive, err)
	}

	if err := ports.sync(registrations); err != nil {
		return result, err
	}
	if err := ports.sync(archive); err != nil {
		return result, err
	}
	return result, nil
}

func missingRegistrationAbsent(path string) error {
	// Resolving the real parent rejects aliases, including /tmp on macOS, while
	// Lstat rejects a symlink at the missing endpoint rather than following it.
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil || parent != filepath.Dir(path) {
		return fmt.Errorf("registered path parent is unavailable or aliased: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("registered path is present or unavailable: %v", err)
	}
	return nil
}

func readMissingRegistrationSnapshot(admin *os.File) (missingRegistrationSnapshot, error) {
	return readMissingRegistrationSnapshotWithIO(admin, missingRegistrationMetadataIO{}.defaults())
}

func readMissingRegistrationSnapshotWithIO(admin *os.File, ports missingRegistrationMetadataIO) (missingRegistrationSnapshot, error) {
	out := missingRegistrationSnapshot{files: map[string][]byte{}, identities: map[string]os.FileInfo{}}
	// Open a new descriptor for each scan (Readdir offsets must not be shared).
	directory, err := ports.openDirectory(int(admin.Fd()), ".", "wb-repair-snapshot", "open retained Git admin")
	if err != nil {
		return out, err
	}
	defer func() { _ = directory.Close() }()
	names, err := ports.readNames(directory)
	if err != nil {
		return out, err
	}
	sort.Strings(names)
	for _, name := range names {
		if name == "refs" {
			refs, err := ports.openDirectory(int(admin.Fd()), name, "wb-repair-refs", "open retained private refs")
			if err != nil {
				return out, err
			}
			children, err := ports.readNames(refs)
			info, statErr := ports.stat(refs)
			_ = refs.Close()
			if err != nil || statErr != nil || len(children) != 0 {
				return out, fmt.Errorf("private Git refs are present or unavailable")
			}
			out.identities["refs"] = info
			continue
		}
		if name == "logs" {
			logs, err := ports.openDirectory(int(admin.Fd()), name, "wb-repair-logs", "open retained Git log")
			if err != nil {
				return out, err
			}
			info, statErr := ports.stat(logs)
			if statErr != nil {
				_ = logs.Close()
				return out, statErr
			}
			out.identities["logs"] = info
			children, err := ports.readNames(logs)
			if err != nil {
				_ = logs.Close()
				return out, err
			}
			if len(children) != 1 || children[0] != "HEAD" {
				_ = logs.Close()
				return out, fmt.Errorf("unrecognized Git admin log metadata")
			}
			err = readMissingRegistrationFile(logs, "HEAD", "logs/HEAD", &out, ports)
			_ = logs.Close()
			if err != nil {
				return out, err
			}
			continue
		}
		switch name {
		case "HEAD", "ORIG_HEAD", "commondir", "gitdir", "index":
		default:
			return out, fmt.Errorf("unrecognized or locked Git admin metadata: %s", name)
		}
		if err := readMissingRegistrationFile(admin, name, name, &out, ports); err != nil {
			return out, err
		}
	}
	for _, name := range []string{"HEAD", "commondir", "gitdir", "index"} {
		if _, ok := out.files[name]; !ok {
			return out, fmt.Errorf("required Git admin metadata unavailable: %s", name)
		}
	}
	return out, nil
}

func readMissingRegistrationFile(directory *os.File, name, key string, out *missingRegistrationSnapshot, ports missingRegistrationMetadataIO) error {
	// Open through the held directory without following links. Retain regular
	// file identity and bytes so a same-content replacement also refuses.
	file, err := ports.openFile(directory, name)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	before, err := ports.stat(file)
	if err != nil || !before.Mode().IsRegular() || before.Size() > 16<<20 {
		return fmt.Errorf("Git metadata is unavailable, oversized or not regular: %s", key)
	}
	content, err := ports.readContent(file)
	if err != nil || len(content) > 16<<20 {
		return fmt.Errorf("read bounded Git metadata %s: %v", key, err)
	}
	afterFile, err := ports.openFile(directory, name)
	if err != nil {
		return err
	}
	after, err := ports.stat(afterFile)
	_ = afterFile.Close()
	if err != nil || !os.SameFile(before, after) || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return fmt.Errorf("Git metadata identity changed: %s", key)
	}
	out.files[key], out.identities[key] = content, before
	return nil
}

func sameMissingRegistrationSnapshot(a, b missingRegistrationSnapshot) bool {
	if !reflect.DeepEqual(a.files, b.files) || len(a.identities) != len(b.identities) {
		return false
	}
	for name, info := range a.identities {
		if !os.SameFile(info, b.identities[name]) {
			return false
		}
	}
	return true
}

// Compare raw NUL-delimited paths, modes and object IDs, including every stage.
// This also rejects intent-to-add entries that diff-index may omit.
func missingRegistrationIndexMatchesTree(index, tree string) bool {
	expected := strings.Split(tree, "\x00")
	actual := strings.Split(index, "\x00")
	if len(expected) != len(actual) {
		return false
	}
	for i, entry := range expected {
		if entry == "" {
			if actual[i] != "" {
				return false
			}
			continue
		}
		header, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 || actual[i] != fields[0]+" "+fields[2]+" 0\t"+path {
			return false
		}
	}
	return true
}
