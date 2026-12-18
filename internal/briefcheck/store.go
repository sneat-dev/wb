package briefcheck

import (
	"bufio"
	"bytes"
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

// maxRecordBytes bounds one store line. Append refuses a larger record and
// Read skips a larger line, so one oversized record can never make every
// later lookup fail.
const maxRecordBytes = 64 << 20

// privateFile is the store file as Append and Read use it; tests substitute
// it to reach every failure.
type privateFile interface {
	io.Reader
	io.ReaderAt
	io.Writer
	io.Closer
	Stat() (os.FileInfo, error)
	Chmod(os.FileMode) error
}

// Store is the private, append-only record of brief checks: a 0700
// directory holding one 0600 JSON-lines file, both owned by the user and
// neither a symlink. The modes are enforced on every open, not only at
// creation: a wider mode is tightened, and a symlink, another owner or a
// file of the wrong type is refused.
type Store struct {
	Dir string
	// The seams below are zero in production, meaning the real filesystem
	// and maxRecordBytes.
	maxRecord int
	open      func(path string, flag int) (privateFile, error)
	lstat     func(path string) (os.FileInfo, error)
	chmod     func(path string, mode os.FileMode) error
}

// Path is the JSON-lines file holding every record.
func (store Store) Path() string { return filepath.Join(store.Dir, storeFileName) }

// Append adds one record as one line, in a single write to a file opened for
// appending. A final line a crash left without its newline is terminated
// first, so the new record is never glued to it.
func (store Store) Append(record any) error {
	line, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode brief record: %w", err)
	}
	if limit := store.recordLimit(); len(line) > limit {
		return fmt.Errorf("brief record of %d bytes exceeds the store's %d-byte line limit", len(line), limit)
	}
	file, err := store.openAppend()
	if err != nil {
		return err
	}
	err = appendLine(file, store.Path(), line)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("append brief record: %w", err)
	}
	return nil
}

// JSON escapes a byte into at most six (\u0026), so every text the answers
// to come can add is reserved six times over.
const jsonEscape = 6

// The fixed room a task check's size estimate keeps besides the texts it
// sizes from their real lengths: per voter and request, its digests, counts,
// attempts and error (detail bounded by the provider); per vote, its
// question key, answer and probability; per question, its consensus fields;
// per arbiter, its answer file (at most maxAnswerBytes) kept twice, on the
// arbiter result and on its questions.
const (
	voterRequestReserve  = 8 << 10
	voteReserve          = 256
	questionReserve      = 1 << 10
	arbiterAnswerReserve = 2 * jsonEscape * maxAnswerBytes
)

// FitsTask refuses, before any model is asked, a task check whose record
// would pass the store's line limit: the record as the inputs build it, plus
// the room the answers to come can take, sized from the plan's profile
// names, models and the bounded snapshot each reply may report. questions
// holds each request's question count.
func (store Store) FitsTask(record TaskRecord, plan Plan, questions []int) error {
	// A record of strings, digests and counts: encoding cannot fail.
	line, _ := json.Marshal(record)
	size := len(line)
	for _, count := range questions {
		for _, voter := range plan.Voters {
			// The name is kept on the request digest, the voter result and
			// each vote; the model and the snapshot on the result and each vote.
			name, model := len(voter.Name), len(voter.Profile.Model)+len(voter.Profile.Provider)+maxSnapshotBytes
			size += voterRequestReserve + jsonEscape*(2*name+model) + count*(voteReserve+jsonEscape*(name+model))
		}
		size += count * questionReserve
		if plan.Arbiter != nil {
			size += voterRequestReserve + jsonEscape*(len(plan.Arbiter.Name)+len(plan.Arbiter.Profile.Model)+len(plan.Arbiter.Profile.Provider)) + arbiterAnswerReserve
		}
	}
	if limit := store.recordLimit(); size > limit {
		return fmt.Errorf("the task check's record would be about %d bytes, over the store's %d-byte line limit", size, limit)
	}
	return nil
}

// Preflight opens the store for appending exactly as Append does, validates
// it and closes it, so a store that cannot take a record is refused before
// any model is asked.
func (store Store) Preflight() error {
	file, err := store.openAppend()
	if err != nil {
		return err
	}
	_, err = ensurePrivateFile(file, store.Path())
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

// openAppend creates the private directory if needed, refuses one that is
// not private, and opens the store file for appending.
func (store Store) openAppend() (privateFile, error) {
	if err := os.MkdirAll(store.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("create brief store %s: %w", store.Dir, err)
	}
	if err := store.ensurePrivateDir(); err != nil {
		return nil, err
	}
	file, err := store.openFile(os.O_RDWR | os.O_APPEND | os.O_CREATE)
	if err != nil {
		return nil, fmt.Errorf("open brief store: %w", err)
	}
	return file, nil
}

func appendLine(file privateFile, path string, line []byte) error {
	info, err := ensurePrivateFile(file, path)
	if err != nil {
		return err
	}
	var record []byte
	if info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := file.ReadAt(last, info.Size()-1); err != nil {
			return fmt.Errorf("read the store's last byte: %w", err)
		}
		if last[0] != '\n' {
			record = append(record, '\n')
		}
	}
	record = append(append(record, line...), '\n')
	_, err = file.Write(record)
	return err
}

func (store Store) openFile(flag int) (privateFile, error) {
	if store.open != nil {
		return store.open(store.Path(), flag)
	}
	file, err := openNoFollow(store.Path(), flag)
	if err != nil {
		return nil, err
	}
	return file, nil
}

// ensurePrivateDir refuses a store directory that is a symlink, not a
// directory, or owned by someone else, and tightens a wider mode to 0700.
func (store Store) ensurePrivateDir() error {
	lstat, chmod := store.lstat, store.chmod
	if lstat == nil {
		lstat = os.Lstat
	}
	if chmod == nil {
		chmod = os.Chmod
	}
	info, err := lstat(store.Dir)
	if err != nil {
		return fmt.Errorf("inspect brief store: %w", err)
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("brief store %s is a symlink; refusing it", store.Dir)
	case !info.IsDir():
		return fmt.Errorf("brief store %s is not a directory", store.Dir)
	}
	if err := checkOwner(info, store.Dir); err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := chmod(store.Dir, 0o700); err != nil {
			return fmt.Errorf("make brief store %s private: %w", store.Dir, err)
		}
	}
	return nil
}

// ensurePrivateFile refuses a store file that is not a regular file or is
// owned by someone else, and tightens a wider mode to 0600.
func ensurePrivateFile(file privateFile, path string) (os.FileInfo, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect brief store file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("brief store file %s is not a regular file", path)
	}
	if err := checkOwner(info, path); err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := file.Chmod(0o600); err != nil {
			return nil, fmt.Errorf("make brief store file %s private: %w", path, err)
		}
	}
	return info, nil
}

// checkOwner refuses a path another user owns.
func checkOwner(info os.FileInfo, path string) error {
	if uid, ok := ownerUID(info); ok && uid != os.Getuid() {
		return fmt.Errorf("%s belongs to another user; refusing it", path)
	}
	return nil
}

// Records are every record in the store, in append order.
type Records struct {
	Checks []CheckRecord
	// Tasks are task checks (spec/features/task-check), kept apart so no
	// brief lookup or label ever reads one as a brief check.
	Tasks  []TaskRecord
	Labels []LabelRecord
	// Skipped counts lines that are not a readable record, such as a line a
	// crash cut short or one over the line limit; they are reported, never
	// fatal.
	Skipped int
}

// Read loads the store, holding it to the same privacy rules as Append. A
// store that does not exist yet is empty.
func (store Store) Read() (Records, error) {
	lstat := store.lstat
	if lstat == nil {
		lstat = os.Lstat
	}
	if _, err := lstat(store.Dir); errors.Is(err, os.ErrNotExist) {
		return Records{}, nil
	}
	if err := store.ensurePrivateDir(); err != nil {
		return Records{}, err
	}
	file, err := store.openFile(os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return Records{}, nil
	}
	if err != nil {
		return Records{}, fmt.Errorf("open brief store: %w", err)
	}
	defer func() { _ = file.Close() }()
	if _, err := ensurePrivateFile(file, store.Path()); err != nil {
		return Records{}, err
	}
	return readRecords(file, store.recordLimit())
}

func (store Store) recordLimit() int {
	if store.maxRecord > 0 {
		return store.maxRecord
	}
	return maxRecordBytes
}

func readRecords(reader io.Reader, limit int) (Records, error) {
	var records Records
	buffered := bufio.NewReaderSize(reader, 64*1024)
	for {
		line, tooLong, err := readLine(buffered, limit)
		if err != nil && !errors.Is(err, io.EOF) {
			return Records{}, fmt.Errorf("read brief store: %w", err)
		}
		switch {
		case tooLong:
			records.Skipped++
		case len(line) > 0:
			records.add(line)
		}
		if err != nil {
			return records, nil
		}
	}
}

// readLine returns the next line without its newline. A line longer than
// limit is consumed and reported as tooLong, never held whole.
func readLine(reader *bufio.Reader, limit int) (line []byte, tooLong bool, err error) {
	for {
		chunk, err := reader.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(bytes.TrimSuffix(chunk, []byte("\n"))) > limit {
				tooLong, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimSuffix(line, []byte("\n")), tooLong, err
	}
}

func (records *Records) add(line []byte) {
	var kind struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(line, &kind) != nil {
		records.Skipped++
		return
	}
	switch kind.Kind {
	case KindCheck:
		var record CheckRecord
		if json.Unmarshal(line, &record) != nil {
			records.Skipped++
			return
		}
		records.Checks = append(records.Checks, record)
	case KindTask:
		var record TaskRecord
		if json.Unmarshal(line, &record) != nil {
			records.Skipped++
			return
		}
		records.Tasks = append(records.Tasks, record)
	case KindLabel:
		var record LabelRecord
		if json.Unmarshal(line, &record) != nil {
			records.Skipped++
			return
		}
		records.Labels = append(records.Labels, record)
	default:
		records.Skipped++
	}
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
// a worktree's brief (its creation_brief_sha256 in `wb worktree log`) to its verdicts.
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
