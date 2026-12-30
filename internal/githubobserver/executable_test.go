package githubobserver

import (
	"context"
	"errors"
	"slices"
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

func TestTheInstallDirectoriesAreTheUsualPackageManagers(t *testing.T) {
	t.Parallel()
	if got := InstallDirectories(); !slices.Equal(got, []string{"/opt/homebrew/bin", "/usr/local/bin", "/home/linuxbrew/.linuxbrew/bin"}) {
		t.Fatalf("InstallDirectories = %v", got)
	}
}
