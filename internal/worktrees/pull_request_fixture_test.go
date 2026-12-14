package worktrees

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/testenv"
)

type pullRequestOpenViews struct {
	Repository, Head, Base string
	Open                   bool
}

// installPullRequestResponses keeps immutable commit receipts separate from
// optional filtered open HEAD/base views. Other fixtures retain prior behavior.
func installPullRequestResponses(t *testing.T, payload, matchHead string, views ...pullRequestOpenViews) string {
	t.Helper()
	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "gh.log")
	script := filepath.Join(binDir, "gh")
	content := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$WB_TEST_GH_LOG"
if [ "$1 $2" != "api --paginate" ]; then
    echo "unexpected gh command: $*" >&2
    exit 2
fi
if [ "$WB_TEST_PR_OPEN_VIEWS" = true ]; then
    case "$3" in
        "$WB_TEST_PR_OPEN_HEAD_QUERY"|"$WB_TEST_PR_OPEN_BASE_QUERY")
            if [ "$WB_TEST_PR_OPEN" = true ]; then printf '%s\n' "$WB_TEST_PRS_PAYLOAD"; else printf '[]\n'; fi
            exit 0 ;;
        "$WB_TEST_PR_OPEN_PREFIX?head="*"&per_page=100&state=open"|"$WB_TEST_PR_OPEN_PREFIX?base="*"&per_page=100&state=open")
            printf '[]\n'; exit 0 ;;
    esac
fi
if [ -n "$WB_TEST_PRS_MATCH_HEAD" ]; then
    case "$3" in
        *"$WB_TEST_PRS_MATCH_HEAD"*) ;;
        *) printf '[]\n'; exit 0;;
    esac
fi
printf '%s\n' "$WB_TEST_PRS_PAYLOAD"
`
	if err := testenv.WriteExecutableFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WB_TEST_PR_OPEN_VIEWS", "false")
	if len(views) > 0 {
		view := views[0]
		owner, _, _ := strings.Cut(view.Repository, "/")
		prefix := "repos/" + view.Repository + "/pulls"
		t.Setenv("WB_TEST_PR_OPEN_VIEWS", "true")
		t.Setenv("WB_TEST_PR_OPEN_PREFIX", prefix)
		t.Setenv("WB_TEST_PR_OPEN_HEAD_QUERY", prefix+"?head="+url.QueryEscape(owner+":"+view.Head)+"&per_page=100&state=open")
		t.Setenv("WB_TEST_PR_OPEN_BASE_QUERY", prefix+"?base="+url.QueryEscape(view.Base)+"&per_page=100&state=open")
		t.Setenv("WB_TEST_PR_OPEN", "false")
		if view.Open {
			t.Setenv("WB_TEST_PR_OPEN", "true")
		}
	}
	t.Setenv("WB_TEST_PRS_PAYLOAD", payload)
	t.Setenv("WB_TEST_PRS_MATCH_HEAD", matchHead)
	t.Setenv("WB_TEST_GH_LOG", logPath)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}
