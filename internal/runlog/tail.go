package runlog

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// OutputTailBytes bounds the output kept for one command: the end of its
// combined stdout and stderr, where a test runner or build prints its result.
const OutputTailBytes = 4096

// tailDirName holds one tail per command, beside events.jsonl.
const tailDirName = "tails"

// OutputTail keeps the last OutputTailBytes bytes written to it. The child's
// stdout and stderr are copied by separate goroutines, so writes are locked.
type OutputTail struct {
	mu   sync.Mutex
	data []byte
}

// Write keeps the end of everything written; it never fails.
func (tail *OutputTail) Write(p []byte) (int, error) {
	tail.mu.Lock()
	defer tail.mu.Unlock()
	tail.data = append(tail.data, p...)
	if extra := len(tail.data) - OutputTailBytes; extra > 0 {
		tail.data = append([]byte(nil), tail.data[extra:]...)
	}
	return len(p), nil
}

// String is the kept tail.
func (tail *OutputTail) String() string {
	tail.mu.Lock()
	defer tail.mu.Unlock()
	return string(tail.data)
}

// CaptureOutput returns the writer whose tail Finish keeps for this command
// (spec/features/task-check#req:run-telemetry). Only a recorder inside a
// managed worktree keeps it.
func (recorder *Recorder) CaptureOutput() *OutputTail {
	recorder.tail = &OutputTail{}
	return recorder.tail
}

// tailRecord is one kept tail and the operation it came from.
type tailRecord struct {
	OperationID string `json:"operation_id"`
	ArgsSHA256  string `json:"args_sha256"`
	Tail        string `json:"tail"`
}

var argsDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// writeOutputTail replaces the command's kept tail through a private
// temporary file and a rename, so a reader never sees half a record.
func writeOutputTail(runDir string, record tailRecord) error {
	dir := filepath.Join(runDir, tailDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create output tail directory: %w", err)
	}
	// The record is strings only, so encoding cannot fail.
	data, _ := json.Marshal(record)
	temp, err := os.CreateTemp(dir, ".tail-*")
	if err != nil {
		return fmt.Errorf("create output tail: %w", err)
	}
	_, err = temp.Write(data)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temp.Name(), filepath.Join(dir, record.ArgsSHA256+".json"))
	}
	if err != nil {
		_ = os.Remove(temp.Name())
		return fmt.Errorf("write output tail: %w", err)
	}
	return nil
}

// ReadOutputTail returns the output tail kept in the managed worktree at root
// for the command with argument digest argsSHA256, when it is the tail of
// operationID; a later run of the same command replaces it, so any other
// tail is not reported.
func ReadOutputTail(root, argsSHA256, operationID string) (string, bool) {
	if !argsDigestPattern.MatchString(argsSHA256) {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(root, ".wb", "local", "run", tailDirName, argsSHA256+".json"))
	if err != nil {
		return "", false
	}
	var record tailRecord
	if json.Unmarshal(data, &record) != nil || record.OperationID != operationID || record.ArgsSHA256 != argsSHA256 {
		return "", false
	}
	return record.Tail, true
}

// headSHA is the HEAD commit of the checkout at root, or empty when it has
// none.
func headSHA(root string) string {
	output, err := exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}
