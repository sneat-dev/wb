package githubobserver

import (
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"sync"
)

// ErrGHNotFound marks a failed GitHub command that never started because there
// is no gh to run: none on PATH, or none any more at the path that was found.
var ErrGHNotFound = errors.New("the GitHub CLI (gh) was not found")

// ErrGHNotSignedIn marks a failed GitHub command that gh or GitHub refused for
// want of valid credentials: gh has none, or GitHub answered 401 to them.
var ErrGHNotSignedIn = errors.New("the GitHub CLI (gh) is not signed in")

// ghExitNotSignedIn is the exit status gh documents for a command that needs
// authentication (`gh help exit-codes`).
const ghExitNotSignedIn = 4

// InstallDirectories is where the usual package managers put gh. A process
// started by launchd or systemd has a PATH without them.
func InstallDirectories() []string {
	return []string{"/opt/homebrew/bin", "/usr/local/bin", "/home/linuxbrew/.linuxbrew/bin"}
}

// FindExecutable is the path of gh: the one on PATH, else the first that can be
// run in directories, else ErrGHNotFound.
func FindExecutable(directories []string) (string, error) {
	if path, err := exec.LookPath("gh"); err == nil {
		return path, nil
	}
	for _, directory := range directories {
		if path, err := exec.LookPath(filepath.Join(directory, "gh")); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("%w on PATH or in %v", ErrGHNotFound, directories)
}

// KeepExecutable is find for a long-running process: it asks find until a gh is
// found and gives that path from then on. A path that can no longer be run is not
// found any more, so it asks again; installing gh therefore needs no restart. It
// is safe for concurrent reads.
func KeepExecutable(find func() (string, error)) func() (string, error) {
	var mu sync.Mutex
	kept := ""
	return func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if kept != "" {
			if _, err := exec.LookPath(kept); err == nil {
				return kept, nil
			}
		}
		var err error
		kept, err = find()
		return kept, err
	}
}

// Reader is the observer as the reads of one context (WithReader).
func (o *Observer) Reader() Reader {
	return Reader{Get: o.Get, Read: o.Read, Execute: o.Execute}
}

// causedError is an error whose cause is known. Its text is the error's own, so
// a message that shows it does not change; errors.Is finds both.
type causedError struct {
	error
	cause error
}

func (e causedError) Unwrap() []error { return []error{e.error, e.cause} }

// commandError adds to the failure of one gh run its cause, when it is that gh
// is missing or not signed in.
func commandError(err error, exitCode int) error {
	var path *fs.PathError
	switch {
	case errors.Is(err, exec.ErrNotFound),
		// A path that was found earlier and is gone. The same error about the
		// working directory (another Op) says nothing about gh.
		errors.As(err, &path) && path.Op == "fork/exec" && errors.Is(path, fs.ErrNotExist):
		return causedError{err, ErrGHNotFound}
	case exitCode == ghExitNotSignedIn:
		return causedError{err, ErrGHNotSignedIn}
	}
	return err
}
