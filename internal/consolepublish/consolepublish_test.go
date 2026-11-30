package consolepublish

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/api/console"
	"github.com/sneat-dev/wb/internal/cockpit/fleet"
)

func fixedKey(t *testing.T, fill string) TaskKey {
	t.Helper()
	key, err := NewTaskKey(strings.NewReader(strings.Repeat(fill, TaskKeyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

func TestTaskKeysAreStableKeyedAndFingerprinted(t *testing.T) {
	t.Parallel()
	key, other := fixedKey(t, "a"), fixedKey(t, "b")
	first, again := key.Of("task-a"), key.Of("task-a")
	if first != again || first == other.Of("task-a") || first == key.Of("task-b") {
		t.Fatal("a task key must be deterministic per key and name, and differ across keys and names")
	}
	if len(key.Of("task-a")) != 22 || key.Of("") != "" {
		t.Fatalf("Of() = %q; an empty task has no key", key.Of("task-a"))
	}
	if len(key.ID()) != 16 || key.ID() == other.ID() {
		t.Fatalf("ID() = %q", key.ID())
	}
	parsed, err := ParseTaskKey(key.Text())
	if err != nil || parsed.ID() != key.ID() {
		t.Fatalf("ParseTaskKey(Text()) = %v, %v", parsed, err)
	}
	for _, text := range []string{"", "not base64!", "c2hvcnQ"} {
		if _, err := ParseTaskKey(text); !errors.Is(err, ErrInvalidTaskKey) {
			t.Fatalf("ParseTaskKey(%q) = %v", text, err)
		}
	}
	if _, err := NewTaskKey(brokenReader{}); err == nil {
		t.Fatal("a failed random source must fail key generation")
	}
	if got := key.entry("wt", "wt-123"); !strings.HasPrefix(got, "wt-k") || got == other.entry("wt", "wt-123") {
		t.Fatalf("entry() = %q", got)
	}
}

func TestTaskKeyFileIsCreatedOnceAndKeptPrivate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials", TaskKeyFile)
	created, isNew, err := LoadOrCreateTaskKey(path, strings.NewReader(strings.Repeat("z", TaskKeyBytes)))
	if err != nil || !isNew {
		t.Fatalf("first load = %v, %v", isNew, err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode = %v", info.Mode().Perm())
	}
	loaded, isNew, err := LoadOrCreateTaskKey(path, brokenReader{})
	if err != nil || isNew || loaded.ID() != created.ID() {
		t.Fatalf("second load = %v, %v, %v", loaded.ID(), isNew, err)
	}
	if err := InstallTaskKey(path, created); err != nil {
		t.Fatalf("installing the same key again is a no-op: %v", err)
	}
	if err := InstallTaskKey(path, fixedKey(t, "q")); !errors.Is(err, ErrTaskKeyMismatch) {
		t.Fatalf("a different key must never replace the existing one: %v", err)
	}
	garbled := filepath.Join(dir, "garbled-key")
	if err := os.WriteFile(garbled, []byte("a b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InstallTaskKey(garbled, created); !errors.Is(err, ErrTaskKeyMismatch) {
		t.Fatalf("an unreadable existing key is not silently replaced: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreateTaskKey(path, nil); err == nil || !strings.Contains(err.Error(), "other users") {
		t.Fatalf("a readable key file must be refused, got %v", err)
	}
}

func TestTaskKeyFileFailuresAreReported(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	garbage := filepath.Join(dir, "garbage")
	if err := os.WriteFile(garbage, []byte("two tokens\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreateTaskKey(garbage, nil); !errors.Is(err, ErrInvalidTaskKey) {
		t.Fatalf("garbage key file = %v", err)
	}
	short := filepath.Join(dir, "short")
	if err := os.WriteFile(short, []byte("c2hvcnQ\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreateTaskKey(short, nil); !errors.Is(err, ErrInvalidTaskKey) {
		t.Fatalf("short key file = %v", err)
	}
	asDirectory := filepath.Join(dir, "directory")
	if err := os.Mkdir(asDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreateTaskKey(asDirectory, nil); err == nil || !strings.Contains(err.Error(), "read console task key") {
		t.Fatalf("a directory in place of the key = %v", err)
	}
	underFile := filepath.Join(garbage, "key")
	if _, _, err := LoadOrCreateTaskKey(underFile, nil); err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("a path under a file = %v", err)
	}
	if _, _, err := LoadOrCreateTaskKey(filepath.Join(dir, "new"), brokenReader{}); err == nil {
		t.Fatal("no entropy must fail creation")
	}
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InstallTaskKey(filepath.Join(blocked, "sub", "key"), fixedKey(t, "a")); err == nil {
		t.Fatal("an uncreatable directory must fail installation")
	}
	if _, _, err := LoadOrCreateTaskKey(filepath.Join(dir, "missing", "key"), strings.NewReader(strings.Repeat("y", TaskKeyBytes))); err != nil {
		t.Fatalf("creation makes the credentials directory: %v", err)
	}
	readOnly := filepath.Join(dir, "readonly")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 {
		if _, _, err := LoadOrCreateTaskKey(filepath.Join(readOnly, "key"), strings.NewReader(strings.Repeat("x", TaskKeyBytes))); err == nil {
			t.Fatal("an unwritable directory must fail creation")
		}
	}
}

func publishableEnvelope() fleet.Envelope {
	repository := fleet.Repository{Entry: fleet.Entry{ID: "rp-1"}, Name: "acme/widgets", DefaultBranch: "main"}
	return fleet.Envelope{SchemaVersion: fleet.ExportSchemaVersion, Machine: "macbook", Fleet: &fleet.Document{
		RepositoriesTotal: 1, Repositories: []fleet.Repository{repository},
		Machines: []fleet.Machine{{Entry: fleet.Entry{ID: "mc-1", ObservedAt: time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)}, WBVersion: "0.211.0"}},
		Worktrees: []fleet.Worktree{
			{Entry: fleet.Entry{ID: "wt-main"}, Repository: "rp-1", Name: "widgets", Task: "", Branch: "main"},
			{Entry: fleet.Entry{ID: "wt-a"}, Repository: "rp-1", Name: "task-a", Task: "task-a", Branch: "feature/a"},
		},
		PullRequests: []fleet.PullRequest{{Entry: fleet.Entry{ID: "pr-7"}, Repository: "rp-1", Worktree: "wt-a", Branch: "feature/a", Number: 7, FailedCheck: "lint"}},
		Agents:       []fleet.Agent{{Entry: fleet.Entry{ID: "ag-1"}, Kind: fleet.AgentRun, State: "running", Task: "task-a", Worktrees: []string{"wt-a"}}},
	}}
}

func TestReduceKeepsTheDefaultBranchAndHashesCanonically(t *testing.T) {
	t.Parallel()
	key := fixedKey(t, "a")
	first, err := Reduce(publishableEnvelope(), nil, console.LevelRepositories, key)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := Reduce(publishableEnvelope(), nil, console.LevelRepositories, key)
	if first.Hash != again.Hash || !strings.HasPrefix(first.Hash, "sha256:") || first.TaskKeyID != key.ID() {
		t.Fatalf("hash %s vs %s, key id %s", first.Hash, again.Hash, first.TaskKeyID)
	}
	var decoded struct {
		Fleet struct {
			Worktrees []map[string]any `json:"worktrees"`
			Pulls     []map[string]any `json:"pull_requests"`
			Agents    []map[string]any `json:"agents"`
		} `json:"fleet"`
	}
	if err := json.Unmarshal(first.Envelope, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Fleet.Worktrees[0]["branch"] != "main" || decoded.Fleet.Worktrees[0]["task_key"] != nil {
		t.Fatalf("a default-branch worktree keeps its branch and has no task: %v", decoded.Fleet.Worktrees[0])
	}
	named := decoded.Fleet.Worktrees[1]
	if named["branch"] != nil || named["task"] != nil || named["name"] != nil || named["task_key"] != key.Of("task-a") || named["id"] == "wt-a" {
		t.Fatalf("a task worktree is withheld and re-keyed: %v", named)
	}
	pull := decoded.Fleet.Pulls[0]
	if pull["worktree"] != nil || pull["branch"] != nil || pull["failed_check"] != nil || pull["number"] != float64(7) {
		t.Fatalf("pull request = %v", pull)
	}
	agent := decoded.Fleet.Agents[0]
	if agent["task"] != nil || agent["worktrees"] != nil || agent["task_key"] != key.Of("task-a") {
		t.Fatalf("agent = %v", agent)
	}
	full, err := Reduce(publishableEnvelope(), nil, console.LevelFull, key)
	if err != nil || full.TaskKeyID != key.ID() || !strings.Contains(string(full.Envelope), `"task":"task-a"`) {
		t.Fatalf("full = %+v, %v", full, err)
	}
	if err := console.CheckLevel(full.RepositoriesEnvelope, console.LevelRepositories); err != nil {
		t.Fatalf("full repositories copy failed CheckLevel: %v", err)
	}
	if string(full.RepositoriesEnvelope) != string(first.Envelope) {
		t.Fatalf("full repositories copy differs from repositories-detail snapshot:\nfull: %s\nrepo: %s", full.RepositoriesEnvelope, first.Envelope)
	}
	now := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	fullRequest := full.Request(now)
	if err := fullRequest.Validate(); err != nil || fullRequest.TaskKeyID != key.ID() || string(fullRequest.RepositoriesEnvelope) != string(first.Envelope) {
		t.Fatalf("full request = %+v, err = %v", fullRequest, err)
	}
	request := first.Request(now)
	if request.Validate() != nil || request.Hash != first.Hash || string(request.Envelope) != string(first.Envelope) || len(request.RepositoriesEnvelope) != 0 {
		t.Fatalf("request = %+v", request)
	}
}

func TestReduceFullCopiesThroughputAndMatchesRepositoriesTaskKeys(t *testing.T) {
	t.Parallel()
	key := fixedKey(t, "k")
	throughput := &fleet.Throughput{WindowDays: 7, Slowest: []fleet.ThroughputTask{
		{Task: "task-a", DurationSeconds: 90, LandedAt: time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)},
	}}
	repos, err := Reduce(publishableEnvelope(), throughput, console.LevelRepositories, key)
	if err != nil {
		t.Fatal(err)
	}
	full, err := Reduce(publishableEnvelope(), throughput, console.LevelFull, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := console.CheckLevel(full.RepositoriesEnvelope, console.LevelRepositories); err != nil {
		t.Fatalf("CheckLevel(full.RepositoriesEnvelope, repositories) = %v", err)
	}
	if string(full.RepositoriesEnvelope) != string(repos.Envelope) {
		t.Fatalf("repositories copy mismatch:\ngot:  %s\nwant: %s", full.RepositoriesEnvelope, repos.Envelope)
	}
	var decoded struct {
		Fleet struct {
			Worktrees  []map[string]any `json:"worktrees"`
			Agents     []map[string]any `json:"agents"`
			Throughput struct {
				Slowest []map[string]any `json:"slowest"`
			} `json:"throughput"`
		} `json:"fleet"`
	}
	if err := json.Unmarshal(full.RepositoriesEnvelope, &decoded); err != nil {
		t.Fatal(err)
	}
	wantTaskKey := key.Of("task-a")
	if decoded.Fleet.Worktrees[1]["task_key"] != wantTaskKey ||
		decoded.Fleet.Agents[0]["task_key"] != wantTaskKey ||
		decoded.Fleet.Throughput.Slowest[0]["task_key"] != wantTaskKey {
		t.Fatalf("task keys in full repositories copy = %+v, want %q", decoded.Fleet, wantTaskKey)
	}
	if err := full.Request(time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)).Validate(); err != nil {
		t.Fatalf("full request invalid: %v", err)
	}
}

func TestReduceRefusesWhatMustNotBePublished(t *testing.T) {
	t.Parallel()
	key := fixedKey(t, "a")
	warming := publishableEnvelope()
	warming.Fleet.WarmingUp = true
	unlistable := publishableEnvelope()
	unlistable.Fleet.Error, unlistable.Fleet.RepositoriesTotal = fleet.ErrorRepositoriesUnreadable, 0
	for name, envelope := range map[string]fleet.Envelope{"metrics only": {}, "warming up": warming, "unlistable": unlistable} {
		if _, err := Reduce(envelope, nil, console.LevelFull, key); !errors.Is(err, ErrNothingToPublish) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Reduce(publishableEnvelope(), nil, console.LevelRepositories, TaskKey{}); !errors.Is(err, ErrInvalidTaskKey) {
		t.Errorf("repositories detail without a key = %v", err)
	}
	if _, err := Reduce(publishableEnvelope(), nil, "summary", key); err == nil {
		t.Error("summary is a share level, never a machine detail level")
	}
	unencodable := &fleet.Throughput{Slowest: []fleet.ThroughputTask{{Task: "t", LandedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}}
	if _, err := Reduce(publishableEnvelope(), unencodable, console.LevelRepositories, key); err == nil {
		t.Error("an unencodable snapshot must fail, not publish")
	}
}

func TestReduceFullRepublishesWhenOnlyTheTaskKeyChanges(t *testing.T) {
	t.Parallel()
	first, err := Reduce(publishableEnvelope(), nil, console.LevelFull, fixedKey(t, "a"))
	if err != nil {
		t.Fatal(err)
	}
	again, err := Reduce(publishableEnvelope(), nil, console.LevelFull, fixedKey(t, "a"))
	if err != nil || again.Hash != first.Hash {
		t.Fatalf("same fleet and key: hash %q, want %q (%v)", again.Hash, first.Hash, err)
	}
	rekeyed, err := Reduce(publishableEnvelope(), nil, console.LevelFull, fixedKey(t, "b"))
	if err != nil {
		t.Fatal(err)
	}
	if string(rekeyed.Envelope) != string(first.Envelope) {
		t.Fatal("a new task key changed the full envelope itself")
	}
	if rekeyed.Hash == first.Hash {
		t.Fatal("a new task key kept the hash, so the publisher would skip the new repositories copy")
	}
}

func TestReduceHashesOneEnvelopeAloneAndAFullSnapshotWithItsCopyAndKeyID(t *testing.T) {
	t.Parallel()
	repositories, err := Reduce(publishableEnvelope(), nil, console.LevelRepositories, fixedKey(t, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(repositories.Envelope); repositories.Hash != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("a repositories snapshot hashes its envelope alone: %s", repositories.Hash)
	}
	full, err := Reduce(publishableEnvelope(), nil, console.LevelFull, fixedKey(t, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if full.Hash != console.SnapshotHash(full.Envelope, full.RepositoriesEnvelope, full.TaskKeyID) {
		t.Fatalf("a full snapshot with its copy is hashed by console.SnapshotHash: %s", full.Hash)
	}
	alone := full.WithoutRepositories()
	if sum := sha256.Sum256(full.Envelope); alone.Hash != "sha256:"+hex.EncodeToString(sum[:]) ||
		alone.TaskKeyID != "" || alone.RepositoriesEnvelope != nil || string(alone.Envelope) != string(full.Envelope) {
		t.Fatalf("a full snapshot without its copy hashes its envelope alone: %+v", alone)
	}
	if err := alone.Request(time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)).Validate(); err != nil {
		t.Fatalf("a full request without the copy is valid: %v", err)
	}
}

func TestReduceAtFullWithoutAUsableKeySendsTheFullEnvelopeAlone(t *testing.T) {
	t.Parallel()
	keyed, err := Reduce(publishableEnvelope(), nil, console.LevelFull, fixedKey(t, "a"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := Reduce(publishableEnvelope(), nil, console.LevelFull, TaskKey{})
	if err != nil {
		t.Fatalf("full detail without a key = %v", err)
	}
	if snapshot.RepositoriesEnvelope != nil || snapshot.TaskKeyID != "" || string(snapshot.Envelope) != string(keyed.Envelope) ||
		snapshot.Hash != keyed.WithoutRepositories().Hash {
		t.Fatalf("full detail without a key sends the full envelope alone: %+v", snapshot)
	}
	if err := snapshot.Request(time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)).Validate(); err != nil {
		t.Fatalf("full request without a key invalid: %v", err)
	}
}
