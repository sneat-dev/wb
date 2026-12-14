package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestGitCommandDiscoverableAndNarrowWriteBoundary(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run([]string{"commands", "--search", "git commit", "--format", "json"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("wb commands --search git commit failed: code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"wb git commit"`) {
		t.Fatalf("expected wb git commit in catalog search output:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"commands", "--search", "git push", "--format", "json"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("wb commands --search git push failed: code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"wb git push"`) {
		t.Fatalf("expected wb git push in catalog search output:\n%s", stdout.String())
	}

	// Read-only git commands must NOT be wrapped (exitUsage = 2).
	for _, forbidden := range []string{"status", "diff", "log", "show"} {
		stdout.Reset()
		stderr.Reset()
		code = run([]string{"git", forbidden}, &stdout, &stderr)
		if code != exitUsage {
			t.Fatalf("wb git %s exit code = %d, want %d (must not exist as wrapped command)", forbidden, code, exitUsage)
		}
	}
}
