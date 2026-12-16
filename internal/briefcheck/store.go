package briefcheck

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Record kinds in the store. Records are appended and never rewritten.
const (
	KindCheck = "check"
	KindLabel = "label"
)

// StoreDirName is the store's directory under the WB home.
const StoreDirName = "briefs"

// storeFileName is the append-only JSON-lines file inside the store.
const storeFileName = "checks.jsonl"

// checkIDPrefix follows the repository's prefixed random-hex ID style.
const checkIDPrefix = "brief-"

// Text is one input stored in full beside its digest.
type Text struct {
	Path   string `json:"path,omitempty"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
	Text   string `json:"text"`
}

// NewText digests one input.
func NewText(path, text string) Text {
	return Text{Path: path, SHA256: sha256Hex([]byte(text)), Bytes: len(text), Text: text}
}

// CheckRecord is one check, analysable on its own: the brief and the original
// prompt in full, the digest of everything the models were sent, and every
// answer. It never holds a key.
type CheckRecord struct {
	Kind           string    `json:"kind"`
	CheckID        string    `json:"check_id"`
	Time           time.Time `json:"time"`
	WBVersion      string    `json:"wb_version"`
	StandardPath   string    `json:"standard_path"`
	StandardSHA256 string    `json:"standard_sha256"`
	Brief          Text      `json:"brief"`
	OriginalPrompt *Text     `json:"original_prompt"`
	Source         string    `json:"source,omitempty"`
	Tags           []string  `json:"tags,omitempty"`
	Outcome
}

// LabelRecord is a person's ground truth for one question of one check.
type LabelRecord struct {
	Kind      string    `json:"kind"`
	CheckID   string    `json:"check_id"`
	Question  string    `json:"question"`
	Yes       bool      `json:"yes"`
	Note      string    `json:"note,omitempty"`
	Time      time.Time `json:"time"`
	WBVersion string    `json:"wb_version"`
}

// NewCheckID returns a fresh check ID.
func NewCheckID() string {
	var random [12]byte
	// crypto/rand.Read fills the buffer or terminates the process.
	_, _ = rand.Read(random[:])
	return checkIDPrefix + hex.EncodeToString(random[:])
}

// Store is the private, append-only record of brief checks.
type Store struct {
	Dir string
	// openAppend is the write seam; nil means the real file.
	openAppend func(path string) (io.WriteCloser, error)
}

// Path is the JSON-lines file holding every record.
func (store Store) Path() string { return filepath.Join(store.Dir, storeFileName) }

// Append adds one record as one line. The directory is created 0700 and the
// file 0600; each record is a single write to a file opened for appending.
func (store Store) Append(record any) error {
	line, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode brief record: %w", err)
	}
	if err := os.MkdirAll(store.Dir, 0o700); err != nil {
		return fmt.Errorf("create brief store %s: %w", store.Dir, err)
	}
	open := store.openAppend
	if open == nil {
		open = openAppendFile
	}
	file, err := open(store.Path())
	if err != nil {
		return fmt.Errorf("open brief store: %w", err)
	}
	_, err = file.Write(append(line, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("append brief record: %w", err)
	}
	return nil
}

func openAppendFile(path string) (io.WriteCloser, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
}

// Records are every record in the store, in append order.
type Records struct {
	Checks []CheckRecord
	Labels []LabelRecord
	// Skipped counts lines that are not a readable record, such as a line a
	// crash cut short; they are reported, never fatal.
	Skipped int
}

// Read loads the store. A store that does not exist yet is empty.
func (store Store) Read() (Records, error) {
	file, err := os.Open(store.Path())
	if errors.Is(err, os.ErrNotExist) {
		return Records{}, nil
	}
	if err != nil {
		return Records{}, fmt.Errorf("open brief store: %w", err)
	}
	defer func() { _ = file.Close() }()
	return readRecords(file)
}

func readRecords(reader io.Reader) (Records, error) {
	var records Records
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 64<<20)
	for scanner.Scan() {
		var kind struct {
			Kind string `json:"kind"`
		}
		line := scanner.Bytes()
		if json.Unmarshal(line, &kind) != nil {
			records.Skipped++
			continue
		}
		switch kind.Kind {
		case KindCheck:
			var record CheckRecord
			if json.Unmarshal(line, &record) != nil {
				records.Skipped++
				continue
			}
			records.Checks = append(records.Checks, record)
		case KindLabel:
			var record LabelRecord
			if json.Unmarshal(line, &record) != nil {
				records.Skipped++
				continue
			}
			records.Labels = append(records.Labels, record)
		default:
			records.Skipped++
		}
	}
	if err := scanner.Err(); err != nil {
		return Records{}, fmt.Errorf("read brief store: %w", err)
	}
	return records, nil
}

// ErrCheckNotFound reports a check ID the store does not hold.
var ErrCheckNotFound = errors.New("no recorded brief check")

// Find returns the recorded check with this ID: the read path from a check ID
// to its brief, original prompt, digests, answers and verdict.
func (store Store) Find(checkID string) (CheckRecord, error) {
	records, err := store.Read()
	if err != nil {
		return CheckRecord{}, err
	}
	for _, check := range records.Checks {
		if check.CheckID == checkID {
			return check, nil
		}
	}
	return CheckRecord{}, fmt.Errorf("%w %s", ErrCheckNotFound, checkID)
}

// ChecksForBrief returns every recorded check of the brief with this sha256,
// newest first: empty means the brief was never checked. It is the lookup from
// a worktree's brief (worktrees.WorktreeBrief) to its verdicts.
func (store Store) ChecksForBrief(briefSHA256 string) ([]CheckRecord, error) {
	records, err := store.Read()
	if err != nil {
		return nil, err
	}
	var checks []CheckRecord
	for _, check := range records.Checks {
		if check.Brief.SHA256 == briefSHA256 {
			checks = append(checks, check)
		}
	}
	sort.SliceStable(checks, func(i, j int) bool { return checks[i].Time.After(checks[j].Time) })
	return checks, nil
}
