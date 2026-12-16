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
	if _, err := readRecords(iotest.ErrReader(errors.New("device gone"))); err == nil || !strings.Contains(err.Error(), "device gone") {
		t.Fatalf("read error = %v", err)
	}
}

type failingWriter struct{ writeErr, closeErr error }

func (writer failingWriter) Write(data []byte) (int, error) { return len(data), writer.writeErr }
func (writer failingWriter) Close() error                   { return writer.closeErr }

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
		"encode":    {Store{Dir: t.TempDir()}, make(chan int), "encode brief record"},
		"directory": {Store{Dir: filepath.Join(blocker, "briefs")}, sampleCheck("x", time.Now()), "create brief store"},
		"open":      {Store{Dir: t.TempDir(), openAppend: func(string) (io.WriteCloser, error) { return nil, failing }}, sampleCheck("x", time.Now()), "open brief store: quota"},
		"write":     {Store{Dir: t.TempDir(), openAppend: func(string) (io.WriteCloser, error) { return failingWriter{writeErr: failing}, nil }}, sampleCheck("x", time.Now()), "append brief record: quota"},
		"close":     {Store{Dir: t.TempDir(), openAppend: func(string) (io.WriteCloser, error) { return failingWriter{closeErr: failing}, nil }}, sampleCheck("x", time.Now()), "append brief record: quota"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := test.store.Append(test.record); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err = %v, want %q", err, test.want)
			}
		})
	}
	if _, err := (Store{Dir: blocker}).Read(); err == nil || !strings.Contains(err.Error(), "open brief store") {
		t.Fatalf("read through a file = %v", err)
	}
	if _, err := (Store{Dir: blocker}).Find("x"); err == nil {
		t.Fatal("find through a file succeeded")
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
