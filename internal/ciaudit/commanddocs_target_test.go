package ciaudit

import (
	"errors"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/quality"
)

func TestCompareCommandDocsPendingRefusesEveryAddedPath(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		local, target string
		added         []string
	}{
		"grown":   {local: "wb a\nwb b\n", target: "# header\nwb a\n", added: []string{"wb b"}},
		"swapped": {local: "wb b\nwb c\n", target: "wb a\nwb b\n", added: []string{"wb c"}},
		"renamed": {local: "wb x\nwb y\n", target: "wb a\nwb b\nwb c\n", added: []string{"wb x", "wb y"}},
	} {
		root := t.TempDir()
		write(t, root, quality.CommandDocsPendingPath, test.local)
		git := &fakeUnitTierGit{t: t, currentBranch: "feature/x", showContent: test.target}
		findings, err := compareCommandDocsPending(root, "main", git.run)
		if err != nil || len(findings) != len(test.added) {
			t.Fatalf("%s: findings = %+v, err = %v", name, findings, err)
		}
		for i, path := range test.added {
			if findings[i].Code != "command-docs-pending-added" || findings[i].File != quality.CommandDocsPendingPath ||
				!strings.Contains(findings[i].Message, "adds "+path+", which main does not list") {
				t.Errorf("%s: finding %d = %+v, want %s", name, i, findings[i], path)
			}
		}
	}
}

func TestCompareCommandDocsPendingAcceptsASubsetAndExemptCases(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		local, target string
		branch        string
		showErr       error
	}{
		"unchanged":         {local: "wb a\n", target: "wb a\n", branch: "feature/x"},
		"shrunk":            {local: "wb a\n", target: "wb a\nwb b\n", branch: "feature/x"},
		"emptied":           {local: "# all documented\n", target: "wb a\n", branch: "feature/x"},
		"on the target":     {local: "wb a\nwb b\n", target: "", branch: "main"},
		"creating PR":       {local: "wb a\n", branch: "feature/x", showErr: gitShowPathMissingErr("origin/main", quality.CommandDocsPendingPath)},
		"created on branch": {local: "wb a\n", branch: "feature/x", showErr: gitShowPathExistsOnDiskButNotOnTargetErr("origin/main", quality.CommandDocsPendingPath)},
	} {
		root := t.TempDir()
		write(t, root, quality.CommandDocsPendingPath, test.local)
		git := &fakeUnitTierGit{t: t, currentBranch: test.branch, showContent: test.target, showErr: test.showErr}
		findings, err := compareCommandDocsPending(root, "main", git.run)
		if err != nil || len(findings) != 0 {
			t.Errorf("%s: findings = %+v, err = %v", name, findings, err)
		}
	}
	if findings, err := compareCommandDocsPending(t.TempDir(), " ", nil); findings != nil || err != nil {
		t.Fatalf("blank target = %v, %v", findings, err)
	}
}

func TestCompareCommandDocsPendingPropagatesErrors(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("boom")
	valid := t.TempDir()
	write(t, valid, quality.CommandDocsPendingPath, "wb a\n")
	for name, test := range map[string]struct {
		root string
		git  *fakeUnitTierGit
		want string
	}{
		"branch":      {valid, &fakeUnitTierGit{currentBranchErr: sentinel}, "determine the current branch"},
		"fetch":       {valid, &fakeUnitTierGit{currentBranch: "x", fetchErr: sentinel}, "fetch origin/main"},
		"local list":  {t.TempDir(), &fakeUnitTierGit{currentBranch: "x"}, "parse local internal/quality/testdata/command_docs.pending"},
		"show":        {valid, &fakeUnitTierGit{currentBranch: "x", showErr: sentinel}, "show origin/main:internal/quality/testdata/command_docs.pending"},
		"target list": {valid, &fakeUnitTierGit{currentBranch: "x", showContent: "not-a-path\n"}, "parse origin/main:internal/quality/testdata/command_docs.pending"},
	} {
		test.git.t = t
		if _, err := compareCommandDocsPending(test.root, "main", test.git.run); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: err = %v, want %q", name, err, test.want)
		}
	}
}
