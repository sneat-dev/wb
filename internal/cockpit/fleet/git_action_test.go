package fleet

import (
	"context"
	"strings"
	"testing"
)

func TestActionLocalReaderUsesHardenedGitAndRefusesUnsupportedRuntime(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"git version 2.50.0", "git version 2.44.0", "unreadable"} {
		run := newFakeCommand(t, func(call commandCall) gitReply {
			if call.Args[len(call.Args)-1] == "version" {
				return gitReply{Out: version}
			}
			if !strings.Contains(strings.Join(call.Args, " "), "core.fsmonitor=false") {
				t.Fatal("repository config hooks not suppressed")
			}
			return gitReply{Out: "approved-head"}
		})
		out, e := ReadLocalGit(context.Background(), run, "git", "/repo", "rev-parse", "HEAD")
		if version == "git version 2.50.0" {
			if e != nil || string(out) != "approved-head" {
				t.Fatalf("read=%s %v", out, e)
			}
		} else if e == nil {
			t.Fatal("unsupported Git accepted")
		}
	}
}
