package githubobserver

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sneat-dev/wb/internal/testenv"
)

// pathWithoutGH gives the test the PATH launchd gives a daemon's children. On a
// machine whose system directories hold a gh of their own (a Linux package) it
// is an empty directory instead, so that gh is off PATH everywhere.
func pathWithoutGH(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", "/usr/bin:/bin")
	if _, err := exec.LookPath("gh"); err == nil {
		t.Setenv("PATH", t.TempDir())
	}
}

// installGH writes script as the gh of a new directory and returns its path.
func installGH(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gh")
	if err := testenv.WriteExecutableFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// at is the lookup of an observer that was given one path.
func at(path string) func() (string, error) { return func() (string, error) { return path, nil } }

// TestALookupIsRepeatedUntilGHIsFoundAndThenKept counts the lookups of one
// process through a missing gh, its installation, many concurrent reads, and its
// move to another directory.
func TestALookupIsRepeatedUntilGHIsFoundAndThenKept(t *testing.T) {
	t.Parallel()
	installed, lookups := "", 0
	locate := KeepExecutable(func() (string, error) {
		lookups++
		if installed == "" {
			return "", ErrGHNotFound
		}
		return installed, nil
	})
	expect := func(want string, wantErr error, wantLookups int) {
		t.Helper()
		if path, err := locate(); path != want || !errors.Is(err, wantErr) || lookups != wantLookups {
			t.Fatalf("locate = %q, %v after %d lookups; want %q, %v after %d", path, err, lookups, want, wantErr, wantLookups)
		}
	}
	expect("", ErrGHNotFound, 1)
	expect("", ErrGHNotFound, 2)
	installed = installGH(t, "exit 0\n")
	var reads sync.WaitGroup
	for range 8 {
		reads.Go(func() { _, _ = locate() })
	}
	reads.Wait()
	expect(installed, nil, 3)
	if err := os.Remove(installed); err != nil {
		t.Fatal(err)
	}
	installed = installGH(t, "exit 0\n")
	expect(installed, nil, 4)
	expect(installed, nil, 4)
}

func TestAReadWithoutGHNamesTheLookupsAnswer(t *testing.T) {
	t.Parallel()
	observer := &Observer{StateDir: t.TempDir(), Locate: func() (string, error) { return "", ErrGHNotFound }}
	if result := observer.Execute(context.Background(), "", "version"); result.ExitCode != 1 || !errors.Is(result.Err, ErrGHNotFound) {
		t.Fatalf("Execute = %+v, want exit 1 and ErrGHNotFound", result)
	}
	if _, err := observer.Get(context.Background(), GetRequest{Repository: "acme/app", Endpoint: "repos/acme/app"}); !errors.Is(err, ErrGHNotFound) {
		t.Fatalf("Get = %v, want ErrGHNotFound", err)
	}
}

func TestGHOutsidePATHIsFoundInAnInstallDirectoryAndRun(t *testing.T) {
	pathWithoutGH(t)
	installed := installGH(t, `printf 'HTTP/2 200 OK\n\n{"ran":"installed"}'`+"\n")
	directories := []string{t.TempDir(), filepath.Dir(installed)}

	found, err := FindExecutable(directories)
	if err != nil || found != installed {
		t.Fatalf("FindExecutable = %q, %v; want %q", found, err, installed)
	}
	request := GetRequest{Repository: "acme/app", Endpoint: "repos/acme/app"}
	reader := (&Observer{StateDir: t.TempDir(), Locate: at(found)}).Reader()
	response, err := Get(WithReader(context.Background(), reader), request)
	if err != nil || string(response.Body) != `{"ran":"installed"}` {
		t.Fatalf("a read through the found gh = %q, %v", response.Body, err)
	}
	if out, err := Read(WithReader(context.Background(), reader), "", "version"); err != nil || !strings.Contains(string(out), "installed") {
		t.Fatalf("Read through the found gh = %q, %v", out, err)
	}
	if result := Execute(WithReader(context.Background(), reader), "", "version"); result.Err != nil {
		t.Fatalf("Execute through the found gh = %+v", result)
	}
	// The control: an observer that was given no path cannot read anything here.
	if _, err := (&Observer{StateDir: t.TempDir()}).Get(context.Background(), request); !errors.Is(err, ErrGHNotFound) {
		t.Fatalf("a read by name = %v, want ErrGHNotFound", err)
	}
}

func TestTheGHOnPATHIsPreferredToAnInstalledOne(t *testing.T) {
	onPath, installed := installGH(t, "exit 0\n"), installGH(t, "exit 0\n")
	t.Setenv("PATH", filepath.Dir(onPath))
	if found, err := FindExecutable([]string{filepath.Dir(installed)}); err != nil || found != onPath {
		t.Fatalf("FindExecutable = %q, %v; want the one on PATH, %q", found, err, onPath)
	}
}

func TestAGHThatCannotRunIsNotFound(t *testing.T) {
	pathWithoutGH(t)
	notExecutable := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := FindExecutable([]string{t.TempDir(), filepath.Dir(notExecutable)}); found != "" || !errors.Is(err, ErrGHNotFound) {
		t.Fatalf("FindExecutable = %q, %v; want ErrGHNotFound", found, err)
	}
}

func TestTheInstallDirectoriesAreTheUsualPackageManagers(t *testing.T) {
	t.Parallel()
	if got := InstallDirectories(); !slices.Equal(got, []string{"/opt/homebrew/bin", "/usr/local/bin", "/home/linuxbrew/.linuxbrew/bin"}) {
		t.Fatalf("InstallDirectories = %v", got)
	}
}

// TestAFailedReadSaysWhetherGHIsMissingOrNotSignedIn runs real processes that
// answer as gh 2.108 does, and pins that the text of each failure is what it
// was: only errors.Is learns more.
func TestAFailedReadSaysWhetherGHIsMissingOrNotSignedIn(t *testing.T) {
	t.Parallel()
	const signInAdvice = "To get started with GitHub CLI, please run:  gh auth login"
	for name, test := range map[string]struct {
		executable string
		want       error
		text       string
	}{
		"removed since it was found": {filepath.Join(t.TempDir(), "gh"), ErrGHNotFound, "no such file"},
		"no credentials":             {installGH(t, "echo '"+signInAdvice+"' >&2\nexit 4\n"), ErrGHNotSignedIn, "gh api repos/acme/app: exit status 4: " + signInAdvice},
		"a refused token": {installGH(t, "echo 'gh: Bad credentials (HTTP 401)' >&2\nprintf 'HTTP/2.0 401 Unauthorized\\n\\n{}'\nexit 1\n"),
			ErrGHNotSignedIn, "GitHub repos/acme/app returned HTTP 401: gh: Bad credentials (HTTP 401)"},
		"an unknown repository": {installGH(t, "echo 'gh: Not Found (HTTP 404)' >&2\nprintf 'HTTP/2.0 404 Not Found\\n\\n{}'\nexit 1\n"),
			nil, "GitHub repos/acme/app returned HTTP 404: gh: Not Found (HTTP 404)"},
		"another failure": {installGH(t, "echo 'gh: broken' >&2\nexit 1\n"), nil, "gh api repos/acme/app: exit status 1: gh: broken"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			observer := &Observer{StateDir: t.TempDir(), Locate: at(test.executable)}
			_, err := observer.Get(context.Background(), GetRequest{Repository: "acme/app", Endpoint: "repos/acme/app"})
			if err == nil || !strings.Contains(err.Error(), test.text) {
				t.Fatalf("error = %v, want the text %q", err, test.text)
			}
			for _, cause := range []error{ErrGHNotFound, ErrGHNotSignedIn} {
				if got, want := errors.Is(err, cause), cause == test.want; got != want {
					t.Errorf("errors.Is(%v, %v) = %v, want %v", err, cause, got, want)
				}
			}
			var exit *exec.ExitError
			if result := observer.Execute(context.Background(), "", "version"); test.want != ErrGHNotFound && !errors.As(result.Err, &exit) {
				t.Errorf("the exit status is lost: %v", result.Err)
			}
		})
	}
}

func TestAMissingWorkingDirectoryIsNotAMissingGH(t *testing.T) {
	t.Parallel()
	observer := &Observer{Locate: at(installGH(t, "exit 0\n"))}
	result := observer.Execute(context.Background(), filepath.Join(t.TempDir(), "absent"), "version")
	if result.Err == nil || errors.Is(result.Err, ErrGHNotFound) {
		t.Fatalf("error = %v, want a failure that does not blame gh", result.Err)
	}
}
