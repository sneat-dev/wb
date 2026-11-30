package cmdpr

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/orchestrate"
)

func TestPrintPullRequestLandDisplaysUmbrella(t *testing.T) {
	t.Parallel()
	result := orchestrate.PullRequestLandResult{
		Outcome:     orchestrate.LandSuccess,
		Repository:  "sneat-co/backstage",
		PullRequest: 846,
		BaseRef:     "main",
		MergeSHA:    "0123456789abcdef0123456789abcdef01234567",
		Umbrella:    "github:sneat-co/backstage#845",
		Evidence:    map[string]string{},
	}
	var out bytes.Buffer
	if err := printPullRequestLand(outputCommand(&out), result); err != nil {
		t.Fatalf("printPullRequestLand: %v", err)
	}
	if !strings.Contains(out.String(), "umbrella: github:sneat-co/backstage#845") {
		t.Fatalf("printPullRequestLand output missing umbrella:\n%s", out.String())
	}

	// Writer errors on umbrella line propagate.
	for failAt := 1; failAt <= 3; failAt++ {
		if err := printPullRequestLand(newFailingCommand(failAt), result); err == nil {
			t.Fatalf("failAt=%d unexpectedly succeeded", failAt)
		}
	}
}
