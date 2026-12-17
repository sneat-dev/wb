package briefcheck

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func sampleCheck(id string, at time.Time) CheckRecord {
	original := NewText("prompt.md", "please fix the 403")
	return CheckRecord{
		Kind: KindCheck, CheckID: id, Time: at, WBVersion: "test",
		StandardPath: "/q.json", StandardSHA256: "std-sha",
		Brief: NewText("brief.md", "the whole brief"), OriginalPrompt: &original,
		Tags: []string{"pilot"}, Source: "orchestrator",
		Outcome: Outcome{Status: StatusReady, Verdict: VerdictReady, Rule: RuleUnanimous, MinResponses: 2},
	}
}

func TestStoreRoundTripsChecksAndLabelsPrivately(t *testing.T) {
	t.Parallel()
	store := Store{Dir: filepath.Join(t.TempDir(), "briefs")}
	at := time.Date(2026, 12, 16, 23, 0, 0, 0, time.UTC)
	check := sampleCheck("brief-1", at)
	label := LabelRecord{Kind: KindLabel, CheckID: "brief-1", Question: "P_ac", Yes: false, Note: "AC5 untested", Time: at, WBVersion: "test"}
	for _, record := range []any{check, label} {
		if err := store.Append(record); err != nil {
			t.Fatal(err)
		}
	}
	records, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(records.Checks) != 1 || !reflect.DeepEqual(records.Checks[0], check) || !reflect.DeepEqual(records.Labels, []LabelRecord{label}) || records.Skipped != 0 {
		t.Fatalf("records = %#v", records)
	}
	if dir, _ := os.Stat(store.Dir); dir.Mode().Perm() != 0o700 {
		t.Fatalf("store directory mode = %v", dir.Mode().Perm())
	}
	if file, _ := os.Stat(store.Path()); file.Mode().Perm() != 0o600 {
		t.Fatalf("store file mode = %v", file.Mode().Perm())
	}
	raw, _ := os.ReadFile(store.Path())
	if lines := strings.Count(string(raw), "\n"); lines != 2 {
		t.Fatalf("store has %d lines", lines)
	}
	found, err := store.Find("brief-1")
	if err != nil || found.Brief.Text != "the whole brief" || found.OriginalPrompt.Text != "please fix the 403" {
		t.Fatalf("found = %+v, %v", found, err)
	}
	if _, err := store.Find("brief-2"); !errors.Is(err, ErrCheckNotFound) {
		t.Fatalf("missing check error = %v", err)
	}
}

func TestStoredTextsCarryTheirDigests(t *testing.T) {
	t.Parallel()
	text := NewText("brief.md", "abc")
	if text.SHA256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" || text.Bytes != 3 || text.Text != "abc" {
		t.Fatalf("text = %+v", text)
	}
	if id := NewCheckID(); !strings.HasPrefix(id, "brief-") || len(id) != len("brief-")+24 || id == NewCheckID() {
		t.Fatalf("check id = %q", id)
	}
}

func TestStoreReadSkipsDamagedLinesAndToleratesAnAbsentStore(t *testing.T) {
	t.Parallel()
	store := Store{Dir: t.TempDir()}
	if records, err := store.Read(); err != nil || len(records.Checks)+len(records.Labels)+records.Skipped != 0 {
		t.Fatalf("absent = %+v, %v", records, err)
	}
	if records, err := (Store{Dir: filepath.Join(t.TempDir(), "never-created")}).Read(); err != nil || len(records.Checks) != 0 {
		t.Fatalf("absent directory = %+v, %v", records, err)
	}
	damaged := strings.Join([]string{
		`{"kind":"check","check_id":"ok","time":"2026-12-16T00:00:00Z"}`,
		`{"kind":"check","time":"yesterday"}`,
		`{"kind":"label","yes":"perhaps"}`,
		`{"kind":"future"}`,
		`{"kind":"check","check_id":"cut sho`,
	}, "\n")
	if err := os.WriteFile(store.Path(), []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}
	records, err := store.Read()
	if err != nil || len(records.Checks) != 1 || records.Checks[0].CheckID != "ok" || records.Skipped != 4 {
		t.Fatalf("records = %+v, %v", records, err)
	}
	if _, err := readRecords(iotest.ErrReader(errors.New("device gone")), maxRecordBytes); err == nil || !strings.Contains(err.Error(), "device gone") {
		t.Fatalf("read error = %v", err)
	}
}

// fakeFile is a store file whose every effect can fail.
type fakeFile struct {
	mode                                           os.FileMode
	size                                           int64
	sys                                            any
	statErr, chmodErr, readErr, writeErr, closeErr error
	written                                        []byte
}

type fakeInfo struct {
	mode os.FileMode
	size int64
	sys  any
}

func (info fakeInfo) Name() string       { return "checks.jsonl" }
func (info fakeInfo) Size() int64        { return info.size }
func (info fakeInfo) Mode() os.FileMode  { return info.mode }
func (info fakeInfo) ModTime() time.Time { return time.Time{} }
func (info fakeInfo) IsDir() bool        { return info.mode.IsDir() }
func (info fakeInfo) Sys() any           { return info.sys }

func (file *fakeFile) Read([]byte) (int, error) { return 0, io.EOF }
func (file *fakeFile) ReadAt(data []byte, _ int64) (int, error) {
	if file.readErr != nil {
		return 0, file.readErr
	}
	data[0] = '}'
	return 1, nil
}
func (file *fakeFile) Write(data []byte) (int, error) {
	file.written = append(file.written, data...)
	return len(data), file.writeErr
}
func (file *fakeFile) Close() error { return file.closeErr }
func (file *fakeFile) Stat() (os.FileInfo, error) {
	return fakeInfo{mode: file.mode, size: file.size, sys: file.sys}, file.statErr
}
func (file *fakeFile) Chmod(os.FileMode) error { return file.chmodErr }

func storeOpening(file *fakeFile) func(string, int) (privateFile, error) {
	return func(string, int) (privateFile, error) { return file, nil }
}

func TestStoreReportsEveryWriteFailure(t *testing.T) {
	t.Parallel()
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	failing := errors.New("quota")
	cases := map[string]struct {
		store  Store
		record any
		want   string
	}{
		"encode":      {Store{Dir: t.TempDir()}, make(chan int), "encode brief record"},
		"too large":   {Store{Dir: t.TempDir(), maxRecord: 10}, sampleCheck("x", time.Now()), "exceeds the store's 10-byte line limit"},
		"directory":   {Store{Dir: filepath.Join(blocker, "briefs")}, sampleCheck("x", time.Now()), "create brief store"},
		"inspect":     {Store{Dir: t.TempDir(), lstat: func(string) (os.FileInfo, error) { return nil, failing }}, sampleCheck("x", time.Now()), "inspect brief store: quota"},
		"dir chmod":   {Store{Dir: t.TempDir(), lstat: func(string) (os.FileInfo, error) { return fakeInfo{mode: os.ModeDir | 0o755}, nil }, chmod: func(string, os.FileMode) error { return failing }}, sampleCheck("x", time.Now()), "make brief store"},
		"open":        {Store{Dir: t.TempDir(), open: func(string, int) (privateFile, error) { return nil, failing }}, sampleCheck("x", time.Now()), "open brief store: quota"},
		"stat":        {Store{Dir: t.TempDir(), open: storeOpening(&fakeFile{statErr: failing})}, sampleCheck("x", time.Now()), "inspect brief store file: quota"},
		"not regular": {Store{Dir: t.TempDir(), open: storeOpening(&fakeFile{mode: os.ModeNamedPipe | 0o600})}, sampleCheck("x", time.Now()), "is not a regular file"},
		"file chmod":  {Store{Dir: t.TempDir(), open: storeOpening(&fakeFile{mode: 0o644, chmodErr: failing})}, sampleCheck("x", time.Now()), "make brief store file"},
		"last byte":   {Store{Dir: t.TempDir(), open: storeOpening(&fakeFile{mode: 0o600, size: 9, readErr: failing})}, sampleCheck("x", time.Now()), "read the store's last byte: quota"},
		"write":       {Store{Dir: t.TempDir(), open: storeOpening(&fakeFile{mode: 0o600, writeErr: failing})}, sampleCheck("x", time.Now()), "append brief record: quota"},
		"close":       {Store{Dir: t.TempDir(), open: storeOpening(&fakeFile{mode: 0o600, closeErr: failing})}, sampleCheck("x", time.Now()), "append brief record: quota"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := test.store.Append(test.record); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err = %v, want %q", err, test.want)
			}
		})
	}
	if _, err := (Store{Dir: blocker}).Read(); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("read through a file = %v", err)
	}
	if _, err := (Store{Dir: blocker}).Find("x"); err == nil {
		t.Fatal("find through a file succeeded")
	}
	for name, store := range map[string]Store{
		"open": {Dir: t.TempDir(), open: func(string, int) (privateFile, error) { return nil, failing }},
		"stat": {Dir: t.TempDir(), open: storeOpening(&fakeFile{statErr: failing})},
	} {
		if _, err := store.Read(); err == nil || !strings.Contains(err.Error(), "quota") {
			t.Fatalf("read %s: err = %v", name, err)
		}
	}
}

// Round 2 ruling 7: the preflight opens and validates the store exactly as
// Append does, and creates nothing but the empty private file.
func TestStorePreflightRefusesWhatAppendWouldRefuse(t *testing.T) {
	t.Parallel()
	failing := errors.New("quota")
	store := Store{Dir: filepath.Join(t.TempDir(), "briefs")}
	if err := store.Preflight(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(store.Path()); err != nil || info.Size() != 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("store file = %v, %v", info, err)
	}
	for name, test := range map[string]struct {
		store Store
		want  string
	}{
		"open":        {Store{Dir: t.TempDir(), open: func(string, int) (privateFile, error) { return nil, failing }}, "open brief store: quota"},
		"not regular": {Store{Dir: t.TempDir(), open: storeOpening(&fakeFile{mode: os.ModeNamedPipe | 0o600})}, "is not a regular file"},
		"close":       {Store{Dir: t.TempDir(), open: storeOpening(&fakeFile{mode: 0o600, closeErr: failing})}, "quota"},
	} {
		if err := test.store.Preflight(); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

// Ruling 10: modes are enforced on every open, not only at creation.
func TestStoreTightensWiderModesOnEveryOpen(t *testing.T) {
	t.Parallel()
	store := Store{Dir: filepath.Join(t.TempDir(), "briefs")}
	if err := os.Mkdir(store.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// WriteFile is subject to the umask, so widen explicitly.
	for path, mode := range map[string]os.FileMode{store.Dir: 0o755, store.Path(): 0o644} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Append(sampleCheck("brief-1", time.Now())); err != nil {
		t.Fatal(err)
	}
	modes := func() (os.FileMode, os.FileMode) {
		dir, _ := os.Stat(store.Dir)
		file, _ := os.Stat(store.Path())
		return dir.Mode().Perm(), file.Mode().Perm()
	}
	if dir, file := modes(); dir != 0o700 || file != 0o600 {
		t.Fatalf("after append: dir %v, file %v", dir, file)
	}
	_ = os.Chmod(store.Dir, 0o750)
	_ = os.Chmod(store.Path(), 0o640)
	if records, err := store.Read(); err != nil || len(records.Checks) != 1 {
		t.Fatalf("records = %+v, err = %v", records, err)
	}
	if dir, file := modes(); dir != 0o700 || file != 0o600 {
		t.Fatalf("after read: dir %v, file %v", dir, file)
	}
}

// Ruling 10: neither the store directory nor its file may be a symlink.
func TestStoreRefusesSymlinks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	linkedDir := Store{Dir: filepath.Join(root, "linked")}
	if err := os.Symlink(real, linkedDir.Dir); err != nil {
		t.Fatal(err)
	}
	if err := linkedDir.Append(sampleCheck("x", time.Now())); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("append through a linked directory = %v", err)
	}
	if _, err := linkedDir.Read(); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("read through a linked directory = %v", err)
	}
	linkedFile := Store{Dir: filepath.Join(root, "store")}
	if err := os.Mkdir(linkedFile.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "elsewhere.jsonl")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, linkedFile.Path()); err != nil {
		t.Fatal(err)
	}
	if err := linkedFile.Append(sampleCheck("x", time.Now())); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("append to a linked file = %v", err)
	}
	if _, err := linkedFile.Read(); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("read a linked file = %v", err)
	}
	if raw, _ := os.ReadFile(target); len(raw) != 0 {
		t.Fatalf("the link target was written: %q", raw)
	}
}

// Ruling 10 and Sol M5: a line a crash cut short is terminated before the
// next append, so the next record survives.
func TestStoreTerminatesACutLineBeforeAppending(t *testing.T) {
	t.Parallel()
	store := Store{Dir: t.TempDir()}
	if err := os.WriteFile(store.Path(), []byte(`{"kind":"check","check_id":"cut sho`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(sampleCheck("brief-next", time.Now())); err != nil {
		t.Fatal(err)
	}
	if found, err := store.Find("brief-next"); err != nil || found.CheckID != "brief-next" {
		t.Fatalf("found = %+v, err = %v", found, err)
	}
	if records, _ := store.Read(); records.Skipped != 1 {
		t.Fatalf("skipped = %d", records.Skipped)
	}
	file := &fakeFile{mode: 0o600, size: 5}
	if err := (Store{Dir: t.TempDir(), open: storeOpening(file)}).Append(LabelRecord{Kind: KindLabel}); err != nil || file.written[0] != '\n' {
		t.Fatalf("written = %q, err = %v", file.written, err)
	}
}

// Astra M3: a line over the limit is skipped, never fatal to the rest.
func TestStoreReadSkipsALineOverTheLimit(t *testing.T) {
	t.Parallel()
	raw := `{"kind":"label","check_id":"a"}` + "\n" + `{"kind":"label","check_id":"` + strings.Repeat("x", 200000) + `"}` + "\n" + `{"kind":"label","check_id":"b"}`
	records, err := readRecords(strings.NewReader(raw), 1000)
	if err != nil || len(records.Labels) != 2 || records.Labels[1].CheckID != "b" || records.Skipped != 1 {
		t.Fatalf("records = %+v, err = %v", records, err)
	}
	if records, err := readRecords(strings.NewReader("\n\n"), 10); err != nil || records.Skipped != 0 {
		t.Fatalf("blank lines = %+v, %v", records, err)
	}
}

func TestChecksForBriefFindsEveryCheckOfThatBriefNewestFirst(t *testing.T) {
	t.Parallel()
	store := Store{Dir: t.TempDir()}
	base := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	other := sampleCheck("brief-other", base.Add(time.Hour))
	other.Brief = NewText("other.md", "another brief")
	for _, record := range []CheckRecord{sampleCheck("brief-old", base), other, sampleCheck("brief-new", base.Add(2*time.Hour)), sampleCheck("brief-mid", base.Add(30*time.Minute))} {
		if err := store.Append(record); err != nil {
			t.Fatal(err)
		}
	}
	digest := NewText("", "the whole brief").SHA256
	checks, err := store.ChecksForBrief(digest)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, check := range checks {
		ids = append(ids, check.CheckID)
	}
	if !reflect.DeepEqual(ids, []string{"brief-new", "brief-mid", "brief-old"}) {
		t.Fatalf("checks = %v", ids)
	}
	if one, err := store.ChecksForBrief(other.Brief.SHA256); err != nil || len(one) != 1 || one[0].CheckID != "brief-other" {
		t.Fatalf("one = %+v, err = %v", one, err)
	}
	if none, err := store.ChecksForBrief(NewText("", "never checked").SHA256); err != nil || len(none) != 0 {
		t.Fatalf("never checked = %+v, err = %v", none, err)
	}
	if none, err := (Store{Dir: t.TempDir()}).ChecksForBrief(digest); err != nil || len(none) != 0 {
		t.Fatalf("empty store = %+v, err = %v", none, err)
	}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (Store{Dir: blocker}).ChecksForBrief(digest); err == nil {
		t.Fatal("an unreadable store had no error")
	}
}
