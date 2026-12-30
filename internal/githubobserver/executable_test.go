package githubobserver

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
)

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

// TestConcurrentReadsShareOneLookup stays in the unit tier, because CI runs the
// race detector there. The test binary is the program that is found: all that
// counts is that it can be run.
func TestConcurrentReadsShareOneLookup(t *testing.T) {
	t.Parallel()
	found, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	lookups := 0
	locate := KeepExecutable(func() (string, error) { lookups++; return found, nil })
	var reads sync.WaitGroup
	for range 8 {
		reads.Go(func() {
			if path, err := locate(); path != found || err != nil {
				t.Errorf("locate = %q, %v; want %q", path, err, found)
			}
		})
	}
	reads.Wait()
	if lookups != 1 {
		t.Fatalf("%d lookups, want one for all reads", lookups)
	}
}

func TestTheInstallDirectoriesAreTheUsualPackageManagers(t *testing.T) {
	t.Parallel()
	if got := InstallDirectories(); !slices.Equal(got, []string{"/opt/homebrew/bin", "/usr/local/bin", "/home/linuxbrew/.linuxbrew/bin"}) {
		t.Fatalf("InstallDirectories = %v", got)
	}
}
